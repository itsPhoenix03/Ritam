package changes

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"ritam/internal/domain"
	"ritam/internal/fsutil"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// MonitorOptions configure a Monitor.
type MonitorOptions struct {
	// Root is the workspace whose changes are recorded.
	Root string
	// Enabled turns capture on (changes.enabled); off, every turn records
	// nothing.
	Enabled bool
	// SerializeWriters lets one turn of an agent that may write run at a
	// time (changes.serializeWriters), so each change is told apart.
	SerializeWriters bool
	// Scan is what snapshots leave out and keep: Exclude, ExcludeDirs,
	// RespectGitignore and MaxFileBytes. The monitor sets the rest.
	Scan ScanOptions
	// Agents names the team, whose build folders are left out
	// (BuildExcludes). It is asked at each turn's start, as the team can
	// change.
	Agents func() []domain.AgentID
	// Blobs keeps the content of what snapshots read. When it is nil,
	// BlobDir is opened as the store when a snapshot first needs one, so a
	// workspace no agent writes in is left as it was.
	Blobs   *BlobStore
	BlobDir string
	// Store keeps the change sets.
	Store *ports.Storage
	// StateDir keeps the last snapshot and the turns in progress, for a
	// restart: <workspace>/.ritam/changes.
	StateDir string
	// MaxDiffLines is the most lines a file may have, old and new together,
	// for its added and removed lines to be counted by a diff; a longer
	// file's are counted roughly (CountLinesRoughly). Zero means
	// DefaultMaxDiffLines.
	MaxDiffLines int
	// OnCaptured is told of each change set the monitor stores that no
	// turn returns: the external ones, found between turns or left by a
	// turn a stop interrupted. A turn's own goes back through End.
	OnCaptured func(*domain.ChangeSet)
	// JournalDir keeps the journal of a revert while it is made, so a
	// revert a crash stopped is finished at the next start:
	// <workspace>/.ritam/journal.
	JournalDir string
	// OnReverted is told of each change set a revert put back, wholly or
	// in part, with what it did; OnConflict of each revert that stopped
	// at a file someone else changed, or on an error, part-way through.
	OnReverted func(*domain.ChangeSet, ports.RevertReport)
	OnConflict func(cs *domain.ChangeSet, journal string, err error)
	// Baseline returns the baseline of agent's lane on task
	// (LaneManager.Baseline), with Root the lane's folder: what a turn run
	// in the lane (ports.TurnScope.Lane) is compared with. Its contents
	// must be in the same blob store. Nil refuses every such turn.
	Baseline func(task domain.TaskID, agent domain.AgentID) (*Manifest, error)
	// Lanes returns the lane manager whose lanes' change sets Land lands
	// (UseLanes). Nil makes one for landing alone: a lane's change set,
	// and a landing a stop interrupted, may outlive lanes.enabled.
	Lanes func() (*LaneManager, error)
	// Protected reports, by path, the files of a lane's change set that no
	// landing may write, and why: those ritam and the human protect, with
	// the change set's paths placed in the workspace (UseProtected). Nil
	// refuses every landing, as nothing could tell.
	Protected func(ctx context.Context, cs *domain.ChangeSet) (map[string]string, error)
	// OnLanded is told of each change set landed, with what the landing
	// did; OnNotLanded of each that landed nothing because of a conflict,
	// now conflicted, with why.
	OnLanded    func(*domain.ChangeSet, ports.LandReport)
	OnNotLanded func(*domain.ChangeSet, ports.LandReport)
	Log         *logging.Logger
}

// DefaultMaxDiffLines is the default of MonitorOptions.MaxDiffLines.
const DefaultMaxDiffLines = 20000

// The files the monitor keeps in its state folder.
const (
	lastManifestFile = "last-manifest.json.gz"
	openTurnsFile    = "open-turns.json"
	// maxManifestBytes bounds what a stored snapshot may decompress to: the
	// file sits in the workspace, where an agent's command can write.
	maxManifestBytes = 256 << 20
)

// Monitor records what the turns of agents that may write change in one
// workspace (ports.ChangeMonitor). Each such turn is a snapshot before and
// after; what differs is the turn's change set. Changes found at a turn's
// start that are not in the last snapshot were made between turns, and are
// stored as an external change set, never the agent's.
//
// With SerializeWriters on, one writing turn runs at a time: a second waits
// in BeginTurn until the first has ended. Off, writing turns overlap, and a
// change made while two do may be put down to either of them. Either way
// the lock is held while a turn's start snapshot is taken, and by a revert
// or a landing for all of its run, so neither runs beside a writing turn.
type Monitor struct {
	o    MonitorOptions
	lock chan struct{}

	mu sync.Mutex
	// last is the workspace as last seen: after the last turn, or before
	// the one in progress. fromDisk marks one read back from the state
	// folder at start: it is compared with, but never trusted for a hash
	// it did not read, since the file is in the workspace.
	last     *Manifest
	fromDisk bool
	// saved is what the state folder holds, so an unchanged snapshot is
	// not written again.
	saved *Manifest
	// open are the writing turns in progress, as the state folder records
	// them for a restart.
	open  map[uint64]openTurn
	token uint64
	// restored are the files the file guard put back, by key (pathKey):
	// what a turn's end finds there is the guard's doing, not the agent's.
	restored map[string]restoredFile
	// note goes on the next external change set: why changes a turn made
	// are found among them.
	note string
	// laneTurns counts the turns in progress in lanes, which open holds
	// no record of: restored is kept while any runs.
	laneTurns int
	// inLane counts those turns by lane, named as a change set names it
	// ("<task>/<agent>"); landing are the lanes a change is landing from.
	// A lane takes no writing turn while it lands, and does not land while
	// such a turn runs in it.
	inLane  map[string]int
	landing map[string]bool
	// lanes is the lane manager made for landing when none was given.
	lanes *LaneManager
	// blobs is the store, once open; opened says the monitor opened it, and
	// closes it.
	blobs  *BlobStore
	opened bool
}

// openTurn is a writing turn in progress, as the state folder records it.
type openTurn struct {
	Task  domain.TaskID  `json:"task"`
	Agent domain.AgentID `json:"agent"`
	Turn  domain.TurnID  `json:"turn,omitempty"`
	Began time.Time      `json:"began"`
}

type restoredFile struct {
	hash string
	at   time.Time
}

// NewMonitor builds a monitor. Call Recover before the first turn.
func NewMonitor(o MonitorOptions) *Monitor {
	if o.Log == nil {
		o.Log = logging.NewDiscard()
	}
	if o.MaxDiffLines <= 0 {
		o.MaxDiffLines = DefaultMaxDiffLines
	}
	return &Monitor{o: o, lock: make(chan struct{}, 1), open: map[uint64]openTurn{},
		restored: map[string]restoredFile{}, inLane: map[string]int{}, landing: map[string]bool{}, blobs: o.Blobs}
}

// blobStore is the store contents are kept in, opened the first time it is
// needed. A store that cannot be opened is an error each time it is asked
// for: a turn that cannot keep contents is not recorded, so does not run.
func (m *Monitor) blobStore() (*BlobStore, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.blobs != nil {
		return m.blobs, nil
	}
	if m.o.BlobDir == "" {
		return nil, errors.New("changes: no blob store")
	}
	b, err := OpenBlobStore(m.o.BlobDir)
	if err != nil {
		return nil, err
	}
	m.blobs, m.opened = b, true
	return b, nil
}

// BlobStore is the store the snapshots keep contents in, opened the first
// time it is needed. A lane's baseline keeps its contents there too, for
// the lane's change sets to be read from.
func (m *Monitor) BlobStore() (*BlobStore, error) { return m.blobStore() }

// Latest is the newest snapshot of the workspace the monitor took itself
// (LaneOptions.Latest); nil when it has none. One read back from the state
// folder is never offered: an agent can write it.
func (m *Monitor) Latest() *Manifest {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fromDisk {
		return nil
	}
	return m.last
}

// UseBaselines sets MonitorOptions.Baseline, for a monitor made before the
// lane manager is. Call it before the first turn.
func (m *Monitor) UseBaselines(f func(domain.TaskID, domain.AgentID) (*Manifest, error)) {
	m.o.Baseline = f
}

// Close closes the blob store if the monitor opened it.
func (m *Monitor) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.opened {
		return nil
	}
	m.opened = false
	return m.blobs.Close()
}

var _ ports.ChangeMonitor = (*Monitor)(nil)

// noTurn is a turn that records nothing: a read-only one, or any with
// capture off.
type noTurn struct{}

func (noTurn) End(context.Context) (*domain.ChangeSet, error) { return nil, nil }

// BeginTurn opens a turn (ports.ChangeMonitor). An error means the turn
// cannot be recorded and must not run; ctx's error when it ended while the
// turn waited for another writer.
func (m *Monitor) BeginTurn(ctx context.Context, scope ports.TurnScope) (ports.ChangeTurn, error) {
	if m == nil || !m.o.Enabled || !scope.Writes {
		return noTurn{}, nil
	}
	if scope.Lane != "" {
		// A lane is its agent's alone: its turn waits for no other writer,
		// and the workspace's snapshot is neither taken nor moved on.
		return m.beginLane(ctx, scope)
	}
	select {
	case m.lock <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	t, err := m.begin(ctx, scope)
	if err != nil {
		<-m.lock
		return nil, err
	}
	// Overlapping turns hold the lock only while they start.
	if !m.o.SerializeWriters {
		<-m.lock
	}
	return t, nil
}

func (m *Monitor) unlock() {
	if m.o.SerializeWriters {
		<-m.lock
	}
}

func (m *Monitor) begin(ctx context.Context, scope ports.TurnScope) (*changeTurn, error) {
	opts, before, err := m.look(ctx, scope.Task)
	if err != nil {
		return nil, err
	}
	t := &changeTurn{m: m, scope: scope, opts: opts, before: before, began: time.Now()}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.last, m.fromDisk = before, false
	m.token++
	t.token = m.token
	m.open[t.token] = openTurn{Task: scope.Task, Agent: scope.Agent, Turn: scope.TurnID, Began: t.began}
	// Saved before the turn runs, so a restart that finds the turn still
	// open knows what the workspace held when it began (Recover).
	if err := m.saveLocked(); err != nil {
		delete(m.open, t.token)
		return nil, fmt.Errorf("changes: save the snapshot before the turn: %w", err)
	}
	return t, nil
}

// look snapshots the workspace, the lock held, and stores what differs from
// the last snapshot as an external change set of task: it was changed since
// by someone else.
func (m *Monitor) look(ctx context.Context, task domain.TaskID) (ScanOptions, *Manifest, error) {
	opts, err := m.scanOptions()
	if err != nil {
		return ScanOptions{}, nil, err
	}
	m.mu.Lock()
	prev, fromDisk, others := m.last, m.fromDisk, len(m.open) > 0
	m.mu.Unlock()
	so := opts
	if !fromDisk {
		so.Prev = prev
	}
	now, err := Scan(ctx, m.o.Root, so)
	if err != nil {
		return ScanOptions{}, nil, err
	}
	// While another writing turn runs, what differs from the last snapshot
	// may be that turn's work: it is left for that turn's end to record.
	if prev != nil && !others {
		base := m.visible(prev, opts, now)
		if files := Compare(base, now); len(files) > 0 {
			m.mu.Lock()
			note := m.note
			m.mu.Unlock()
			cs := m.newChangeSet(task, "", "", files, note, base)
			if err := m.store(ctx, cs); err != nil {
				return ScanOptions{}, nil, fmt.Errorf("changes: record the changes made since the last turn: %w", err)
			}
			m.mu.Lock()
			m.note = ""
			m.mu.Unlock()
			m.captured(cs)
		}
	}
	return opts, now, nil
}

// scanOptions are the snapshot options of a turn: the configured ones, the
// team's build folders left out, contents kept.
func (m *Monitor) scanOptions() (ScanOptions, error) {
	blobs, err := m.blobStore()
	if err != nil {
		return ScanOptions{}, err
	}
	o := m.o.Scan
	o.Exclude = slices.Clone(o.Exclude)
	if m.o.Agents != nil {
		o.Exclude = append(o.Exclude, BuildExcludes(m.o.Agents())...)
	}
	o.Blobs, o.Prev, o.RulesOf = blobs, nil, nil
	return o, nil
}

// visible is prev without the entries a snapshot taken now would not look
// at: a folder .gitignore ignores since, an agent's build folder for a
// newly recruited agent. Those went from view, not from the workspace.
func (m *Monitor) visible(prev *Manifest, o ScanOptions, now *Manifest) *Manifest {
	seen := o.seer(now)
	out := &Manifest{Root: prev.Root, TakenAt: prev.TakenAt, Entries: make(map[string]Entry, len(prev.Entries))}
	for p, e := range prev.Entries {
		if seen(p) {
			out.Entries[p] = e
		}
	}
	return out
}

// changeTurn is one writing turn as the monitor sees it.
type changeTurn struct {
	m      *Monitor
	scope  ports.TurnScope
	opts   ScanOptions
	before *Manifest
	began  time.Time
	token  uint64

	once sync.Once
	cs   *domain.ChangeSet
	err  error
}

// End records the turn (ports.ChangeTurn).
func (t *changeTurn) End(ctx context.Context) (*domain.ChangeSet, error) {
	t.once.Do(func() {
		defer t.m.finish(t.token)
		t.cs, t.err = t.end(ctx)
	})
	return t.cs, t.err
}

func (t *changeTurn) end(ctx context.Context) (*domain.ChangeSet, error) {
	m := t.m
	so := t.opts
	so.Prev, so.RulesOf = t.before, t.before
	after, err := Scan(ctx, m.o.Root, so)
	if err != nil {
		m.leftBehind(t.scope)
		return nil, err
	}
	files := m.dropRestored(Compare(t.before, after), t.began, m.o.Root)
	var cs *domain.ChangeSet
	if len(files) > 0 {
		cs = m.newChangeSet(t.scope.Task, t.scope.TurnID, t.scope.Agent, files, "", t.before)
		if err := m.store(ctx, cs); err != nil {
			m.leftBehind(t.scope)
			return nil, fmt.Errorf("changes: record %s's turn: %w", t.scope.Agent, err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.last, m.fromDisk = after, false
	if err := m.saveLocked(); err != nil {
		m.o.Log.Warn("save the snapshot after a turn", "taskId", string(t.scope.Task), "agentId",
			string(t.scope.Agent), "error", err)
	}
	return cs, nil
}

// leftBehind notes that a turn's changes could not be recorded as its own.
// The last snapshot stays the one from before the turn, so the next turn's
// start finds them, and stores them as external with this note.
func (m *Monitor) leftBehind(scope ports.TurnScope) {
	m.mu.Lock()
	defer m.mu.Unlock()
	turn := ""
	if scope.TurnID != "" {
		turn = " " + string(scope.TurnID)
	}
	m.note = fmt.Sprintf("includes what %s's turn%s changed: its end could not be recorded", scope.Agent, turn)
}

// finish closes the turn token: it is no longer in progress, and the
// writer lock is free.
func (m *Monitor) finish(token uint64) {
	m.mu.Lock()
	delete(m.open, token)
	if len(m.open) == 0 && m.laneTurns == 0 {
		clear(m.restored)
	}
	if err := m.saveOpenLocked(); err != nil {
		m.o.Log.Warn("record the turns in progress", "error", err)
	}
	m.mu.Unlock()
	m.unlock()
}

// NoteRestored is told of a guarded file the file guard put back after a
// turn (core.FileGuard's OnRestore, for a restore that succeeded). What a
// turn's end then finds at that path, if it is what the guard wrote, is not
// the agent's change: the change set leaves it out.
func (m *Monitor) NoteRestored(path string) {
	if m == nil {
		return
	}
	key, ok := m.pathKey(path)
	if !ok {
		return
	}
	hash := ""
	switch data, err := os.ReadFile(path); {
	case err == nil:
		hash = HashOf(data)
	case !errors.Is(err, fs.ErrNotExist):
		return // unknown: nothing is left out on its account
	}
	m.mu.Lock()
	m.restored[key] = restoredFile{hash: hash, at: time.Now()}
	m.mu.Unlock()
}

// pathKey is path relative to the root, slash-separated, the way a change
// set names it; lower-cased on Windows, where names differ in case alone.
func (m *Monitor) pathKey(path string) (string, bool) {
	rel, err := filepath.Rel(m.o.Root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return foldCase(filepath.ToSlash(rel)), true
}

func foldCase(rel string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(rel)
	}
	return rel
}

// dropRestored leaves out of files, relative to root (the workspace, or a
// lane in it), those the guard put back since the turn began whose content
// now is what the guard wrote: a guarded file that differed when the turn
// began is put back to ritam's version, and that is no change of the
// agent's.
func (m *Monitor) dropRestored(files []domain.FileChange, since time.Time, root string) []domain.FileChange {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := files[:0]
	for _, f := range files {
		key, ok := m.pathKey(filepath.Join(root, filepath.FromSlash(f.Path)))
		if r, found := m.restored[key]; ok && found && !r.at.Before(since) && r.hash == f.NewHash {
			continue
		}
		out = append(out, f)
	}
	return out
}

// newChangeSet builds a change set of files, each described (describe),
// from before, the snapshot the files were compared against.
func (m *Monitor) newChangeSet(task domain.TaskID, turn domain.TurnID, agent domain.AgentID, files []domain.FileChange, note string, before *Manifest) *domain.ChangeSet {
	for i := range files {
		m.describe(&files[i])
	}
	now := time.Now()
	return &domain.ChangeSet{TaskID: task, TurnID: turn, AgentID: agent, Root: m.o.Root, Files: files,
		Hash: domain.ChangeSetHash(files), State: domain.ChangeCaptured, Note: note, CreatedAt: now, UpdatedAt: now,
		FolderFiles: folderFiles(before, files)}
}

// folderFiles counts, for each folder files deletes a file from, the
// entries the snapshot before held directly in it ("." for the root). It
// is counted now because the snapshot is replaced once the change is
// recorded, and the share of a folder a change emptied cannot be told
// from the change alone. nil when nothing was deleted.
func folderFiles(before *Manifest, files []domain.FileChange) map[string]int {
	if before == nil {
		return nil
	}
	var counts map[string]int
	for _, f := range files {
		if f.Op == domain.FileDeleted {
			if counts == nil {
				counts = map[string]int{}
			}
			counts[path.Dir(f.Path)] = 0
		}
	}
	for p := range before.Entries {
		if n, ok := counts[path.Dir(p)]; ok {
			counts[path.Dir(p)] = n + 1
		}
	}
	return counts
}

// Open reads a content the snapshots kept, by its hash. The reader checks
// what it reads against the hash (BlobStore.Open), so whoever reads a
// change through it reads exactly what was recorded.
func (m *Monitor) Open(hash string) (io.ReadCloser, error) {
	if m == nil || !m.o.Enabled {
		return nil, errOff
	}
	blobs, err := m.blobStore()
	if err != nil {
		return nil, err
	}
	return blobs.Open(hash)
}

// store gives cs the next id and stores it, both or neither.
func (m *Monitor) store(ctx context.Context, cs *domain.ChangeSet) error {
	return m.o.Store.WithTx(ctx, func(tx *ports.Storage) error {
		n, err := tx.ChangeSets.NextSequence(ctx)
		if err != nil {
			return err
		}
		cs.ID = domain.FormatChangeSetID(n)
		return tx.ChangeSets.Create(ctx, cs)
	})
}

func (m *Monitor) captured(cs *domain.ChangeSet) {
	if m.o.OnCaptured != nil {
		m.o.OnCaptured(cs.Clone())
	}
}

// describe fills in what Compare leaves out: whether a copy of each side
// was kept, whether the content is binary, and the lines added and
// removed. A file .gitignore ignores, a link and anything that is not a
// file have none of these.
func (m *Monitor) describe(f *domain.FileChange) {
	if f.Ignored || !plain(f.OldMode, f.Op == domain.FileAdded) || !plain(f.NewMode, f.Op == domain.FileDeleted) {
		return
	}
	old, okOld := m.content(f.OldHash, f.OldSize, f.Op == domain.FileAdded)
	cur, okNew := m.content(f.NewHash, f.NewSize, f.Op == domain.FileDeleted)
	if !okOld || !okNew {
		f.TooLarge = true
		return
	}
	if IsBinary(old) || IsBinary(cur) {
		f.Binary = true
		return
	}
	a, b := SplitLines(old), SplitLines(cur)
	if len(a)+len(b) > m.o.MaxDiffLines {
		f.Added, f.Removed = CountLinesRoughly(a, b)
		return
	}
	f.Added, f.Removed = CountLines(a, b)
}

// plain reports whether a side of a change is a regular file, or absent.
func plain(mode uint32, absent bool) bool {
	return absent || fs.FileMode(mode).Type() == 0
}

// content reads one side of a change from the blob store: nothing for an
// absent side, and false when no copy of it was kept.
func (m *Monitor) content(hash string, size int64, absent bool) ([]byte, bool) {
	if absent {
		return nil, true
	}
	max := m.o.Scan.MaxFileBytes
	if max <= 0 {
		max = DefaultMaxFileBytes
	}
	m.mu.Lock()
	blobs := m.blobs
	m.mu.Unlock()
	if hash == "" || size > max || blobs == nil {
		return nil, false
	}
	r, err := blobs.Open(hash)
	if err != nil {
		return nil, false
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil || int64(len(data)) > max {
		return nil, false
	}
	return data, true
}

// Recover is run once at start, before any turn. It reads the last snapshot
// back from the state folder; and when the folder says writing turns were
// in progress when ritam stopped, which never had their end snapshot, it
// takes one now and stores what differs from the snapshot before them as an
// external change set, "interrupted turn of <agent>": what the turn did,
// and whatever happened while ritam was not running, cannot be told apart.
// A landing a stop interrupted is finished or taken back from its journal
// first (recoverLandings). A revert a stop interrupted is finished from its
// journal next (replay), and what it changed is stored the same way.
func (m *Monitor) Recover(ctx context.Context) error {
	if m == nil || !m.o.Enabled {
		return nil
	}
	last, err := loadManifest(filepath.Join(m.o.StateDir, lastManifestFile))
	if err != nil {
		m.o.Log.Warn("the last workspace snapshot could not be read; the next turn starts from a new one", "error", err)
		last = nil
	}
	if last != nil && last.Root != m.o.Root {
		last = nil // taken of another folder: the project moved
	}
	interrupted, err := loadOpenTurns(filepath.Join(m.o.StateDir, openTurnsFile))
	if err != nil {
		m.o.Log.Warn("the record of turns in progress could not be read", "error", err)
	}
	m.mu.Lock()
	m.last, m.fromDisk, m.saved = last, last != nil, last
	m.mu.Unlock()
	lands, journals := landJournals(m.journals())
	if len(lands) == 0 {
		// A lane left landing with no journal was stopped before its
		// landing wrote anything.
		m.unstickLanes(ctx, nil)
	}
	if len(interrupted) == 0 && len(journals) == 0 && len(lands) == 0 {
		return nil
	}
	m.lock <- struct{}{}
	defer func() { <-m.lock }()
	// A landing a stop interrupted is finished or taken back first. What
	// it wrote is the landed change set's, not a change made between
	// turns: the last snapshot, which it saved before it began, is moved
	// on by what it wrote.
	if len(lands) > 0 {
		last = m.recoverLandings(ctx, lands, last)
		if len(interrupted) == 0 && len(journals) == 0 {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.last = last
			return m.saveLocked()
		}
	}
	// A revert a stop interrupted is finished next; what it changed is
	// then among what differs from the last snapshot, which it saved
	// before it began.
	var notes []string
	var task domain.TaskID
	for _, file := range journals {
		if cs := m.replay(ctx, file); cs != nil {
			notes = append(notes, "the human's revert of "+string(cs.ID)+", finished after a restart")
			task = cs.TaskID
		}
	}
	opts, err := m.scanOptions()
	if err != nil {
		return fmt.Errorf("changes: snapshot after an interrupted turn: %w", err)
	}
	now, err := Scan(ctx, m.o.Root, opts)
	if err != nil {
		return fmt.Errorf("changes: snapshot after an interrupted turn: %w", err)
	}
	if !m.alreadyRecorded(ctx, interrupted) {
		var agents []string
		for _, t := range interrupted {
			if !slices.Contains(agents, string(t.Agent)) {
				agents = append(agents, string(t.Agent))
			}
		}
		notes = append([]string{"interrupted turn of " + strings.Join(agents, " and ")}, notes...)
		task = interrupted[0].Task
	}
	if last != nil && len(notes) > 0 {
		base := m.visible(last, opts, now)
		if files := Compare(base, now); len(files) > 0 {
			cs := m.newChangeSet(task, "", "", files, strings.Join(notes, "; "), base)
			if err := m.store(ctx, cs); err != nil {
				return fmt.Errorf("changes: record an interrupted turn: %w", err)
			}
			m.captured(cs)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.last, m.fromDisk = now, false
	return m.saveLocked()
}

// alreadyRecorded reports whether the change sets of the interrupted turns
// were all stored before ritam stopped: it stopped between storing the last
// one and saving the snapshot after it. While one is not, what differs is
// stored, even if that repeats a change already recorded: a change recorded
// twice is better than one not recorded at all.
func (m *Monitor) alreadyRecorded(ctx context.Context, turns []openTurn) bool {
	for _, t := range turns {
		if t.Turn == "" || !m.recorded(ctx, t) {
			return false
		}
	}
	return true
}

func (m *Monitor) recorded(ctx context.Context, t openTurn) bool {
	sets, err := m.o.Store.ChangeSets.ListByTask(ctx, t.Task)
	if err != nil {
		return false
	}
	for _, cs := range sets {
		if cs.TurnID == t.Turn && cs.AgentID == t.Agent {
			return true
		}
	}
	return false
}

// saveLocked writes the last snapshot, when it changed, and the turns in
// progress to the state folder. m.mu is held.
func (m *Monitor) saveLocked() error {
	if m.last != nil && (m.saved == nil || len(Compare(m.saved, m.last)) > 0 || m.saved.Root != m.last.Root) {
		if err := saveManifest(filepath.Join(m.o.StateDir, lastManifestFile), m.last); err != nil {
			return err
		}
		m.saved = m.last
	}
	return m.saveOpenLocked()
}

func (m *Monitor) saveOpenLocked() error {
	turns := make([]openTurn, 0, len(m.open))
	for _, t := range m.open {
		turns = append(turns, t)
	}
	slices.SortFunc(turns, func(a, b openTurn) int { return a.Began.Compare(b.Began) })
	data, err := json.Marshal(turns)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(filepath.Join(m.o.StateDir, openTurnsFile), data)
}

func saveManifest(path string, mf *Manifest) error {
	data, err := encodeManifest(mf)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, data)
}

// loadManifest reads a stored snapshot; nil, nil when there is none.
func loadManifest(path string) (*Manifest, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return decodeManifest(f, path)
}

// decodeManifest reads a stored snapshot from r; name says where it came
// from in an error.
func decodeManifest(r io.Reader, name string) (*Manifest, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var mf Manifest
	if err := json.NewDecoder(io.LimitReader(zr, maxManifestBytes)).Decode(&mf); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if mf.Entries == nil {
		mf.Entries = map[string]Entry{}
	}
	return &mf, nil
}

// encodeManifest is a snapshot as it is stored: gzip-compressed JSON.
func encodeManifest(mf *Manifest) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(mf); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func loadOpenTurns(path string) ([]openTurn, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var turns []openTurn
	if err := json.Unmarshal(data, &turns); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return turns, nil
}
