package changes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ritam/internal/brand"
	"ritam/internal/domain"
	"ritam/internal/fsutil"
	"ritam/internal/ports"
)

// landPrefix starts the name of a landing's journal: "LAND-CS-007".
const landPrefix = "LAND-"

func landJournal(id domain.ChangeSetID) string { return landPrefix + string(id) }

// landJournals splits the journals a stop may have left into those of
// landings and the others, which are reverts'.
func landJournals(files []string) (lands, others []string) {
	for _, f := range files {
		if strings.HasPrefix(filepath.Base(f), landPrefix) {
			lands = append(lands, f)
		} else {
			others = append(others, f)
		}
	}
	return lands, others
}

// errLaneTurn refuses a landing while its lane's agent is on a writing
// turn there: the turn would change what lands while it lands.
var errLaneTurn = errors.New("a turn of the lane's agent is running in the lane: wait for it to end, and try again")

// onLandStep, when a test sets it, is called before each step of a
// landing's journal is made, forward or back, with the step's index. True
// stops the landing there as a crash would: nothing more is written, and
// the journal, the lane and the change set are left as they are.
var onLandStep func(jn *Journal, i int) bool

// errStopped is a landing a test stopped as a crash would (onLandStep).
var errStopped = errors.New("changes: the landing was stopped")

// UseLanes sets MonitorOptions.Lanes, for a monitor made before the lane
// manager is. Call it before the first turn.
func (m *Monitor) UseLanes(f func() (*LaneManager, error)) { m.o.Lanes = f }

// UseProtected sets MonitorOptions.Protected, for a monitor made before
// what checks the paths is. Call it before Recover.
func (m *Monitor) UseProtected(f func(context.Context, *domain.ChangeSet) (map[string]string, error)) {
	m.o.Protected = f
}

// Land applies cs, an approved change set of a lane, to the workspace,
// and returns what it did, file by file. Each file the lane changed is
// decided against the lane's baseline and the workspace as it is now: one
// only the lane changed takes the lane's version, one the workspace already
// holds as the lane has it is left, and one both changed is merged three
// ways (Merge3) when it is text both changed in different places. Anything
// else conflicts: lines both changed, a file deleted on one side and
// changed on the other, one added on both with different content, a
// binary or too large file changed on both sides, a path ritam or the
// human protects (MonitorOptions.Protected) or ritam never writes, and a
// file that changes while the landing runs. A conflict is never resolved
// and never overwrites a file: a single one lands nothing, cs becomes
// conflicted, OnNotLanded is told, and the error wraps
// ports.ErrLandConflict. A file .gitignore ignores is never written, as no
// copy of it was kept, and does not keep the rest from landing.
//
// What lands is written through a journal, LAND-CS-n, as a revert is,
// after every content it writes and every content it replaces is kept in
// the blob store: a step that finds its file changed, or fails, takes
// back the steps made, so the workspace changes whole or not at all, and
// a landing a stop interrupted is finished or taken back at the next
// start (Recover). Once landed, cs is landed, the lane's baseline takes
// the lane's version of each file landed, so the lane's next change set
// leaves them out, and OnLanded is told.
//
// One landing runs at a time: Land waits for the writer lock, so no turn
// writes in the workspace while it runs, and refuses (ErrBusy) while a
// writing turn runs there without the lock (SerializeWriters off). The
// lane is marked landing in the store meanwhile, and takes no writing turn
// until it is put back as it was; a landing is refused while a writing
// turn runs in the lane. A change set that is not a lane's, or is not
// approved, is refused and stays as it is.
func (m *Monitor) Land(ctx context.Context, cs *domain.ChangeSet) (ports.LandReport, error) {
	none := ports.LandReport{Reason: map[string]string{}}
	if m == nil || !m.o.Enabled {
		return none, errOff
	}
	if err := landable(cs); err != nil {
		return none, err
	}
	if m.o.Protected == nil {
		return none, fmt.Errorf("changes: %s: nothing checks the paths a landing may not write, so nothing lands", cs.ID)
	}
	select {
	case m.lock <- struct{}{}:
	case <-ctx.Done():
		return none, ctx.Err()
	}
	defer func() { <-m.lock }()
	lane := cs.Lane
	m.mu.Lock()
	shared, inLane := len(m.open) > 0, m.inLane[lane] > 0
	if !shared && !inLane {
		m.landing[lane] = true
	}
	m.mu.Unlock()
	switch {
	case shared:
		return none, ErrBusy
	case inLane:
		return none, fmt.Errorf("changes: %s: %w", cs.ID, errLaneTurn)
	}
	defer func() {
		m.mu.Lock()
		delete(m.landing, lane)
		m.mu.Unlock()
	}()
	// Read again now that nothing else lands or reverts: it may have been
	// moved on while Land waited.
	now, err := m.o.Store.ChangeSets.Get(ctx, cs.ID)
	if err != nil {
		return none, err
	}
	*cs = *now
	if err := landable(cs); err != nil {
		return none, err
	}
	mgr, err := m.laneManager()
	if err != nil {
		return none, err
	}
	l, was, err := m.markLanding(ctx, cs)
	if err != nil {
		return none, err
	}
	back := &laneBack{f: func() { m.unmarkLanding(context.WithoutCancel(ctx), cs.TaskID, cs.AgentID, was) }}
	rep, err := m.land(ctx, cs, mgr, l, was, back)
	if !errors.Is(err, errStopped) {
		back.run()
	}
	return rep, err
}

// landable refuses a change set that does not land: one that is not a
// lane's, one whose lane is not its author's on its task, and one that is
// not approved, landed, reverted, superseded or conflicted among them.
func landable(cs *domain.ChangeSet) error {
	switch {
	case cs.External() || cs.Lane == "":
		return fmt.Errorf("changes: %s is not a lane's change, and only a lane's change lands", cs.ID)
	case cs.Lane != laneID(cs.TaskID, cs.AgentID):
		return fmt.Errorf("changes: %s names lane %s, which is not its author's on its task", cs.ID, cs.Lane)
	case cs.State == domain.ChangeLanded:
		return fmt.Errorf("changes: %s has landed already", cs.ID)
	case !domain.CanTransitionChange(cs.State, domain.ChangeLanded):
		return fmt.Errorf("changes: %s is %s, and only an approved change set lands", cs.ID, cs.State)
	}
	return intact(cs)
}

// laneBack puts a landing's lane back as it was, once.
type laneBack struct {
	done bool
	f    func()
}

func (b *laneBack) run() {
	if !b.done {
		b.done = true
		b.f()
	}
}

// hold leaves the lane landing, for the next start to finish the landing.
func (b *laneBack) hold() { b.done = true }

// land is Land once the lock is held and the lane marked landing; was is
// the state the lane had, which back puts back.
func (m *Monitor) land(ctx context.Context, cs *domain.ChangeSet, mgr *LaneManager, lane *domain.Lane, was domain.LaneState, back *laneBack) (ports.LandReport, error) {
	none := ports.LandReport{Reason: map[string]string{}}
	// What changed in the workspace since the last snapshot is stored
	// first, as at a turn's start: it is the workspace's, not the
	// landing's.
	_, before, err := m.look(ctx, cs.TaskID)
	if err != nil {
		return none, err
	}
	root, err := os.OpenRoot(m.o.Root)
	if err != nil {
		return none, err
	}
	defer root.Close()
	blobs, err := m.blobStore()
	if err != nil {
		return none, err
	}
	protected, err := m.o.Protected(ctx, cs)
	if err != nil {
		return none, fmt.Errorf("changes: check the paths %s would write: %w", cs.ID, err)
	}
	base, err := mgr.Baseline(cs.TaskID, cs.AgentID)
	if err != nil {
		return none, err
	}
	p := m.plan(cs, root, base, protected)
	if len(p.rep.Conflicts) == 0 {
		m.keep(p, root, blobs, mgr, lane)
	}
	if len(p.rep.Conflicts) > 0 {
		rep := ports.LandReport{Conflicts: p.rep.Conflicts, Skipped: p.rep.Skipped, Reason: p.rep.Reason}
		if err := m.notLanded(ctx, cs, &rep, back); err != nil {
			m.o.Log.Warn("record a change set that did not land", "changeSet", string(cs.ID), "error", err)
		}
		return rep, landConflict(cs, rep)
	}

	m.mu.Lock()
	m.last, m.fromDisk = before, false
	// Saved before anything changes, so that a stop part-way leaves the
	// snapshot the landing started from, which recovery moves on by what
	// the landing wrote.
	err = m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		return none, fmt.Errorf("changes: save the snapshot before landing %s: %w", cs.ID, err)
	}
	// Once the workspace is written, what follows is recorded whatever
	// becomes of the caller's context.
	ctx = context.WithoutCancel(ctx)
	jn := p.jn
	jn.LaneWas = was
	j := &journaler{dir: m.o.JournalDir, root: root, blobs: blobs}
	if err := j.forward(jn); err != nil {
		if errors.Is(err, errStopped) {
			return none, err
		}
		return m.takeBack(ctx, cs, j, jn, p.rep, err, back)
	}
	if err := mgr.landBaseline(cs.TaskID, cs.AgentID, p.files); err != nil {
		m.o.Log.Warn("a landed lane's baseline was not moved on: its next change set shows the landed files again",
			"changeSet", string(cs.ID), "lane", cs.Lane, "error", err)
	}
	now, err := m.advance(ctx, cs.ID, domain.ChangeLanded)
	if err != nil {
		// The workspace holds the change. The lane stays landing and the
		// journal done, so the next start records the landing.
		back.hold()
		return p.rep, fmt.Errorf("changes: %s landed, but could not be recorded as landed (%w); the next start records it", cs.ID, err)
	}
	*cs = *now
	m.mu.Lock()
	m.last = afterLanding(root, before, jn)
	if err := m.saveLocked(); err != nil {
		m.o.Log.Warn("save the snapshot after a landing", "changeSet", string(cs.ID), "error", err)
	}
	m.mu.Unlock()
	back.run()
	if err := os.Remove(j.file(jn.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.o.Log.Warn("remove a finished landing's journal", "changeSet", string(cs.ID), "error", err)
	}
	rep := p.rep
	sortReport(&rep)
	if m.o.OnLanded != nil {
		m.o.OnLanded(cs.Clone(), rep)
	}
	return rep, nil
}

// takeBack takes back what a landing that could not finish (why) wrote,
// and records how it ended. A file changed while the landing ran is a
// conflict: cs is conflicted and OnNotLanded told. Any other error lands
// nothing and leaves cs approved, to be landed again. An undo that cannot
// finish leaves its journal, failed, for the human, and cs conflicted, as
// the workspace holds part of it.
func (m *Monitor) takeBack(ctx context.Context, cs *domain.ChangeSet, j *journaler, jn *Journal, planned ports.LandReport, why error, back *laneBack) (ports.LandReport, error) {
	rep := ports.LandReport{Skipped: planned.Skipped, Reason: map[string]string{}}
	for _, p := range planned.Skipped {
		rep.Reason[p] = planned.Reason[p]
	}
	var sc *StepConflict
	conflict := errors.As(why, &sc)
	if conflict {
		rep.Conflicts = []string{sc.Step.Path}
		rep.Reason[sc.Step.Path] = "changed while the landing ran"
	}
	if err := j.back(jn, true); err != nil {
		if errors.Is(err, errStopped) {
			return rep, err
		}
		var bc *StepConflict
		if errors.As(err, &bc) && !slices.Contains(rep.Conflicts, bc.Step.Path) {
			rep.Conflicts = append(rep.Conflicts, bc.Step.Path)
			rep.Reason[bc.Step.Path] = "changed while the landing was taken back"
		}
		rep.Journal = jn.ID
		m.leftPart(cs.ID)
		if nerr := m.notLanded(ctx, cs, &rep, back); nerr != nil {
			m.o.Log.Warn("record a change set that did not land", "changeSet", string(cs.ID), "error", nerr)
		}
		return rep, fmt.Errorf("changes: the landing of %s stopped (%v), and taking it back stopped too (%w): "+
			"the workspace holds part of it, and what was not taken back is in .%s/journal/%s.json",
			cs.ID, why, err, brand.Name, jn.ID)
	}
	if conflict {
		if err := m.notLanded(ctx, cs, &rep, back); err != nil {
			m.o.Log.Warn("record a change set that did not land", "changeSet", string(cs.ID), "error", err)
		}
		return rep, landConflict(cs, rep)
	}
	back.run()
	return rep, fmt.Errorf("changes: the landing of %s stopped, and what it had written was taken back: %w", cs.ID, why)
}

// notLanded records a landing that left the workspace without cs, or
// with part of it when rep names a journal: cs is conflicted, its lane
// put back as it was, and OnNotLanded told.
func (m *Monitor) notLanded(ctx context.Context, cs *domain.ChangeSet, rep *ports.LandReport, back *laneBack) error {
	sortReport(rep)
	now, err := m.advance(ctx, cs.ID, domain.ChangeConflicted)
	if err == nil {
		*cs = *now
	}
	back.run()
	if m.o.OnNotLanded != nil {
		m.o.OnNotLanded(cs.Clone(), *rep)
	}
	return err
}

// leftPart notes that the workspace may hold part of cs, which no change
// set records: the next change set made between turns says so.
func (m *Monitor) leftPart(id domain.ChangeSetID) {
	m.mu.Lock()
	m.note = "includes part of the landing of " + string(id) + ", which could not be taken back whole"
	m.mu.Unlock()
}

// landConflict is the error of a landing a conflict kept from landing.
func landConflict(cs *domain.ChangeSet, rep ports.LandReport) error {
	return fmt.Errorf("changes: %s: %w: %s", cs.ID, ports.ErrLandConflict, reasons(rep, 3))
}

// reasons says why the first n files of rep conflict, one after the
// other, and how many more do.
func reasons(rep ports.LandReport, n int) string {
	var parts []string
	for i, p := range rep.Conflicts {
		if i == n {
			parts = append(parts, fmt.Sprintf("and %d more", len(rep.Conflicts)-n))
			break
		}
		parts = append(parts, p+": "+rep.Reason[p])
	}
	return strings.Join(parts, "; ")
}

func sortReport(r *ports.LandReport) {
	for _, l := range [][]string{r.Written, r.Merged, r.Removed, r.Already, r.Conflicts, r.Skipped} {
		slices.Sort(l)
	}
}

// advance moves change set id to state to, when it may move there from
// the state it is in now, reading it again when another writer moved it on
// meanwhile, and returns it as it stands.
func (m *Monitor) advance(ctx context.Context, id domain.ChangeSetID, to domain.ChangeState) (*domain.ChangeSet, error) {
	for try := 0; ; try++ {
		cs, err := m.o.Store.ChangeSets.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if cs.State == to {
			return cs, nil
		}
		if !domain.CanTransitionChange(cs.State, to) {
			return nil, fmt.Errorf("changes: %s is %s, and cannot become %s", id, cs.State, to)
		}
		cs.State, cs.UpdatedAt = to, time.Now()
		err = m.o.Store.ChangeSets.Update(ctx, cs)
		switch {
		case err == nil:
			return cs, nil
		case !errors.Is(err, ports.ErrConflict) || try == 2:
			return nil, err
		}
	}
}

// laneManager is the lane manager whose lanes' change sets land: the one
// given (UseLanes), or one made for landing alone.
func (m *Monitor) laneManager() (*LaneManager, error) {
	if m.o.Lanes != nil {
		return m.o.Lanes()
	}
	blobs, err := m.blobStore()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lanes == nil {
		m.lanes = NewLaneManager(LaneOptions{Root: m.o.Root, Scan: m.o.Scan, Agents: m.o.Agents, Blobs: blobs,
			Store: m.o.Store, Log: m.o.Log})
	}
	return m.lanes, nil
}

// markLanding marks the lane cs was made in landing, and returns it with
// the state it had, which the landing puts back once it is over. A lane of
// another workspace, one cs was not taken of, and one no change may land
// from now (landing already, finished or removed) are refused.
func (m *Monitor) markLanding(ctx context.Context, cs *domain.ChangeSet) (*domain.Lane, domain.LaneState, error) {
	for range 3 {
		l, err := m.o.Store.Lanes.Get(ctx, cs.TaskID, cs.AgentID)
		if err != nil {
			return nil, "", fmt.Errorf("changes: %s's lane: %w", cs.ID, err)
		}
		switch {
		case !sameFolder(l.Root, m.o.Root):
			return nil, "", fmt.Errorf("changes: %s's lane is a copy of %s, not of this workspace", cs.ID, l.Root)
		case !sameFolder(l.Path, cs.Root):
			return nil, "", fmt.Errorf("changes: %s was taken of %s, not of its lane %s", cs.ID, cs.Root, l.Path)
		case !domain.CanTransitionLane(l.State, domain.LaneLanding):
			return nil, "", fmt.Errorf("changes: %s's lane is %s, and no change lands from it", cs.ID, l.State)
		}
		was := l.State
		l.State, l.UpdatedAt = domain.LaneLanding, time.Now()
		err = m.o.Store.Lanes.Update(ctx, l)
		if errors.Is(err, ports.ErrConflict) {
			continue // it changed since it was read: look again
		}
		if err != nil {
			return nil, "", fmt.Errorf("changes: %s's lane: %w", cs.ID, err)
		}
		return l, was, nil
	}
	return nil, "", fmt.Errorf("changes: %s's lane kept changing: %w", cs.ID, ports.ErrConflict)
}

// unmarkLanding puts agent's lane on task back to was once a landing from
// it is over, unless something else moved it on meanwhile. A state a
// landing cannot end in is taken for active.
func (m *Monitor) unmarkLanding(ctx context.Context, task domain.TaskID, agent domain.AgentID, was domain.LaneState) {
	if !domain.CanTransitionLane(domain.LaneLanding, was) {
		was = domain.LaneActive
	}
	for range 3 {
		l, err := m.o.Store.Lanes.Get(ctx, task, agent)
		if err == nil && l.State != domain.LaneLanding {
			return
		}
		if err == nil {
			l.State, l.UpdatedAt = was, time.Now()
			if err = m.o.Store.Lanes.Update(ctx, l); errors.Is(err, ports.ErrConflict) {
				continue
			}
		}
		if err != nil {
			m.o.Log.Warn("a lane was left landing; the next start puts it back", "taskId", string(task),
				"agentId", string(agent), "error", err)
		}
		return
	}
}

// landSide is one version of a file in a landing: its content's hash, its
// size and its mode, or no file at all (hash "").
type landSide struct {
	hash string
	size int64
	mode fs.FileMode
}

func (s landSide) absent() bool { return s.hash == "" }

func (s landSide) perm() fs.FileMode { return s.mode.Perm() }

// same reports whether two versions are one: the same content with the
// same permission bits, or no file on both.
func (s landSide) same(o landSide) bool {
	return s.hash == o.hash && (s.absent() || s.perm() == o.perm())
}

// landFile is one path a lane's change set changes, as a landing sees it:
// as the lane's baseline had it (base), and as the lane has it (lane).
type landFile struct {
	path       string
	base, lane landSide
	// plain is false when a side is anything but a file, or a file whose
	// content could not be read: a landing writes files whose content it
	// has, and nothing else.
	plain bool
	// ignored is a file .gitignore ignores, of which no copy was kept.
	ignored bool
}

// landFiles are the paths cs changes, in path order: a renamed file is
// its old path deleted and its new one added.
func landFiles(cs *domain.ChangeSet) []landFile {
	var out []landFile
	for _, f := range cs.Files {
		added, deleted := f.Op == domain.FileAdded, f.Op == domain.FileDeleted
		lf := landFile{path: f.Path, ignored: f.Ignored,
			plain: plain(f.OldMode, added) && plain(f.NewMode, deleted) &&
				(added || f.OldHash != "") && (deleted || f.NewHash != "")}
		if !added {
			lf.base = landSide{hash: f.OldHash, size: f.OldSize, mode: fs.FileMode(f.OldMode)}
		}
		if !deleted {
			lf.lane = landSide{hash: f.NewHash, size: f.NewSize, mode: fs.FileMode(f.NewMode)}
		}
		if f.Op == domain.FileRenamed {
			old := lf
			old.path, old.lane = f.OldPath, landSide{}
			lf.base = landSide{}
			out = append(out, old)
		}
		out = append(out, lf)
	}
	slices.SortStableFunc(out, func(a, b landFile) int { return strings.Compare(a.path, b.path) })
	return out
}

// landPlan is what a landing of a change set does.
type landPlan struct {
	// files are the change set's files the landing decides on: all but
	// those it skips.
	files []landFile
	jn    *Journal
	rep   ports.LandReport
	// merged holds the content of each merged file, by its hash.
	merged map[string][]byte
}

// conflict records that path keeps the change from landing, and why.
func (p *landPlan) conflict(path, why string) {
	if was, ok := p.rep.Reason[path]; ok && slices.Contains(p.rep.Conflicts, path) {
		p.rep.Reason[path] = was + "; " + why
		return
	}
	p.rep.Conflicts = append(p.rep.Conflicts, path)
	p.rep.Reason[path] = why
}

// plan decides each file of cs against the workspace as it is now (root):
// those that conflict, and the journal that lands the rest, every write
// before every deletion. base is the lane's baseline, protected the paths
// no landing may write. It writes nothing.
func (m *Monitor) plan(cs *domain.ChangeSet, root *os.Root, base *Manifest, protected map[string]string) *landPlan {
	p := &landPlan{jn: &Journal{ID: landJournal(cs.ID), ChangeSet: cs.ID},
		rep: ports.LandReport{Reason: map[string]string{}}, merged: map[string][]byte{}}
	var writes, deletes []JournalStep
	seen := map[string]string{}
	for _, lf := range landFiles(cs) {
		if lf.ignored {
			p.rep.Skipped = append(p.rep.Skipped, lf.path)
			p.rep.Reason[lf.path] = ".gitignore ignores it, so no copy of it was kept, and a landing never writes it"
			continue
		}
		p.files = append(p.files, lf)
		key := foldCase(lf.path)
		other, twice := seen[key]
		seen[key] = lf.path
		why, guarded := protected[lf.path]
		switch {
		case twice:
			p.conflict(lf.path, "named twice, or differs only in case from "+other)
			continue
		case !writablePath(lf.path):
			p.conflict(lf.path, "not a path "+brand.Name+" writes to")
			continue
		case guarded:
			p.conflict(lf.path, "protected: "+why)
			continue
		case !lf.plain:
			p.conflict(lf.path, "not a file on both sides: a landing writes files only")
			continue
		case !inBaseline(base, lf):
			p.conflict(lf.path, "the lane's baseline changed since "+string(cs.ID)+" was made")
			continue
		}
		if err := safeParents(root, lf.path); err != nil {
			p.conflict(lf.path, "the way to it in the workspace: "+err.Error())
			continue
		}
		st, data, err := m.readWorkspace(root, lf.path)
		switch {
		case err != nil:
			p.conflict(lf.path, "cannot be read in the workspace: "+err.Error())
			continue
		case st.exists && !st.file:
			p.conflict(lf.path, "not a file in the workspace")
			continue
		}
		ws := landSide{}
		if st.exists {
			ws = landSide{hash: st.hash, size: st.size, mode: st.perm}
		}
		read := func(s landSide) ([]byte, bool) {
			if s.hash == ws.hash && data != nil {
				return data, true
			}
			return m.content(s.hash, s.size, s.absent())
		}
		r, merged, why := m.resolve(lf.base, ws, lf.lane, read)
		if why != "" {
			p.conflict(lf.path, why)
			continue
		}
		step := JournalStep{Path: lf.path, Expect: ws.hash, Write: r.hash, Mode: uint32(r.perm()), Was: uint32(ws.perm())}
		switch {
		case r.same(ws):
			p.rep.Already = append(p.rep.Already, lf.path)
		case r.absent():
			step.Mode = 0
			p.rep.Removed = append(p.rep.Removed, lf.path)
			deletes = append(deletes, step)
		case r.same(lf.lane):
			p.rep.Written = append(p.rep.Written, lf.path)
			writes = append(writes, step)
		default:
			p.rep.Merged = append(p.rep.Merged, lf.path)
			p.merged[r.hash] = merged
			writes = append(writes, step)
		}
	}
	p.jn.Steps = append(writes, deletes...)
	return p
}

// inBaseline reports whether the lane's baseline still holds the file as
// cs found it there: a baseline moved on since leaves cs's account of what
// the lane changed out of date.
func inBaseline(base *Manifest, lf landFile) bool {
	e, ok := base.Entries[lf.path]
	if lf.base.absent() {
		return !ok
	}
	return ok && e.Hash == lf.base.hash && e.Mode == lf.base.mode
}

// resolve decides one file from its three versions: base in the lane's
// baseline, ws in the workspace now, lane in the lane. It returns the
// version the workspace is to hold, with its content when it is a merge,
// or why the file conflicts. read gives a version's content, false when
// there is none to read: no copy was kept, or it is too large to keep.
// Content and permission bits are decided apart, each taking the side
// that changed it, so a file whose content one side changed and whose
// bits the other did takes both.
func (m *Monitor) resolve(base, ws, lane landSide, read func(landSide) ([]byte, bool)) (landSide, []byte, string) {
	switch {
	case ws.same(lane):
		return ws, nil, ""
	case ws.same(base):
		return lane, nil, ""
	case lane.same(base):
		return ws, nil, ""
	case base.absent():
		return landSide{}, nil, "added in the workspace too, with other content or permissions"
	case lane.absent():
		return landSide{}, nil, "deleted in the lane, and changed in the workspace"
	case ws.absent():
		return landSide{}, nil, "deleted in the workspace, and changed in the lane"
	}
	perm, ok := pick3(base.perm(), ws.perm(), lane.perm())
	if !ok {
		return landSide{}, nil, "both changed its permissions"
	}
	// Changed on both sides: only text both changed is ever combined.
	var text [3][]byte
	for i, s := range []landSide{base, ws, lane} {
		data, ok := read(s)
		switch {
		case !ok:
			return landSide{}, nil, "changed on both sides, and too large to merge"
		case IsBinary(data):
			return landSide{}, nil, "changed on both sides, and binary"
		}
		text[i] = data
	}
	if hash, ok := pick3(base.hash, ws.hash, lane.hash); ok {
		size := ws.size
		if hash == lane.hash {
			size = lane.size
		}
		return landSide{hash: hash, size: size, mode: perm}, nil, ""
	}
	b, w, l := SplitLines(text[0]), SplitLines(text[1]), SplitLines(text[2])
	if len(b)+len(w) > m.o.MaxDiffLines || len(b)+len(l) > m.o.MaxDiffLines {
		return landSide{}, nil, "changed on both sides, and too long to merge"
	}
	merged, conflicts := Merge3(b, w, l)
	if len(conflicts) > 0 {
		c := conflicts[0]
		why := "both changed " + c.Where()
		if len(c.Base) == 0 {
			why = "both added lines " + c.Where()
		}
		if n := len(conflicts) - 1; n > 0 {
			why += fmt.Sprintf(", and %d more places", n)
		}
		return landSide{}, nil, why
	}
	data := []byte(strings.Join(merged, ""))
	return landSide{hash: HashOf(data), size: int64(len(data)), mode: perm}, data, ""
}

// pick3 is the three-way rule on one thing: the side that changed it, or
// either when both changed it alike; false when both changed it apart.
func pick3[T comparable](base, ours, theirs T) (T, bool) {
	switch {
	case ours == base:
		return theirs, true
	case theirs == base, ours == theirs:
		return ours, true
	}
	return ours, false
}

// maxBytes is the most bytes of a file whose content is kept.
func (m *Monitor) maxBytes() int64 {
	if m.o.Scan.MaxFileBytes > 0 {
		return m.o.Scan.MaxFileBytes
	}
	return DefaultMaxFileBytes
}

// readWorkspace reads what rel is in the workspace now, without following
// a link at it, and its content when it is a file no larger than the
// snapshots keep: what a merge may need.
func (m *Monitor) readWorkspace(root *os.Root, rel string) (fileState, []byte, error) {
	name := filepath.FromSlash(rel)
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fileState{}, nil, nil
	}
	if err != nil {
		return fileState{}, nil, err
	}
	max := m.maxBytes()
	if !fi.Mode().IsRegular() || fi.Size() > max {
		st, err := stateAt(root, rel)
		return st, nil, err
	}
	f, err := root.Open(name)
	if err != nil {
		return fileState{}, nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return fileState{}, nil, err
	}
	if int64(len(data)) > max {
		st, err := stateAt(root, rel)
		return st, nil, err
	}
	if data == nil {
		data = []byte{}
	}
	return fileState{exists: true, file: true, hash: HashOf(data), perm: fi.Mode().Perm(), size: int64(len(data))}, data, nil
}

// keep stores, before anything is written, every content the journal
// writes and every content it replaces, so that a landing can be taken
// back and finished from them. A merged content is stored as it was made;
// a lane's version no copy of which was kept is read from the lane, and a
// workspace's from the workspace, and each must be the version the plan
// decided on. One that cannot be kept is a conflict.
func (m *Monitor) keep(p *landPlan, root *os.Root, blobs *BlobStore, mgr *LaneManager, lane *domain.Lane) {
	var laneRoot *os.Root
	defer func() {
		if laneRoot != nil {
			_ = laneRoot.Close()
		}
	}()
	fromLane := func() (*os.Root, error) {
		if laneRoot == nil {
			dir, err := mgr.present(lane)
			if err != nil {
				return nil, err
			}
			if laneRoot, err = os.OpenRoot(dir); err != nil {
				return nil, err
			}
		}
		return laneRoot, nil
	}
	for _, s := range p.jn.Steps {
		if s.Write != "" && !blobs.Has(s.Write) {
			var err error
			if data, ok := p.merged[s.Write]; ok {
				err = putChecked(blobs, bytes.NewReader(data), s.Write)
			} else if r, lerr := fromLane(); lerr != nil {
				err = lerr
			} else {
				err = keepFile(blobs, r, s.Path, s.Write)
			}
			if err != nil {
				p.conflict(s.Path, "the version to write could not be kept: "+err.Error())
			}
		}
		if s.Expect != "" && !blobs.Has(s.Expect) {
			if err := keepFile(blobs, root, s.Path, s.Expect); err != nil {
				p.conflict(s.Path, "changed while the landing ran: "+err.Error())
			}
		}
	}
}

// keepFile stores the content of the file at rel in root, which must be
// hash.
func keepFile(blobs *BlobStore, root *os.Root, rel, hash string) error {
	name := filepath.FromSlash(rel)
	fi, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New("not a file")
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	return putChecked(blobs, f, hash)
}

func putChecked(blobs *BlobStore, r io.Reader, hash string) error {
	got, _, err := blobs.Put(r)
	if err == nil && got != hash {
		err = errors.New("its content is not the version decided on")
	}
	return err
}

// afterLanding is last moved on by what the journal's steps left in the
// workspace: each file as its step left it, read again, with no time, so
// that the next snapshot reads it rather than trust it. A file that is not
// as its step left it keeps its entry, and what differs is found as a
// change made between turns.
func afterLanding(root *os.Root, last *Manifest, jn *Journal) *Manifest {
	if last == nil {
		return nil
	}
	out := *last
	out.Entries = maps.Clone(last.Entries)
	for _, s := range jn.Steps {
		st, err := stateAt(root, s.Path)
		switch {
		case err != nil || !st.ends(s):
		case s.Write == "":
			delete(out.Entries, s.Path)
		default:
			out.Entries[s.Path] = Entry{Path: s.Path, Size: st.size, Mode: st.perm, Hash: st.hash}
		}
	}
	return &out
}

// landBaseline gives agent's lane on task, in its baseline, the lane's
// version of each file landed from it: the lane holds that version, so the
// lane's next change set leaves the file out. What the workspace merged
// into a landed file is not the lane's: bringing it into the lane is a
// refresh's work. The lane is landing, which keeps it from being made
// again or removed meanwhile.
func (m *LaneManager) landBaseline(task domain.TaskID, agent domain.AgentID, files []landFile) error {
	mf, err := m.Baseline(task, agent)
	if err != nil {
		return err
	}
	for _, lf := range files {
		if lf.lane.absent() {
			delete(mf.Entries, lf.path)
			continue
		}
		mf.Entries[lf.path] = Entry{Path: lf.path, Size: lf.lane.size, Mode: lf.lane.mode, Hash: lf.lane.hash}
	}
	lanes, err := m.openLanes(false)
	if err != nil {
		return err
	}
	defer lanes.Close()
	_, name := lanePaths(task, agent)
	return writeIn(lanes, name, mf)
}

// forward makes the steps of a landing's journal as run makes a revert's,
// but stops at the first that cannot be made, leaving the journal
// applying, for back to take back what was made. Done, the journal is
// saved done.
func (j *journaler) forward(jn *Journal) error {
	stopped := false
	defer func() {
		if !stopped {
			j.unstage(jn)
		}
	}()
	if jn.State != JournalApplying {
		jn.State = JournalPlanned
		if err := j.save(jn); err != nil {
			return err
		}
	}
	if err := j.stage(jn); err != nil {
		return err
	}
	jn.State = JournalApplying
	if err := j.save(jn); err != nil {
		return err
	}
	made := 0
	for i := range jn.Steps {
		s := &jn.Steps[i]
		if s.Done {
			continue
		}
		if onLandStep != nil && onLandStep(jn, i) {
			stopped = true
			return errStopped
		}
		if err := j.step(jn.ID, s); err != nil {
			return err
		}
		s.Done = true
		if made++; made%journalEvery == 0 {
			if err := j.save(jn); err != nil {
				return err
			}
		}
	}
	jn.State = JournalDone
	return j.save(jn)
}

// back takes back what a landing's journal made, the last step first: a
// file the landing wrote gets the content and permission bits it had
// before, from the copy kept before the landing began, and one it deleted
// is written back. With sure, the steps marked done are those made.
// Without (a journal read back after a stop, whose marks may lag behind
// the steps made), a step not marked is taken back too when its file is as
// the step leaves it. A file that is neither as the landing left it nor
// as it found it stops the undo: the journal is saved failed, for the
// human. Done, the journal is removed.
func (j *journaler) back(jn *Journal, sure bool) error {
	jn.State = JournalUndoing
	if err := j.save(jn); err != nil {
		return j.failed(jn, err)
	}
	var undo []JournalStep
	var at []int
	for i := len(jn.Steps) - 1; i >= 0; i-- {
		if s := jn.Steps[i]; s.Done || !sure {
			undo = append(undo, JournalStep{Path: s.Path, Expect: s.Write, Write: s.Expect, Mode: s.Was})
			at = append(at, i)
		}
	}
	plan := &Journal{ID: jn.ID, Steps: undo}
	stopped := false
	defer func() {
		if !stopped {
			j.unstage(plan)
		}
	}()
	if err := j.stage(plan); err != nil {
		return j.failed(jn, err)
	}
	made := 0
	for n := range undo {
		s := &jn.Steps[at[n]]
		if !s.Done {
			if st, err := stateAt(j.root, s.Path); err != nil || !st.ends(*s) {
				continue // never made
			}
		}
		if onLandStep != nil && onLandStep(jn, at[n]) {
			stopped = true
			return errStopped
		}
		if err := j.step(jn.ID, &undo[n]); err != nil {
			return j.failed(jn, err)
		}
		s.Done = false
		if made++; made%journalEvery == 0 {
			if err := j.save(jn); err != nil {
				return j.failed(jn, err)
			}
		}
	}
	// A journal left behind, every step taken back, takes nothing back
	// when it is read again.
	_ = os.Remove(j.file(jn.ID))
	return nil
}

// failed saves jn failed, for the human, and returns err.
func (j *journaler) failed(jn *Journal, err error) error {
	jn.State = JournalFailed
	if serr := j.save(jn); serr != nil {
		return errors.Join(err, serr)
	}
	return err
}

// recoverLandings finishes or takes back each landing a stop interrupted,
// the lock held, and returns last moved on by what they left written. Then
// each lane left landing with no journal is put back: its landing was
// stopped before it wrote anything, or after it was over.
func (m *Monitor) recoverLandings(ctx context.Context, files []string, last *Manifest) *Manifest {
	handled := map[string]bool{}
	for _, file := range files {
		last = m.recoverLanding(ctx, file, last, handled)
	}
	m.unstickLanes(ctx, handled)
	return last
}

// recoverLanding finishes or takes back the landing whose journal is
// file. A journal is replayed only while its change set's lane is landing,
// which only a landing marks it, and only when each of its steps is one a
// landing of that change set makes (matchesLand): it sits in the
// workspace, where an agent's command can write. One that does not match
// is set aside, not replayed, and its change set conflicted, as the
// workspace may hold part of it. A landing whose change set is approved
// is finished: each step is made, or found made, again; one that finds a
// file changed is taken back, and its change set conflicted. A landing
// that was being taken back, or whose change set is no longer approved,
// is taken back. One whose change set is landed is over but for its
// record. The lane is put back as it was.
func (m *Monitor) recoverLanding(ctx context.Context, file string, last *Manifest, handled map[string]bool) *Manifest {
	jn, err := loadJournal(file)
	if err != nil {
		m.setAsideLanding(file, err)
		return last
	}
	cs, err := m.o.Store.ChangeSets.Get(ctx, jn.ChangeSet)
	if err != nil {
		m.setAsideLanding(file, fmt.Errorf("its change set %s: %w", jn.ChangeSet, err))
		return last
	}
	l, err := m.o.Store.Lanes.Get(ctx, cs.TaskID, cs.AgentID)
	if err != nil || l.State != domain.LaneLanding || cs.Lane != laneID(cs.TaskID, cs.AgentID) {
		switch {
		case jn.State == JournalFailed:
			// Left for the human, as a revert's that stopped is.
			m.o.Log.Warn("a landing stopped and could not be taken back whole; what it did not take back is in its journal",
				"changeSet", string(jn.ChangeSet), "journal", file)
		case err == nil && jn.State == JournalDone && jn.ID == landJournal(cs.ID):
			_ = os.Remove(file) // a landing that was over
		default:
			m.setAsideLanding(file, errors.New("no landing of its change set was under way"))
		}
		return last
	}
	handled[cs.Lane] = true
	back := &laneBack{f: func() { m.unmarkLanding(ctx, cs.TaskID, cs.AgentID, jn.LaneWas) }}
	defer back.run()
	none := ports.LandReport{Reason: map[string]string{}}
	if jn.State == JournalFailed {
		m.o.Log.Warn("a landing stopped and could not be taken back whole; what it did not take back is in its journal",
			"changeSet", string(cs.ID), "journal", file)
		m.leftPart(cs.ID)
		none.Journal = jn.ID
		_ = m.notLanded(ctx, cs, &none, back)
		return last
	}
	files, err := m.matchesLand(ctx, jn, cs)
	if err != nil {
		m.setAsideLanding(file, err)
		m.leftPart(cs.ID)
		none.Journal = jn.ID
		_ = m.notLanded(ctx, cs, &none, back)
		return last
	}
	root, err := os.OpenRoot(m.o.Root)
	if err != nil {
		m.o.Log.Warn("finish an interrupted landing", "changeSet", string(cs.ID), "error", err)
		return last
	}
	defer root.Close()
	blobs, err := m.blobStore()
	if err != nil {
		m.o.Log.Warn("finish an interrupted landing", "changeSet", string(cs.ID), "error", err)
		return last
	}
	j := &journaler{dir: m.o.JournalDir, root: root, blobs: blobs}
	if cs.State != domain.ChangeLanded {
		var why error
		finish := cs.State == domain.ChangeApproved && jn.State != JournalUndoing
		if finish {
			for i := range jn.Steps {
				jn.Steps[i].Done = false
			}
			jn.State = JournalApplying
			why = j.forward(jn)
		}
		if !finish || why != nil {
			if err := j.back(jn, false); err != nil {
				m.o.Log.Warn("an interrupted landing could not be taken back whole; what it did not take back is in its journal",
					"changeSet", string(cs.ID), "journal", file, "error", err)
				m.leftPart(cs.ID)
				none.Journal = jn.ID
				_ = m.notLanded(ctx, cs, &none, back)
				return last
			}
			var sc *StepConflict
			if errors.As(why, &sc) {
				none.Conflicts = []string{sc.Step.Path}
				none.Reason[sc.Step.Path] = "changed while ritam was stopped part-way through the landing"
				_ = m.notLanded(ctx, cs, &none, back)
			} else if why != nil {
				m.o.Log.Warn("an interrupted landing could not be finished, and was taken back", "changeSet",
					string(cs.ID), "error", why)
			}
			return last
		}
		if err := m.laneBaseline(cs, files); err != nil {
			m.o.Log.Warn("a landed lane's baseline was not moved on: its next change set shows the landed files again",
				"changeSet", string(cs.ID), "lane", cs.Lane, "error", err)
		}
		now, err := m.advance(ctx, cs.ID, domain.ChangeLanded)
		if err != nil {
			m.o.Log.Warn("record an interrupted landing finished", "changeSet", string(cs.ID), "error", err)
			back.hold()
			return afterLanding(root, last, jn)
		}
		*cs = *now
	} else if err := m.laneBaseline(cs, files); err != nil {
		m.o.Log.Warn("a landed lane's baseline was not moved on: its next change set shows the landed files again",
			"changeSet", string(cs.ID), "lane", cs.Lane, "error", err)
	}
	last = afterLanding(root, last, jn)
	back.run()
	_ = os.Remove(file)
	if m.o.OnLanded != nil {
		m.o.OnLanded(cs.Clone(), landReport(cs, jn))
	}
	return last
}

// laneBaseline is landBaseline for the lane of cs.
func (m *Monitor) laneBaseline(cs *domain.ChangeSet, files []landFile) error {
	mgr, err := m.laneManager()
	if err != nil {
		return err
	}
	return mgr.landBaseline(cs.TaskID, cs.AgentID, files)
}

// landReport is what a landing's journal landed of cs, file by file.
func landReport(cs *domain.ChangeSet, jn *Journal) ports.LandReport {
	rep := ports.LandReport{Reason: map[string]string{}}
	steps := map[string]JournalStep{}
	for _, s := range jn.Steps {
		steps[s.Path] = s
	}
	for _, lf := range landFiles(cs) {
		s, made := steps[lf.path]
		switch {
		case lf.ignored:
			rep.Skipped = append(rep.Skipped, lf.path)
			rep.Reason[lf.path] = ".gitignore ignores it, so no copy of it was kept, and a landing never writes it"
		case !made:
			rep.Already = append(rep.Already, lf.path)
		case s.Write == "":
			rep.Removed = append(rep.Removed, lf.path)
		case s.Write == lf.lane.hash && fs.FileMode(s.Mode).Perm() == lf.lane.perm():
			rep.Written = append(rep.Written, lf.path)
		default:
			rep.Merged = append(rep.Merged, lf.path)
		}
	}
	sortReport(&rep)
	return rep
}

// matchesLand checks a landing's journal read back from the workspace
// against the change set it lands, and returns the files the landing
// decides on. Each step must be the one plan makes of that change set for
// a workspace holding what the step expects, each on its own path, none of
// them protected. A journal that does not is never replayed, so a forged
// one cannot have ritam write anything but what a landing of an approved
// change would.
func (m *Monitor) matchesLand(ctx context.Context, jn *Journal, cs *domain.ChangeSet) ([]landFile, error) {
	if jn.ID != landJournal(cs.ID) || jn.ChangeSet != cs.ID {
		return nil, fmt.Errorf("journal %s is not a landing of %s", jn.ID, cs.ID)
	}
	if err := intact(cs); err != nil {
		return nil, err
	}
	if m.o.Protected == nil {
		return nil, errors.New("nothing checks the paths a landing may not write")
	}
	protected, err := m.o.Protected(ctx, cs)
	if err != nil {
		return nil, err
	}
	var files []landFile
	byPath := map[string]landFile{}
	for _, lf := range landFiles(cs) {
		if !lf.ignored {
			files = append(files, lf)
			byPath[lf.path] = lf
		}
	}
	read := func(s landSide) ([]byte, bool) { return m.content(s.hash, s.size, s.absent()) }
	seen := map[string]bool{}
	for _, s := range jn.Steps {
		lf, ok := byPath[s.Path]
		_, guarded := protected[s.Path]
		key := foldCase(s.Path)
		if !ok || seen[key] || guarded || !writablePath(s.Path) || !lf.plain {
			return nil, fmt.Errorf("journal %s writes %s, which a landing of %s does not", jn.ID, s.Path, cs.ID)
		}
		seen[key] = true
		ws := landSide{hash: s.Expect, mode: fs.FileMode(s.Was).Perm()}
		r, _, why := m.resolve(lf.base, ws, lf.lane, read)
		if why != "" || r.same(ws) || r.hash != s.Write || !r.absent() && r.perm() != fs.FileMode(s.Mode).Perm() {
			return nil, fmt.Errorf("journal %s changes %s in a way a landing of %s does not", jn.ID, s.Path, cs.ID)
		}
	}
	return files, nil
}

// unstickLanes puts back every lane of this workspace left landing whose
// landing has no journal, but those in handled: a landing stopped before
// it wrote anything, or after it was over, needs nothing more.
func (m *Monitor) unstickLanes(ctx context.Context, handled map[string]bool) {
	if m.o.Store == nil || m.o.Store.Lanes == nil {
		return
	}
	lanes, err := m.o.Store.Lanes.List(ctx)
	if err != nil {
		m.o.Log.Warn("look for lanes left landing", "error", err)
		return
	}
	for _, l := range lanes {
		if l.State != domain.LaneLanding || handled[laneID(l.TaskID, l.AgentID)] || !sameFolder(l.Root, m.o.Root) {
			continue
		}
		m.o.Log.Info("a lane left landing by a stop, before its landing wrote anything, is put back",
			"taskId", string(l.TaskID), "agentId", string(l.AgentID))
		m.unmarkLanding(ctx, l.TaskID, l.AgentID, domain.LaneActive)
	}
}

// setAsideLanding moves a landing's journal ritam will not replay out of
// the way, kept for the human to look at.
func (m *Monitor) setAsideLanding(file string, why error) {
	aside, err := fsutil.SetAside(file)
	if err != nil {
		aside = file
	}
	m.o.Log.Warn("a landing journal that does not match its change set was not replayed", "journal", aside,
		"error", why)
}
