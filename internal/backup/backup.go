// Package backup keeps copies of each project's database in the app home.
//
// A project's database lives in the project, so deleting the project folder
// (or just its hidden folder) would lose its history. The Manager writes
// compressed snapshots to <app home>/backups/<project>/: when a task
// finishes, when the app exits, every so often while work is going on, and
// before the database is upgraded. A snapshot is skipped when nothing has
// changed since the last one, so an idle project costs nothing, and only the
// newest few routine ones, and of each kind of safety copy, are kept (see
// Prune).
//
// Snapshots are taken with SQLite's VACUUM INTO, never by copying the file:
// a copy of a live database misses whatever is still in its write-ahead log.
package backup

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"ritam/internal/logging"
	"ritam/internal/storage"
)

// suffix ends every snapshot's file name.
const suffix = ".db.gz"

// stamp is the time format that starts a snapshot's name. Names are written
// in UTC with a Z after the stamp, so the clocks going back cannot make an
// hour of names repeat; names without the Z, written before, are in local
// time.
const stamp = "20060102-150405.000"

// Manager takes and prunes one project's snapshots.
type Manager struct {
	db   *storage.SQLite
	dir  string
	keep int
	log  *logging.Logger

	mu   sync.Mutex
	last int64 // the database's change count at the last snapshot
}

// New makes a manager writing to dir and keeping the newest keep snapshots
// of each class (at least one; see Prune).
func New(db *storage.SQLite, dir string, keep int, log *logging.Logger) *Manager {
	if keep < 1 {
		keep = 1
	}
	if log == nil {
		log = logging.NewDiscard()
	}
	return &Manager{db: db, dir: dir, keep: keep, log: log}
}

// Dir is where the snapshots go.
func (m *Manager) Dir() string { return m.dir }

// Snapshot takes a snapshot unless nothing has changed since the last one.
// It returns the snapshot's path, or "" when it was skipped.
func (m *Manager) Snapshot(ctx context.Context, reason string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.db.Changes(ctx)
	if err != nil {
		return "", err
	}
	if n == m.last {
		return "", nil
	}
	path, err := Take(ctx, m.db, m.dir, reason)
	if err != nil {
		return "", err
	}
	m.last = n
	// The snapshot just taken is spared by name, not only by being newest:
	// a clock set back would sort it behind older ones.
	if err := Prune(m.dir, m.keep, path); err != nil {
		m.log.Warn("prune backups", "dir", m.dir, "error", err)
	}
	m.log.Info("backup taken", "reason", reason, "file", path)
	return path, nil
}

// Run takes a snapshot every interval until ctx ends. Unchanged databases
// are skipped, so this costs nothing while the project is idle. An interval
// of 0 (backups.interval: 0) takes no periodic snapshots; that is said in
// the log, so it is never a silent surprise.
func (m *Manager) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		m.log.Info("periodic backups are off", "interval", interval.String())
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := m.Snapshot(ctx, "periodic"); err != nil && ctx.Err() == nil {
				m.log.Warn("periodic backup", "error", err)
			}
		}
	}
}

// Take writes one compressed snapshot of db into dir, whatever has changed.
func Take(ctx context.Context, db *storage.SQLite, dir, reason string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("backup: %w", err)
	}
	name := time.Now().UTC().Format(stamp) + "Z-" + cleanReason(reason)
	raw := filepath.Join(dir, "."+name+".db.tmp")
	_ = os.Remove(raw)
	if err := db.Snapshot(ctx, raw); err != nil {
		return "", err
	}
	defer os.Remove(raw)
	out := filepath.Join(dir, name+suffix)
	if err := gzipFile(raw, out); err != nil {
		return "", fmt.Errorf("backup: %w", err)
	}
	return out, nil
}

// Snapshot describes one snapshot file.
type Snapshot struct {
	Path   string
	Taken  time.Time
	Reason string
	Size   int64
}

// List returns the snapshots in dir, newest first.
func List(dir string) ([]Snapshot, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Snapshot
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, suffix) {
			continue
		}
		taken, rest, ok := parseName(name)
		if !ok {
			continue
		}
		info, _ := e.Info()
		var size int64
		if info != nil {
			size = info.Size()
		}
		reason := strings.TrimSuffix(strings.TrimPrefix(rest, "-"), suffix)
		out = append(out, Snapshot{Path: filepath.Join(dir, name), Taken: taken, Reason: reason, Size: size})
	}
	// In time order: names in local time and in UTC do not sort together.
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Taken.Equal(out[j].Taken) {
			return out[i].Taken.After(out[j].Taken)
		}
		return out[i].Path > out[j].Path
	})
	return out, nil
}

// parseName reads the time a snapshot's name starts with, and what follows
// it: in UTC when a Z follows the stamp, else in local time, as names were
// written before.
func parseName(name string) (taken time.Time, rest string, ok bool) {
	if len(name) < len(stamp) {
		return time.Time{}, "", false
	}
	head, rest := name[:len(stamp)], name[len(stamp):]
	var err error
	if after, utc := strings.CutPrefix(rest, "Z"); utc {
		taken, err = time.Parse(stamp, head)
		rest = after
	} else {
		taken, err = time.ParseInLocation(stamp, head, time.Local)
	}
	return taken, rest, err == nil
}

// BeforeRestore is the reason of the copy a restore keeps of what it
// replaces.
const BeforeRestore = "before-restore"

// Latest is the newest of list (newest first) that is not a copy a restore
// kept: right after a restore that copy is the newest, and restoring it
// would undo the restore. false when there is none.
func Latest(list []Snapshot) (Snapshot, bool) {
	for _, s := range list {
		if s.Reason != BeforeRestore {
			return s, true
		}
	}
	return Snapshot{}, false
}

// class groups snapshots for pruning. Routine ones (on a timer, when a task
// finishes, at exit) replace each other; each kind of safety copy (manual,
// before a restore, before an upgrade) is counted apart, so routine
// snapshots never push one out. A reason not known here counts as its own
// class: unknown means keep.
func class(reason string) string {
	switch {
	case reason == "periodic", reason == "task-finished", reason == "exit":
		return "routine"
	case strings.HasPrefix(reason, "before-upgrade"):
		return "before-upgrade"
	}
	return reason
}

// Prune deletes the snapshots in dir that have keep newer ones of their
// class (see class), never the ones named in spare. The newest of each
// class is always kept, whatever keep says: a keep of 0 or less, from a bad
// setting, would otherwise delete every backup, the one just taken included.
func Prune(dir string, keep int, spare ...string) error {
	keep = max(keep, 1)
	list, err := List(dir)
	if err != nil {
		return err
	}
	newer := map[string]int{}
	var errs []error
	for _, s := range list {
		c := class(s.Reason)
		n := newer[c]
		newer[c]++
		if n < keep || slices.ContainsFunc(spare, func(p string) bool { return samePath(p, s.Path) }) {
			continue
		}
		if err := os.Remove(s.Path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// samePath reports whether a and b name the same file, however they are
// written.
func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// Restore replaces the database at dbPath with a snapshot. The database must
// not be open; the CLI's restore command keeps its lock meanwhile, so no
// other ritam opens the old file or a half-replaced one. What it replaces is
// not lost: the caller takes a snapshot of it first.
//
// Nothing is touched until the snapshot is known to be a database this
// build opens, and a failure part-way puts the current files back (see
// putDatabase).
func Restore(snapshot, dbPath string) error {
	tmp := dbPath + ".restoring"
	if err := gunzipFile(snapshot, tmp); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("restore: %w", err)
	}
	if err := putDatabase(tmp, dbPath, snapshot); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	return nil
}

// putDatabase puts the database at tmp in the place of the one at dbPath,
// once storage.CheckFile has passed it; from names where it came from. tmp
// is gone afterwards either way.
func putDatabase(tmp, dbPath, from string) error {
	if err := storage.CheckFile(tmp); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("%s is not a usable database: %w", from, err)
	}
	if err := swapIn(databaseFiles(dbPath), []move{{from: tmp, to: dbPath}}); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// databaseFiles are the files that make up the database at path, in the
// order they are moved aside. The -wal comes first because it is the file
// another process holds open, so a failure there changes nothing. The old
// -wal must never be left beside a restored database, or SQLite would
// replay it into it.
func databaseFiles(path string) []string {
	return []string{path + "-wal", path + "-shm", path}
}

// move is a new file and the place it goes.
type move struct{ from, to string }

// swapIn makes the moves all or none. First each file in aside that exists
// is renamed to <name>.<UTC time>Z.replaced, in order; then each move is
// made. On a failure the moves made are taken back and the files set aside
// put back, and the error says if that failed too. Once every move is made,
// the set-aside files are removed as far as they can be: renamed, they no
// longer count as what they were.
func swapIn(aside []string, moves []move) error {
	tag := "." + time.Now().UTC().Format(stamp) + "Z.replaced"
	var moved []string
	var placed []move
	undo := func(cause error) error {
		var errs []error
		for i := len(placed) - 1; i >= 0; i-- {
			if err := os.Rename(placed[i].to, placed[i].from); err != nil {
				errs = append(errs, err)
			}
		}
		for i := len(moved) - 1; i >= 0; i-- {
			if err := os.Rename(moved[i]+tag, moved[i]); err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("%w; putting the files back failed too, so the old ones end in %s (%w)", cause, tag, errors.Join(errs...))
		}
		return cause
	}
	for _, f := range aside {
		if err := os.Rename(f, f+tag); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return undo(err)
		}
		moved = append(moved, f)
	}
	for _, m := range moves {
		if err := os.Rename(m.from, m.to); err != nil {
			return undo(err)
		}
		placed = append(placed, m)
	}
	for _, f := range moved {
		_ = os.Remove(f + tag)
	}
	return nil
}

// Archive writes a zip at out holding a snapshot of db (as its base name)
// and copies of the given files that exist, for keeping a project's tasks
// before they are cleared.
func Archive(ctx context.Context, db *storage.SQLite, files []string, out string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return err
	}
	raw := out + ".db.tmp"
	_ = os.Remove(raw)
	if err := db.Snapshot(ctx, raw); err != nil {
		return err
	}
	defer os.Remove(raw)

	f, err := os.Create(out)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	add := func(src, name string) error {
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, in)
		return err
	}
	err = add(raw, filepath.Base(db.Path()))
	for _, src := range files {
		if err != nil {
			break
		}
		if _, statErr := os.Stat(src); statErr == nil {
			err = add(src, filepath.Base(src))
		}
	}
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(out)
	}
	return err
}

func cleanReason(r string) string {
	r = strings.Map(func(c rune) rune {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
			return c
		case c >= 'A' && c <= 'Z':
			return c + ('a' - 'A')
		}
		return '-'
	}, r)
	if r == "" {
		return "manual"
	}
	return r
}

func gzipFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(out)
	_, err = io.Copy(zw, in)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func gunzipFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer zr.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, zr)
	return closeFlushed(out, err)
}

// closeFlushed flushes a file just written to disk and closes it, keeping
// the first error. A restored file is renamed over the current one next,
// and a power cut must not leave a rename of data still in memory.
func closeFlushed(f *os.File, err error) error {
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// RestoreArchive puts an archive made by Archive back into a project: the
// database to dbPath and the other files into dbPath's folder. Like Restore,
// the database must not be open.
func RestoreArchive(archive, dbPath string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	defer zr.Close()
	dir := filepath.Dir(dbPath)
	for _, f := range zr.File {
		name := filepath.Base(f.Name) // never a path out of the folder
		dst := filepath.Join(dir, name)
		isDB := name == filepath.Base(dbPath)
		if isDB {
			dst = dbPath + ".restoring"
		}
		if err := extract(f, dst); err != nil {
			if isDB {
				_ = os.Remove(dst)
			}
			return fmt.Errorf("restore: %w", err)
		}
		if isDB {
			if err := putDatabase(dst, dbPath, archive+"'s "+name); err != nil {
				return fmt.Errorf("restore: %w", err)
			}
		}
	}
	return nil
}

func extract(f *zip.File, dst string) error {
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return closeFlushed(out, err)
}
