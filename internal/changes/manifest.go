package changes

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"ritam/internal/brand"
	"ritam/internal/domain"
	"ritam/internal/fsutil"
	"ritam/internal/review/facts"
)

// Entry is one file, link or other entry that is not a folder, in a
// snapshot. A link (a symbolic link, or a junction on Windows) has mode
// fs.ModeSymlink and the hash of where it points; it is never followed. A
// pipe, socket or device is never opened and has no hash.
type Entry struct {
	Path    string      `json:"p"` // slash-separated relative path
	Size    int64       `json:"s"`
	ModTime int64       `json:"m"` // UnixNano
	Mode    fs.FileMode `json:"o"`
	Hash    string      `json:"h"`
	// Ignored is a file .gitignore ignores: its hash is taken, its content
	// is not kept.
	Ignored bool `json:"i,omitempty"`
}

// Manifest is a snapshot of a folder tree: every entry under Root that was
// not left out, by its path. encoding/json writes the entries in path
// order, so equal snapshots serialise to equal bytes.
type Manifest struct {
	Root    string           `json:"root"`
	TakenAt time.Time        `json:"at"`
	Entries map[string]Entry `json:"entries"`
	// rules are the .gitignore files' rules the snapshot was taken with,
	// by folder, for a later snapshot to reuse (ScanOptions.RulesOf).
	rules ignoreRules
}

// ScanOptions say what a snapshot leaves out and keeps.
type ScanOptions struct {
	// Exclude are globs, in the review rules' syntax (facts.MatchGlob),
	// matched against the slash-separated path relative to the root. A
	// folder that matches is not looked into; "dir/**" matches dir itself.
	Exclude []string
	// ExcludeDirs are folder names skipped wherever they are. nil means
	// DefaultExcludeDirs; an empty list skips none.
	ExcludeDirs []string
	// RespectGitignore applies the .gitignore files met on the way (see
	// ignore.go): an ignored folder is not looked into, an ignored file is
	// recorded with Ignored set, by hash only.
	RespectGitignore bool
	// MaxFileBytes is the largest file whose content goes to Blobs; a
	// larger one is hashed only. Zero or less means DefaultMaxFileBytes.
	MaxFileBytes int64
	// Blobs keeps the contents of the files read; nil keeps none.
	Blobs *BlobStore
	// Prev is an earlier snapshot of the same root: a file whose size and
	// modification time are unchanged since keeps its hash, unread, as long
	// as its content is in Blobs when Blobs is set and its time is at least
	// racyWindow before Prev was taken.
	Prev *Manifest
	// RulesOf, when set, is an earlier snapshot whose .gitignore rules
	// apply instead of the files' as they are now: a turn's own edits to
	// .gitignore then cannot hide what the turn changed from its end
	// snapshot.
	RulesOf *Manifest
	// OnFolder, when set, is told of every folder below the root that the
	// snapshot looks into, with its mode, from the walk's one goroutine. A
	// snapshot records files only; a lane made from one needs its empty
	// folders too.
	OnFolder func(rel string, mode fs.FileMode)
}

// DefaultExcludeDirs are the folders a snapshot skips by default: ritam's
// own, version control's, and dependency, cache and editor folders that
// tools rewrite wholesale.
var DefaultExcludeDirs = []string{brand.HiddenDir(), ".git", "node_modules", "__pycache__", ".venv", ".gradle", ".idea", ".vs"}

// DefaultMaxFileBytes is the largest file whose content is kept when
// nothing says otherwise: 4 MiB.
const DefaultMaxFileBytes int64 = 4 << 20

// BuildExcludes are the Exclude globs that leave each agent's own build
// folder, build/<agent>, out of a snapshot: what an agent builds there is
// output, not a change to the workspace. A name an agent could not have is
// skipped, since a glob character in it would leave out more than its
// folder.
func BuildExcludes(agents []domain.AgentID) []string {
	var out []string
	for _, a := range agents {
		if domain.CheckAgentName(string(a)) == nil {
			out = append(out, "build/"+string(a)+"/**")
		}
	}
	return out
}

// scanWorkers is how many files a snapshot reads at once. Reading is mostly
// waiting: on the disk, and on Windows for the virus scanner, which looks
// at every file opened.
const scanWorkers = 8

// onHash, when set by a test, is told of every file whose content a
// snapshot reads.
var onHash func(rel string)

// Scan takes a snapshot of the tree at root. It never follows a link: a
// link is recorded as one, and every file is opened through an os.Root on
// the root, so a link put in place of a file or folder while the snapshot
// runs cannot lead it outside the tree. Anything that cannot be read is an
// error rather than a gap in the snapshot, except an entry removed while
// the snapshot runs, which is left out as absent.
func Scan(ctx context.Context, root string, o ScanOptions) (*Manifest, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("changes: snapshot %s: %w", root, err)
	}
	r, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("changes: snapshot %s: %w", abs, err)
	}
	defer r.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &scanner{
		ctx:     ctx,
		cancel:  cancel,
		root:    r,
		opts:    o,
		env:     facts.Env{OS: globOS()},
		dirs:    o.ExcludeDirs,
		max:     o.MaxFileBytes,
		ignores: ignoreRules{},
		jobs:    make(chan Entry),
		m:       &Manifest{Root: abs, TakenAt: time.Now(), Entries: map[string]Entry{}},
	}
	if s.dirs == nil {
		s.dirs = DefaultExcludeDirs
	}
	if s.max <= 0 {
		s.max = DefaultMaxFileBytes
	}
	if o.Prev != nil && o.Prev.Root == abs {
		s.prev = o.Prev.Entries
		s.trusted = trustedBefore(o.Prev.TakenAt)
	}
	// Every file handed to a reader is read, even after the context ends:
	// skipping one would leave the snapshot short with no error to say so.
	// The walk stops handing them out instead, so at most one per reader is
	// read in vain.
	var wg sync.WaitGroup
	for range scanWorkers {
		wg.Go(func() {
			for e := range s.jobs {
				s.read(e)
			}
		})
	}
	walkErr := fs.WalkDir(r.FS(), ".", s.visit)
	close(s.jobs)
	wg.Wait()
	switch {
	case s.err != nil:
		return nil, fmt.Errorf("changes: snapshot %s: %w", abs, s.err)
	case walkErr != nil:
		return nil, fmt.Errorf("changes: snapshot %s: %w", abs, walkErr)
	}
	s.m.rules = s.ignores
	return s.m, nil
}

// Seen reports whether a snapshot taken with o, whose .gitignore rules were
// those of m, would look at the entry at rel: no folder on the way to it is
// left out, and it is not left out itself. An ignored file is seen (it is
// recorded, by hash). It tells an entry that went from a snapshot because it
// is left out now from one that was removed.
func (o ScanOptions) Seen(m *Manifest, rel string) bool { return o.seer(m)(rel) }

// seer is Seen for many paths against the same snapshot.
func (o ScanOptions) seer(m *Manifest) func(rel string) bool {
	s := &scanner{opts: o, env: facts.Env{OS: globOS()}, dirs: o.ExcludeDirs}
	if s.dirs == nil {
		s.dirs = DefaultExcludeDirs
	}
	if m != nil {
		s.ignores = m.rules
	}
	return func(rel string) bool {
		names := strings.Split(rel, "/")
		for i := 1; i < len(names); i++ {
			if s.skipDir(strings.Join(names[:i], "/"), names[i-1]) {
				return false
			}
		}
		return !s.excluded(rel)
	}
}

// globOS is the OS name the review rules' globs are matched for, which
// decides whether case counts.
func globOS() string {
	switch runtime.GOOS {
	case "windows":
		return "windows"
	case "darwin", "ios":
		return "macos"
	}
	return "linux"
}

type scanner struct {
	ctx     context.Context
	cancel  context.CancelFunc
	root    *os.Root
	opts    ScanOptions
	env     facts.Env
	dirs    []string
	max     int64
	prev    map[string]Entry
	trusted int64 // UnixNano: a file's time must be before it to be trusted
	ignores ignoreRules
	jobs    chan Entry

	mu  sync.Mutex // guards m.Entries and err, which the readers write too
	m   *Manifest
	err error
}

// visit decides what each entry of the walk is. Files whose content must
// be read go to the readers; everything else is recorded here.
func (s *scanner) visit(rel string, d fs.DirEntry, err error) error {
	if err != nil {
		// An entry listed a moment ago and gone now was removed while the
		// snapshot ran, and is absent from it.
		if rel != "." && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if d.IsDir() {
		if rel != "." && s.skipDir(rel, d.Name()) {
			return fs.SkipDir
		}
		if rel != "." && s.opts.OnFolder != nil {
			if info, err := d.Info(); err == nil {
				s.opts.OnFolder(rel, info.Mode())
			}
		}
		s.loadIgnore(rel)
		return nil
	}
	if s.excluded(rel) {
		return nil
	}
	info, err := d.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	e := Entry{Path: rel, Size: info.Size(), ModTime: info.ModTime().UnixNano(), Mode: info.Mode()}
	// The rules that decide what is ignored are never themselves ignored:
	// a change to them changes what later snapshots see. Case is not
	// compared, as Windows opens .GITIGNORE for .gitignore.
	e.Ignored = !strings.EqualFold(d.Name(), ignoreFile) && s.ignored(rel, false)
	switch {
	case e.Mode&(fs.ModeSymlink|fs.ModeIrregular) != 0 && s.link(&e):
		s.add(e)
		return nil
	case !fileLike(e.Mode):
		s.add(e) // a pipe, socket or device: recorded, never opened
		return nil
	}
	if p, ok := s.prev[rel]; ok && p.Hash != "" && p.Size == e.Size && p.ModTime == e.ModTime &&
		p.ModTime < s.trusted && p.Mode.Type() == e.Mode.Type() && (!s.stores(e) || s.opts.Blobs.Has(p.Hash)) {
		e.Hash = p.Hash
		s.add(e)
		return nil
	}
	select {
	case s.jobs <- e:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// racyWindow is how long before a snapshot a file's modification time must
// be for its size and time to prove it unchanged since. A file system's
// clock ticks coarsely (NTFS's write times move about every 16 ms, FAT's
// every 2 s, and a network share keeps its own clock), so a file written
// again at the same size within one tick keeps both, and trusting them
// would miss the change. A file that close to the earlier snapshot is read
// again, as git treats an entry that is racily clean. A file whose time is
// later than the snapshot, as a clock running ahead leaves it, is read
// every time.
const racyWindow = 2 * time.Second

// trustedBefore is the time a file's modification time must be before for
// its hash in a snapshot taken at taken to be reused. A snapshot with no
// time trusts nothing.
func trustedBefore(taken time.Time) int64 {
	if taken.IsZero() {
		return math.MinInt64
	}
	return taken.Add(-racyWindow).UnixNano()
}

// skipDir reports whether the folder at rel is left out whole.
func (s *scanner) skipDir(rel, name string) bool {
	return slices.Contains(s.dirs, name) || s.excluded(rel) || s.ignored(rel, true)
}

func (s *scanner) excluded(rel string) bool {
	for _, p := range s.opts.Exclude {
		if s.env.MatchGlob(p, rel) {
			return true
		}
	}
	return false
}

func (s *scanner) ignored(rel string, dir bool) bool {
	return s.opts.RespectGitignore && s.ignores.ignored(rel, dir)
}

// stores reports whether the content of the file e is kept.
func (s *scanner) stores(e Entry) bool {
	return s.opts.Blobs != nil && !e.Ignored && e.Size <= s.max
}

// link fills e in as a link, a symbolic link or a junction: the hash of
// where it points, never anything read through it. It reports false for an
// irregular file that is no link (a cloud file's placeholder on Windows),
// which reads as a file.
func (s *scanner) link(e *Entry) bool {
	target, err := s.root.Readlink(e.Path)
	if err != nil {
		if e.Mode&fs.ModeSymlink == 0 {
			return false
		}
		target = "" // a link whose target cannot be read: recorded with no hash
	}
	e.Mode = fs.ModeSymlink | e.Mode.Perm()
	if target != "" {
		e.Hash = HashOf([]byte(target))
	}
	return true
}

// loadIgnore reads the .gitignore file of the folder at rel, if any.
func (s *scanner) loadIgnore(rel string) {
	if !s.opts.RespectGitignore {
		return
	}
	if s.opts.RulesOf != nil {
		if rules := s.opts.RulesOf.rules[rel]; len(rules) > 0 {
			s.ignores[rel] = rules
		}
		return
	}
	name := ignoreFile
	if rel != "." {
		name = rel + "/" + ignoreFile
	}
	if data, ok := s.readSmall(name, maxIgnoreBytes); ok {
		if rules := parseIgnore(data); len(rules) > 0 {
			s.ignores[rel] = rules
		}
	}
}

// readSmall reads the file at name whole when it is a file no larger than
// limit.
func (s *scanner) readSmall(name string, limit int64) ([]byte, bool) {
	f, err := s.root.OpenFile(name, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fileLike(fi.Mode()) {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, false
	}
	return data, true
}

// read hashes the file e, keeping its content when it is to be kept, and
// records it. On Windows a file another program holds open without
// sharing it is waited for a moment (fsutil.RetryInUse); past that the
// snapshot fails.
func (s *scanner) read(e Entry) {
	var f *os.File
	err := fsutil.RetryInUse(func() (err error) {
		f, err = s.root.OpenFile(e.Path, os.O_RDONLY|openNoWait, 0)
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return // removed while the snapshot ran
	}
	if err != nil {
		s.fail(err)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		s.fail(err)
		return
	}
	if !fileLike(fi.Mode()) {
		// Something else took the file's place while the snapshot ran:
		// recorded as what it is now, never read.
		e.Mode, e.Size = fi.Mode(), fi.Size()
		s.add(e)
		return
	}
	if onHash != nil {
		onHash(e.Path)
	}
	if s.stores(e) {
		e.Hash, _, err = s.opts.Blobs.Put(f)
	} else {
		e.Hash, err = hashReader(f)
	}
	if err != nil {
		s.fail(fmt.Errorf("%s: %w", e.Path, err))
		return
	}
	s.add(e)
}

func hashReader(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hashName(h), nil
}

func (s *scanner) add(e Entry) {
	s.mu.Lock()
	s.m.Entries[e.Path] = e
	s.mu.Unlock()
}

// fail records the first error a reader met and stops the snapshot.
func (s *scanner) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
	s.cancel()
}

// Compare lists what changed from before to after, sorted by path. An
// entry in after only is added, in before only deleted, and in both but
// with another hash or mode modified; a change of mode alone is a
// modification with equal hashes. An added and a deleted file with the same
// non-empty content and of the same kind are paired as a rename. Either
// manifest may be nil, as an empty one.
func Compare(before, after *Manifest) []domain.FileChange {
	var was, is map[string]Entry
	if before != nil {
		was = before.Entries
	}
	if after != nil {
		is = after.Entries
	}
	var out, added, deleted []domain.FileChange
	for p, n := range is {
		o, ok := was[p]
		switch {
		case !ok:
			added = append(added, domain.FileChange{Path: p, Op: domain.FileAdded, NewHash: n.Hash, NewSize: n.Size,
				NewMode: uint32(n.Mode), Ignored: n.Ignored})
		case o.Hash != n.Hash || o.Mode != n.Mode:
			out = append(out, domain.FileChange{Path: p, Op: domain.FileModified, OldHash: o.Hash, NewHash: n.Hash,
				OldSize: o.Size, NewSize: n.Size, OldMode: uint32(o.Mode), NewMode: uint32(n.Mode),
				Ignored: o.Ignored || n.Ignored})
		}
	}
	for p, o := range was {
		if _, ok := is[p]; !ok {
			deleted = append(deleted, domain.FileChange{Path: p, Op: domain.FileDeleted, OldHash: o.Hash, OldSize: o.Size,
				OldMode: uint32(o.Mode), Ignored: o.Ignored})
		}
	}
	out = append(out, pairRenames(added, deleted)...)
	slices.SortFunc(out, func(a, b domain.FileChange) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// emptyContent is the hash of no bytes. Empty files are not paired as
// renames: one is as good as another, so the pairing would be a guess.
var emptyContent = HashOf(nil)

// pairRenames pairs added and deleted files of the same content and kind
// as renames, each added file in path order with the first deleted one in
// path order that is left, so the pairing does not depend on map order.
func pairRenames(added, deleted []domain.FileChange) []domain.FileChange {
	byPath := func(a, b domain.FileChange) int { return strings.Compare(a.Path, b.Path) }
	slices.SortFunc(added, byPath)
	slices.SortFunc(deleted, byPath)
	type kind struct {
		hash string
		typ  fs.FileMode
	}
	pool := map[kind][]int{}
	for i, d := range deleted {
		if d.OldHash != "" && d.OldHash != emptyContent {
			k := kind{d.OldHash, fs.FileMode(d.OldMode).Type()}
			pool[k] = append(pool[k], i)
		}
	}
	paired := make([]bool, len(deleted))
	out := make([]domain.FileChange, 0, len(added)+len(deleted))
	for _, a := range added {
		k := kind{a.NewHash, fs.FileMode(a.NewMode).Type()}
		if q := pool[k]; a.NewHash != "" && a.NewHash != emptyContent && len(q) > 0 {
			d := deleted[q[0]]
			pool[k], paired[q[0]] = q[1:], true
			out = append(out, domain.FileChange{Path: a.Path, OldPath: d.Path, Op: domain.FileRenamed,
				OldHash: d.OldHash, NewHash: a.NewHash, OldSize: d.OldSize, NewSize: a.NewSize,
				OldMode: d.OldMode, NewMode: a.NewMode, Ignored: d.Ignored || a.Ignored})
			continue
		}
		out = append(out, a)
	}
	for i, d := range deleted {
		if !paired[i] {
			out = append(out, d)
		}
	}
	return out
}
