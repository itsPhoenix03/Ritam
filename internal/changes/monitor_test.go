package changes

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// monitorEnv is a workspace with a monitor on it, its change sets in an
// in-memory store, and the external change sets it reported.
type monitorEnv struct {
	root  string
	state string
	store *ports.Storage
	blobs *BlobStore
	mon   *Monitor

	mu       sync.Mutex
	captured []*domain.ChangeSet
}

func newMonitorEnv(t *testing.T, tweak func(*MonitorOptions)) *monitorEnv {
	t.Helper()
	root := t.TempDir()
	e := &monitorEnv{root: root, state: filepath.Join(root, ".ritam", "changes"), store: storage.NewInMemory()}
	var err error
	if e.blobs, err = OpenBlobStore(filepath.Join(root, ".ritam", "blobs")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.blobs.Close() })
	e.mon = e.monitor(t, tweak)
	return e
}

// monitor builds a monitor on the environment, as a restart would.
func (e *monitorEnv) monitor(t *testing.T, tweak func(*MonitorOptions)) *Monitor {
	t.Helper()
	o := MonitorOptions{Root: e.root, Enabled: true, SerializeWriters: true,
		Scan:  ScanOptions{RespectGitignore: true},
		Blobs: e.blobs, Store: e.store, StateDir: e.state,
		OnCaptured: func(cs *domain.ChangeSet) {
			e.mu.Lock()
			e.captured = append(e.captured, cs)
			e.mu.Unlock()
		}}
	if tweak != nil {
		tweak(&o)
	}
	m := NewMonitor(o)
	if err := m.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m
}

func (e *monitorEnv) externals() []*domain.ChangeSet {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.captured)
}

func writing(task domain.TaskID, agent domain.AgentID, turn domain.TurnID) ports.TurnScope {
	return ports.TurnScope{Task: task, Agent: agent, TurnID: turn, Writes: true}
}

func begin(t *testing.T, m *Monitor, scope ports.TurnScope) ports.ChangeTurn {
	t.Helper()
	ct, err := m.BeginTurn(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

func end(t *testing.T, ct ports.ChangeTurn) *domain.ChangeSet {
	t.Helper()
	cs, err := ct.End(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func filePaths(cs *domain.ChangeSet) []string {
	if cs == nil {
		return nil
	}
	var out []string
	for _, f := range cs.Files {
		out = append(out, string(f.Op)+" "+f.Path)
	}
	return out
}

func removeFile(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
}

// TestMonitorCapturesWriteTurn: what a writing turn adds, changes and
// removes is stored as one change set, named after its task, agent and
// turn, with each file's hashes, line counts and the set's hash.
func TestMonitorCapturesWriteTurn(t *testing.T) {
	e := newMonitorEnv(t, nil)
	writeTree(t, e.root, map[string]string{"keep.txt": "same\n", "edit.go": "a\nb\nc\n", "gone.txt": "bye\n"})
	ct := begin(t, e.mon, writing("TASK-001", "codex", "TURN-1"))
	writeTree(t, e.root, map[string]string{"edit.go": "a\nB\nc\nd\n", "new/one.txt": "1\n2\n"})
	removeFile(t, e.root, "gone.txt")
	cs := end(t, ct)

	if got := filePaths(cs); !slices.Equal(got, []string{"modify edit.go", "delete gone.txt", "add new/one.txt"}) {
		t.Fatalf("files %v", got)
	}
	if cs.ID != "CS-001" || cs.TaskID != "TASK-001" || cs.AgentID != "codex" || cs.TurnID != "TURN-1" ||
		cs.State != domain.ChangeCaptured || cs.Root != e.root || cs.Hash != domain.ChangeSetHash(cs.Files) {
		t.Fatalf("change set %+v", cs)
	}
	f := cs.Files
	if f[0].Added != 2 || f[0].Removed != 1 || f[1].Removed != 1 || f[2].Added != 2 || f[0].Binary || f[0].TooLarge {
		t.Fatalf("line counts %+v", f)
	}
	if f[0].OldHash != HashOf([]byte("a\nb\nc\n")) || f[0].NewHash != HashOf([]byte("a\nB\nc\nd\n")) {
		t.Fatalf("hashes %+v", f[0])
	}
	stored, err := e.store.ChangeSets.Get(context.Background(), "CS-001")
	if err != nil || stored.Hash != cs.Hash || len(stored.Files) != 3 {
		t.Fatalf("the change set is stored: %v %+v", err, stored)
	}
	if len(e.externals()) != 0 {
		t.Fatal("a turn's own change set is returned by End, not reported as external")
	}
	if again, err := ct.End(context.Background()); again != cs || err != nil {
		t.Fatal("a second End returns the first result")
	}

	// A turn that changes nothing stores nothing.
	ct = begin(t, e.mon, writing("TASK-001", "codex", "TURN-2"))
	if cs := end(t, ct); cs != nil {
		t.Fatalf("a turn that changed nothing: %+v", cs)
	}
	if list, _ := e.store.ChangeSets.ListByTask(context.Background(), "TASK-001"); len(list) != 1 {
		t.Fatalf("one change set, got %d", len(list))
	}
}

// TestMonitorReadOnlyTurnNoop: a turn that cannot write, or any turn with
// capture off, records nothing, takes no snapshot and holds no lock.
func TestMonitorReadOnlyTurnNoop(t *testing.T) {
	for _, c := range []struct {
		name    string
		enabled bool
		writes  bool
	}{{"read-only", true, false}, {"capture off", false, true}} {
		t.Run(c.name, func(t *testing.T) {
			e := newMonitorEnv(t, func(o *MonitorOptions) { o.Enabled = c.enabled })
			writeTree(t, e.root, map[string]string{"a.txt": "a"})
			scope := writing("TASK-001", "opus", "TURN-1")
			scope.Writes = c.writes
			ct := begin(t, e.mon, scope)
			// A writing turn alongside is not held up by it.
			done := make(chan struct{})
			go func() {
				if c.enabled {
					w := begin(t, e.mon, writing("TASK-001", "codex", "TURN-2"))
					_, _ = w.End(context.Background())
				}
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("a read-only turn held the writer lock")
			}
			writeTree(t, e.root, map[string]string{"a.txt": "changed", "b.txt": "new"})
			if cs := end(t, ct); cs != nil {
				t.Fatalf("a read-only turn recorded %+v", cs)
			}
			if list, _ := e.store.ChangeSets.ListByTask(context.Background(), "TASK-001"); len(list) != 0 {
				t.Fatalf("nothing is stored: %+v", list)
			}
			if !c.enabled {
				if _, err := os.Stat(e.state); err == nil {
					t.Fatal("capture off takes no snapshot")
				}
			}
		})
	}
}

// TestMonitorSerializesWriters: a second writing turn waits until the first
// has ended; one whose context ends while it waits gives up with the
// context's error and leaves the lock as it was.
func TestMonitorSerializesWriters(t *testing.T) {
	e := newMonitorEnv(t, nil)
	writeTree(t, e.root, map[string]string{"a.txt": "a"})
	first := begin(t, e.mon, writing("TASK-001", "codex", "TURN-1"))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := e.mon.BeginTurn(ctx, writing("TASK-002", "opus", "TURN-9")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a writer that gave up waiting: %v", err)
	}

	began := make(chan ports.ChangeTurn)
	go func() {
		ct, err := e.mon.BeginTurn(context.Background(), writing("TASK-002", "opus", "TURN-2"))
		if err != nil {
			t.Error(err)
		}
		began <- ct
	}()
	select {
	case <-began:
		t.Fatal("the second writer began while the first was running")
	case <-time.After(300 * time.Millisecond):
	}
	writeTree(t, e.root, map[string]string{"a.txt": "by codex"})
	if cs := end(t, first); cs == nil || cs.AgentID != "codex" {
		t.Fatalf("the first turn's change: %+v", cs)
	}
	var second ports.ChangeTurn
	select {
	case second = <-began:
	case <-time.After(10 * time.Second):
		t.Fatal("the second writer never began after the first ended")
	}
	writeTree(t, e.root, map[string]string{"b.txt": "by opus"})
	if cs := end(t, second); !slices.Equal(filePaths(cs), []string{"add b.txt"}) || cs.AgentID != "opus" {
		t.Fatalf("each turn records only its own change: %+v", filePaths(cs))
	}
	if len(e.externals()) != 0 {
		t.Fatalf("the first turn's change is not taken for an external one: %+v", e.externals())
	}
	// With serializing off, writers do not wait for each other, and what one
	// has written when the other begins is not taken for external: it is
	// left for its own turn's end.
	e2 := newMonitorEnv(t, func(o *MonitorOptions) { o.SerializeWriters = false })
	end(t, begin(t, e2.mon, writing("TASK-001", "codex", "TURN-0")))
	a := begin(t, e2.mon, writing("TASK-001", "codex", "TURN-1"))
	writeTree(t, e2.root, map[string]string{"x.txt": "by codex"})
	b := begin(t, e2.mon, writing("TASK-001", "opus", "TURN-2"))
	if ext := e2.externals(); len(ext) != 0 {
		t.Fatalf("a running turn's change is not external: %+v", filePaths(ext[0]))
	}
	if cs := end(t, a); !slices.Equal(filePaths(cs), []string{"add x.txt"}) {
		t.Fatalf("the running turn's change is its own: %v", filePaths(cs))
	}
	end(t, b)
}

// failingTx is a store's transactions, failing while fail is set.
type failingTx struct {
	inner ports.Transactor
	fail  *atomic.Bool
}

func (f failingTx) WithTx(ctx context.Context, fn func(tx *ports.Storage) error) error {
	if f.fail.Load() {
		return errors.New("database is locked")
	}
	return f.inner.WithTx(ctx, fn)
}

// TestMonitorReleasesTheLockOnEveryPath: a turn that cannot begin (its
// snapshot fails), or whose end cannot snapshot or store, still lets the
// next writer in, and what a failed end left is stored as external at the
// next start, with a note naming the turn.
func TestMonitorReleasesTheLockOnEveryPath(t *testing.T) {
	e := newMonitorEnv(t, nil)
	var fail atomic.Bool
	e.store.Tx = failingTx{inner: e.store.Tx, fail: &fail}
	writeTree(t, e.root, map[string]string{"a.txt": "a"})
	bad := NewMonitor(MonitorOptions{Root: filepath.Join(e.root, "missing"), Enabled: true, SerializeWriters: true,
		Blobs: e.blobs, Store: e.store, StateDir: e.state})
	if _, err := bad.BeginTurn(context.Background(), writing("T", "codex", "TURN-1")); err == nil {
		t.Fatal("a snapshot that fails fails the turn's start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ct, err := bad.BeginTurn(ctx, writing("T", "codex", "TURN-2"))
	if err == nil || errors.Is(err, context.DeadlineExceeded) || ct != nil {
		t.Fatalf("the failed start must release the lock: %v", err)
	}

	// An end whose snapshot fails: a file it cannot read.
	ct = begin(t, e.mon, writing("TASK-001", "codex", "TURN-3"))
	writeTree(t, e.root, map[string]string{"b.txt": "b"})
	release := holdUnreadable(t, filepath.Join(e.root, "b.txt"))
	cs, err := ct.End(context.Background())
	release()
	if err == nil || cs != nil {
		t.Fatalf("an end that cannot snapshot: %v %+v", err, cs)
	}
	next, err := e.mon.BeginTurn(ctx, writing("TASK-001", "opus", "TURN-4"))
	if err != nil {
		t.Fatalf("the failed end must release the lock: %v", err)
	}
	ext := e.externals()
	if len(ext) != 1 || !slices.Equal(filePaths(ext[0]), []string{"add b.txt"}) || !ext[0].External() ||
		!strings.Contains(ext[0].Note, "codex's turn TURN-3") {
		t.Fatalf("what the turn left is external, with a note: %+v", ext)
	}
	end(t, next)

	// An end whose change set cannot be stored.
	ct = begin(t, e.mon, writing("TASK-001", "codex", "TURN-5"))
	writeTree(t, e.root, map[string]string{"c.txt": "c"})
	fail.Store(true)
	cs, err = ct.End(context.Background())
	fail.Store(false)
	if err == nil || cs != nil {
		t.Fatalf("an end that cannot store: %v %+v", err, cs)
	}
	next, err = e.mon.BeginTurn(ctx, writing("TASK-001", "opus", "TURN-6"))
	if err != nil {
		t.Fatalf("the failed end must release the lock: %v", err)
	}
	ext = e.externals()
	if len(ext) != 2 || !slices.Equal(filePaths(ext[1]), []string{"add c.txt"}) ||
		!strings.Contains(ext[1].Note, "codex's turn TURN-5") {
		t.Fatalf("what the turn left is external, with a note: %+v", ext)
	}
	end(t, next)
}

// TestMonitorExternalChangesSeparated: a change made between turns is
// stored as an external change set when the next writing turn begins, and
// that turn's own change set holds only what the turn did.
func TestMonitorExternalChangesSeparated(t *testing.T) {
	e := newMonitorEnv(t, nil)
	writeTree(t, e.root, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	end(t, begin(t, e.mon, writing("TASK-001", "codex", "TURN-1")))

	writeTree(t, e.root, map[string]string{"b.txt": "b by the human\n"})
	ct := begin(t, e.mon, writing("TASK-001", "codex", "TURN-2"))
	ext := e.externals()
	if len(ext) != 1 || !slices.Equal(filePaths(ext[0]), []string{"modify b.txt"}) || ext[0].AgentID != "" ||
		ext[0].TurnID != "" || ext[0].TaskID != "TASK-001" || ext[0].Note != "" {
		t.Fatalf("the human's change is external: %+v", ext)
	}
	writeTree(t, e.root, map[string]string{"a.txt": "a by codex\n"})
	cs := end(t, ct)
	if !slices.Equal(filePaths(cs), []string{"modify a.txt"}) || cs.AgentID != "codex" {
		t.Fatalf("the turn's change set holds only its own change: %v", filePaths(cs))
	}
	// A read-only turn in between does not take the external change for
	// itself either: the next writing turn finds it.
	writeTree(t, e.root, map[string]string{"c.txt": "c\n"})
	end(t, begin(t, e.mon, ports.TurnScope{Task: "TASK-001", Agent: "opus", TurnID: "TURN-3"}))
	end(t, begin(t, e.mon, writing("TASK-001", "codex", "TURN-4")))
	if ext := e.externals(); len(ext) != 2 || !slices.Equal(filePaths(ext[1]), []string{"add c.txt"}) {
		t.Fatalf("the change made during a read-only turn is external: %+v", ext)
	}
}

// TestMonitorProtectedRestoreNotCaptured: a guarded file the file guard
// put back is no change of the agent's, even when what the guard put back
// differs from what the turn began with; a change to it after the restore
// is.
func TestMonitorProtectedRestoreNotCaptured(t *testing.T) {
	e := newMonitorEnv(t, nil)
	guarded := filepath.Join(e.root, ".vscode", "tasks.json")
	writeTree(t, e.root, map[string]string{".vscode/tasks.json": "ritam's", "a.txt": "a"})
	end(t, begin(t, e.mon, writing("TASK-001", "codex", "TURN-1")))

	// Changed while another turn ran, so the guard did not take it as the
	// human's: it is external at the next writing turn's start.
	writeTree(t, e.root, map[string]string{".vscode/tasks.json": "changed between turns"})
	ct := begin(t, e.mon, writing("TASK-001", "codex", "TURN-2"))
	writeTree(t, e.root, map[string]string{".vscode/tasks.json": "the agent's", "a.txt": "by codex"})
	// After the turn, the guard puts ritam's version back.
	writeTree(t, e.root, map[string]string{".vscode/tasks.json": "ritam's"})
	e.mon.NoteRestored(guarded)
	cs := end(t, ct)
	if !slices.Equal(filePaths(cs), []string{"modify a.txt"}) {
		t.Fatalf("the guard's restore is not the agent's change: %v", filePaths(cs))
	}

	// A restore noted before the turn began does not hide the turn's change,
	// even one back to what the guard wrote then.
	e.mon.NoteRestored(guarded)
	time.Sleep(20 * time.Millisecond)
	writeTree(t, e.root, map[string]string{".vscode/tasks.json": "the human's"})
	ct = begin(t, e.mon, writing("TASK-001", "codex", "TURN-3"))
	writeTree(t, e.root, map[string]string{".vscode/tasks.json": "ritam's"})
	if cs := end(t, ct); !slices.Equal(filePaths(cs), []string{"modify .vscode/tasks.json"}) {
		t.Fatalf("a change the guard did not put back during the turn is the agent's: %v", filePaths(cs))
	}

	// Put back, then changed again before the turn's end: the agent's.
	ct = begin(t, e.mon, writing("TASK-001", "codex", "TURN-4"))
	writeTree(t, e.root, map[string]string{".vscode/tasks.json": "ritam's"})
	e.mon.NoteRestored(guarded)
	writeTree(t, e.root, map[string]string{".vscode/tasks.json": "changed after the restore"})
	if cs := end(t, ct); !slices.Equal(filePaths(cs), []string{"modify .vscode/tasks.json"}) {
		t.Fatalf("a change after the restore is the agent's: %v", filePaths(cs))
	}
	e.mon.NoteRestored(filepath.Join(filepath.Dir(e.root), "elsewhere.txt")) // outside: ignored
}

// TestMonitorRecoversAnInterruptedTurn: a turn still open when ritam
// stopped has its changes stored, at the next start, as external, with a
// note naming the agent; a turn whose change set was stored just before the
// stop is not stored twice.
func TestMonitorRecoversAnInterruptedTurn(t *testing.T) {
	e := newMonitorEnv(t, nil)
	writeTree(t, e.root, map[string]string{"a.txt": "a\n"})
	_ = begin(t, e.mon, writing("TASK-004", "codex", "TURN-1"))
	writeTree(t, e.root, map[string]string{"a.txt": "a\nb\n", "half.txt": "half\n"})

	// Restart: a new monitor on the same folder and store.
	m2 := e.monitor(t, nil)
	ext := e.externals()
	if len(ext) != 1 || !slices.Equal(filePaths(ext[0]), []string{"modify a.txt", "add half.txt"}) ||
		ext[0].TaskID != "TASK-004" || !ext[0].External() || ext[0].Note != "interrupted turn of codex" {
		t.Fatalf("the interrupted turn's changes: %+v", ext)
	}
	if turns, err := loadOpenTurns(filepath.Join(e.state, openTurnsFile)); err != nil || len(turns) != 0 {
		t.Fatalf("no turn is open after recovery: %v %+v", err, turns)
	}
	// The next turn starts from the recovered state: nothing external.
	end(t, begin(t, m2, writing("TASK-004", "codex", "TURN-2")))
	if len(e.externals()) != 1 {
		t.Fatalf("recovered changes are not reported again: %+v", e.externals())
	}

	// Stopped after its change set was stored, before the snapshot after it
	// was saved: the open-turn record names a turn whose set exists.
	ct := begin(t, m2, writing("TASK-004", "codex", "TURN-3"))
	writeTree(t, e.root, map[string]string{"c.txt": "c\n"})
	saved, _ := os.ReadFile(filepath.Join(e.state, openTurnsFile))
	manifest, _ := os.ReadFile(filepath.Join(e.state, lastManifestFile))
	end(t, ct)
	_ = os.WriteFile(filepath.Join(e.state, openTurnsFile), saved, 0o600)
	_ = os.WriteFile(filepath.Join(e.state, lastManifestFile), manifest, 0o600)
	e.monitor(t, nil)
	if len(e.externals()) != 1 {
		t.Fatalf("a turn already recorded is not recorded again: %+v", e.externals())
	}
}

// TestMonitorTurnEndKeepsTheTurnsStartIgnoreRules: an agent that adds a
// folder to .gitignore during its turn does not hide what it wrote there:
// the end snapshot applies the rules the turn began with. The next turn's
// start does not take the folder now ignored for deleted files.
func TestMonitorTurnEndKeepsTheTurnsStartIgnoreRules(t *testing.T) {
	e := newMonitorEnv(t, nil)
	writeTree(t, e.root, map[string]string{".gitignore": "*.log\n", "src/old.go": "old\n"})
	ct := begin(t, e.mon, writing("TASK-001", "codex", "TURN-1"))
	writeTree(t, e.root, map[string]string{".gitignore": "*.log\nsrc/\n", "src/new.go": "planted\n"})
	cs := end(t, ct)
	if !slices.Equal(filePaths(cs), []string{"modify .gitignore", "add src/new.go"}) {
		t.Fatalf("the turn's own .gitignore edit hid its change: %v", filePaths(cs))
	}
	end(t, begin(t, e.mon, writing("TASK-001", "codex", "TURN-2")))
	if ext := e.externals(); len(ext) != 0 {
		t.Fatalf("a folder now ignored is not deleted: %+v", filePaths(ext[0]))
	}
}

// TestMonitorLeavesOutTheTeamsBuildFolders: what an agent builds in its
// build folder is output, not a change, for any agent on the team as it is
// at the turn's start.
func TestMonitorLeavesOutTheTeamsBuildFolders(t *testing.T) {
	team := []domain.AgentID{"codex"}
	var mu sync.Mutex
	e := newMonitorEnv(t, func(o *MonitorOptions) {
		o.Agents = func() []domain.AgentID { mu.Lock(); defer mu.Unlock(); return slices.Clone(team) }
	})
	writeTree(t, e.root, map[string]string{"build/opus/x.o": "x"})
	ct := begin(t, e.mon, writing("TASK-001", "codex", "TURN-1"))
	writeTree(t, e.root, map[string]string{"build/codex/out.bin": "1", "main.go": "m"})
	if got := filePaths(end(t, ct)); !slices.Equal(got, []string{"add main.go"}) {
		t.Fatalf("the build folder is left out: %v", got)
	}
	mu.Lock()
	team = append(team, "opus") // recruited: its build folder is left out from now on
	mu.Unlock()
	end(t, begin(t, e.mon, writing("TASK-001", "codex", "TURN-2")))
	if ext := e.externals(); len(ext) != 0 {
		t.Fatalf("a folder left out from now on is not deleted: %+v", filePaths(ext[0]))
	}
}

// TestMonitorDescribesFiles: binary content, content over the size limit,
// and line counts too long to diff.
func TestMonitorDescribesFiles(t *testing.T) {
	e := newMonitorEnv(t, func(o *MonitorOptions) {
		o.Scan.MaxFileBytes = 64
		o.MaxDiffLines = 10
	})
	long := "1\n2\n3\n4\n5\n6\n7\n8\n"
	writeTree(t, e.root, map[string]string{"bin.dat": "a\x00b", "big.txt": strings.Repeat("y", 100), "long.txt": long,
		"frombin.dat": "a\x00b", "short.txt": "1\n2\n3\n4\n"})
	ct := begin(t, e.mon, writing("TASK-001", "codex", "TURN-1"))
	// Two separate edits: counted roughly, everything between the first and
	// the last is changed; diffed, two lines are.
	writeTree(t, e.root, map[string]string{"bin.dat": "a\x00c", "big.txt": strings.Repeat("z", 100),
		"long.txt": "1\nTWO\n3\n4\n5\n6\nSEVEN\n8\n", "frombin.dat": "text now\n", "short.txt": "1\nB\n3\nD\n",
		"bignew.txt": strings.Repeat("n", 100)})
	cs := end(t, ct)
	byPath := map[string]domain.FileChange{}
	for _, f := range cs.Files {
		byPath[f.Path] = f
	}
	if f := byPath["bin.dat"]; !f.Binary || f.Added != 0 || f.TooLarge {
		t.Fatalf("binary: %+v", f)
	}
	if f := byPath["big.txt"]; !f.TooLarge || f.Binary {
		t.Fatalf("over the size limit: %+v", f)
	}
	if f := byPath["long.txt"]; f.Added != 6 || f.Removed != 6 {
		t.Fatalf("counted roughly past the diff limit: %+v", f)
	}
	if f := byPath["short.txt"]; f.Added != 2 || f.Removed != 2 {
		t.Fatalf("diffed within the limit: %+v", f)
	}
	if f := byPath["frombin.dat"]; !f.Binary {
		t.Fatalf("binary before is binary: %+v", f)
	}
	if f := byPath["bignew.txt"]; !f.TooLarge || f.Added != 0 {
		t.Fatalf("a new file over the size limit has no copy kept: %+v", f)
	}
}

// TestMonitorDoesNotTrustTheStoredSnapshotsHashes: the snapshot kept for a
// restart lies in the workspace, where an agent's command can write. A file
// changed while ritam was not running, its size and time kept, is still
// found at the next start, however the stored snapshot names it.
func TestMonitorDoesNotTrustTheStoredSnapshotsHashes(t *testing.T) {
	e := newMonitorEnv(t, nil)
	writeTree(t, e.root, map[string]string{"a.txt": "good"})
	end(t, begin(t, e.mon, writing("TASK-001", "codex", "TURN-1")))
	p := filepath.Join(e.root, "a.txt")
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, e.root, map[string]string{"a.txt": "evil"})
	if err := os.Chtimes(p, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	m := e.monitor(t, nil)
	end(t, begin(t, m, writing("TASK-001", "codex", "TURN-2")))
	if ext := e.externals(); len(ext) != 1 || !slices.Equal(filePaths(ext[0]), []string{"modify a.txt"}) {
		t.Fatalf("the change made while ritam was stopped is found: %+v", ext)
	}
}

// TestMonitorWritesNothingUntilAWritingTurn: a workspace no agent writes
// in is left as it was; the blob store and the state folder are made at
// the first writing turn. A blob store that cannot be opened fails the
// turn's start, and lets the next writer in.
func TestMonitorWritesNothingUntilAWritingTurn(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "a"})
	hidden := filepath.Join(root, ".ritam")
	m := NewMonitor(MonitorOptions{Root: root, Enabled: true, SerializeWriters: true,
		BlobDir: filepath.Join(hidden, "blobs"), Store: storage.NewInMemory(), StateDir: filepath.Join(hidden, "changes")})
	t.Cleanup(func() { _ = m.Close() })
	if err := m.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	end(t, begin(t, m, ports.TurnScope{Task: "TASK-001", Agent: "opus", TurnID: "TURN-1"}))
	if _, err := os.Stat(hidden); err == nil {
		t.Fatal("nothing is written before a writing turn")
	}
	ct := begin(t, m, writing("TASK-001", "codex", "TURN-2"))
	writeTree(t, root, map[string]string{"b.txt": "b"})
	if cs := end(t, ct); !slices.Equal(filePaths(cs), []string{"add b.txt"}) {
		t.Fatalf("change set %v", filePaths(cs))
	}
	if _, err := os.Stat(filepath.Join(hidden, "blobs")); err != nil {
		t.Fatalf("the blob store is made at the first writing turn: %v", err)
	}

	blocked := filepath.Join(t.TempDir(), "file")
	writeTree(t, filepath.Dir(blocked), map[string]string{"file": "not a folder"})
	bad := NewMonitor(MonitorOptions{Root: root, Enabled: true, SerializeWriters: true,
		BlobDir: filepath.Join(blocked, "blobs"), Store: storage.NewInMemory(), StateDir: t.TempDir()})
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := bad.BeginTurn(ctx, writing("TASK-001", "codex", "TURN-3"))
		cancel()
		if err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a blob store that cannot be opened fails the start, and frees the lock: %v", err)
		}
	}
}

// TestMonitorRecoversWhenOnlySomeInterruptedTurnsWereRecorded: of two
// overlapping turns open at the stop, one had its change set stored; the
// other's changes are still stored at the next start, as external.
func TestMonitorRecoversWhenOnlySomeInterruptedTurnsWereRecorded(t *testing.T) {
	e := newMonitorEnv(t, func(o *MonitorOptions) { o.SerializeWriters = false })
	writeTree(t, e.root, map[string]string{"a.txt": "a\n"})
	end(t, begin(t, e.mon, writing("TASK-001", "codex", "TURN-0")))
	a := begin(t, e.mon, writing("TASK-001", "codex", "TURN-A"))
	_ = begin(t, e.mon, writing("TASK-001", "opus", "TURN-B"))
	writeTree(t, e.root, map[string]string{"by-codex.txt": "c\n", "by-opus.txt": "o\n"})
	saved, _ := os.ReadFile(filepath.Join(e.state, openTurnsFile))
	manifest, _ := os.ReadFile(filepath.Join(e.state, lastManifestFile))
	end(t, a)
	_ = os.WriteFile(filepath.Join(e.state, openTurnsFile), saved, 0o600)
	_ = os.WriteFile(filepath.Join(e.state, lastManifestFile), manifest, 0o600)
	e.monitor(t, nil)
	ext := e.externals()
	if len(ext) != 1 || !strings.Contains(ext[0].Note, "opus") {
		t.Fatalf("the unrecorded turn's changes are stored: %+v", ext)
	}
}

// TestMonitorCountsTheFoldersAChangeDeletesFrom: a change set records, for
// each folder it deleted a file from, the entries the folder held directly
// before it, from the snapshot it was compared against: a turn's start, or
// the last snapshot for changes made between turns. A change that deletes
// nothing records none.
func TestMonitorCountsTheFoldersAChangeDeletesFrom(t *testing.T) {
	e := newMonitorEnv(t, nil)
	writeTree(t, e.root, map[string]string{"src/a.go": "a\n", "src/b.go": "b\n", "src/c.go": "c\n",
		"src/sub/d.go": "d\n", "top.txt": "t\n", "other/x.txt": "x\n"})
	ct := begin(t, e.mon, writing("TASK-001", "codex", "TURN-1"))
	removeFile(t, e.root, "src/a.go")
	removeFile(t, e.root, "src/b.go")
	removeFile(t, e.root, "top.txt")
	writeTree(t, e.root, map[string]string{"other/x.txt": "y\n"})
	cs := end(t, ct)
	want := map[string]int{"src": 3, ".": 1}
	if !maps.Equal(cs.FolderFiles, want) {
		t.Fatalf("folder counts %v, want %v", cs.FolderFiles, want)
	}
	if stored, err := e.store.ChangeSets.Get(context.Background(), cs.ID); err != nil || !maps.Equal(stored.FolderFiles, want) {
		t.Fatalf("stored folder counts: %v %+v", err, stored)
	}

	// Between turns: counted from the last snapshot.
	removeFile(t, e.root, "src/sub/d.go")
	ct = begin(t, e.mon, writing("TASK-001", "codex", "TURN-2"))
	ext := e.externals()
	if len(ext) != 1 || !maps.Equal(ext[0].FolderFiles, map[string]int{"src/sub": 1}) {
		t.Fatalf("the external change's folder counts: %+v", ext)
	}
	writeTree(t, e.root, map[string]string{"src/new.go": "n\n"})
	if cs := end(t, ct); cs.FolderFiles != nil {
		t.Fatalf("a change that deletes nothing counts no folder: %v", cs.FolderFiles)
	}
}

// TestMonitorOpensWhatItKept: a content is read back by its hash; an
// unknown hash is an error, and so is any read with capture off.
func TestMonitorOpensWhatItKept(t *testing.T) {
	e := newMonitorEnv(t, nil)
	ct := begin(t, e.mon, writing("TASK-001", "codex", "TURN-1"))
	writeTree(t, e.root, map[string]string{"new.txt": "kept\n"})
	cs := end(t, ct)
	r, err := e.mon.Open(cs.Files[0].NewHash)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || string(data) != "kept\n" {
		t.Fatalf("read back %q: %v", data, err)
	}
	if _, err := e.mon.Open(HashOf([]byte("never kept"))); err == nil {
		t.Error("an unknown hash opened")
	}
	off := NewMonitor(MonitorOptions{Root: e.root})
	if _, err := off.Open(cs.Files[0].NewHash); !errors.Is(err, errOff) {
		t.Errorf("capture off: %v", err)
	}
}
