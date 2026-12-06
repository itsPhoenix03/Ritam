package core

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
// Some guarded files are shared (GuardShared): the app home's, which every
// ritam on the machine writes (the project list on each start, approvals,
// what was learned about models) and the user edits. Remembered once, they
// went stale as soon as another ritam wrote them, and the next turn here
// put the old version back, telling the human an agent had tampered with
// it. So their record is taken again whenever agent activity starts in this
// process (Begin, from no turn running to one): only a change made while a
// turn runs is an agent's. Not while another turn runs, which would accept
// that turn's agent's change as the way things are.
type FileGuard struct {
	mu    sync.Mutex
	known map[string]pathState
	// shared are the guarded files read again when agent activity starts;
	// turns counts the agent turns running.
	shared map[string]bool
	turns  int
	dirs   []string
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
}

// Restore reports one guarded path found changed after agent turns.
type Restore struct {
	Path string
	// Agents are those whose turns may have made the change: the agent
	// whose turn just ended.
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
	g := &FileGuard{known: map[string]pathState{}, shared: map[string]bool{}, setAside: map[string]bool{}, keepDir: keepDir}
	for _, p := range paths {
		if p != "" {
			g.known[filepath.Clean(p)] = record(p)
		}
	}
	return g
}

// GuardShared guards paths that others may change between this process's
// agent turns: other ritam instances and the user. Each is remembered as it
// is when agent activity starts (see Begin) rather than as it was here.
func (g *FileGuard) GuardShared(paths ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range paths {
		if p == "" {
			continue
		}
		p = filepath.Clean(p)
		g.shared[p] = true
		g.known[p] = record(p)
	}
}

// Begin records that agent's turn is starting, before its process runs, and
// returns what ends it, after the process and everything it started have
// ended: a Check, then the turn no longer counts. When no other turn is
// running, the shared files are read again first, so what others wrote
// since stays. A nil guard begins and ends nothing.
func (g *FileGuard) Begin(agent domain.AgentID) (end func() []string) {
	if g == nil {
		return func() []string { return nil }
	}
	g.mu.Lock()
	if g.turns == 0 {
		for p := range g.shared {
			g.known[p] = record(p)
		}
	}
	g.turns++
	g.mu.Unlock()

	var once sync.Once
	return func() (restored []string) {
		once.Do(func() {
			// Checked while the turn still counts: a turn beginning between
			// the two must not read the files again before they are put back.
			restored = g.Check(agent)
			g.mu.Lock()
			g.turns--
			g.mu.Unlock()
		})
		return restored
	}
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
		for _, f := range filesIn(d) {
			g.known[f] = record(f)
		}
	}
}

// filesIn lists the files under dir, nothing when it does not exist.
func filesIn(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, filepath.Clean(p))
		}
		return nil
	})
	return out
}

// Write runs ritam's own write of path, then remembers the result.
// A nil guard, or a path it does not guard, just writes.
func (g *FileGuard) Write(path string, write func() error) error {
	if g == nil {
		return write()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	err := write()
	if _, ok := g.known[filepath.Clean(path)]; ok {
		g.known[filepath.Clean(path)] = record(path)
	}
	return err
}

// Check puts back every guarded file that changed since ritam last read or
// wrote it, after a turn of agent, tells OnRestore of each and whether it
// is back, and returns the paths found changed, put back or not.
func (g *FileGuard) Check(agent domain.AgentID) []string {
	if g == nil {
		return nil
	}
	var reports []Restore
	g.mu.Lock()
	for _, d := range g.dirs {
		for _, f := range filesIn(d) {
			if _, ok := g.known[f]; !ok && !g.wasSetAside(f) {
				g.known[f] = pathState{} // appeared during the turn: taken away below
			}
		}
	}
	for _, path := range g.order() {
		want := g.known[path]
		got := inspect(path, want.readsThrough)
		if same(got, want) {
			continue
		}
		aside, found, err := restore(path, want, got)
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
		reports = append(reports, Restore{Path: path, Agents: []domain.AgentID{agent}, Kept: kept, Found: found, Err: err})
	}
	g.mu.Unlock()

	// Told outside the lock: whoever is told may write a guarded file.
	paths := make([]string, len(reports))
	for i, r := range reports {
		paths[i] = r.Path
		if g.OnRestore != nil {
			g.OnRestore(r)
		}
	}
	return paths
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

// restore puts want back at path, where got was found, and reads it back: a
// nil error means want is there now. What is in the way is cleared first and
// never followed: a link is removed (only the link; what it points to
// stays), and a folder, a pipe or a file that could not be read is moved
// aside to <path>.bad-<time> rather than deleted, as its content was not
// kept. aside is where it went; found says what it was, when no file.
func restore(path string, want, got pathState) (aside, found string, err error) {
	if got.kind == pathLink && got.target == want.target && want.kind == pathLink {
		// The user's own link is still there, but what it points to has
		// changed, and the guard does not write through links: the file a
		// link points to may be anywhere.
		return "", "", fmt.Errorf("it is a link to %s, whose file changed, and links are not written through", got.target)
	}
	switch {
	case got.kind == pathLink:
		found = got.describe()
		err = withWritableParent(path, func() error { return os.Remove(path) })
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
		err = withWritableParent(path, func() error {
			var e error
			aside, e = fsutil.SetAside(path)
			return e
		})
	}
	if err != nil {
		return aside, found, fmt.Errorf("moving away %s: %w", got.describe(), err)
	}
	if got.kind == pathFile && got.mode&0o200 == 0 && (want.kind == pathAbsent || want.kind == pathFile) {
		// Read-only: Windows will neither replace nor remove it so. A
		// failure here shows as the write's or the removal's.
		_ = os.Chmod(path, got.mode|0o200)
	}
	switch want.kind {
	case pathAbsent:
		err = withWritableParent(path, func() error {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})
	case pathFile:
		err = withWritableParent(path, func() error { return writeFileAtomic(path, want.data, want.mode) })
	default:
		return aside, found, fmt.Errorf("it was %s before, which cannot be put back", want.describe())
	}
	if err != nil {
		return aside, found, err
	}
	if now := inspect(path, nil); !same(now, want) {
		return aside, found, fmt.Errorf("read back, it is %s, not the version put back", now.describe())
	}
	return aside, found, nil
}

// withWritableParent runs op, and when the folder refused it, once more with
// the owner's write and search bits added to the folder: an agent may take
// them away to keep its version in place. The folder's mode is put back
// after, and a folder that is a link is left alone.
func withWritableParent(path string, op func() error) error {
	err := op()
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	dir := filepath.Dir(path)
	fi, statErr := os.Lstat(dir)
	if statErr != nil || !fi.IsDir() || fi.Mode().Perm()&0o300 == 0o300 {
		return err
	}
	if os.Chmod(dir, fi.Mode().Perm()|0o300) != nil {
		return err
	}
	defer func() { _ = os.Chmod(dir, fi.Mode().Perm()) }()
	return op()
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

// guardRename is os.Rename; a test makes restores fail through it.
var guardRename = os.Rename

// writeFileAtomic writes data to path with mode, through a temporary file
// and a rename, so a reader never sees half a file.
func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err == nil {
		err = guardRename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("restoring %s: %w", path, err)
	}
	return nil
}
