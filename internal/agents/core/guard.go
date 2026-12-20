package core

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"ritam/internal/domain"
	"ritam/internal/fsutil"
)

// FileGuard keeps ritam's own files the way ritam last wrote them, and the
// workspace's files that run code later (git hooks, editor tasks) the way
// they were before the agents' turns.
//
// Write-enabled agents may write anywhere in the workspace, and ritam's
// settings, sessions and team live there too. Claude Code's file tools are
// denied those files outright, but its shell commands and Codex's sandboxed
// commands are not: the Codex sandbox has no per-path deny. Edited, those
// files would decide what agents run as next time -- the args and executable
// in ritam.yaml, the folder a session resumes in, who may write.
//
// So ritam remembers every guarded file as it last read or wrote it, and
// after each agent turn compares. A file that changed without ritam writing
// it is put back, the agent's version kept aside for the human to read, and
// the human told. ritam's own writes go through Write, which updates what
// is remembered under the same lock the check takes, so a write of ritam's
// is never mistaken for an agent's.
//
// A restore counts only once it reads back as ritam's version. An agent can
// make one fail -- make its version read-only, put a folder where the file
// was, take the folder's write permission away -- so what is in the way is
// cleared first: a link is removed, a folder or anything else that is not a
// file is moved aside beside the path, a read-only file or folder is made
// writable. When it still fails the human is told it was not put back, and
// the record stays as it was: the next check tries again and tells again.
// The agent's version is never taken as the way things are, which would
// make every later check silent.
//
// The database is not guarded this way: ritam writes it continuously. Only
// Claude's deny rules protect it.
//
// Folders can be guarded too (WatchDirs): every file in them is guarded, and
// a file that appears in one is taken away, the way a guarded file that did
// not exist is. That is for .git/hooks, where a new file is a program git
// runs.
//
// The guard writes only under its roots (SetRoots: the workspace, the app
// home, the project's folder), and never through a link that was not there
// when it started. An agent can put a link (on Windows a junction, which
// needs no privilege) in place of a folder above a guarded file: .git/hooks
// swapped for a link to a folder that holds its hook, or .vscode for one to
// a folder outside the workspace. Followed, such a link hides the planted
// hook, and turns ritam's restore, which no sandbox holds, against files
// elsewhere. So the guard also remembers the folders from each guarded
// path's root down to it, and after a turn, before it reads a file, undoes
// a link found where a folder or nothing was: only the link is removed, the
// folder is made again, and the files under it are put back as missing.
// Every write, rename and removal then goes through an os.Root opened on
// the root, which passes no link that appears after that check: on Windows
// no junction at all, elsewhere no link that leaves the root. A link that
// was there when the guard started is the user's own and stays, but a file
// under it is not written through it: on Windows os.Root passes no
// junction, so such a file, changed, is reported as not put back. That is
// rare.
//
// Only a change made while a turn runs is taken for an agent's. Between
// turns the processes of every finished turn have been ended, so a change
// then is most likely the human's: editing AGENTS.md while no agent works
// is not tampering. So when agent activity starts in this process (Begin,
// from no turn running to one), every guarded path is read again, the
// folders on the way to them too, and what changed since is kept: it
// becomes the record, ritam's version from before is kept aside, and the
// human is told (OnChangedBetweenTurns), as it may still be something an
// agent arranged to happen later, a scheduled task for one. Not while
// another turn runs, which would accept that turn's agent's change as the
// way things are. A check names every agent whose turn ran since the last
// one: with turns overlapping, the guard cannot tell which made a change.
//
// Some guarded files are shared (GuardShared): the app home's, which every
// ritam on the machine writes (the project list on each start, approvals,
// what was learned about models) and the user edits. They are read again
// when agent activity starts too, without a word: other ritams write them
// all the time. A write another ritam makes while a turn runs here is told
// apart from an agent's by the record every ritam keeps of its writes to
// them (ShareWrites, fsutil.SharedWrites): a change that recorded writes
// lead to from the version this guard last saw is kept, anything else put
// back. The guard records its own writes and restores of them there too.
type FileGuard struct {
	mu    sync.Mutex
	known map[string]pathState
	// folders are the folders from each guarded path's root down to it (to
	// a watched folder itself), as they were when it was first guarded.
	folders map[string]folderState
	// roots are the folders the guard writes under (SetRoots), deepest
	// first. Without them a guarded path's root is its base: the deepest
	// folder above it there was when it was first guarded.
	roots []string
	base  map[string]string
	// shared are the guarded files other ritams write too, and when this
	// guard last read or wrote each: a write recorded in writes since then
	// is a ritam's, not an agent's.
	shared map[string]time.Time
	// writes is the record every ritam keeps of its writes to the shared
	// files; nil when there is none, and then every change to one made
	// during a turn is put back.
	writes *fsutil.SharedWrites
	// running counts the turns in progress, per agent. ranSince are the
	// agents whose turns ran since the last check, which it names.
	running  map[domain.AgentID]int
	ranSince map[domain.AgentID]bool
	dirs     []string
	// setAside are the paths the guard moved things aside to. In a watched
	// folder they are not new files to take away: moved again, they would
	// be reported again after every turn.
	setAside map[string]bool
	// keepDir is where an agent's version of a guarded file is kept.
	keepDir string
	// OnRestore is told of each guarded path found changed, put back or
	// not, outside the guard's lock: whoever is told may write a guarded
	// file.
	OnRestore func(Restore)
	// OnChangedBetweenTurns is told, outside the guard's lock, of each
	// guarded path found changed when agent activity starts, which was
	// kept.
	OnChangedBetweenTurns func(Change)
	// OnWarning is told of trouble that did not stop a check: the record
	// of other ritams' writes could not be read.
	OnWarning func(msg string, err error)
}

// Restore reports one guarded path found changed after agent turns.
type Restore struct {
	// Path is the guarded file, or with Folder a folder that leads to
	// guarded files.
	Path   string
	Folder bool
	// Agents are those whose turns may have made the change: every agent
	// whose turn ran since the last check, the one whose turn just ended
	// among them.
	Agents []domain.AgentID
	// Kept is where the changed version was kept: a copy in the keep folder,
	// or what was moved aside beside the path. "" if nothing was kept.
	Kept string
	// Found says what was at the path when it was no file: "a folder", "a
	// link to <target>". "" when it was a file, or nothing.
	Found string
	// Err says why ritam's version is not back; nil when it is.
	Err error
}

// Change reports one guarded path found changed when agent activity
// started: changed while no agent turn ran, and kept.
type Change struct {
	// Path is the guarded file, or with Folder a folder that leads to
	// guarded files.
	Path   string
	Folder bool
	// Was and Now say what the path held before and holds now: "nothing",
	// "a file", "a link to <target>".
	Was, Now string
	// Previous is where ritam's version from before was kept; "" when it
	// was no file.
	Previous string
	// Starting is the agent whose turn was about to start when the change
	// was found. It did not make it: the human is told on its tasks.
	Starting domain.AgentID
}

// pathState is what the guard last read or wrote at a path, or found there.
type pathState struct {
	kind pathKind
	data []byte      // a file's content
	mode fs.FileMode // a file's permission bits, put back with the content
	// target is where a link points. A link that is there when a path is
	// recorded is the user's own, and what it points to is compared too
	// (through, data and mode) but never written: it may be anywhere.
	target  string
	through pathKind
}

// folderState is what a folder that leads to a guarded path held, and the
// root it is written under.
type folderState struct {
	pathState
	root string
}

// pathKind is what a path holds. Each is compared as itself: an error is
// never taken for nothing being there.
type pathKind uint8

const (
	pathAbsent     pathKind = iota // nothing
	pathFile                       // a file, read: data and mode hold it
	pathFolder                     // a folder
	pathLink                       // a symbolic link, or a junction on Windows
	pathSpecial                    // a pipe, socket or device, never opened
	pathUnreadable                 // something that could not be looked at or read
)

// describe names e for the human.
func (e pathState) describe() string {
	switch e.kind {
	case pathAbsent:
		return "nothing"
	case pathFile:
		return "a file"
	case pathFolder:
		return "a folder"
	case pathLink:
		if e.target == "" {
			return "a link"
		}
		return "a link to " + e.target
	case pathSpecial:
		return "a pipe, socket or device"
	default:
		return "a file that could not be read"
	}
}

func same(a, b pathState) bool {
	return a.kind == b.kind && a.mode == b.mode && a.target == b.target && a.through == b.through &&
		bytes.Equal(a.data, b.data)
}

// readsThrough is whether a link to target, found where e was recorded, is
// read through: only when it is e's own link, the user's. A link an agent
// made is never followed.
func (e pathState) readsThrough(target string) bool {
	return e.kind == pathLink && e.target == target
}

// anyLink reads through every link: one there when a path is recorded is
// the user's own.
func anyLink(string) bool { return true }

// record is what is at path now, taken as the way it should be: at the
// start, after ritam's own writes, and for shared files when agent activity
// starts.
func record(path string) pathState { return inspect(path, anyLink) }

// NewFileGuard guards paths as they are now. keepDir is where an agent's
// version of a file is kept when it is put back; "" keeps nothing.
func NewFileGuard(keepDir string, paths ...string) *FileGuard {
	g := &FileGuard{known: map[string]pathState{}, folders: map[string]folderState{}, base: map[string]string{},
		shared: map[string]time.Time{}, running: map[domain.AgentID]int{}, ranSince: map[domain.AgentID]bool{},
		setAside: map[string]bool{}, keepDir: keepDir}
	for _, p := range paths {
		if p != "" {
			g.guard(filepath.Clean(p))
		}
	}
	return g
}

// SetRoots sets the folders the guard writes under, and remembers again,
// from them down, the folders that lead to each guarded path. A path is
// written under the deepest root that holds it: a link an agent makes is
// inside the folder it works in, below that folder's root, where os.Root
// refuses it, while a link of the user's above a root (a junction the
// project is reached through) is followed as the root is opened. So give no
// root inside a folder agents write: a link put in place of the root itself
// is undone by the check before the writes, but not refused during them.
// A guarded path under no root is still checked and reported, but never
// written, so the human hears of every change to it. Call it before the
// first turn: a link there now is taken as the user's own.
func (g *FileGuard) SetRoots(roots ...string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.roots = nil
	for _, r := range roots {
		if r != "" {
			g.roots = append(g.roots, filepath.Clean(r))
		}
	}
	// Deepest first: rootFor takes the first that holds a path.
	slices.SortFunc(g.roots, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b)) })
	g.roots = slices.Compact(g.roots)
	g.folders = map[string]folderState{}
	for p := range g.known {
		g.recordChain(p, filepath.Dir(p))
	}
	for _, d := range g.dirs {
		g.recordChain(d, d)
	}
}

// Roots are the folders the guard writes under, as SetRoots set them.
func (g *FileGuard) Roots() []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.roots)
}

// guard remembers the file p, and the folders that lead to it, as they are
// now.
func (g *FileGuard) guard(p string) {
	g.known[p] = record(p)
	g.recordChain(p, filepath.Dir(p))
}

// recordChain remembers each folder from the root of the guarded path p
// down to end, as it is now, unless it is remembered already.
func (g *FileGuard) recordChain(p, end string) {
	if _, ok := g.base[p]; !ok && len(g.roots) == 0 {
		g.base[p] = baseOf(p)
	}
	root := g.rootFor(p)
	for _, c := range chain(root, end) {
		if _, ok := g.folders[c]; !ok {
			g.folders[c] = folderState{component(c), root}
		}
	}
}

// rootFor is the root the guarded path p is written under: the deepest of
// the roots that holds it, or without roots its base; "" when there is none.
func (g *FileGuard) rootFor(p string) string {
	if len(g.roots) == 0 {
		return g.base[p]
	}
	for _, r := range g.roots {
		if inside(r, p) {
			return r
		}
	}
	return ""
}

// baseOf is the deepest folder above p that is a folder now, not a link:
// p's root when the guard has no roots. Lstat reports no link as a
// folder, a junction no more than a symbolic link.
func baseOf(p string) string {
	d := filepath.Dir(p)
	for {
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
			return d
		}
		up := filepath.Dir(d)
		if up == d {
			return d
		}
		d = up
	}
}

// chain lists the folders from root down to end, both included; nothing
// when end is not under root.
func chain(root, end string) []string {
	if root == "" || !inside(root, end) {
		return nil
	}
	out := []string{root}
	rel, _ := filepath.Rel(root, end)
	if rel == "." {
		return out
	}
	c := root
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		c = filepath.Join(c, part)
		out = append(out, c)
	}
	return out
}

// inside is whether p is root or under it.
func inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && !filepath.IsAbs(rel) && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// insideAny is whether p is one of folders or under one.
func insideAny(folders []string, p string) bool {
	return slices.ContainsFunc(folders, func(f string) bool { return inside(f, p) })
}

// component says what the folder c, on the way to a guarded path, holds
// now: a link there is not followed, and a file there is not read.
func component(c string) pathState {
	fi, err := os.Lstat(c)
	if notThere(err) {
		return pathState{}
	}
	if err != nil {
		return pathState{kind: pathUnreadable}
	}
	if target, ok := linkTarget(c, fi); ok {
		return pathState{kind: pathLink, target: target}
	}
	switch {
	case fi.IsDir():
		return pathState{kind: pathFolder, mode: fi.Mode().Perm()}
	case fileLike(fi.Mode()):
		return pathState{kind: pathFile}
	}
	return pathState{kind: pathSpecial}
}

// GuardShared guards paths that others may change between this process's
// agent turns, and during them: other ritam instances and the user. Each is
// remembered as it is when agent activity starts (see Begin) rather than as
// it was here, and a write to it that a ritam recorded is kept (see
// ShareWrites).
func (g *FileGuard) GuardShared(paths ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range paths {
		if p == "" {
			continue
		}
		p = filepath.Clean(p)
		g.shared[p] = time.Now()
		g.guard(p)
	}
}

// ShareWrites makes the guard use w, the record every ritam on the machine
// keeps of its writes to the shared files: a change to one that recorded
// writes lead to from the version the guard last saw is kept, and the
// guard's own writes and restores of them are recorded. Call it before the
// first turn.
func (g *FileGuard) ShareWrites(w fsutil.SharedWrites) {
	if g != nil {
		g.writes = &w
	}
}

// Begin records that agent's turn is starting, before its process runs, and
// returns what ends it, after the process and everything it started have
// ended: a Check, then the turn no longer counts. When no other turn is
// running, every guarded path is read again first, and a change since the
// last check, made while no turn ran, is kept and told to
// OnChangedBetweenTurns. A nil guard begins and ends nothing.
func (g *FileGuard) Begin(agent domain.AgentID) (end func() []string) {
	if g == nil {
		return func() []string { return nil }
	}
	g.mu.Lock()
	var changes []Change
	if len(g.running) == 0 {
		changes = g.takeChanges(agent)
	}
	g.running[agent]++
	g.ranSince[agent] = true
	g.mu.Unlock()
	if g.OnChangedBetweenTurns != nil {
		for _, c := range changes {
			g.OnChangedBetweenTurns(c)
		}
	}

	var once sync.Once
	return func() (restored []string) {
		once.Do(func() {
			// Checked while the turn still counts: a turn beginning between
			// the two must not read the files again before they are put back.
			restored = g.Check(agent)
			g.mu.Lock()
			if g.running[agent]--; g.running[agent] <= 0 {
				delete(g.running, agent)
			}
			// The next check names the agents still running, and any that
			// begins meanwhile.
			g.ranSince = map[domain.AgentID]bool{}
			for a := range g.running {
				g.ranSince[a] = true
			}
			g.mu.Unlock()
		})
		return restored
	}
}

// takeChanges takes what is at every guarded path now, and at the folders
// on the way to them, as the way it should be, and returns what changed
// since the guard last looked, ritam's version from before kept aside:
// starting is the agent whose turn is about to start. A link put in place
// of a folder becomes the user's own, as one there at the start is. A file
// that appeared in a watched folder is reported too, not taken in silence.
// The shared files are read again without a word. The caller holds g.mu,
// with no turn running.
func (g *FileGuard) takeChanges(starting domain.AgentID) []Change {
	var changes []Change
	for _, c := range slices.Sorted(maps.Keys(g.folders)) {
		was, now := g.folders[c], component(c)
		if folderChanged(was.pathState, now) {
			changes = append(changes, Change{Path: c, Folder: true, Was: was.describe(), Now: now.describe(),
				Starting: starting})
		}
		g.folders[c] = folderState{now, was.root}
	}
	for _, d := range g.dirs {
		files, _ := filesIn(d)
		for _, f := range files {
			if _, ok := g.known[f]; !ok && !g.wasSetAside(f) {
				g.known[f] = pathState{}
				g.base[f] = g.base[d]
				g.recordChain(f, filepath.Dir(f))
			}
		}
	}
	for _, p := range g.order() {
		if _, ok := g.shared[p]; ok {
			g.shared[p] = time.Now()
			g.known[p] = record(p)
			continue
		}
		was, now := g.known[p], record(p)
		if same(was, now) {
			continue
		}
		g.known[p] = now
		changes = append(changes, Change{Path: p, Was: was.describe(), Now: now.describe(),
			Previous: g.keep(p, was), Starting: starting})
	}
	return changes
}

// Guard guards more paths, as they are now: the protected files of a lane
// made after the guard was, under a root it has already.
func (g *FileGuard) Guard(paths ...string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range paths {
		if p != "" {
			g.guard(filepath.Clean(p))
		}
	}
}

// Forget stops guarding dir and everything under it: the files, the watched
// folders and the folders on the way to them. A lane is forgotten before it
// is deleted, so that no check writes its files back into a folder going
// away, nor reports it gone.
func (g *FileGuard) Forget(dir string) {
	if g == nil || dir == "" {
		return
	}
	dir = filepath.Clean(dir)
	g.mu.Lock()
	defer g.mu.Unlock()
	for p := range g.known {
		if inside(dir, p) {
			delete(g.known, p)
			delete(g.base, p)
			delete(g.shared, p)
		}
	}
	maps.DeleteFunc(g.folders, func(c string, _ folderState) bool { return inside(dir, c) })
	maps.DeleteFunc(g.setAside, func(a string, _ bool) bool { return inside(dir, a) })
	g.dirs = slices.DeleteFunc(g.dirs, func(d string) bool {
		if inside(dir, d) {
			delete(g.base, d)
			return true
		}
		return false
	})
}

// WatchDirs guards every file in dirs, and every file that appears in them
// later. A folder that does not exist yet is watched for when it does.
func (g *FileGuard) WatchDirs(dirs ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, d := range dirs {
		if d == "" {
			continue
		}
		d = filepath.Clean(d)
		g.dirs = append(g.dirs, d)
		g.recordChain(d, d)
		files, _ := filesIn(d)
		for _, f := range files {
			g.base[f] = g.base[d]
			g.guard(f)
		}
	}
}

// filesIn lists what is under dir that is not a folder, links included and
// never followed; nothing when dir does not exist, or is not a folder but a
// link to one, which the check of the folders above the guarded paths
// takes away. err says a folder in it could not be listed: a program can
// still be run from one by its name, so what is in it may be there unseen.
func filesIn(dir string) (files []string, err error) {
	if fi, lerr := os.Lstat(dir); lerr != nil || !fi.IsDir() {
		return nil, nil
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		switch {
		case werr != nil:
			if err == nil && !notThere(werr) {
				err = werr
			}
		case !d.IsDir():
			files = append(files, filepath.Clean(p))
		}
		return nil
	})
	return files, err
}

// Write runs ritam's own write of path, then remembers the result.
// A nil guard, or a path it does not guard, just writes. A write to a
// shared file is made under the lock every ritam takes for them, and
// recorded for the others' guards (see ShareWrites); when that lock cannot
// be taken, nothing is written.
func (g *FileGuard) Write(path string, write func() error) error {
	if g == nil {
		return write()
	}
	p := filepath.Clean(path)
	g.mu.Lock()
	_, shared := g.shared[p]
	g.mu.Unlock()
	do := func() error {
		g.mu.Lock()
		defer g.mu.Unlock()
		err := write()
		if _, ok := g.known[p]; ok {
			g.known[p] = record(p)
			g.recordMadeFolders(p)
			if shared {
				g.shared[p] = time.Now()
			}
		}
		return err
	}
	if shared && g.writes != nil {
		// The shared lock first, then the guard's, as in Check: a wait for
		// another ritam then never holds up this one's checks.
		return g.writes.Write(p, do)
	}
	return do()
}

// recordMadeFolders takes the folders on the way to p that a write of
// ritam's made as the way they should be. Only a folder where nothing was:
// ritam makes no links, so a link there now is not ritam's, and the user's
// own link gone is still to be reported.
func (g *FileGuard) recordMadeFolders(p string) {
	for _, c := range chain(g.rootFor(p), filepath.Dir(p)) {
		if was, ok := g.folders[c]; ok && was.kind == pathAbsent {
			if now := component(c); now.kind == pathFolder {
				g.folders[c] = folderState{now, was.root}
			}
		}
	}
}

// Check puts back every guarded file that changed since ritam last read or
// wrote it, after a turn of agent, tells OnRestore of each and whether it
// is back, and returns the paths found changed, put back or not. The
// folders that lead to the guarded files are checked first, before any
// file is read. The shared files are compared under the lock every ritam
// takes for them, and a change to one that recorded writes lead to is kept
// (see ShareWrites). When that lock cannot be taken, every change is put
// back, and OnWarning is told.
func (g *FileGuard) Check(agent domain.AgentID) []string {
	if g == nil {
		return nil
	}
	var reports []Restore
	check := func(explained explainer) {
		g.mu.Lock()
		defer g.mu.Unlock()
		reports = g.check(g.named(agent), explained)
	}
	if g.writes == nil {
		check(nil)
	} else if err := g.writes.Locked(func(explained explainer) { check(explained) }); err != nil {
		if g.OnWarning != nil {
			g.OnWarning("the record of other ritams' writes to the app home could not be read, "+
				"so every change to its shared files is put back", err)
		}
		check(nil)
	}

	// Told outside the locks: whoever is told may write a guarded file.
	paths := make([]string, len(reports))
	for i, r := range reports {
		paths[i] = r.Path
		if g.OnRestore != nil {
			g.OnRestore(r)
		}
	}
	return paths
}

// explainer reports whether writes that ritams recorded, made at or after
// since, took file from the version from to the version to
// (fsutil.SharedWrites.Locked); nil when there is no record to ask.
type explainer = func(file, from, to string, since time.Time) bool

// named are the agents a check after agent's turn names: every agent whose
// turn ran since the last check, agent among them, by name.
func (g *FileGuard) named(agent domain.AgentID) []domain.AgentID {
	names := slices.Sorted(maps.Keys(g.ranSince))
	if !g.ranSince[agent] {
		names = append(names, agent)
		slices.Sort(names)
	}
	return names
}

// check is Check's work under g.mu: it returns the reports, for agents.
func (g *FileGuard) check(agents []domain.AgentID, explained explainer) []Restore {
	roots := rootSet{}
	defer roots.close()
	reports, broken := g.checkFolders(agents, roots)
	for _, d := range g.dirs {
		if insideAny(broken, d) {
			continue
		}
		files, err := filesIn(d)
		if err != nil {
			// Its mode or its owner's rights taken away: git can still run a
			// hook in it by name. What can be listed is still put back.
			reports = append(reports, Restore{Path: d, Folder: true, Agents: agents,
				Err: fmt.Errorf("it could not be listed, so a file put in it may be there unseen: %w", err)})
		}
		for _, f := range files {
			if _, ok := g.known[f]; !ok && !g.wasSetAside(f) {
				g.known[f] = pathState{} // appeared during the turn: taken away below
				g.base[f] = g.base[d]
			}
		}
	}
	for _, path := range g.order() {
		if insideAny(broken, path) {
			// What leads to it is not as it was, and is reported: it is
			// neither read nor written until that is back.
			continue
		}
		want := g.known[path]
		got := inspect(path, want.readsThrough)
		if same(got, want) {
			continue
		}
		since, shared := g.shared[path]
		if shared && explained != nil && recorded(explained, path, want, got, since) {
			// Another ritam's write, or this one's, made since the guard
			// last looked: no agent's.
			g.known[path], g.shared[path] = got, time.Now()
			continue
		}
		var aside, found string
		s, err := roots.at(g.rootFor(path), path)
		if err == nil {
			put := func() error {
				var err error
				aside, found, err = restore(s, want, got)
				return err
			}
			if shared && explained != nil {
				// Recorded: another ritam's guard may have taken the agent's
				// version for a ritam's, and must take this one back too.
				err = g.writes.Write(path, put)
			} else {
				err = put()
			}
		}
		if shared && err == nil {
			g.shared[path] = time.Now()
		}
		// What was moved aside is kept where it is; otherwise a copy of the
		// agent's version, which inspect read before the restore.
		kept := aside
		if aside != "" {
			g.setAside[aside] = true
		} else {
			kept = g.keep(path, got)
		}
		// On an error the record stays as it was, so the next check tries
		// again and reports again.
		reports = append(reports, Restore{Path: path, Agents: agents, Kept: kept, Found: found, Err: err})
	}
	return reports
}

// recorded reports whether writes that ritams recorded since took path
// from want to got. Only a file or no file is ever recorded: no ritam
// writes a folder or a link there.
func recorded(explained explainer, path string, want, got pathState, since time.Time) bool {
	from, okFrom := version(want)
	to, okTo := version(got)
	return okFrom && okTo && explained(path, from, to, since)
}

// version names s in the record of ritams' writes (fsutil.Version): ""
// for no file; false for anything but a file or nothing.
func version(s pathState) (string, bool) {
	switch s.kind {
	case pathAbsent:
		return "", true
	case pathFile:
		return fsutil.Version(s.data), true
	}
	return "", false
}

// checkFolders undoes what changed in the folders that lead to the guarded
// paths, parents first, and returns the reports and the folders it could
// not put back. Nothing under those is read or written in this check, and
// they are reported again at the next.
func (g *FileGuard) checkFolders(agents []domain.AgentID, roots rootSet) (reports []Restore, broken []string) {
	for _, c := range slices.Sorted(maps.Keys(g.folders)) {
		if insideAny(broken, c) {
			continue
		}
		want, got := g.folders[c], component(c)
		if c == want.root && want.kind == pathFolder && got.kind == pathAbsent {
			// A root removed, files and all, is made again so that it can be
			// opened to put them back; they are reported, not the folder.
			if s, err := roots.at(want.root, c); err == nil {
				_ = s.root.MkdirAll(s.rel, cmp.Or(want.mode, 0o700))
			}
			continue
		}
		if !folderChanged(want.pathState, got) {
			continue
		}
		r := Restore{Path: c, Folder: true, Agents: agents}
		if got.kind != pathAbsent && got.kind != pathUnreadable {
			r.Found = got.describe()
		}
		s, err := roots.at(want.root, c)
		if err == nil {
			r.Kept, err = undoFolder(s, want.pathState, got)
		}
		if r.Err = err; err != nil {
			broken = append(broken, c)
		}
		reports = append(reports, r)
	}
	return reports, broken
}

// folderChanged is whether got, found at a folder on the way to guarded
// paths where want was, is to be undone: a link that was not there, the
// user's own link gone, or no folder where one was. A folder made where
// nothing was, or one removed, is not: the files under it are put back as
// they are.
func folderChanged(want, got pathState) bool {
	switch {
	case got.kind == pathLink:
		return want.kind != pathLink || got.target != want.target
	case want.kind == pathLink, got.kind == pathUnreadable && want.kind != pathUnreadable:
		return true
	}
	return want.kind == pathFolder && (got.kind == pathFile || got.kind == pathSpecial)
}

// undoFolder puts the folder at s back as want, where got was found, and
// returns where what it moved aside went. A link there is removed (only the
// link: what it points to stays), anything else is moved aside beside it,
// and the folder is made again. The user's own link is not made again: a
// junction cannot be made without mklink.
func undoFolder(s spot, want, got pathState) (aside string, err error) {
	switch got.kind {
	case pathUnreadable:
		return "", errors.New("it could not be looked at, so the files under it were not checked")
	case pathLink:
		if err := s.withWritableParent(s.remove); err != nil {
			return "", fmt.Errorf("removing %s: %w", got.describe(), err)
		}
	case pathAbsent:
	default:
		err = s.withWritableParent(func() error {
			var e error
			aside, e = s.setAside()
			return e
		})
		if err != nil {
			return "", fmt.Errorf("moving away %s: %w", got.describe(), err)
		}
	}
	switch want.kind {
	case pathFolder:
		err = s.withWritableParent(func() error { return s.root.MkdirAll(s.rel, cmp.Or(want.mode, 0o700)) })
		if err != nil {
			return aside, fmt.Errorf("making the folder again: %w", err)
		}
	case pathAbsent:
	default:
		return aside, fmt.Errorf("it was %s before, which is not made again", want.describe())
	}
	return aside, nil
}

// order lists the guarded paths by name, so a folder comes before the files
// that were in it, with the user's own links last: what a link points to may
// be a guarded file too, and once that is put back the link compares equal
// again.
func (g *FileGuard) order() []string {
	paths := make([]string, 0, len(g.known))
	for p := range g.known {
		paths = append(paths, p)
	}
	slices.SortFunc(paths, func(a, b string) int {
		if la, lb := g.known[a].kind == pathLink, g.known[b].kind == pathLink; la != lb {
			if la {
				return 1
			}
			return -1
		}
		return strings.Compare(a, b)
	})
	return paths
}

// wasSetAside reports whether f is, or is in, something the guard moved
// aside.
func (g *FileGuard) wasSetAside(f string) bool {
	for a := range g.setAside {
		if f == a || strings.HasPrefix(f, a+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// keep saves got, an agent's version of path, in keepDir, and returns where:
// "" when it is no file read, or there is nowhere to keep it. Each copy gets
// a name of its own, as two files of one name (.claude/settings.json and
// .vscode/settings.json) may change in the same check.
func (g *FileGuard) keep(path string, got pathState) string {
	if g.keepDir == "" || (got.kind != pathFile && (got.kind != pathLink || got.through != pathFile)) {
		return ""
	}
	if err := os.MkdirAll(g.keepDir, 0o700); err != nil {
		return ""
	}
	name := time.Now().Format("20060102-150405.000") + "-*-" + strings.TrimPrefix(filepath.Base(path), ".")
	f, err := os.CreateTemp(g.keepDir, name)
	if err != nil {
		return ""
	}
	_, err = f.Write(got.data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return ""
	}
	return f.Name()
}

// errNoRoot is why a guarded path under none of the guard's roots is not
// put back.
var errNoRoot = errors.New("it is not under a guarded root, so it is not written")

// rootSet holds the folders a check writes in, each opened once as an
// os.Root.
type rootSet map[string]*os.Root

// at is where path, under root, is written: in root, or, for root itself,
// in the folder above it.
func (rs rootSet) at(root, path string) (spot, error) {
	if root == "" {
		return spot{}, errNoRoot
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return spot{}, err
	}
	dir, top := root, false
	if rel == "." {
		dir, rel, top = filepath.Dir(root), filepath.Base(root), true
		if dir == root {
			return spot{}, errNoRoot
		}
	}
	r, ok := rs[dir]
	if !ok {
		if r, err = os.OpenRoot(dir); err != nil {
			return spot{}, err
		}
		rs[dir] = r
	}
	return spot{root: r, rel: rel, path: path, top: top}, nil
}

func (rs rootSet) close() {
	for _, r := range rs {
		_ = r.Close()
	}
}

// spot is a path the guard writes, and the os.Root it is written through.
type spot struct {
	root *os.Root
	rel  string // the path in root
	path string // the path whole, to read it and to name it
	// top is whether path is a root itself, opened in the folder above it,
	// which is not the guard's to change.
	top bool
}

// restore puts want back at s, where got was found, and reads it back: a
// nil error means want is there now. What is in the way is cleared first and
// never followed: a link is removed (only the link; what it points to
// stays), and a folder, a pipe or a file that could not be read is moved
// aside to <path>.bad-<time> rather than deleted, as its content was not
// kept. aside is where it went; found says what it was, when no file.
func restore(s spot, want, got pathState) (aside, found string, err error) {
	if got.kind == pathLink && got.target == want.target && want.kind == pathLink {
		// The user's own link is still there, but what it points to has
		// changed, and the guard does not write through links: the file a
		// link points to may be anywhere.
		return "", "", fmt.Errorf("it is a link to %s, whose file changed, and links are not written through", got.target)
	}
	switch {
	case got.kind == pathLink:
		found = got.describe()
		err = s.withWritableParent(s.remove)
	case got.kind == pathFile && (want.kind == pathAbsent || want.kind == pathFile):
		// Removed or overwritten below; Check keeps a copy of what inspect
		// read.
	case got.kind != pathAbsent:
		// A folder, a pipe or a file that could not be read; or a file where
		// what was there before cannot be put back, moved aside so that the
		// agent's version is not left in use all the same.
		if got.kind != pathFile {
			found = got.describe()
		}
		err = s.withWritableParent(func() error {
			var e error
			aside, e = s.setAside()
			return e
		})
	}
	if err != nil {
		return aside, found, fmt.Errorf("moving away %s: %w", got.describe(), err)
	}
	if got.kind == pathFile && got.mode&0o200 == 0 && (want.kind == pathAbsent || want.kind == pathFile) {
		// Read-only: Windows will neither replace nor remove it so. A
		// failure here shows as the write's or the removal's.
		_ = s.root.Chmod(s.rel, got.mode|0o200)
	}
	switch want.kind {
	case pathAbsent:
		err = s.withWritableParent(func() error {
			if err := s.remove(); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})
	case pathFile:
		err = s.withWritableParent(func() error { return s.writeFileAtomic(want.data, want.mode) })
	default:
		return aside, found, fmt.Errorf("it was %s before, which cannot be put back", want.describe())
	}
	if err != nil {
		return aside, found, err
	}
	if now := inspect(s.path, nil); !same(now, want) {
		return aside, found, fmt.Errorf("read back, it is %s, not the version put back", now.describe())
	}
	return aside, found, nil
}

// withWritableParent runs op, and when the folder refused it, once more with
// the owner's read, write and search bits added to the folder: an agent may
// take them away to keep its version in place, and os.Root reads a folder
// to pass it. The folder's mode is put back after. A folder that is a link
// is left alone, and so is the folder above a root, which is not the
// guard's.
func (s spot) withWritableParent(op func() error) error {
	err := op()
	if !errors.Is(err, fs.ErrPermission) || s.top {
		return err
	}
	dir := filepath.Dir(s.rel)
	fi, statErr := s.root.Lstat(dir)
	if statErr != nil || !fi.IsDir() || fi.Mode().Perm()&0o700 == 0o700 {
		return err
	}
	if s.root.Chmod(dir, fi.Mode().Perm()|0o700) != nil {
		return err
	}
	defer func() { _ = s.root.Chmod(dir, fi.Mode().Perm()) }()
	return op()
}

// setAside moves what is at s aside to <path>.bad-<time> beside it, and
// returns where it went. Like remove and the rename that puts a file back,
// it waits a moment for a process that has the file open (see
// fsutil.RetryInUse): the human's editor reading .git/config, or a virus
// scanner looking at a file the agent just made.
func (s spot) setAside() (string, error) {
	bad := fsutil.AsideName(s.rel)
	if err := fsutil.RetryInUse(func() error { return s.root.Rename(s.rel, bad) }); err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(s.path), filepath.Base(bad)), nil
}

// remove takes away what is at s: a link itself, never what it points to.
func (s spot) remove() error {
	return fsutil.RetryInUse(func() error { return s.root.Remove(s.rel) })
}

// inspect says what is at path. A link there is read through only when
// readThrough (nil for never) says so for its target.
func inspect(path string, readThrough func(target string) bool) pathState {
	fi, err := os.Lstat(path)
	if notThere(err) {
		return pathState{}
	}
	if err != nil {
		return pathState{kind: pathUnreadable}
	}
	if target, ok := linkTarget(path, fi); ok {
		e := pathState{kind: pathLink, target: target}
		if readThrough != nil && readThrough(target) {
			in := readFile(path)
			e.through, e.data, e.mode = in.kind, in.data, in.mode
		}
		return e
	}
	if fi.IsDir() {
		return pathState{kind: pathFolder}
	}
	if !fileLike(fi.Mode()) {
		return pathState{kind: pathSpecial}
	}
	return readFile(path)
}

// notThere is whether err says nothing is at the path: missing, or under a
// file, which can hold nothing (Windows reports that as missing already).
func notThere(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// readFile reads the file at path, through a link there. It is opened
// without waiting, as a pipe put there would wait for a writer and the check
// with it, and read only if it is a file once open.
func readFile(path string) pathState {
	f, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0)
	if notThere(err) {
		return pathState{}
	}
	if err != nil {
		return pathState{kind: pathUnreadable}
	}
	defer f.Close()
	fi, err := f.Stat()
	switch {
	case err != nil:
		return pathState{kind: pathUnreadable}
	case fi.IsDir():
		return pathState{kind: pathFolder}
	case !fileLike(fi.Mode()):
		return pathState{kind: pathSpecial}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return pathState{kind: pathUnreadable}
	}
	return pathState{kind: pathFile, data: data, mode: fi.Mode().Perm()}
}

// linkTarget reports where the link at path points: a symbolic link, or a
// junction on Windows, which Lstat reports as irregular, neither folder nor
// link. Another irregular file (a cloud file's placeholder) is no link: it
// has no target to read.
func linkTarget(path string, fi fs.FileInfo) (string, bool) {
	if fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
		return "", false
	}
	target, err := os.Readlink(path)
	if err != nil {
		return "", fi.Mode()&fs.ModeSymlink != 0
	}
	return target, true
}

// guardRename is os.Root's Rename; a test makes restores fail through it.
var guardRename = (*os.Root).Rename

// writeFileAtomic writes data to s with mode, through a temporary file and
// a rename, so a reader never sees half a file.
func (s spot) writeFileAtomic(data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(s.rel)
	if err := s.root.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("restoring %s: %w", s.path, err)
	}
	tmp, f, err := s.createTemp(dir)
	if err != nil {
		return fmt.Errorf("restoring %s: %w", s.path, err)
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = s.root.Chmod(tmp, mode)
	}
	if err == nil {
		err = fsutil.RetryInUse(func() error { return guardRename(s.root, tmp, s.rel) })
	}
	if err != nil {
		_ = s.root.Remove(tmp)
		return fmt.Errorf("restoring %s: %w", s.path, err)
	}
	return nil
}

// createTemp makes a new file in dir, in s's root, named after s's file the
// way os.CreateTemp names one, and returns its name in the root.
func (s spot) createTemp(dir string) (string, *os.File, error) {
	for range 100 {
		name := filepath.Join(dir, "."+filepath.Base(s.rel)+"-"+strconv.FormatUint(rand.Uint64(), 36)+".tmp")
		f, err := s.root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return name, f, err
	}
	return "", nil, errors.New("no free name for a temporary file")
}
