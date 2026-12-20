package changes

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

const laneTask domain.TaskID = "TASK-001"

// laneEnv is a workspace with a lane manager on it, its lanes and tasks in
// an in-memory store, and the events it published.
type laneEnv struct {
	root  string
	store *ports.Storage
	blobs *BlobStore
	opts  LaneOptions
	mgr   *LaneManager

	mu     sync.Mutex
	events []domain.Event
}

func newLaneEnv(t *testing.T, files map[string]string, tweak func(*LaneOptions)) *laneEnv {
	t.Helper()
	root := t.TempDir()
	writeTree(t, root, files)
	ageTree(t, root)
	e := &laneEnv{root: root, store: storage.NewInMemory()}
	var err error
	if e.blobs, err = OpenBlobStore(filepath.Join(root, ".ritam", "blobs")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.blobs.Close() })
	addTask(t, e.store, laneTask, domain.TaskImplementing, time.Now(), nil)
	e.opts = LaneOptions{Root: root, Enabled: true, Mode: "copy", Keep: 72 * time.Hour,
		Scan:   ScanOptions{RespectGitignore: true},
		Agents: func() []domain.AgentID { return []domain.AgentID{"codex-1", "opus"} },
		Blobs:  e.blobs, Store: e.store,
		Publish: func(ev domain.Event) {
			e.mu.Lock()
			e.events = append(e.events, ev)
			e.mu.Unlock()
		}}
	if tweak != nil {
		tweak(&e.opts)
	}
	e.mgr = NewLaneManager(e.opts)
	return e
}

func addTask(t *testing.T, s *ports.Storage, id domain.TaskID, state domain.TaskState, updated time.Time, completed *time.Time) {
	t.Helper()
	task := &domain.Task{ID: id, Title: "task", State: state, CreatedAt: updated, UpdatedAt: updated, CompletedAt: completed}
	if err := s.Tasks.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
}

func (e *laneEnv) create(t *testing.T, task domain.TaskID, agent domain.AgentID) *domain.Lane {
	t.Helper()
	l, err := e.mgr.Create(context.Background(), task, agent)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (e *laneEnv) lanes() string { return filepath.Join(e.root, ".ritam", "lanes") }

func (e *laneEnv) lanePath(task domain.TaskID, agent domain.AgentID) string {
	return filepath.Join(e.lanes(), string(task), string(agent))
}

func (e *laneEnv) eventsOf(typ domain.EventType) []domain.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []domain.Event
	for _, ev := range e.events {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

func (e *laneEnv) setState(t *testing.T, task domain.TaskID, agent domain.AgentID, state domain.LaneState) {
	t.Helper()
	l, err := e.store.Lanes.Get(context.Background(), task, agent)
	if err != nil {
		t.Fatal(err)
	}
	l.State = state
	if err := e.store.Lanes.Update(context.Background(), l); err != nil {
		t.Fatal(err)
	}
}

func (e *laneEnv) state(t *testing.T, task domain.TaskID, agent domain.AgentID) domain.LaneState {
	t.Helper()
	l, err := e.store.Lanes.Get(context.Background(), task, agent)
	if err != nil {
		t.Fatal(err)
	}
	return l.State
}

// treeOf is every file under root, by slash path, with its content; a link
// is listed by its path with "LINK" for content, never followed.
func treeOf(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir():
		case d.Type().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] = string(data)
		default:
			out[rel] = "LINK"
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func present(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Lstat(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// TestLaneCreateCopiesTree: a lane holds every file a snapshot of the
// workspace sees, as it is, with its time; its baseline holds each file's
// hash, with the content kept; the lane is recorded and announced; and a
// change on either side never reaches the other. A second lane reuses the
// first's snapshot rather than reading every file again.
func TestLaneCreateCopiesTree(t *testing.T) {
	big := strings.Repeat("0123456789abcdef", 160000) // more than the copy's 1 MB buffer
	files := map[string]string{
		"main.go":          "package main\n",
		"src/a/b/deep.txt": "deep",
		"src/empty.txt":    "",
		"bin.dat":          "\x00\x01\x02\xff",
		"big.bin":          big,
		".gitignore":       "secret.env\nignored/\n",
		"secret.env":       "TOKEN=1",
		"ignored/x.txt":    "x",
	}
	e := newLaneEnv(t, files, nil)
	l := e.create(t, laneTask, "codex-1")
	path := e.lanePath(laneTask, "codex-1")
	if l.Path != path || l.Baseline != path+".baseline.json.gz" || l.State != domain.LaneActive ||
		l.Version != 1 || l.Root != e.root || l.TaskID != laneTask || l.AgentID != "codex-1" || l.CreatedAt.IsZero() {
		t.Fatalf("lane %+v", l)
	}
	want := maps.Clone(files)
	delete(want, "ignored/x.txt") // in a folder .gitignore leaves out
	if got := treeOf(t, path); !maps.Equal(got, want) {
		t.Fatalf("the lane holds %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	for rel := range want {
		ws, _ := os.Stat(filepath.Join(e.root, filepath.FromSlash(rel)))
		lane, _ := os.Stat(filepath.Join(path, filepath.FromSlash(rel)))
		if !lane.ModTime().Equal(ws.ModTime()) {
			t.Errorf("%s: the lane's copy has time %v, the workspace's %v", rel, lane.ModTime(), ws.ModTime())
		}
	}

	base, err := e.mgr.Baseline(laneTask, "codex-1")
	if err != nil {
		t.Fatal(err)
	}
	if base.Root != path || !slices.Equal(paths(base), slices.Sorted(maps.Keys(want))) {
		t.Fatalf("baseline of %s: %v", base.Root, paths(base))
	}
	for rel, content := range want {
		be := base.Entries[rel]
		if be.Hash != HashOf([]byte(content)) || be.Size != int64(len(content)) || be.Path != rel {
			t.Errorf("%s: baseline %+v", rel, be)
		}
		if be.Ignored != (rel == "secret.env") {
			t.Errorf("%s: ignored %v", rel, be.Ignored)
		}
		if !be.Ignored && !e.blobs.Has(be.Hash) {
			t.Errorf("%s: the content the lane started from is not kept", rel)
		}
	}

	stored, err := e.store.Lanes.Get(context.Background(), laneTask, "codex-1")
	if err != nil || stored.Path != path || stored.State != domain.LaneActive || stored.Baseline != l.Baseline {
		t.Fatalf("recorded %v %+v", err, stored)
	}
	ev := e.eventsOf(domain.EvtLaneCreated)
	if len(ev) != 1 || ev[0].TaskID != laneTask || ev[0].AgentID != "codex-1" {
		t.Fatalf("events %+v", ev)
	}
	d := ev[0].Details
	size := 0
	for _, content := range want {
		size += len(content)
	}
	if d["files"] != "7" || d["bytes"] != fmt.Sprint(size) || d["path"] != path || d["lane"] != "TASK-001/codex-1" ||
		d["leftOut"] != "0" || d["shareRefused"] != "" || d["ms"] == "" {
		t.Errorf("details %v", d)
	}
	if m := d["method"]; m != "copy" && (runtime.GOOS == "windows" || m != "clone") {
		t.Errorf("method %q", m)
	}

	// A change on one side never reaches the other.
	writeTree(t, path, map[string]string{"main.go": "lane edit"})
	writeTree(t, e.root, map[string]string{"src/empty.txt": "workspace edit"})
	if readFile(t, e.root, "main.go") != "package main\n" || readFile(t, path, "src/empty.txt") != "" {
		t.Error("a lane shares a file with the workspace")
	}

	if _, err := e.mgr.Create(context.Background(), laneTask, "codex-1"); !errors.Is(err, ports.ErrAlreadyExists) {
		t.Fatalf("a second lane for the same agent and task: %v", err)
	}
	var read []string
	onHash = func(rel string) { read = append(read, rel) }
	defer func() { onHash = nil }()
	e.create(t, laneTask, "opus")
	if !slices.Equal(read, []string{"src/empty.txt"}) {
		t.Errorf("the second lane's snapshot read %v; only the file changed since is read again", read)
	}
	if got := readFile(t, e.lanePath(laneTask, "opus"), "src/empty.txt"); got != "workspace edit" {
		t.Errorf("the second lane holds the workspace as it is now: %q", got)
	}
}

// TestLaneCreateExcludes: a lane never holds ritam's own folder, .git in
// any case, links, or what change capture leaves out: the default folders
// (unless the settings list none), globs, each agent's build folder and
// what .gitignore ignores. An empty list of folders still leaves out
// ritam's own and .git.
func TestLaneCreateExcludes(t *testing.T) {
	files := map[string]string{
		"keep.txt":                  "k",
		".ritam/state.json":         "{}",
		".git/HEAD":                 "ref",
		".git/objects/ab/cd":        "obj",
		"sub/.GIT/config":           "case",
		"sub/x/.Ritam/y":            "case",
		"node_modules/pkg/index.js": "js",
		"sub/__pycache__/m.pyc":     "pyc",
		"dist/out.js":               "built",
		"build/codex-1/bin":         "b",
		"build/other/bin":           "kept",
		"sub/file.txt":              "f",
	}
	for _, tc := range []struct {
		name string
		dirs []string
		want []string
	}{
		{"default folders", nil, []string{"build/other/bin", "keep.txt", "sub/file.txt"}},
		{"no folders", []string{}, []string{"build/other/bin", "keep.txt", "node_modules/pkg/index.js",
			"sub/__pycache__/m.pyc", "sub/file.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLaneEnv(t, files, func(o *LaneOptions) {
				o.Scan.Exclude = []string{"dist/**"}
				o.Scan.ExcludeDirs = tc.dirs
			})
			linkFolder(t, filepath.Join(e.root, "sub"), filepath.Join(e.root, "linked"))
			for _, agent := range []domain.AgentID{"codex-1", "opus"} {
				l := e.create(t, laneTask, agent)
				got := slices.Sorted(maps.Keys(treeOf(t, l.Path)))
				if !slices.Equal(got, tc.want) {
					t.Errorf("%s's lane holds %v, want %v", agent, got, tc.want)
				}
				base, err := e.mgr.Baseline(laneTask, agent)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(paths(base), tc.want) {
					t.Errorf("%s's baseline holds %v, want %v", agent, paths(base), tc.want)
				}
				for _, p := range []string{".ritam", ".git", "linked", "sub/.GIT", "sub/x/.Ritam"} {
					if present(t, filepath.Join(l.Path, filepath.FromSlash(p))) {
						t.Errorf("%s's lane holds %s", agent, p)
					}
				}
			}
			ev := e.eventsOf(domain.EvtLaneCreated)
			if len(ev) != 2 || ev[0].Details["leftOut"] == "0" {
				t.Errorf("the link and the paths no lane holds are counted as left out: %+v", ev)
			}
		})
	}
}

// TestLaneNoHardLinks: no file of a lane is the workspace's file, or a
// hard link to it, and nothing in a lane is a link.
func TestLaneNoHardLinks(t *testing.T) {
	e := newLaneEnv(t, map[string]string{"a.txt": "a", "dir/b.txt": "b", "dir/c/d.bin": "\x00d"}, nil)
	outside := t.TempDir()
	writeTree(t, outside, map[string]string{"o.txt": "outside"})
	linkFolder(t, outside, filepath.Join(e.root, "out"))
	l := e.create(t, laneTask, "codex-1")
	n := 0
	err := filepath.WalkDir(l.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if fi.Mode().Type() != 0 && fi.Mode().Type() != fs.ModeDir {
			t.Errorf("%s is a %s", p, fi.Mode().Type())
		}
		if d.IsDir() {
			return nil
		}
		n++
		rel, _ := filepath.Rel(l.Path, p)
		ws, err := os.Lstat(filepath.Join(e.root, rel))
		if err != nil {
			return err
		}
		if os.SameFile(fi, ws) || linkCount(t, p) != 1 || linkCount(t, filepath.Join(e.root, rel)) != 1 {
			t.Errorf("%s shares storage with the workspace", rel)
		}
		return nil
	})
	if err != nil || n != 3 {
		t.Fatalf("walk %v, %d files", err, n)
	}
}

// TestLaneShareRefusedWithoutSandbox: a lanes.share folder is copied whole,
// never linked, and the refusal is said with its reason: no sandbox has
// verified that it confines writes, the check's own reason, or that
// linking is not built when the check allows it. What a shared folder adds
// is not in the baseline. A shared folder that is a link is not followed.
func TestLaneShareRefusedWithoutSandbox(t *testing.T) {
	files := map[string]string{
		"app.js":                         "app",
		"node_modules/pkg/index.js":      "js",
		"node_modules/pkg/.git/HEAD":     "ref",
		"node_modules/.ritam/state":      "x",
		"vendor/lib.go":                  "lib",
		"real/inside.txt":                "in",
		"node_modules/.bin/placeholder":  "p",
		"node_modules/pkg/sub/deeper.js": "d",
	}
	for _, tc := range []struct {
		name  string
		check func(string) error
		why   string
	}{
		{"no sandbox", nil, "no sandbox has verified that it confines the agent's writes"},
		{"refused", func(f string) error { return errors.New(f + " is inside a write root") }, "node_modules is inside a write root"},
		{"allowed", func(string) error { return nil }, "linking a shared folder is not built yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLaneEnv(t, files, func(o *LaneOptions) {
				o.Share = []string{"node_modules", "vendor", "missing", "linked"}
				o.ShareCheck = tc.check
			})
			linkFolder(t, filepath.Join(e.root, "real"), filepath.Join(e.root, "linked"))
			linkFolder(t, filepath.Join(e.root, "real"), filepath.Join(e.root, "node_modules", "linkdir"))
			l := e.create(t, laneTask, "codex-1")
			got := treeOf(t, l.Path)
			want := map[string]string{"app.js": "app", "vendor/lib.go": "lib", "real/inside.txt": "in",
				"node_modules/pkg/index.js": "js", "node_modules/.bin/placeholder": "p",
				"node_modules/pkg/sub/deeper.js": "d"}
			if !maps.Equal(got, want) {
				t.Fatalf("the lane holds %v", got)
			}
			fi, err := os.Lstat(filepath.Join(l.Path, "node_modules"))
			if err != nil || fi.Mode().Type() != fs.ModeDir {
				t.Fatalf("a shared folder is a folder of the lane's own: %v %v", err, fi)
			}
			ws, _ := os.Stat(filepath.Join(e.root, "node_modules", "pkg", "index.js"))
			lane, _ := os.Stat(filepath.Join(l.Path, "node_modules", "pkg", "index.js"))
			if os.SameFile(ws, lane) {
				t.Error("a shared folder's file is the workspace's")
			}
			base, err := e.mgr.Baseline(laneTask, "codex-1")
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"app.js", "real/inside.txt", "vendor/lib.go"}; !slices.Equal(paths(base), want) {
				t.Errorf("baseline %v, want %v", paths(base), want)
			}
			refused := e.eventsOf(domain.EvtLaneCreated)[0].Details["shareRefused"]
			for _, f := range []string{"node_modules", "vendor", "missing"} {
				if !strings.Contains(refused, f+": "+strings.ReplaceAll(tc.why, "node_modules", f)) {
					t.Errorf("the refusal of %s is said: %q", f, refused)
				}
			}
			if !strings.Contains(refused, "linked: not a folder, and a link is never followed") {
				t.Errorf("a shared folder that is a link is refused: %q", refused)
			}
		})
	}
}

// TestLaneRemoveAndGC: Remove retires a lane and deletes its folder and
// baseline, once; a lane removed may be made again. GC removes the lanes
// of tasks that ended at least lanes.keep ago, counting from completion
// when the task has one, and keeps those of running, unknown and recently
// ended tasks, and a lane a change is landing from. It deletes what
// removed lanes left, and the folders of ended tasks that hold no lane
// kept, but never a folder whose task it does not know.
func TestLaneRemoveAndGC(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ago := func(h float64) time.Time { return now.Add(-time.Duration(h * float64(time.Hour))) }
	at := func(tm time.Time) *time.Time { return &tm }
	e := newLaneEnv(t, map[string]string{"a.txt": "a"}, func(o *LaneOptions) { o.Now = func() time.Time { return now } })
	c := context.Background()
	addTask(t, e.store, "TASK-002", domain.TaskCompleted, ago(100), at(ago(100)))
	addTask(t, e.store, "TASK-003", domain.TaskCompleted, ago(100), at(ago(10)))
	addTask(t, e.store, "TASK-004", domain.TaskFailed, ago(100), nil)
	addTask(t, e.store, "TASK-006", domain.TaskCancelled, ago(72), nil)
	addTask(t, e.store, "TASK-007", domain.TaskCompleted, ago(1), at(ago(100)))
	addTask(t, e.store, "TASK-008", domain.TaskCompleted, ago(100), at(ago(100)))
	addTask(t, e.store, "TASK-010", domain.TaskCancelled, ago(71.9), nil)
	addTask(t, e.store, "TASK-011", domain.TaskImplementing, ago(1000), nil)
	for _, l := range []struct {
		task  domain.TaskID
		agent domain.AgentID
	}{{laneTask, "a"}, {laneTask, "b"}, {"TASK-002", "a"}, {"TASK-002", "b"}, {"TASK-003", "a"}, {"TASK-003", "c"},
		{"TASK-004", "a"}, {"TASK-005", "a"}, {"TASK-006", "a"}, {"TASK-007", "a"}, {"TASK-010", "a"},
		{"TASK-011", "a"}} {
		e.create(t, l.task, l.agent)
	}
	e.setState(t, "TASK-002", "b", domain.LaneLanding)
	e.setState(t, "TASK-003", "c", domain.LaneRemoved) // a remove whose delete failed
	for _, debris := range []string{"TASK-004/stray/f", "TASK-008/x/f", "TASK-009/x/f", "TASK-001/stray/f"} {
		writeTree(t, e.lanes(), map[string]string{debris: "debris"})
	}

	removed, err := e.mgr.GC(c)
	if err != nil || removed != 4 {
		t.Fatalf("GC removed %d: %v", removed, err)
	}
	for _, tc := range []struct {
		task  domain.TaskID
		agent domain.AgentID
		state domain.LaneState
		there bool
	}{
		{laneTask, "a", domain.LaneActive, true}, {laneTask, "b", domain.LaneActive, true},
		{"TASK-002", "a", domain.LaneRemoved, false}, {"TASK-002", "b", domain.LaneLanding, true},
		{"TASK-003", "a", domain.LaneActive, true}, {"TASK-003", "c", domain.LaneRemoved, false},
		{"TASK-004", "a", domain.LaneRemoved, false}, {"TASK-005", "a", domain.LaneActive, true},
		{"TASK-006", "a", domain.LaneRemoved, false}, {"TASK-007", "a", domain.LaneRemoved, false},
		{"TASK-010", "a", domain.LaneActive, true}, {"TASK-011", "a", domain.LaneActive, true},
	} {
		if got := e.state(t, tc.task, tc.agent); got != tc.state {
			t.Errorf("%s/%s is %s, want %s", tc.task, tc.agent, got, tc.state)
		}
		p := e.lanePath(tc.task, tc.agent)
		if present(t, p) != tc.there || present(t, p+baselineSuffix) != tc.there {
			t.Errorf("%s/%s: folder or baseline there %v, want %v", tc.task, tc.agent, present(t, p), tc.there)
		}
	}
	for dir, there := range map[string]bool{"TASK-004": false, "TASK-006": false, "TASK-007": false,
		"TASK-008": false, "TASK-009/x/f": true, "TASK-001/stray/f": true, "TASK-002": true} {
		if present(t, filepath.Join(e.lanes(), filepath.FromSlash(dir))) != there {
			t.Errorf("%s there: %v", dir, !there)
		}
	}
	ev := e.eventsOf(domain.EvtLaneRemoved)
	if len(ev) != 4 {
		t.Fatalf("removed events %+v", ev)
	}
	for _, x := range ev {
		if x.Details["reason"] != "its task ended" || x.Details["leftover"] != "" || x.Details["path"] == "" {
			t.Errorf("event %+v", x)
		}
	}

	// Remove by request, once.
	if err := e.mgr.Remove(c, laneTask, "a"); err != nil {
		t.Fatal(err)
	}
	if present(t, e.lanePath(laneTask, "a")) || present(t, e.lanePath(laneTask, "a")+baselineSuffix) ||
		e.state(t, laneTask, "a") != domain.LaneRemoved || !present(t, e.lanePath(laneTask, "b")) {
		t.Fatal("Remove deletes the lane, and only it")
	}
	if ev := e.eventsOf(domain.EvtLaneRemoved); len(ev) != 5 || ev[4].Details["reason"] != "removed" ||
		ev[4].TaskID != laneTask || ev[4].AgentID != "a" {
		t.Fatalf("removed events %+v", ev)
	}
	if err := e.mgr.Remove(c, laneTask, "a"); err != nil || len(e.eventsOf(domain.EvtLaneRemoved)) != 5 {
		t.Fatalf("removing a removed lane again: %v", err)
	}
	if err := e.mgr.Remove(c, laneTask, "nobody"); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("removing a lane never made: %v", err)
	}
	again := e.create(t, laneTask, "a")
	if again.Version != 3 || again.State != domain.LaneActive || readFile(t, again.Path, "a.txt") != "a" {
		t.Fatalf("a removed lane made again: %+v", again)
	}
	// The task folder goes with its last lane.
	if err := e.mgr.Remove(c, "TASK-003", "a"); err != nil {
		t.Fatal(err)
	}
	if present(t, filepath.Join(e.lanes(), "TASK-003")) {
		t.Error("an empty task folder is left")
	}
}

// TestLaneRemoveRefusedWhileLanding: a lane a change is landing from is
// neither removed by request nor by GC, and stays whole.
func TestLaneRemoveRefusedWhileLanding(t *testing.T) {
	now := time.Now()
	e := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
	addTask(t, e.store, "TASK-002", domain.TaskCompleted, now.Add(-1000*time.Hour), nil)
	e.create(t, "TASK-002", "codex-1")
	e.setState(t, "TASK-002", "codex-1", domain.LaneLanding)
	if err := e.mgr.Remove(context.Background(), "TASK-002", "codex-1"); !errors.Is(err, ports.ErrLaneLanding) {
		t.Fatalf("Remove: %v", err)
	}
	if n, err := e.mgr.GC(context.Background()); err != nil || n != 0 {
		t.Fatalf("GC: %d %v", n, err)
	}
	p := e.lanePath("TASK-002", "codex-1")
	if readFile(t, p, "a.txt") != "a" || !present(t, p+baselineSuffix) ||
		e.state(t, "TASK-002", "codex-1") != domain.LaneLanding || len(e.eventsOf(domain.EvtLaneRemoved)) != 0 {
		t.Fatal("a landing lane was touched")
	}
}

// siblingLink makes link a relative symbolic link to the folder beside it
// named target, which an os.Root follows while it stays inside the root.
// Windows lets only a privileged user make one; without, a junction is
// made instead, which an os.Root never follows.
func siblingLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		linkFolder(t, filepath.Join(filepath.Dir(link), target), link)
	}
}

// TestLaneRemoveNeverLeavesTheLanesFolder: removing a lane deletes nothing
// a link leads to: not through a link inside the lane, nor when the task's
// folder, .ritam/lanes or .ritam is a link to somewhere else. The make,
// the remove and GC are refused instead.
func TestLaneRemoveNeverLeavesTheLanesFolder(t *testing.T) {
	c := context.Background()
	precious := func(t *testing.T, rel string) string {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{rel: "precious"})
		return dir
	}
	t.Run("a link inside the lane", func(t *testing.T) {
		e := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
		l := e.create(t, laneTask, "codex-1")
		outside := precious(t, "keep.txt")
		linkFolder(t, outside, filepath.Join(l.Path, "escape"))
		if err := e.mgr.Remove(c, laneTask, "codex-1"); err != nil {
			t.Fatal(err)
		}
		if present(t, l.Path) || readFile(t, outside, "keep.txt") != "precious" {
			t.Fatal("the remove followed a link out of the lane")
		}
	})
	for _, swap := range []string{".ritam/lanes/" + string(laneTask), ".ritam/lanes", ".ritam"} {
		t.Run(swap+" is a link", func(t *testing.T) {
			e := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
			e.create(t, laneTask, "codex-1")
			addTask(t, e.store, "TASK-002", domain.TaskCompleted, time.Now().Add(-1000*time.Hour), nil)
			e.create(t, "TASK-002", "codex-1")
			_ = e.blobs.Close() // its folder is in .ritam, which may be moved
			// What the link leads to looks like the lanes it replaced.
			below := strings.TrimPrefix(strings.TrimPrefix(".ritam/lanes/"+string(laneTask)+"/codex-1/a.txt", swap), "/")
			outside := precious(t, below)
			real := filepath.Join(e.root, filepath.FromSlash(swap))
			if err := os.Rename(real, real+"-moved"); err != nil {
				t.Fatal(err)
			}
			linkFolder(t, outside, real)
			if err := e.mgr.Remove(c, laneTask, "codex-1"); err == nil {
				t.Error("a remove through a link was not refused")
			}
			if l, err := e.mgr.Create(c, laneTask, "opus"); err == nil {
				t.Errorf("a lane made through a link was not refused: %+v", l)
			}
			_, _ = e.mgr.GC(c)
			if got := readFile(t, outside, below); got != "precious" {
				t.Fatalf("what the link leads to was touched: %q", got)
			}
			if !present(t, real) {
				t.Fatal("the link itself is not the remove's to delete")
			}
		})
	}
	t.Run(".ritam is a link inside the workspace", func(t *testing.T) {
		e := newLaneEnv(t, map[string]string{"a.txt": "a", "decoy/lanes/TASK-001/codex-1/a.txt": "precious"}, nil)
		e.create(t, laneTask, "codex-1")
		_ = e.blobs.Close()
		real := filepath.Join(e.root, ".ritam")
		if err := os.Rename(real, real+"-moved"); err != nil {
			t.Fatal(err)
		}
		siblingLink(t, "decoy", real)
		if err := e.mgr.Remove(c, laneTask, "codex-1"); err == nil {
			t.Error("a remove through a link was not refused")
		}
		if readFile(t, e.root, "decoy/lanes/TASK-001/codex-1/a.txt") != "precious" {
			t.Fatal("what the link leads to was touched")
		}
	})
	t.Run("a task's folder is a link to another task's", func(t *testing.T) {
		e := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
		e.create(t, laneTask, "codex-1")
		addTask(t, e.store, "TASK-002", domain.TaskImplementing, time.Now(), nil)
		e.create(t, "TASK-002", "codex-1")
		real := filepath.Join(e.lanes(), string(laneTask))
		if err := os.RemoveAll(real); err != nil {
			t.Fatal(err)
		}
		siblingLink(t, "TASK-002", real)
		if err := e.mgr.Remove(c, laneTask, "codex-1"); err == nil {
			t.Error("a remove through a link was not refused")
		}
		if _, err := e.mgr.Create(c, laneTask, "opus"); err == nil {
			t.Error("a lane made through a link was not refused")
		}
		if readFile(t, e.lanePath("TASK-002", "codex-1"), "a.txt") != "a" || !present(t, real) {
			t.Fatal("the other task's lane was touched")
		}
	})
}

// TestLaneLongPaths: a lane whose paths are longer than Windows' old limit
// of 260 characters is made and removed whole.
func TestLaneLongPaths(t *testing.T) {
	seg := strings.Repeat("d", 60)
	rel := strings.Join([]string{seg, seg, seg, seg, seg}, "/") + "/" + strings.Repeat("f", 40) + ".txt"
	e := newLaneEnv(t, map[string]string{rel: "long", "short.txt": "s"}, nil)
	l := e.create(t, laneTask, "codex-1")
	long := filepath.Join(l.Path, filepath.FromSlash(rel))
	if len(long) <= 260 {
		t.Fatalf("the path is %d characters", len(long))
	}
	if data, err := os.ReadFile(long); err != nil || string(data) != "long" {
		t.Fatalf("the long path's file: %v %q", err, data)
	}
	if err := e.mgr.Remove(context.Background(), laneTask, "codex-1"); err != nil {
		t.Fatal(err)
	}
	if present(t, l.Path) || present(t, l.Baseline) {
		t.Fatal("the long lane was not deleted whole")
	}
	if readFile(t, e.root, rel) != "long" {
		t.Fatal("the workspace's file went too")
	}
}

// TestLaneKeepsModesAndEmptyFolders: a lane keeps each file's permissions
// (on Windows, whether it is read-only), every folder the snapshot looked
// into, empty or holding only what is left out, and on other systems each
// folder's permissions. A lane with read-only files and folders is removed
// whole.
func TestLaneKeepsModesAndEmptyFolders(t *testing.T) {
	e := newLaneEnv(t, map[string]string{"rw.txt": "rw", "ro.txt": "ro", "web/node_modules/x.js": "x",
		"run.sh": "#!/bin/sh\n", "locked/in.txt": "in"}, nil)
	for _, d := range []string{"empty/a/b", "priv"} {
		if err := os.MkdirAll(filepath.Join(e.root, filepath.FromSlash(d)), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	chmod := func(rel string, mode fs.FileMode) {
		t.Helper()
		if err := os.Chmod(filepath.Join(e.root, filepath.FromSlash(rel)), mode); err != nil {
			t.Fatal(err)
		}
	}
	chmod("ro.txt", 0o444)
	t.Cleanup(func() { chmod("ro.txt", 0o644) })
	if runtime.GOOS != "windows" {
		chmod("run.sh", 0o755)
		chmod("priv", 0o750)
		chmod("locked", 0o555)
		t.Cleanup(func() { chmod("locked", 0o755) })
	}
	l := e.create(t, laneTask, "codex-1")
	for _, rel := range []string{"rw.txt", "ro.txt", "run.sh", "locked/in.txt"} {
		ws, _ := os.Stat(filepath.Join(e.root, filepath.FromSlash(rel)))
		lane, err := os.Stat(filepath.Join(l.Path, filepath.FromSlash(rel)))
		if err != nil || lane.Mode() != ws.Mode() {
			t.Errorf("%s: mode %v in the lane, %v in the workspace (%v)", rel, lane.Mode(), ws.Mode(), err)
		}
	}
	if ro, _ := os.Stat(filepath.Join(l.Path, "ro.txt")); ro.Mode().Perm()&0o200 != 0 {
		t.Error("a read-only file is writable in the lane")
	}
	for _, d := range []string{"empty/a/b", "web", "priv", "locked"} {
		fi, err := os.Lstat(filepath.Join(l.Path, filepath.FromSlash(d)))
		if err != nil || !fi.IsDir() {
			t.Errorf("folder %s: %v", d, err)
			continue
		}
		ws, _ := os.Stat(filepath.Join(e.root, filepath.FromSlash(d)))
		if runtime.GOOS != "windows" && fi.Mode() != ws.Mode() {
			t.Errorf("folder %s: mode %v in the lane, %v in the workspace", d, fi.Mode(), ws.Mode())
		}
	}
	if present(t, filepath.Join(l.Path, "web", "node_modules")) {
		t.Error("a folder left out is in the lane")
	}
	if err := e.mgr.Remove(context.Background(), laneTask, "codex-1"); err != nil {
		t.Fatal(err)
	}
	if present(t, l.Path) {
		t.Fatal("a lane with read-only files was not deleted whole")
	}
}

// TestLaneBaselineDescribesTheLane: the baseline is saved where the
// design puts it, reads back, and is what a snapshot of the lane sees:
// each file's hash, size, mode and time, so no change shows between them.
func TestLaneBaselineDescribesTheLane(t *testing.T) {
	e := newLaneEnv(t, map[string]string{"a.txt": "a", "d/b.txt": "bb", "d/e/c.bin": "\x00\x01", "empty": ""}, nil)
	if err := os.Chmod(filepath.Join(e.root, "a.txt"), 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(e.root, "a.txt"), 0o644) })
	l := e.create(t, laneTask, "codex-1")
	if l.Baseline != filepath.Join(e.root, ".ritam", "lanes", "TASK-001", "codex-1.baseline.json.gz") ||
		!present(t, l.Baseline) {
		t.Fatalf("baseline at %s", l.Baseline)
	}
	f, err := os.Open(l.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := decodeManifest(f, l.Baseline)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	base, err := e.mgr.Baseline(laneTask, "codex-1")
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(stored.Entries, base.Entries) || stored.Root != l.Path || len(base.Entries) != 4 {
		t.Fatalf("baseline %+v", base)
	}
	lane := scan(t, l.Path, ScanOptions{RespectGitignore: true})
	if changes := Compare(base, lane); len(changes) != 0 {
		t.Errorf("the lane differs from its baseline: %+v", changes)
	}
	for rel, be := range base.Entries {
		if le := lane.Entries[rel]; le != be {
			t.Errorf("%s: baseline %+v, the lane %+v", rel, be, le)
		}
	}
	if _, err := e.mgr.Baseline(laneTask, "opus"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the baseline of a lane never made: %v", err)
	}
}

// TestLaneDiskCheck: a lane is refused when the disk has less than twice
// what its files take free, each counted in whole 4 KiB blocks, or when
// the free space cannot be read; nothing is left of it. The real query
// answers for the lanes folder's disk.
func TestLaneDiskCheck(t *testing.T) {
	var free uint64
	var asked string
	var fail error
	e := newLaneEnv(t, map[string]string{"one": "1", "five": strings.Repeat("5", 5000), "none": ""},
		func(o *LaneOptions) {
			o.FreeSpace = func(dir string) (uint64, error) {
				asked = dir
				return free, fail
			}
		})
	const need = 4096 + 8192
	for _, tc := range []struct {
		free uint64
		fail error
		ok   bool
	}{{2*need - 1, nil, false}, {0, nil, false}, {1 << 40, errors.New("no such volume"), false}, {2 * need, nil, true}} {
		free, fail = tc.free, tc.fail
		_, err := e.mgr.Create(context.Background(), laneTask, "codex-1")
		if (err == nil) != tc.ok {
			t.Fatalf("free %d, %v: %v", tc.free, tc.fail, err)
		}
		if tc.ok {
			continue
		}
		if tc.fail == nil && !errors.Is(err, ErrNoSpace) {
			t.Errorf("free %d: %v", tc.free, err)
		}
		if tc.fail != nil && !strings.Contains(err.Error(), "no such volume") {
			t.Errorf("the query's error: %v", err)
		}
		if present(t, e.lanePath(laneTask, "codex-1")) || len(e.eventsOf(domain.EvtLaneCreated)) != 0 {
			t.Fatal("a refused lane left something")
		}
		if _, err := e.store.Lanes.Get(context.Background(), laneTask, "codex-1"); !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("a refused lane is recorded: %v", err)
		}
	}
	if asked != e.lanes() {
		t.Errorf("asked about %s", asked)
	}
	if n, err := freeSpace(t.TempDir()); err != nil || n == 0 {
		t.Errorf("the system's free space: %d %v", n, err)
	}
}

// TestCloneFallback: a lane's files are cloned while the file system can;
// at the first clone that fails, what it left is deleted, the file is
// copied, and so is every file after it. A clone's baseline hash is the
// snapshot's when the file is unchanged, and the clone's own when it
// changed since.
func TestCloneFallback(t *testing.T) {
	saved := cloneFile
	t.Cleanup(func() { cloneFile = saved })
	files := map[string]string{"a.txt": "a", "c/d.txt": "d"}
	for i := range 3 * laneWorkers {
		files[fmt.Sprintf("f/%02d.txt", i)] = fmt.Sprint(i)
	}
	byCopy := func(lanes *os.Root, name string, src *os.File) error {
		dst, err := lanes.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer dst.Close()
		_, err = dst.ReadFrom(src)
		return err
	}

	var mu sync.Mutex
	calls := 0
	cloneFile = func(lanes *os.Root, name string, src *os.File) error {
		mu.Lock()
		calls++
		mu.Unlock()
		_ = lanes.WriteFile(name, []byte("half"), 0o600) // what a failed clone may leave
		return errors.New("this file system cannot clone")
	}
	e := newLaneEnv(t, files, nil)
	l := e.create(t, laneTask, "codex-1")
	if got := treeOf(t, l.Path); !maps.Equal(got, files) {
		t.Fatalf("after a failed clone the lane holds %v", got)
	}
	if calls < 1 || calls > laneWorkers {
		t.Errorf("a clone was tried %d times; cloning stops at the first failure", calls)
	}
	if m := e.eventsOf(domain.EvtLaneCreated)[0].Details["method"]; m != "copy" {
		t.Errorf("method %q", m)
	}

	cloneFile = byCopy
	l = e.create(t, laneTask, "opus")
	if got := treeOf(t, l.Path); !maps.Equal(got, files) {
		t.Fatalf("cloned lane %v", got)
	}
	if m := e.eventsOf(domain.EvtLaneCreated)[1].Details["method"]; m != "clone" {
		t.Errorf("method %q", m)
	}

	// A file changed after the snapshot and before its clone: the baseline
	// holds what the clone holds.
	cloneFile = func(lanes *os.Root, name string, src *os.File) error {
		if strings.HasSuffix(filepath.ToSlash(name), "c/d.txt") {
			if err := os.WriteFile(filepath.Join(e.root, "c", "d.txt"), []byte("changed since"), 0o600); err != nil {
				return err
			}
		}
		return byCopy(lanes, name, src)
	}
	addTask(t, e.store, "TASK-002", domain.TaskImplementing, time.Now(), nil)
	l = e.create(t, "TASK-002", "codex-1")
	base, err := e.mgr.Baseline("TASK-002", "codex-1")
	if err != nil {
		t.Fatal(err)
	}
	lane := readFile(t, l.Path, "c/d.txt")
	if lane != "changed since" || base.Entries["c/d.txt"].Hash != HashOf([]byte(lane)) ||
		base.Entries["a.txt"].Hash != HashOf([]byte("a")) || !e.blobs.Has(HashOf([]byte(lane))) {
		t.Errorf("the lane holds %q; baseline %+v", lane, base.Entries["c/d.txt"])
	}

	// Clones that work at first and then fail.
	calls = 0
	cloneFile = func(lanes *os.Root, name string, src *os.File) error {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n > 1 {
			return errors.New("out of clones")
		}
		return byCopy(lanes, name, src)
	}
	l = e.create(t, "TASK-002", "opus")
	files["c/d.txt"] = "changed since"
	if got := treeOf(t, l.Path); !maps.Equal(got, files) {
		t.Fatalf("lane %v", got)
	}
	if m := e.eventsOf(domain.EvtLaneCreated)[3].Details["method"]; m != "clone and copy" {
		t.Errorf("method %q", m)
	}
}

// TestLaneRefusals: no lane is made, and nothing is written, while lanes
// are off, for a mode not built, without a blob store, for a name that
// cannot name a folder, or for an agent whose lane would share another's
// folder on a system that ignores case.
func TestLaneRefusals(t *testing.T) {
	c := context.Background()
	for _, tc := range []struct {
		name  string
		tweak func(*LaneOptions)
		want  error
	}{
		{"off", func(o *LaneOptions) { o.Enabled = false }, errLanesOff},
		{"git-worktree", func(o *LaneOptions) { o.Mode = "git-worktree" }, ports.ErrNotImplemented},
		{"no blobs", func(o *LaneOptions) { o.Blobs = nil }, nil},
	} {
		e := newLaneEnv(t, map[string]string{"a.txt": "a"}, tc.tweak)
		_, err := e.mgr.Create(c, laneTask, "codex-1")
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if present(t, e.lanes()) {
			t.Errorf("%s: the lanes folder was made", tc.name)
		}
	}

	e := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
	bad := []struct {
		task  domain.TaskID
		agent domain.AgentID
	}{{"../x", "a"}, {"a/b", "a"}, {"x.", "a"}, {"", "a"}, {"-x", "a"}, {laneTask, "../a"}, {laneTask, "a\\b"},
		{laneTask, "human"}, {laneTask, "x.baseline.json.gz"}, {laneTask, "X.Baseline.JSON.gz"}, {laneTask, "a b"},
		{laneTask, ""}, {laneTask, domain.AgentID(strings.Repeat("a", 65))}, {laneTask, "a."}}
	if runtime.GOOS == "windows" {
		bad = append(bad, struct {
			task  domain.TaskID
			agent domain.AgentID
		}{"CON", "a"}, struct {
			task  domain.TaskID
			agent domain.AgentID
		}{laneTask, "nul"})
	}
	for _, b := range bad {
		if _, err := e.mgr.Create(c, b.task, b.agent); err == nil {
			t.Errorf("%q/%q was made", b.task, b.agent)
		}
		if err := e.mgr.Remove(c, b.task, b.agent); err == nil {
			t.Errorf("%q/%q was removed", b.task, b.agent)
		}
	}
	if present(t, e.lanes()) {
		t.Error("a refused name made the lanes folder")
	}
	e.create(t, laneTask, "codex-1")
	if _, err := e.mgr.Create(c, laneTask, "CODEX-1"); !errors.Is(err, ports.ErrAlreadyExists) {
		t.Errorf("an agent whose name differs in case only: %v", err)
	}
	if err := e.mgr.Remove(c, laneTask, "codex-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.mgr.Create(c, laneTask, "CODEX-1"); err != nil {
		t.Errorf("once the other lane is removed: %v", err)
	}
}

// failingLanes records no lane.
type failingLanes struct{ ports.LaneRepository }

func (failingLanes) Create(context.Context, *domain.Lane) error {
	return errors.New("the store is full")
}

// TestLaneThatCannotBeRecordedIsDeleted: a lane made but not recorded is
// deleted, folder and baseline, and not announced.
func TestLaneThatCannotBeRecordedIsDeleted(t *testing.T) {
	e := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
	failing := *e.store
	failing.Lanes = failingLanes{e.store.Lanes}
	o := e.opts
	o.Store = &failing
	m := NewLaneManager(o)
	if _, err := m.Create(context.Background(), laneTask, "codex-1"); err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("Create: %v", err)
	}
	if p := e.lanePath(laneTask, "codex-1"); present(t, p) || present(t, p+baselineSuffix) ||
		len(e.eventsOf(domain.EvtLaneCreated)) != 0 {
		t.Fatal("the lane that could not be recorded is left")
	}
	// What a make cut short left at the lane's place is cleared by the next.
	writeTree(t, e.lanePath(laneTask, "codex-1"), map[string]string{"debris.txt": "x"})
	l := e.create(t, laneTask, "codex-1")
	if got := treeOf(t, l.Path); !maps.Equal(got, map[string]string{"a.txt": "a"}) {
		t.Fatalf("lane %v", got)
	}
}

// TestLaneClaims: a lane is worked on by one make or remove at a time, and
// a task's folder is cleared away only while none of its lanes is.
func TestLaneClaims(t *testing.T) {
	m := NewLaneManager(LaneOptions{Root: t.TempDir()})
	ra, err := m.claim("T", "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.claim("T", "a"); !errors.Is(err, errLaneBusy) {
		t.Fatalf("the same lane twice: %v", err)
	}
	if _, err := m.claim("T", ""); !errors.Is(err, errLaneBusy) {
		t.Fatalf("the task's folder while a lane is busy: %v", err)
	}
	rb, err := m.claim("T", "b")
	if err != nil {
		t.Fatal(err)
	}
	ro, err := m.claim("U", "a")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	busy := m.taskBusy("T", "a")
	m.mu.Unlock()
	if !busy {
		t.Error("another lane of the task is busy")
	}
	ra()
	rb()
	m.mu.Lock()
	busy = m.taskBusy("T", "a")
	m.mu.Unlock()
	if busy {
		t.Error("no other lane of the task is busy")
	}
	rt, err := m.claim("T", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.claim("T", "c"); !errors.Is(err, errLaneBusy) {
		t.Fatalf("a lane while its task's folder is cleared: %v", err)
	}
	rt()
	ro()
	if _, err := m.claim("T", "c"); err != nil {
		t.Fatal(err)
	}
}

// TestLaneReusesTheCallersSnapshot: a lane's snapshot reuses the hashes of
// a newer snapshot its caller hands it, reading only what changed since.
func TestLaneReusesTheCallersSnapshot(t *testing.T) {
	var latest *Manifest
	e := newLaneEnv(t, map[string]string{"a.txt": "a", "d/b.txt": "b"}, func(o *LaneOptions) {
		o.Latest = func() *Manifest { return latest }
	})
	latest = scan(t, e.root, ScanOptions{RespectGitignore: true, Blobs: e.blobs})
	writeTree(t, e.root, map[string]string{"d/b.txt": "changed"})
	var read []string
	onHash = func(rel string) { read = append(read, rel) }
	defer func() { onHash = nil }()
	l := e.create(t, laneTask, "codex-1")
	if !slices.Equal(read, []string{"d/b.txt"}) {
		t.Errorf("the lane's snapshot read %v", read)
	}
	if got := treeOf(t, l.Path); !maps.Equal(got, map[string]string{"a.txt": "a", "d/b.txt": "changed"}) {
		t.Errorf("lane %v", got)
	}
}
