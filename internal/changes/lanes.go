package changes

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ritam/internal/brand"
	"ritam/internal/domain"
	"ritam/internal/fsutil"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// The lanes' layout: each lane is <workspace>/.ritam/lanes/<task>/<agent>,
// and its baseline sits beside it as <agent>.baseline.json.gz.
const (
	lanesFolder    = "lanes"
	baselineSuffix = ".baseline.json.gz"

	// laneModeCopy is the one way of making a lane built so far; an empty
	// mode means it too.
	laneModeCopy = "copy"

	// laneCopyBuffer is the plain copy's buffer: large enough that a large
	// file is copied in few reads and writes.
	laneCopyBuffer = 1 << 20
	// laneWorkers is how many files a lane copies at once. As with a
	// snapshot, copying is mostly waiting: on the disk, and on Windows for
	// the virus scanner, which looks at every file written.
	laneWorkers = 8
	// diskBlock is what the disk check rounds each file's size up to: few
	// file systems give a file less room than this.
	diskBlock = 4 << 10
)

var (
	// ErrNoSpace refuses a lane the disk has too little room for: less
	// than twice what the lane's files take.
	ErrNoSpace = errors.New("not enough free disk space for a lane")
	// errLanesOff refuses a lane while lanes.enabled is off.
	errLanesOff = errors.New("lanes are off (lanes.enabled)")
	// errLaneBusy refuses to make, remove or clear away a lane that is
	// being made or removed already.
	errLaneBusy = errors.New("the lane is being made or removed")
	// errNotAFolder skips a lanes.share entry that is not a folder.
	errNotAFolder = errors.New("not a folder, and a link is never followed")
)

// laneName is what a task's and an agent's names must be to name a
// folder: one plain file name on every system.
var laneName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// LaneOptions configure a LaneManager.
type LaneOptions struct {
	// Root is the workspace the lanes are copies of.
	Root string
	// Enabled is lanes.enabled: off, no lane is made. Lanes made before
	// may still be removed.
	Enabled bool
	// Mode is lanes.mode. Only copy is built; "" means copy.
	Mode string
	// Share is lanes.share: folders to link into each lane instead of
	// copying, which ShareCheck must allow.
	Share []string
	// Keep is lanes.keep: how long the lanes of a task that ended are kept
	// before GC removes them.
	Keep time.Duration
	// Scan says what a lane leaves out, as change capture's snapshots do:
	// the same globs, folders and .gitignore rules. Blobs, Prev, RulesOf
	// and OnFolder are the manager's to set.
	Scan ScanOptions
	// Agents lists the team's agents, whose build folders are left out.
	Agents func() []domain.AgentID
	// Blobs keeps the content of the files a lane starts from, for its
	// changes to be compared with and merged later. It is required.
	Blobs *BlobStore
	// Store records the lanes, and holds the tasks GC asks about.
	Store *ports.Storage
	// Latest, when set, returns the newest snapshot of the workspace that
	// the caller took itself, with the same blob store (the change
	// monitor's last, never one read back from disk). A lane's snapshot
	// reuses its hashes for the files unchanged since, rather than read
	// and store every file again. Nil, or nil returned, reuses only the
	// manager's own last snapshot.
	Latest func() *Manifest
	// ShareCheck says whether a lanes.share folder may be linked into a
	// lane: only when the agent's sandbox has verified that it confines
	// the agent's writes, and the folder is outside the places the agent
	// may write. It returns why not. Nil refuses every folder.
	ShareCheck func(folder string) error
	// FreeSpace reports the bytes free to this user on the volume holding
	// dir. Nil asks the system.
	FreeSpace func(dir string) (uint64, error)
	// Publish is told of each lane made and removed. Nil tells no one.
	Publish func(domain.Event)
	// Retiring is told of each lane about to be deleted, once its record
	// is marked removed and before its folder goes: whatever still
	// watches the lane's files lets go of them first, so nothing writes
	// them back into a folder being deleted. Nil tells no one.
	Retiring func(*domain.Lane)
	// Log records what is refused or left behind.
	Log *logging.Logger
	// Now is the clock GC measures lanes.keep with; nil is time.Now.
	Now func() time.Time
}

// LaneManager makes, records, removes and clears away the lanes of one
// workspace (ports.LaneManager). A lane is a copy, never sharing storage
// with the workspace: a file is copied, or cloned where the file system
// makes a separate copy-on-write file, and never hard-linked; a link is
// never copied, as one could lead back into the workspace. Every file
// operation on lanes goes through an os.Root on .ritam/lanes, so nothing
// a lane holds, and no link put in its way, can make a removal reach
// outside that folder.
type LaneManager struct {
	o    LaneOptions
	root string

	mu sync.Mutex
	// busy are the lanes being made or removed, and the task folders
	// being cleared away (agent ""), so that two never work on the same
	// folder at once.
	busy map[laneKey]bool
	// last is the newest workspace snapshot a lane was made from. The next
	// lane's snapshot reuses its hashes for the files unchanged since; it
	// is never read from disk, where an agent could have written it.
	last *Manifest
	// warned are the tasks not known whose lanes GC said it keeps, so it
	// says so once for each.
	warned map[domain.TaskID]bool
}

type laneKey struct {
	task  domain.TaskID
	agent domain.AgentID
}

var _ ports.LaneManager = (*LaneManager)(nil)

// NewLaneManager returns a manager for the lanes of o.Root.
func NewLaneManager(o LaneOptions) *LaneManager {
	if o.Log == nil {
		o.Log = logging.NewDiscard()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.FreeSpace == nil {
		o.FreeSpace = freeSpace
	}
	root, err := filepath.Abs(o.Root)
	if err != nil {
		root = filepath.Clean(o.Root)
	}
	return &LaneManager{o: o, root: root, busy: map[laneKey]bool{}, warned: map[domain.TaskID]bool{}}
}

// checkLaneNames refuses a task or agent name that is not one plain file
// name everywhere: each names a folder under .ritam/lanes. A name ending
// in a dot is refused, as Windows drops the dot and two names would share
// a folder, and so is an agent name a baseline's file could have.
func checkLaneNames(task domain.TaskID, agent domain.AgentID) error {
	for _, n := range []string{string(task), string(agent)} {
		if !laneName.MatchString(n) || strings.HasSuffix(n, ".") || !filepath.IsLocal(n) ||
			strings.HasSuffix(strings.ToLower(n), baselineSuffix) {
			return fmt.Errorf("changes: lane %s/%s: %q cannot name a lane's folder", task, agent, n)
		}
	}
	return domain.CheckAgentName(string(agent))
}

// lanePaths are a lane's folder and baseline, relative to .ritam/lanes.
func lanePaths(task domain.TaskID, agent domain.AgentID) (dir, baseline string) {
	dir = filepath.Join(string(task), string(agent))
	return dir, dir + baselineSuffix
}

// claim marks a lane, or with agent "" a whole task's folder, as being
// worked on, until release.
func (m *LaneManager) claim(task domain.TaskID, agent domain.AgentID) (release func(), err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.busy {
		if k.task == task && (agent == "" || k.agent == "" || k.agent == agent) {
			return nil, fmt.Errorf("changes: lane %s/%s: %w", task, agent, errLaneBusy)
		}
	}
	k := laneKey{task, agent}
	m.busy[k] = true
	return func() {
		m.mu.Lock()
		delete(m.busy, k)
		m.mu.Unlock()
	}, nil
}

// openLanes opens .ritam/lanes, making it when create is set. Each step is
// taken from the one before, by handle: .ritam and .ritam/lanes must be
// folders, not links (a junction on Windows is one), and the folder opened
// must be the one checked, so that a link put in their place, before or
// while they are opened, cannot move the lanes outside the workspace's own
// .ritam folder.
func (m *LaneManager) openLanes(create bool) (*os.Root, error) {
	ws, err := os.OpenRoot(m.root)
	if err != nil {
		return nil, fmt.Errorf("changes: lanes: %w", err)
	}
	defer ws.Close()
	hidden, err := openFolderIn(ws, brand.HiddenDir(), create)
	if err != nil {
		return nil, err
	}
	defer hidden.Close()
	return openFolderIn(hidden, lanesFolder, create)
}

// openFolderIn opens the folder name in parent as a root of its own,
// refusing a link, or a folder other than the one it checked.
func openFolderIn(parent *os.Root, name string, create bool) (*os.Root, error) {
	where := filepath.Join(parent.Name(), name)
	fi, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := parent.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("changes: lanes: %w", err)
		}
		fi, err = parent.Lstat(name)
	}
	if err != nil {
		return nil, fmt.Errorf("changes: lanes: %w", err)
	}
	if fi.Mode().Type() != fs.ModeDir {
		return nil, fmt.Errorf("changes: lanes: %s is not a folder (%s), and a link is never followed", where, fi.Mode().Type())
	}
	r, err := parent.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("changes: lanes: %w", err)
	}
	if st, err := r.Stat("."); err != nil || !os.SameFile(fi, st) {
		_ = r.Close()
		return nil, fmt.Errorf("changes: lanes: %s changed while it was opened", where)
	}
	return r, nil
}

// Create makes agent's lane on task (see ports.LaneManager): a snapshot of
// the workspace, a copy of every file it sees and every folder it looked
// into, the snapshot of what was copied saved as the lane's baseline, and
// the lane recorded and announced. A lane that cannot be made whole is
// removed again.
func (m *LaneManager) Create(ctx context.Context, task domain.TaskID, agent domain.AgentID) (*domain.Lane, error) {
	if !m.o.Enabled {
		return nil, fmt.Errorf("changes: lane %s/%s: %w", task, agent, errLanesOff)
	}
	if m.o.Mode != "" && m.o.Mode != laneModeCopy {
		return nil, fmt.Errorf("changes: lane %s/%s: lanes.mode %s: %w", task, agent, m.o.Mode, ports.ErrNotImplemented)
	}
	if m.o.Blobs == nil {
		return nil, fmt.Errorf("changes: lane %s/%s: no blob store to keep its baseline's content", task, agent)
	}
	if err := checkLaneNames(task, agent); err != nil {
		return nil, err
	}
	release, err := m.claim(task, agent)
	if err != nil {
		return nil, err
	}
	defer release()

	prev, err := m.record(ctx, task, agent)
	if err != nil {
		return nil, err
	}
	lanes, err := m.openLanes(true)
	if err != nil {
		return nil, err
	}
	defer lanes.Close()
	dir, baseline := lanePaths(task, agent)
	// Whatever is at the lane's place is not a lane: a lane that was never
	// recorded, from a make that was cut short, or one removed whose
	// folder was not deleted whole.
	if err := clearLane(lanes, dir, baseline); err != nil {
		return nil, fmt.Errorf("changes: lane %s/%s: clear its place: %w", task, agent, err)
	}

	start := time.Now()
	made, err := m.fill(ctx, lanes, dir, baseline)
	if err != nil {
		if cerr := clearLane(lanes, dir, baseline); cerr != nil {
			m.o.Log.Warn("a lane that could not be made was not deleted whole", "taskId", string(task),
				"agentId", string(agent), "error", cerr)
		}
		return nil, fmt.Errorf("changes: lane %s/%s: %w", task, agent, err)
	}
	took := time.Since(start)

	now := m.o.Now()
	l := &domain.Lane{TaskID: task, AgentID: agent, Root: m.root,
		Path:     filepath.Join(m.lanesPath(), dir),
		Baseline: filepath.Join(m.lanesPath(), baseline),
		State:    domain.LaneActive, CreatedAt: now, UpdatedAt: now}
	if prev == nil {
		err = m.o.Store.Lanes.Create(ctx, l)
	} else {
		l.Version = prev.Version
		err = m.o.Store.Lanes.Update(ctx, l)
	}
	if err != nil {
		_ = clearLane(lanes, dir, baseline)
		return nil, fmt.Errorf("changes: lane %s/%s: record it: %w", task, agent, err)
	}
	m.publish(domain.Event{Type: domain.EvtLaneCreated, TaskID: task, AgentID: agent,
		Summary: fmt.Sprintf("lane made for %s: %d files, %d bytes in %d ms (%s)", agent, made.files,
			made.bytes, took.Milliseconds(), made.method()),
		Details: made.details(l, took)})
	return l.Clone(), nil
}

// record returns the lane's record when it is one a new lane may take
// over (removed), nil when there is none, and refuses a lane the agent
// has. A lane whose agent's name differs only in case is refused too: on
// Windows and macOS both would be the same folder.
func (m *LaneManager) record(ctx context.Context, task domain.TaskID, agent domain.AgentID) (*domain.Lane, error) {
	lanes, err := m.o.Store.Lanes.ListByTask(ctx, task)
	if err != nil {
		return nil, fmt.Errorf("changes: lane %s/%s: %w", task, agent, err)
	}
	var prev *domain.Lane
	for _, l := range lanes {
		switch {
		case l.AgentID == agent && l.State == domain.LaneRemoved:
			prev = l
		case l.AgentID == agent:
			return nil, fmt.Errorf("changes: lane %s/%s is %s: %w", task, agent, l.State, ports.ErrAlreadyExists)
		case strings.EqualFold(string(l.AgentID), string(agent)) && l.State != domain.LaneRemoved:
			return nil, fmt.Errorf("changes: lane %s/%s would share the folder of %s's lane: %w", task, agent,
				l.AgentID, ports.ErrAlreadyExists)
		}
	}
	return prev, nil
}

// lanesPath is the absolute path of .ritam/lanes.
func (m *LaneManager) lanesPath() string {
	return filepath.Join(m.root, brand.HiddenDir(), lanesFolder)
}

// clearLane deletes what is at a lane's place: its folder and its
// baseline. On Windows a file another program has open (a virus scanner,
// an indexer) is waited for a moment. On other systems a folder the lane
// copied without write permission holds its files fast, so the folders
// are made writable and the delete tried again.
func clearLane(lanes *os.Root, dir, baseline string) error {
	// The task's folder must be a folder: one put in its place as a link is
	// never deleted through, wherever it leads.
	if fi, err := lanes.Lstat(filepath.Dir(dir)); err == nil && fi.Mode().Type() != fs.ModeDir {
		return fmt.Errorf("%s is not a folder (%s), and a link is never followed", filepath.Dir(dir), fi.Mode().Type())
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	err := fsutil.RetryInUse(func() error { return lanes.RemoveAll(dir) })
	if err != nil && runtime.GOOS != "windows" && errors.Is(err, fs.ErrPermission) {
		makeWritable(lanes, dir)
		err = lanes.RemoveAll(dir)
	}
	if err != nil {
		return err
	}
	if err := fsutil.RetryInUse(func() error { return lanes.Remove(baseline) }); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// makeWritable gives the owner write permission on every folder in dir,
// never following a link.
func makeWritable(lanes *os.Root, dir string) {
	_ = fs.WalkDir(lanes.FS(), filepath.ToSlash(dir), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if info, err := d.Info(); err == nil {
				_ = lanes.Chmod(filepath.FromSlash(p), info.Mode().Perm()|0o700)
			}
		}
		return nil
	})
}

// laneItem is one file a lane is given: its path, relative both to the
// workspace and to the lane, and what the snapshot saw. A file copied from
// a lanes.share folder the snapshot leaves out is not in the baseline: no
// snapshot of the lane will see it either.
type laneItem struct {
	rel   string
	entry Entry
	base  bool
}

// laneFolder is a folder the lane is given, and its mode.
type laneFolder struct {
	rel  string
	mode fs.FileMode
}

// laneMade is what making a lane did.
type laneMade struct {
	files, folders, leftOut int
	cloned, copied          int64
	bytes                   int64
	refused                 []string
}

func (r laneMade) method() string {
	switch {
	case r.cloned == 0:
		return "copy"
	case r.copied == 0:
		return "clone"
	}
	return "clone and copy"
}

func (r laneMade) details(l *domain.Lane, took time.Duration) map[string]string {
	d := map[string]string{
		"lane": string(l.TaskID) + "/" + string(l.AgentID), "path": l.Path,
		"files": fmt.Sprint(r.files), "folders": fmt.Sprint(r.folders), "bytes": fmt.Sprint(r.bytes),
		"ms": fmt.Sprint(took.Milliseconds()), "method": r.method(), "leftOut": fmt.Sprint(r.leftOut),
	}
	if len(r.refused) > 0 {
		d["shareRefused"] = strings.Join(r.refused, "; ")
	}
	return d
}

// fill fills the lane's folder, dir, and writes its baseline.
func (m *LaneManager) fill(ctx context.Context, lanes *os.Root, dir, baseline string) (laneMade, error) {
	var made laneMade
	ws, err := os.OpenRoot(m.root)
	if err != nil {
		return made, err
	}
	defer ws.Close()

	snap, folders, err := m.snapshot(ctx)
	if err != nil {
		return made, err
	}
	planned := map[string]bool{}
	var items []laneItem
	for _, rel := range slices.Sorted(maps.Keys(snap.Entries)) {
		e := snap.Entries[rel]
		if !fileLike(e.Mode) || !writablePath(rel) {
			made.leftOut++ // a link, pipe or device, or a path no lane holds
			continue
		}
		items = append(items, laneItem{rel: rel, entry: e, base: true})
		planned[rel] = true
	}
	folders = slices.DeleteFunc(folders, func(f laneFolder) bool { return !writablePath(f.rel) })
	for _, f := range m.o.Share {
		why := m.shareRefusal(f)
		m.o.Log.Warn("a lanes.share folder is copied into the lane, not linked", "folder", f, "reason", why)
		made.refused = append(made.refused, f+": "+why)
		more, moreFolders, left, err := shareWalk(ws, f, planned)
		if errors.Is(err, errNotAFolder) {
			made.leftOut++
			made.refused = append(made.refused, f+": "+err.Error())
			continue
		}
		if err != nil {
			return made, fmt.Errorf("lanes.share %s: %w", f, err)
		}
		items = append(items, more...)
		folders = append(folders, moreFolders...)
		made.leftOut += left
	}

	if err := m.checkSpace(items); err != nil {
		return made, err
	}

	slices.SortFunc(folders, func(a, b laneFolder) int { return strings.Compare(a.rel, b.rel) })
	folders = slices.CompactFunc(folders, func(a, b laneFolder) bool { return a.rel == b.rel })
	m.mu.Lock()
	err = lanes.MkdirAll(dir, 0o755)
	m.mu.Unlock()
	if err != nil {
		return made, err
	}
	// The lane's files are made through a root on its own folder: a name
	// through .ritam/lanes would have two more folders to open for each.
	lane, err := openFolderIn(lanes, dir, false)
	if err != nil {
		return made, err
	}
	defer lane.Close()
	for _, f := range folders {
		if err := lane.MkdirAll(filepath.FromSlash(f.rel), 0o755); err != nil {
			return made, err
		}
	}
	c := &laneCopy{ws: ws, lane: lane, blobs: m.o.Blobs, max: m.maxFileBytes(), base: map[string]Entry{}}
	c.clone.Store(cloneFile != nil)
	err = c.run(ctx, items)
	if c.firstCloneError != nil {
		m.o.Log.Debug("this file system cannot clone a file; the lane's files were copied",
			"error", c.firstCloneError)
	}
	if err != nil {
		return made, err
	}
	// A folder's own mode is set once its files are in: one without write
	// permission could not have been filled. Windows keeps no permissions
	// on a folder, only attributes no tool reads as such.
	if runtime.GOOS != "windows" {
		for _, f := range slices.Backward(folders) {
			if err := lane.Chmod(filepath.FromSlash(f.rel), f.mode.Perm()); err != nil {
				return made, err
			}
		}
	}

	base := &Manifest{Root: filepath.Join(m.lanesPath(), dir), TakenAt: snap.TakenAt, Entries: c.base,
		rules: snap.rules}
	if err := writeIn(lanes, baseline, base); err != nil {
		return made, fmt.Errorf("save the baseline: %w", err)
	}
	m.mu.Lock()
	if m.last == nil || !snap.TakenAt.Before(m.last.TakenAt) {
		m.last = snap
	}
	m.mu.Unlock()

	made.files = int(c.cloned.Load() + c.copied.Load())
	made.folders = len(folders)
	made.cloned, made.copied = c.cloned.Load(), c.copied.Load()
	made.bytes = c.bytes.Load()
	made.leftOut += int(c.leftOut.Load())
	return made, nil
}

// snapshot takes the snapshot a lane is made from, keeping the content of
// the files it reads: a lane's changes are later compared with, and merged
// from, what it started with. It leaves out what change capture leaves
// out, and always ritam's own folder and .git, whatever the settings say.
func (m *LaneManager) snapshot(ctx context.Context) (*Manifest, []laneFolder, error) {
	o := m.o.Scan
	o.Blobs = m.o.Blobs
	o.RulesOf = nil
	if m.o.Agents != nil {
		o.Exclude = append(slices.Clip(o.Exclude), BuildExcludes(m.o.Agents())...)
	}
	o.ExcludeDirs = laneExcludeDirs(o.ExcludeDirs)
	m.mu.Lock()
	o.Prev = m.last
	m.mu.Unlock()
	if m.o.Latest != nil {
		if p := m.o.Latest(); p != nil && (o.Prev == nil || p.TakenAt.After(o.Prev.TakenAt)) {
			o.Prev = p
		}
	}
	var folders []laneFolder
	o.OnFolder = func(rel string, mode fs.FileMode) { folders = append(folders, laneFolder{rel, mode}) }
	snap, err := Scan(ctx, m.root, o)
	if err != nil {
		return nil, nil, err
	}
	return snap, folders, nil
}

// laneExcludeDirs are the folders a snapshot of the workspace for a lane,
// or of a lane, leaves out: those dirs names (nil for DefaultExcludeDirs),
// and always ritam's own folder and .git, whatever the settings say. A
// lane's .ritam holds what its agent is given to read, never its change.
func laneExcludeDirs(dirs []string) []string {
	if dirs == nil {
		dirs = DefaultExcludeDirs
	}
	out := slices.Clip(dirs)
	for _, d := range []string{brand.HiddenDir(), ".git"} {
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

func (m *LaneManager) maxFileBytes() int64 {
	if m.o.Scan.MaxFileBytes > 0 {
		return m.o.Scan.MaxFileBytes
	}
	return DefaultMaxFileBytes
}

// shareRefusal says why the lanes.share folder f is copied into a lane
// rather than linked. A link would let the agent write into the
// workspace's own folder, so one is made only where the agent's sandbox
// has verified it confines writes and f is outside the places the agent
// may write (ShareCheck). Even then linking is not built yet: the folder
// is copied.
func (m *LaneManager) shareRefusal(f string) string {
	if m.o.ShareCheck == nil {
		return "no sandbox has verified that it confines the agent's writes"
	}
	if err := m.o.ShareCheck(f); err != nil {
		return err.Error()
	}
	return "linking a shared folder is not built yet"
}

// shareWalk lists what a lanes.share folder adds to a lane: its files and
// folders that are not planned already, whatever the snapshot left out
// there, except links, pipes and devices, and ritam's own folder and .git
// anywhere inside. A folder that is missing adds nothing; one that is a
// link is errNotAFolder, never followed.
func shareWalk(ws *os.Root, folder string, planned map[string]bool) ([]laneItem, []laneFolder, int, error) {
	rel := path.Clean(filepath.ToSlash(folder))
	if !writablePath(rel) {
		return nil, nil, 0, errors.New("not a folder inside the workspace that a lane may hold")
	}
	fi, err := ws.Lstat(filepath.FromSlash(rel))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, 0, nil
	}
	if err != nil {
		return nil, nil, 0, err
	}
	if fi.Mode().Type() != fs.ModeDir {
		return nil, nil, 0, fmt.Errorf("%w (%s)", errNotAFolder, fi.Mode().Type())
	}
	var (
		items   []laneItem
		folders []laneFolder
		left    int
	)
	err = fs.WalkDir(ws.FS(), rel, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p != rel && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !writablePath(p) {
			left++
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			folders = append(folders, laneFolder{p, info.Mode()})
		case planned[p]:
		case !fileLike(info.Mode()) || isLink(ws, p, info.Mode()):
			left++
		default:
			planned[p] = true
			items = append(items, laneItem{rel: p,
				entry: Entry{Path: p, Size: info.Size(), ModTime: info.ModTime().UnixNano(), Mode: info.Mode()}})
		}
		return nil
	})
	return items, folders, left, err
}

// isLink reports whether the entry at rel, of mode, is a link: a symbolic
// link, or on Windows a junction, which reads as an irregular file.
func isLink(ws *os.Root, rel string, mode fs.FileMode) bool {
	if mode&fs.ModeSymlink != 0 {
		return true
	}
	if mode.Type() != fs.ModeIrregular {
		return false
	}
	_, err := ws.Readlink(filepath.FromSlash(rel))
	return err == nil
}

// checkSpace refuses a lane the disk holding .ritam/lanes has too little
// room for: less than twice what its files take, so that the lane's
// builds, and the next lane, still fit. A disk whose free space cannot be
// read is refused too.
func (m *LaneManager) checkSpace(items []laneItem) error {
	var need uint64
	for _, it := range items {
		need += (uint64(max(it.entry.Size, 0)) + diskBlock - 1) / diskBlock * diskBlock
	}
	free, err := m.o.FreeSpace(m.lanesPath())
	if err != nil {
		return fmt.Errorf("read the free disk space: %w", err)
	}
	if free/2 < need {
		return fmt.Errorf("%w: the lane needs about %d bytes and twice that must be free; %d are", ErrNoSpace, need, free)
	}
	return nil
}

// writeIn writes the snapshot mf to name in root, whole or not at all.
func writeIn(root *os.Root, name string, mf *Manifest) error {
	data, err := encodeManifest(mf)
	if err != nil {
		return err
	}
	tmp := name + ".tmp"
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = fsutil.RetryInUse(func() error { return root.Rename(tmp, name) })
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// Baseline returns the baseline of agent's lane on task: the snapshot of
// what the lane was given when it was made, with Root the lane's folder.
func (m *LaneManager) Baseline(task domain.TaskID, agent domain.AgentID) (*Manifest, error) {
	if err := checkLaneNames(task, agent); err != nil {
		return nil, err
	}
	lanes, err := m.openLanes(false)
	if err != nil {
		return nil, err
	}
	defer lanes.Close()
	_, name := lanePaths(task, agent)
	f, err := lanes.Open(name)
	if err != nil {
		return nil, fmt.Errorf("changes: lane %s/%s: baseline: %w", task, agent, err)
	}
	defer f.Close()
	return decodeManifest(f, filepath.Join(m.lanesPath(), name))
}

// laneCopy copies the files of one lane.
type laneCopy struct {
	ws, lane *os.Root
	blobs    *BlobStore
	max      int64
	// clone is set while cloning is tried: one failure means the file
	// system cannot, and the rest are copied.
	clone           atomic.Bool
	cloned, copied  atomic.Int64
	bytes, leftOut  atomic.Int64
	mu              sync.Mutex
	base            map[string]Entry
	firstCloneError error
}

// run copies items with laneWorkers at once, and stops at the first
// error.
func (c *laneCopy) run(ctx context.Context, items []laneItem) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan laneItem)
	var (
		wg    sync.WaitGroup
		errMu sync.Mutex
		first error
	)
	for range laneWorkers {
		wg.Go(func() {
			buf := make([]byte, laneCopyBuffer)
			for it := range jobs {
				if err := c.file(it, buf); err != nil {
					errMu.Lock()
					if first == nil {
						first = fmt.Errorf("%s: %w", it.rel, err)
					}
					errMu.Unlock()
					cancel()
				}
			}
		})
	}
feed:
	for _, it := range items {
		select {
		case jobs <- it:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}

// file copies one file into the lane: cloned while the file system can,
// copied otherwise, with its permissions and modification time. What it
// records for the baseline is what the lane holds: the hash of the bytes
// written, or for a clone the snapshot's hash when the file has not
// changed since, and the clone's own otherwise. Content the blob store
// lacks is stored from the lane's copy.
func (c *laneCopy) file(it laneItem, buf []byte) error {
	var src *os.File
	err := fsutil.RetryInUse(func() (err error) {
		src, err = c.ws.OpenFile(filepath.FromSlash(it.rel), os.O_RDONLY|openNoWait, 0)
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil // removed since the snapshot: the lane is as if after
	}
	if err != nil {
		return err
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil {
		return err
	}
	if !fileLike(fi.Mode()) {
		c.leftOut.Add(1) // something else took the file's place
		return nil
	}
	name := filepath.FromSlash(it.rel)
	perm := fi.Mode().Perm()

	var (
		hash  string
		size  int64
		timed bool
	)
	if c.clone.Load() {
		hash, size, err = c.cloneOne(it, src, fi, name)
		if err != nil {
			c.noClone(name, err)
		}
	}
	if hash == "" {
		if hash, size, timed, err = c.copyOne(src, name, perm, fi.ModTime(), buf); err != nil {
			return err
		}
		c.copied.Add(1)
	} else {
		c.cloned.Add(1)
	}
	if !timed {
		if err := fsutil.RetryInUse(func() error { return c.lane.Chtimes(name, time.Time{}, fi.ModTime()) }); err != nil {
			return err
		}
	}
	c.bytes.Add(size)
	if !it.base {
		return nil
	}
	e := Entry{Path: it.rel, Size: size, ModTime: fi.ModTime().UnixNano(), Mode: perm, Hash: hash,
		Ignored: it.entry.Ignored}
	if hash != it.entry.Hash && !e.Ignored && e.Size <= c.max && !c.blobs.Has(hash) {
		if err := c.store(name, hash); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.base[it.rel] = e
	c.mu.Unlock()
	return nil
}

// copyOne writes src to a new file at name in the lane, hashing what it
// writes, and gives it the time mt where the system lets that be set on
// the open file (timed). The buffer is used even where the system could
// copy without one, so that every byte written is hashed.
func (c *laneCopy) copyOne(src *os.File, name string, perm fs.FileMode, mt time.Time, buf []byte) (hash string, n int64, timed bool, err error) {
	dst, err := c.lane.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, false, err
	}
	h := sha256.New()
	n, err = io.CopyBuffer(io.MultiWriter(dst, h), struct{ io.Reader }{src}, buf)
	if err == nil {
		timed, err = setModTime(dst, mt)
	}
	if err == nil && needsChmod(perm) {
		err = dst.Chmod(perm)
	}
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, false, err
	}
	return hashName(h), n, timed, nil
}

// cloneOne clones src to name in the lane and returns the clone's hash.
// The snapshot's hash stands when the file's size and time are what the
// snapshot saw both before and after the clone; otherwise the clone is
// read and hashed.
func (c *laneCopy) cloneOne(it laneItem, src *os.File, before fs.FileInfo, name string) (string, int64, error) {
	if err := cloneFile(c.lane, name, src); err != nil {
		return "", 0, err
	}
	perm := before.Mode().Perm()
	if needsChmod(perm) {
		if err := c.lane.Chmod(name, perm); err != nil {
			return "", 0, err
		}
	}
	after, err := src.Stat()
	if err != nil {
		return "", 0, err
	}
	same := func(fi fs.FileInfo) bool {
		return fi.Size() == it.entry.Size && fi.ModTime().UnixNano() == it.entry.ModTime
	}
	if it.entry.Hash != "" && same(before) && same(after) {
		return it.entry.Hash, after.Size(), nil
	}
	f, err := c.lane.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hashName(h), n, nil
}

// noClone turns cloning off for the rest of the lane after it failed, and
// deletes whatever the failed clone left at name, so that the file is
// copied instead.
func (c *laneCopy) noClone(name string, err error) {
	c.clone.Store(false)
	_ = c.lane.Remove(name)
	c.mu.Lock()
	if c.firstCloneError == nil {
		c.firstCloneError = err
	}
	c.mu.Unlock()
}

// store keeps the content of the lane's file at name, whose hash is hash.
func (c *laneCopy) store(name, hash string) error {
	f, err := c.lane.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	got, _, err := c.blobs.Put(f)
	if err != nil {
		return err
	}
	if got != hash {
		return fmt.Errorf("the lane's copy changed while it was stored (%s, then %s)", hash, got)
	}
	return nil
}

// needsChmod reports whether a file made with mode 0600 must have its
// permissions set to perm. Windows keeps only whether a file is read-only.
func needsChmod(perm fs.FileMode) bool {
	if runtime.GOOS == "windows" {
		return perm&0o200 == 0
	}
	return true
}

// Remove retires agent's lane on task and deletes its folder and baseline
// (see ports.LaneManager). The record is marked removed first, so that a
// lane whose delete fails part way is never taken for a whole one: GC
// tries the delete again. Removing a lane removed already deletes what it
// left behind, if anything.
func (m *LaneManager) Remove(ctx context.Context, task domain.TaskID, agent domain.AgentID) error {
	return m.remove(ctx, task, agent, "removed")
}

func (m *LaneManager) remove(ctx context.Context, task domain.TaskID, agent domain.AgentID, reason string) error {
	if err := checkLaneNames(task, agent); err != nil {
		return err
	}
	release, err := m.claim(task, agent)
	if err != nil {
		return err
	}
	defer release()
	l, err := m.retire(ctx, task, agent)
	if err != nil {
		return err
	}
	lanes, err := m.openLanes(false)
	if errors.Is(err, fs.ErrNotExist) {
		lanes, err = nil, nil // nothing was ever made
	}
	if err != nil {
		return fmt.Errorf("changes: lane %s/%s: %w", task, agent, err)
	}
	if l != nil && m.o.Retiring != nil {
		m.o.Retiring(l.Clone())
	}
	var leftover error
	if lanes != nil {
		defer lanes.Close()
		dir, baseline := lanePaths(task, agent)
		leftover = clearLane(lanes, dir, baseline)
		m.mu.Lock()
		if leftover == nil && !m.taskBusy(task, agent) {
			_ = lanes.Remove(string(task)) // the task's folder, once it holds no lane
		}
		m.mu.Unlock()
	}
	if l != nil {
		d := map[string]string{"lane": string(task) + "/" + string(agent), "path": l.Path, "reason": reason}
		summary := fmt.Sprintf("lane of %s removed (%s)", agent, reason)
		if leftover != nil {
			d["leftover"] = leftover.Error()
			summary += "; its folder was not deleted whole"
		}
		m.publish(domain.Event{Type: domain.EvtLaneRemoved, TaskID: task, AgentID: agent, Summary: summary, Details: d})
	}
	if leftover != nil {
		m.o.Log.Warn("a removed lane's folder was not deleted whole; the next clean-up tries again",
			"taskId", string(task), "agentId", string(agent), "error", leftover)
		return fmt.Errorf("changes: lane %s/%s: delete its folder: %w", task, agent, leftover)
	}
	return nil
}

// taskBusy reports whether a lane of task other than agent's is being
// made or removed. m.mu is held.
func (m *LaneManager) taskBusy(task domain.TaskID, agent domain.AgentID) bool {
	for k := range m.busy {
		if k.task == task && k.agent != agent {
			return true
		}
	}
	return false
}

// retire marks the lane removed, and returns it; nil when it was removed
// already. A lane a change is landing from is refused.
func (m *LaneManager) retire(ctx context.Context, task domain.TaskID, agent domain.AgentID) (*domain.Lane, error) {
	for range 5 {
		l, err := m.o.Store.Lanes.Get(ctx, task, agent)
		if err != nil {
			return nil, fmt.Errorf("changes: lane %s/%s: %w", task, agent, err)
		}
		switch {
		case l.State == domain.LaneRemoved:
			return nil, nil
		case l.State == domain.LaneLanding:
			return nil, fmt.Errorf("changes: lane %s/%s: %w", task, agent, ports.ErrLaneLanding)
		case !domain.CanTransitionLane(l.State, domain.LaneRemoved):
			return nil, fmt.Errorf("changes: lane %s/%s is %s, and cannot be removed", task, agent, l.State)
		}
		l.State, l.UpdatedAt = domain.LaneRemoved, m.o.Now()
		err = m.o.Store.Lanes.Update(ctx, l)
		if errors.Is(err, ports.ErrConflict) {
			continue // it changed since it was read: look again
		}
		if err != nil {
			return nil, fmt.Errorf("changes: lane %s/%s: %w", task, agent, err)
		}
		return l, nil
	}
	return nil, fmt.Errorf("changes: lane %s/%s kept changing while it was removed: %w", task, agent, ports.ErrConflict)
}

// GC removes the lanes of tasks that ended at least lanes.keep ago, and
// deletes what removed lanes left behind (see ports.LaneManager). A lane
// is kept while its task runs, is not known, or ended less than
// lanes.keep ago, and while a change is landing from it. A task's folder
// is cleared away whole once its task is past keeping and it holds no
// lane that is kept.
func (m *LaneManager) GC(ctx context.Context) (int, error) {
	all, err := m.o.Store.Lanes.List(ctx)
	if err != nil {
		return 0, fmt.Errorf("changes: lanes: %w", err)
	}
	over := map[domain.TaskID]bool{}
	kept := map[domain.TaskID]bool{}
	var errs []error
	isOver := func(task domain.TaskID) (bool, error) {
		if v, ok := over[task]; ok {
			return v, nil
		}
		v, err := m.taskOver(ctx, task)
		if err == nil {
			over[task] = v
		}
		return v, err
	}
	removed := 0
	for _, l := range all {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if l.State == domain.LaneRemoved {
			if err := m.clearRemoved(ctx, l); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		done, err := isOver(l.TaskID)
		if err != nil {
			errs = append(errs, err)
			kept[l.TaskID] = true
			continue
		}
		if !done {
			kept[l.TaskID] = true
			continue
		}
		// The remove reads the lane's state again under its claim, so a
		// lane a change is landing from is refused there, from a state
		// that cannot be old, and kept.
		switch err := m.remove(ctx, l.TaskID, l.AgentID, "its task ended"); {
		case err == nil:
			removed++
		case errors.Is(err, errLaneBusy), errors.Is(err, ports.ErrLaneLanding):
			kept[l.TaskID] = true
		default:
			kept[l.TaskID] = true
			errs = append(errs, err)
		}
	}
	if err := m.clearTasks(ctx, isOver, kept); err != nil {
		errs = append(errs, err)
	}
	return removed, errors.Join(errs...)
}

// taskOver reports whether task ended at least lanes.keep ago. A task not
// known is not over: what is not known is kept, and the log says so once,
// naming the folder, for the human to delete when it is not needed.
func (m *LaneManager) taskOver(ctx context.Context, id domain.TaskID) (bool, error) {
	t, err := m.o.Store.Tasks.Get(ctx, id)
	if errors.Is(err, ports.ErrNotFound) {
		m.mu.Lock()
		first := !m.warned[id]
		m.warned[id] = true
		m.mu.Unlock()
		if first {
			m.o.Log.Warn("lanes of a task this project does not know are kept; delete their folder when "+
				"nothing in it is needed", "taskId", string(id), "folder", filepath.Join(m.lanesPath(), string(id)))
		}
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("changes: lanes of %s: %w", id, err)
	}
	if !t.State.IsTerminal() {
		return false, nil
	}
	ended := t.UpdatedAt
	if t.CompletedAt != nil {
		ended = *t.CompletedAt
	}
	return m.o.Now().Sub(ended) >= m.o.Keep, nil
}

// clearRemoved deletes what a removed lane left behind, unless a new lane
// is being made in its place.
func (m *LaneManager) clearRemoved(ctx context.Context, l *domain.Lane) error {
	release, err := m.claim(l.TaskID, l.AgentID)
	if err != nil {
		return nil
	}
	defer release()
	// The record is read again under the claim: a lane made in its place
	// since the list was read is not a leftover.
	if cur, err := m.o.Store.Lanes.Get(ctx, l.TaskID, l.AgentID); err != nil ||
		cur.State != domain.LaneRemoved {
		return nil
	}
	lanes, err := m.openLanes(false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lanes.Close()
	dir, baseline := lanePaths(l.TaskID, l.AgentID)
	if _, err := lanes.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if _, err := lanes.Lstat(baseline); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
	}
	if err := clearLane(lanes, dir, baseline); err != nil {
		return fmt.Errorf("changes: lane %s/%s: delete what it left: %w", l.TaskID, l.AgentID, err)
	}
	return nil
}

// clearTasks deletes the folders of tasks past keeping that hold no lane
// kept: what lanes that were never recorded left there. A folder whose
// task is not known is kept.
func (m *LaneManager) clearTasks(ctx context.Context, isOver func(domain.TaskID) (bool, error), kept map[domain.TaskID]bool) error {
	lanes, err := m.openLanes(false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lanes.Close()
	f, err := lanes.Open(".")
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range names {
		task := domain.TaskID(name)
		if kept[task] || checkLaneNames(task, "x") != nil {
			continue
		}
		if fi, err := lanes.Lstat(name); err != nil || fi.Mode().Type() != fs.ModeDir {
			continue
		}
		done, err := isOver(task)
		if err != nil || !done {
			continue
		}
		if err := m.clearTask(ctx, lanes, task); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// clearTask deletes a task's lanes folder, unless one of its lanes is
// being made or removed, or one is recorded and not removed.
func (m *LaneManager) clearTask(ctx context.Context, lanes *os.Root, task domain.TaskID) error {
	release, err := m.claim(task, "")
	if err != nil {
		return nil
	}
	defer release()
	recorded, err := m.o.Store.Lanes.ListByTask(ctx, task)
	if err != nil {
		return err
	}
	for _, l := range recorded {
		if l.State != domain.LaneRemoved {
			return nil
		}
	}
	if err := fsutil.RetryInUse(func() error { return lanes.RemoveAll(string(task)) }); err != nil {
		if runtime.GOOS != "windows" && errors.Is(err, fs.ErrPermission) {
			makeWritable(lanes, string(task))
			err = lanes.RemoveAll(string(task))
		}
		if err != nil {
			return fmt.Errorf("changes: lanes of %s: %w", task, err)
		}
	}
	return nil
}

func (m *LaneManager) publish(e domain.Event) {
	if m.o.Publish != nil {
		m.o.Publish(e)
	}
}
