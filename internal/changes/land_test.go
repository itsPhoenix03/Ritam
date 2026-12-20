package changes

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// landEnv is a workspace with lanes, a monitor that lands their change
// sets, and what the monitor told of each landing.
type landEnv struct {
	*laneEnv
	m     *Monitor
	lanes map[domain.AgentID]*domain.Lane
	// protected is what the monitor is told no landing may write.
	protected map[string]string
	tweak     func(*MonitorOptions)

	hookMu    sync.Mutex
	landed    []landCall
	notLanded []landCall
}

type landCall struct {
	cs  *domain.ChangeSet
	rep ports.LandReport
}

func newLandEnv(t *testing.T, files map[string]string, tweak func(*MonitorOptions)) *landEnv {
	t.Helper()
	e := &landEnv{laneEnv: newLaneEnv(t, files, nil), lanes: map[domain.AgentID]*domain.Lane{}, tweak: tweak}
	e.m = e.monitor(t)
	return e
}

// monitor builds a monitor on the environment, as a restart would.
func (e *landEnv) monitor(t *testing.T) *Monitor {
	t.Helper()
	o := MonitorOptions{Root: e.root, Enabled: true, SerializeWriters: true,
		Scan: ScanOptions{RespectGitignore: true}, Blobs: e.blobs, Store: e.store,
		StateDir:   filepath.Join(e.root, ".ritam", "changes"),
		JournalDir: filepath.Join(e.root, ".ritam", "journal"),
		Baseline:   e.mgr.Baseline,
		Lanes:      func() (*LaneManager, error) { return e.mgr, nil },
		Protected: func(context.Context, *domain.ChangeSet) (map[string]string, error) {
			return e.protected, nil
		},
		OnLanded: func(cs *domain.ChangeSet, rep ports.LandReport) {
			e.hookMu.Lock()
			defer e.hookMu.Unlock()
			e.landed = append(e.landed, landCall{cs, rep})
		},
		OnNotLanded: func(cs *domain.ChangeSet, rep ports.LandReport) {
			e.hookMu.Lock()
			defer e.hookMu.Unlock()
			e.notLanded = append(e.notLanded, landCall{cs, rep})
		},
	}
	if e.tweak != nil {
		e.tweak(&o)
	}
	m := NewMonitor(o)
	if err := m.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m
}

func (e *landEnv) calls() (landed, notLanded []landCall) {
	e.hookMu.Lock()
	defer e.hookMu.Unlock()
	return slices.Clone(e.landed), slices.Clone(e.notLanded)
}

// lane is agent's lane, made the first time it is asked for.
func (e *landEnv) lane(t *testing.T, agent domain.AgentID) *domain.Lane {
	t.Helper()
	if l, ok := e.lanes[agent]; ok {
		return l
	}
	l := e.create(t, laneTask, agent)
	e.lanes[agent] = l
	return l
}

// change writes files into agent's lane and removes those named, in a
// writing turn there, and returns the change set it stored, approved.
func (e *landEnv) change(t *testing.T, agent domain.AgentID, files map[string]string, remove ...string) *domain.ChangeSet {
	t.Helper()
	l := e.lane(t, agent)
	turn := begin(t, e.m, inLane(laneTask, agent, "", l.Path))
	writeTree(t, l.Path, files)
	for _, r := range remove {
		removeFile(t, l.Path, r)
	}
	cs := end(t, turn)
	if cs == nil {
		t.Fatal("the lane's turn stored nothing")
	}
	return e.setChange(t, cs.ID, domain.ChangeApproved)
}

// setChange moves a change set to state, as the gates will.
func (e *landEnv) setChange(t *testing.T, id domain.ChangeSetID, state domain.ChangeState) *domain.ChangeSet {
	t.Helper()
	cs := storedSet(t, e.laneEnv, id)
	cs.State = state
	if err := e.store.ChangeSets.Update(context.Background(), cs); err != nil {
		t.Fatal(err)
	}
	return storedSet(t, e.laneEnv, id)
}

func (e *landEnv) land(t *testing.T, id domain.ChangeSetID) (ports.LandReport, error) {
	t.Helper()
	return e.m.Land(context.Background(), storedSet(t, e.laneEnv, id))
}

func (e *landEnv) journals(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(e.root, ".ritam", "journal", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// wsTree is the workspace's files, ritam's own folder left out.
func (e *landEnv) wsTree(t *testing.T) map[string]string {
	t.Helper()
	tree := treeOf(t, e.root)
	for p := range tree {
		if strings.HasPrefix(p, ".ritam/") {
			delete(tree, p)
		}
	}
	return tree
}

// stopLandingAt makes the next landing stop as a crash would before the
// forward step at index at, and is undone when the test ends.
func stopLandingAt(t *testing.T, at int) {
	t.Helper()
	onLandStep = func(jn *Journal, i int) bool { return jn.State == JournalApplying && i == at }
	t.Cleanup(func() { onLandStep = nil })
}

const goBase = "package f\n\nfunc one() int {\n\treturn 1\n}\n\nfunc two() int {\n\treturn 2\n}\n"

// TestLandFastForward: a change set whose files the workspace did not
// change lands as the lane has them: written, added in a new folder,
// deleted, renamed. The change set is landed, the lane active again, no
// journal is left, OnLanded is told what was done, and what the landing
// wrote is not taken for a change made between turns.
func TestLandFastForward(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "moved\n", "gone.txt": "bye\n", "keep.txt": "k\n"}, nil)
	l := e.lane(t, "codex-1")
	if err := os.Rename(filepath.Join(l.Path, "b.txt"), filepath.Join(l.Path, "c.txt")); err != nil {
		t.Fatal(err)
	}
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "a, changed\n", "new/n.txt": "new\n"}, "gone.txt")
	if !slices.Contains(filePaths(cs), "rename c.txt") {
		t.Fatalf("the lane's set is %v, with no rename", filePaths(cs))
	}
	before := len(e.externals(t))

	rep, err := e.land(t, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.Written, []string{"a.txt", "c.txt", "new/n.txt"}) ||
		!slices.Equal(rep.Removed, []string{"b.txt", "gone.txt"}) || len(rep.Merged)+len(rep.Already)+len(rep.Conflicts) != 0 {
		t.Fatalf("report %+v", rep)
	}
	want := map[string]string{"a.txt": "a, changed\n", "c.txt": "moved\n", "new/n.txt": "new\n", "keep.txt": "k\n"}
	if got := e.wsTree(t); !mapsEqual(got, want) {
		t.Fatalf("workspace %v, want %v", got, want)
	}
	if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeLanded {
		t.Fatalf("the change set is %s", got.State)
	}
	if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive {
		t.Fatalf("the lane is %s", st)
	}
	if j := e.journals(t); len(j) != 0 {
		t.Fatalf("journals left: %v", j)
	}
	landed, notLanded := e.calls()
	if len(landed) != 1 || landed[0].cs.State != domain.ChangeLanded || landed[0].rep.Landed() != 5 || len(notLanded) != 0 {
		t.Fatalf("told %+v and %+v", landed, notLanded)
	}
	// A writing turn in the workspace finds nothing changed since.
	turn := begin(t, e.m, writing(laneTask, "opus", "TURN-W"))
	if cs := end(t, turn); cs != nil {
		t.Fatalf("the turn after the landing stored %v", filePaths(cs))
	}
	if n := len(e.externals(t)); n != before {
		t.Fatalf("the landing was taken for %d changes made between turns", n-before)
	}
	if _, err := e.land(t, cs.ID); err == nil || !strings.Contains(err.Error(), "landed already") {
		t.Fatalf("landing it again: %v", err)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// TestLandMerged: a text file both the lane and the workspace changed, in
// different places, gets both changes; the workspace's change, made
// between turns, is recorded as its own first.
func TestLandMerged(t *testing.T) {
	e := newLandEnv(t, map[string]string{"f.go": goBase}, nil)
	cs := e.change(t, "codex-1", map[string]string{"f.go": strings.Replace(goBase, "return 1", "return 10", 1)})
	end(t, begin(t, e.m, writing(laneTask, "opus", "TURN-0")))
	writeTree(t, e.root, map[string]string{"f.go": strings.Replace(goBase, "return 2", "return 20", 1)})

	rep, err := e.land(t, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.Merged, []string{"f.go"}) || len(rep.Written) != 0 {
		t.Fatalf("report %+v", rep)
	}
	want := strings.Replace(strings.Replace(goBase, "return 1", "return 10", 1), "return 2", "return 20", 1)
	if got := readFile(t, e.root, "f.go"); got != want {
		t.Fatalf("merged file:\n%s", got)
	}
	ext := e.externals(t)
	if len(ext) != 1 || !slices.Equal(filePaths(ext[0]), []string{"modify f.go"}) {
		t.Fatalf("the workspace's own change was not recorded first: %d sets", len(ext))
	}
	turn := begin(t, e.m, writing(laneTask, "opus", "TURN-W"))
	if cs := end(t, turn); cs != nil || len(e.externals(t)) != 1 {
		t.Fatal("the merged file was taken for a change made between turns")
	}
}

// TestLandTwoLanesEditingOneFile is the acceptance: two lanes edit
// different functions of one file; landing the first, then the second,
// leaves a file with both edits, and neither is a conflict.
func TestLandTwoLanesEditingOneFile(t *testing.T) {
	e := newLandEnv(t, map[string]string{"f.go": goBase}, nil)
	e.lane(t, "codex-1")
	e.lane(t, "opus")
	a := e.change(t, "codex-1", map[string]string{"f.go": strings.Replace(goBase, "return 1", "return 10", 1)})
	b := e.change(t, "opus", map[string]string{"f.go": strings.Replace(goBase, "return 2", "return 20", 1)})

	ra, err := e.land(t, a.ID)
	if err != nil || !slices.Equal(ra.Written, []string{"f.go"}) {
		t.Fatalf("landing the first: %+v, %v", ra, err)
	}
	rb, err := e.land(t, b.ID)
	if err != nil || !slices.Equal(rb.Merged, []string{"f.go"}) || len(rb.Conflicts) != 0 {
		t.Fatalf("landing the second: %+v, %v", rb, err)
	}
	want := strings.Replace(strings.Replace(goBase, "return 1", "return 10", 1), "return 2", "return 20", 1)
	if got := readFile(t, e.root, "f.go"); got != want {
		t.Fatalf("the file:\n%s", got)
	}
	for _, id := range []domain.ChangeSetID{a.ID, b.ID} {
		if got := storedSet(t, e.laneEnv, id); got.State != domain.ChangeLanded {
			t.Fatalf("%s is %s", id, got.State)
		}
	}
	if _, notLanded := e.calls(); len(notLanded) != 0 {
		t.Fatalf("a conflict was reported: %+v", notLanded)
	}
}

// TestLandConflictAllOrNothing: one file in conflict lands nothing, the
// files that would merge cleanly included. The change set is conflicted,
// the lane active again, OnNotLanded told which file and why, the error is
// ErrLandConflict, no journal is left, and the change set lands no more.
func TestLandConflictAllOrNothing(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "one\ntwo\n"}, nil)
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "a, changed\n", "b.txt": "one\nlane\n"})
	writeTree(t, e.root, map[string]string{"b.txt": "one\nworkspace\n"})
	was := e.wsTree(t)

	rep, err := e.land(t, cs.ID)
	if !errors.Is(err, ports.ErrLandConflict) {
		t.Fatalf("err %v", err)
	}
	if !slices.Equal(rep.Conflicts, []string{"b.txt"}) || rep.Reason["b.txt"] != "both changed line 2" || rep.Landed() != 0 {
		t.Fatalf("report %+v", rep)
	}
	if got := e.wsTree(t); !mapsEqual(got, was) {
		t.Fatalf("the workspace changed: %v", got)
	}
	if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeConflicted {
		t.Fatalf("the change set is %s", got.State)
	}
	if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive {
		t.Fatalf("the lane is %s", st)
	}
	landed, notLanded := e.calls()
	if len(landed) != 0 || len(notLanded) != 1 || notLanded[0].cs.State != domain.ChangeConflicted ||
		!slices.Equal(notLanded[0].rep.Conflicts, []string{"b.txt"}) {
		t.Fatalf("told %+v and %+v", landed, notLanded)
	}
	if j := e.journals(t); len(j) != 0 {
		t.Fatalf("journals left: %v", j)
	}
	if _, err := e.land(t, cs.ID); err == nil || errors.Is(err, ports.ErrLandConflict) {
		t.Fatalf("a conflicted change set was landed again: %v", err)
	}
}

// TestLandDecidesEachFile goes through the landing table, one file at a
// time: what the workspace did to it since the lane was made, what the
// lane did, and what the landing does.
func TestLandDecidesEachFile(t *testing.T) {
	big := strings.Repeat("a line of a large file\n", 4)
	cases := []struct {
		name  string
		files map[string]string
		// ws is what the workspace changes, rm what it removes; lane and
		// laneRm the same in the lane.
		ws, lane     map[string]string
		wsRm, laneRm []string
		small        bool
		want         string // written, already, merged, removed, or the conflict's reason
		content      string // f's content after, "" for none
	}{
		{name: "only the lane changed it", files: map[string]string{"f": "x\n"},
			lane: map[string]string{"f": "y\n"}, want: "written", content: "y\n"},
		{name: "both changed it alike", files: map[string]string{"f": "x\n"},
			ws: map[string]string{"f": "y\n"}, lane: map[string]string{"f": "y\n"}, want: "already", content: "y\n"},
		{name: "text changed on both sides apart", files: map[string]string{"f": "1\n2\n3\n4\n5\n"},
			ws: map[string]string{"f": "one\n2\n3\n4\n5\n"}, lane: map[string]string{"f": "1\n2\n3\n4\nfive\n"},
			want: "merged", content: "one\n2\n3\n4\nfive\n"},
		{name: "text changed on both sides on one line", files: map[string]string{"f": "1\n2\n3\n"},
			ws: map[string]string{"f": "1\nws\n3\n"}, lane: map[string]string{"f": "1\nlane\n3\n"},
			want: "both changed line 2", content: "1\nws\n3\n"},
		{name: "both added lines at one place", files: map[string]string{"f": "1\n2\n"},
			ws: map[string]string{"f": "1\n2\nws\n"}, lane: map[string]string{"f": "1\n2\nlane\n"},
			want: "both added lines after line 2", content: "1\n2\nws\n"},
		{name: "binary changed on both sides", files: map[string]string{"f": "bin\x00ary"},
			ws: map[string]string{"f": "bin\x00ws"}, lane: map[string]string{"f": "bin\x00lane"},
			want: "changed on both sides, and binary", content: "bin\x00ws"},
		{name: "too large changed on both sides", files: map[string]string{"f": big}, small: true,
			ws: map[string]string{"f": big + "ws\n"}, lane: map[string]string{"f": "lane\n" + big},
			want: "changed on both sides, and too large to merge", content: big + "ws\n"},
		{name: "too large changed in the lane only", files: map[string]string{"f": big}, small: true,
			lane: map[string]string{"f": big + "lane\n"}, want: "written", content: big + "lane\n"},
		{name: "deleted in the workspace, modified in the lane", files: map[string]string{"f": "x\n"},
			wsRm: []string{"f"}, lane: map[string]string{"f": "y\n"},
			want: "deleted in the workspace, and changed in the lane"},
		{name: "modified in the workspace, deleted in the lane", files: map[string]string{"f": "x\n"},
			ws: map[string]string{"f": "y\n"}, laneRm: []string{"f"},
			want: "deleted in the lane, and changed in the workspace", content: "y\n"},
		{name: "deleted on both sides", files: map[string]string{"f": "x\n", "g": "g\n"},
			wsRm: []string{"f"}, laneRm: []string{"f"}, want: "already"},
		{name: "deleted in the lane only", files: map[string]string{"f": "x\n"},
			laneRm: []string{"f"}, want: "removed"},
		{name: "added on both sides apart", files: map[string]string{"g": "g\n"},
			ws: map[string]string{"f": "ws\n"}, lane: map[string]string{"f": "lane\n"},
			want: "added in the workspace too, with other content or permissions", content: "ws\n"},
		{name: "a folder in the workspace where the lane adds a file", files: map[string]string{"g": "g\n"},
			ws: map[string]string{"f/inner": "x\n"}, lane: map[string]string{"f": "lane\n"},
			want: "not a file in the workspace"},
		{name: "added on both sides alike", files: map[string]string{"g": "g\n"},
			ws: map[string]string{"f": "same\n"}, lane: map[string]string{"f": "same\n"}, want: "already", content: "same\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var tweak func(*MonitorOptions)
			if c.small {
				tweak = func(o *MonitorOptions) { o.Scan.MaxFileBytes = 32 }
			}
			e := newLandEnv(t, c.files, tweak)
			cs := e.change(t, "codex-1", c.lane, c.laneRm...)
			writeTree(t, e.root, c.ws)
			for _, r := range c.wsRm {
				removeFile(t, e.root, r)
			}
			rep, err := e.land(t, cs.ID)
			got := ""
			switch {
			case slices.Contains(rep.Written, "f"):
				got = "written"
			case slices.Contains(rep.Merged, "f"):
				got = "merged"
			case slices.Contains(rep.Already, "f"):
				got = "already"
			case slices.Contains(rep.Removed, "f"):
				got = "removed"
			case slices.Contains(rep.Conflicts, "f"):
				got = rep.Reason["f"]
				if !errors.Is(err, ports.ErrLandConflict) {
					t.Fatalf("a conflict's error is %v", err)
				}
			}
			if got != c.want || slices.Contains(rep.Conflicts, "f") != (err != nil) {
				t.Fatalf("got %q (%v), want %q; report %+v", got, err, c.want, rep)
			}
			switch content, there := readFileIfAny(e.root, "f"); {
			case c.content == "" && there:
				t.Fatalf("f is %q, want none", content)
			case c.content != "" && content != c.content:
				t.Fatalf("f is %q, want %q", content, c.content)
			}
		})
	}
}

func readFileIfAny(root, rel string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	return string(data), err == nil
}

// TestLandAFileChangedWhileItLands: a file someone changes after the
// landing decided on it, before its step, stops the landing at that step:
// the steps made are taken back, the file someone changed is left as they
// made it, and the change set is conflicted.
func TestLandAFileChangedWhileItLands(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}, nil)
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "b.txt": "B\n", "c.txt": "C\n"})
	onLandStep = func(jn *Journal, i int) bool {
		if jn.State == JournalApplying && i == 2 {
			writeTree(t, e.root, map[string]string{jn.Steps[2].Path: "someone else\n"})
		}
		return false
	}
	t.Cleanup(func() { onLandStep = nil })

	rep, err := e.land(t, cs.ID)
	if !errors.Is(err, ports.ErrLandConflict) || !slices.Equal(rep.Conflicts, []string{"c.txt"}) ||
		rep.Reason["c.txt"] != "changed while the landing ran" || rep.Landed() != 0 {
		t.Fatalf("report %+v, %v", rep, err)
	}
	want := map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "someone else\n"}
	if got := e.wsTree(t); !mapsEqual(got, want) {
		t.Fatalf("workspace %v, want %v", got, want)
	}
	if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeConflicted {
		t.Fatalf("the change set is %s", got.State)
	}
	if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive {
		t.Fatalf("the lane is %s", st)
	}
	if j := e.journals(t); len(j) != 0 {
		t.Fatalf("journals left: %v", j)
	}
}

// TestLandRefusesProtected: a path ritam or the human protects, or one
// ritam never writes, lands nothing, the rest of the change included; with
// nothing to check the paths, nothing lands at all.
func TestLandRefusesProtected(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n", "CLAUDE.md": "rules\n"}, nil)
	e.protected = map[string]string{"CLAUDE.md": "a file ritam protects"}
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "CLAUDE.md": "other rules\n"})
	rep, err := e.land(t, cs.ID)
	if !errors.Is(err, ports.ErrLandConflict) || !slices.Equal(rep.Conflicts, []string{"CLAUDE.md"}) ||
		rep.Reason["CLAUDE.md"] != "protected: a file ritam protects" {
		t.Fatalf("report %+v, %v", rep, err)
	}
	if readFile(t, e.root, "a.txt") != "a\n" || readFile(t, e.root, "CLAUDE.md") != "rules\n" {
		t.Fatal("a refused landing wrote the workspace")
	}

	e2 := newLandEnv(t, map[string]string{"a.txt": "a\n"}, func(o *MonitorOptions) { o.Protected = nil })
	cs2 := e2.change(t, "codex-1", map[string]string{"a.txt": "A\n"})
	if _, err := e2.land(t, cs2.ID); err == nil || errors.Is(err, ports.ErrLandConflict) {
		t.Fatalf("a landing nothing checks: %v", err)
	}
	if got := storedSet(t, e2.laneEnv, cs2.ID); got.State != domain.ChangeApproved || readFile(t, e2.root, "a.txt") != "a\n" {
		t.Fatalf("a landing nothing checks moved the change set to %s or wrote the workspace", got.State)
	}

	p := newLandEnv(t, map[string]string{"a.txt": "a\n"}, nil)
	plan := p.m.plan(&domain.ChangeSet{ID: "CS-009", Files: []domain.FileChange{
		{Path: ".git/config", Op: domain.FileAdded, NewHash: HashOf([]byte("x")), NewSize: 1, NewMode: 0o644}}},
		mustRoot(t, p.root), &Manifest{Entries: map[string]Entry{}}, nil)
	if !slices.Equal(plan.rep.Conflicts, []string{".git/config"}) || !strings.Contains(plan.rep.Reason[".git/config"], "not a path") {
		t.Fatalf("a path ritam never writes: %+v", plan.rep)
	}
}

func mustRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// TestLandRefusesWhatDoesNotLand: a change set that is not a lane's, or
// is not approved, is refused, and stays as it is: the lane's own when it
// is captured, landed, reverted, superseded or conflicted, one whose lane
// is removed, and one whose root is not its lane's.
func TestLandRefusesWhatDoesNotLand(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n"}, nil)
	turn := begin(t, e.m, writing(laneTask, "opus", "TURN-W"))
	writeTree(t, e.root, map[string]string{"w.txt": "w\n"})
	shared := end(t, turn)
	e.setChange(t, shared.ID, domain.ChangeApproved)
	if _, err := e.land(t, shared.ID); err == nil || !strings.Contains(err.Error(), "not a lane's change") {
		t.Fatalf("a workspace change set: %v", err)
	}
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n"})
	for _, state := range []domain.ChangeState{domain.ChangeCaptured, domain.ChangeChecked, domain.ChangeLanded,
		domain.ChangeReverted, domain.ChangeSuperseded, domain.ChangeConflicted, domain.ChangeRejected} {
		e.setChange(t, cs.ID, state)
		if _, err := e.land(t, cs.ID); err == nil {
			t.Fatalf("a %s change set landed", state)
		}
		if got := storedSet(t, e.laneEnv, cs.ID); got.State != state {
			t.Fatalf("a refused %s change set became %s", state, got.State)
		}
	}
	e.setChange(t, cs.ID, domain.ChangeApproved)
	e.setState(t, laneTask, "codex-1", domain.LaneRemoved)
	if _, err := e.land(t, cs.ID); err == nil || !strings.Contains(err.Error(), "no change lands from it") {
		t.Fatalf("a change set of a removed lane: %v", err)
	}
	if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeApproved || e.state(t, laneTask, "codex-1") != domain.LaneRemoved {
		t.Fatalf("a refused landing moved the change set to %s or the lane", got.State)
	}
	e.setState(t, laneTask, "codex-1", domain.LaneActive)
	moved := e.setChange(t, cs.ID, domain.ChangeApproved)
	moved.Root = e.root
	if err := e.store.ChangeSets.Update(context.Background(), moved); err != nil {
		t.Fatal(err)
	}
	if _, err := e.land(t, cs.ID); err == nil || !strings.Contains(err.Error(), "not of its lane") {
		t.Fatalf("a change set taken of another folder: %v", err)
	}
	if readFile(t, e.root, "a.txt") != "a\n" || e.state(t, laneTask, "codex-1") != domain.LaneActive {
		t.Fatal("a refused landing changed the workspace or the lane")
	}
	if _, err := (&Monitor{o: MonitorOptions{}}).Land(context.Background(), cs); !errors.Is(err, errOff) {
		t.Fatalf("with capture off: %v", err)
	}
}

// TestLandOneAtATime: a landing waits for the writer lock a writing turn
// holds; while it runs, no writing turn starts in the workspace, a second
// landing waits, the lane is landing and its agent's writing turn is
// refused, by the lane manager and by the monitor. A landing is refused
// while a writing turn runs in its lane, or in the workspace without the
// lock.
func TestLandOneAtATime(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, nil)
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n"})
	other := e.change(t, "opus", map[string]string{"b.txt": "B\n"})
	l := e.lane(t, "codex-1")

	// A writing turn in the workspace holds the lock: the landing waits.
	shared := begin(t, e.m, writing(laneTask, "opus", "TURN-W"))
	done := make(chan error, 1)
	pending := storedSet(t, e.laneEnv, cs.ID)
	go func() {
		_, err := e.m.Land(context.Background(), pending)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the landing did not wait for the writing turn: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	end(t, shared)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// While a landing runs.
	next := e.change(t, "codex-1", map[string]string{"a.txt": "AA\n"})
	var during []string
	onLandStep = func(jn *Journal, i int) bool {
		if jn.State != JournalApplying || i != 0 {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		if _, err := e.m.BeginTurn(ctx, writing(laneTask, "codex-1", "TURN-X")); !errors.Is(err, context.DeadlineExceeded) {
			during = append(during, "a writing turn in the workspace started: "+errString(err))
		}
		if _, err := e.m.Land(ctx, storedSet(t, e.laneEnv, next.ID)); !errors.Is(err, context.DeadlineExceeded) {
			during = append(during, "a second landing did not wait: "+errString(err))
		}
		if st := e.state(t, laneTask, "opus"); st != domain.LaneLanding {
			during = append(during, "the lane is "+string(st))
		}
		ol := e.lane(t, "opus")
		if _, err := e.m.BeginTurn(context.Background(), inLane(laneTask, "opus", "TURN-L", ol.Path)); err == nil {
			during = append(during, "the monitor began a writing turn in the landing lane")
		}
		if _, err := e.mgr.LaneFor(context.Background(), laneTask, "opus", true); err == nil {
			during = append(during, "the lane manager gave out the landing lane for a writing turn")
		}
		return false
	}
	t.Cleanup(func() { onLandStep = nil })
	if _, err := e.land(t, other.ID); err != nil {
		t.Fatal(err)
	}
	onLandStep = nil
	if len(during) > 0 {
		t.Fatal(strings.Join(during, "; "))
	}
	if st := e.state(t, laneTask, "opus"); st != domain.LaneActive {
		t.Fatalf("the lane after its landing is %s", st)
	}

	// A writing turn in the lane keeps its change from landing.
	running := begin(t, e.m, inLane(laneTask, "codex-1", "TURN-L", l.Path))
	if _, err := e.land(t, next.ID); !errors.Is(err, errLaneTurn) {
		t.Fatalf("with a turn in the lane: %v", err)
	}
	end(t, running)
	if _, err := e.land(t, next.ID); err != nil {
		t.Fatal(err)
	}

	// Writing turns that overlap hold no lock: the landing is refused.
	o := newLandEnv(t, map[string]string{"a.txt": "a\n"}, func(o *MonitorOptions) { o.SerializeWriters = false })
	ocs := o.change(t, "codex-1", map[string]string{"a.txt": "A\n"})
	turn := begin(t, o.m, writing(laneTask, "opus", "TURN-W"))
	if _, err := o.land(t, ocs.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("with an overlapping turn: %v", err)
	}
	end(t, turn)
	if _, err := o.land(t, ocs.ID); err != nil {
		t.Fatal(err)
	}
}

func errString(err error) string {
	if err == nil {
		return "no error"
	}
	return err.Error()
}

// TestLandUpdatesAuthorBaseline: once landed, the lane's baseline holds
// the lane's version of each file landed, merged ones included, so the
// lane's next change set holds only what it changed since. Another lane's
// baseline is left as it was.
func TestLandUpdatesAuthorBaseline(t *testing.T) {
	e := newLandEnv(t, map[string]string{"f.go": goBase, "gone.txt": "bye\n", "x.txt": "x\n"}, nil)
	e.lane(t, "opus")
	cs := e.change(t, "codex-1", map[string]string{"f.go": strings.Replace(goBase, "return 1", "return 10", 1),
		"new.txt": "new\n"}, "gone.txt")
	writeTree(t, e.root, map[string]string{"f.go": strings.Replace(goBase, "return 2", "return 20", 1)})
	otherBefore, err := e.mgr.Baseline(laneTask, "opus")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := e.land(t, cs.ID)
	if err != nil || !slices.Equal(rep.Merged, []string{"f.go"}) {
		t.Fatalf("%+v, %v", rep, err)
	}
	base, err := e.mgr.Baseline(laneTask, "codex-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := base.Entries["f.go"].Hash; got != HashOf([]byte(strings.Replace(goBase, "return 1", "return 10", 1))) {
		t.Fatalf("the baseline's f.go is %s, not the lane's", got)
	}
	if _, ok := base.Entries["gone.txt"]; ok || base.Entries["new.txt"].Hash != HashOf([]byte("new\n")) {
		t.Fatalf("the baseline's entries: %v", paths(base))
	}
	if len(Compare(otherBefore, mustBaseline(t, e, "opus"))) != 0 {
		t.Fatal("another lane's baseline changed")
	}

	l := e.lane(t, "codex-1")
	if cs := end(t, begin(t, e.m, inLane(laneTask, "codex-1", "TURN-2", l.Path))); cs != nil {
		t.Fatalf("a turn that changed nothing after the landing stored %v", filePaths(cs))
	}
	next := e.change(t, "codex-1", map[string]string{"x.txt": "x, changed\n"})
	if !slices.Equal(filePaths(next), []string{"modify x.txt"}) {
		t.Fatalf("the next change set holds %v", filePaths(next))
	}
	if rep, err := e.land(t, next.ID); err != nil || !slices.Equal(rep.Written, []string{"x.txt"}) {
		t.Fatalf("landing the next: %+v, %v", rep, err)
	}
	if got := readFile(t, e.root, "f.go"); !strings.Contains(got, "return 20") || !strings.Contains(got, "return 10") {
		t.Fatalf("the next landing undid the workspace's own change:\n%s", got)
	}
}

func mustBaseline(t *testing.T, e *landEnv, agent domain.AgentID) *Manifest {
	t.Helper()
	b, err := e.mgr.Baseline(laneTask, agent)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestLandCrashRecovery: a landing stopped part-way, as by a crash, leaves
// the workspace with part of the change, the lane landing and the
// journal; the next start finishes it from the journal: every file lands,
// the change set is landed, the lane active and its baseline moved on, the
// journal gone, OnLanded told, and nothing it wrote is taken for a change
// made between turns.
func TestLandCrashRecovery(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n", "f.go": goBase}, nil)
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "b.txt": "B\n",
		"f.go": strings.Replace(goBase, "return 1", "return 10", 1)}, "c.txt")
	writeTree(t, e.root, map[string]string{"f.go": strings.Replace(goBase, "return 2", "return 20", 1)})
	stopLandingAt(t, 2)
	if _, err := e.land(t, cs.ID); !errors.Is(err, errStopped) {
		t.Fatalf("the stopped landing: %v", err)
	}
	onLandStep = nil
	if readFile(t, e.root, "a.txt") != "A\n" || readFile(t, e.root, "b.txt") != "B\n" || !exists(e.root, "c.txt") {
		t.Fatal("the landing did not stop where it was told to")
	}
	if st := e.state(t, laneTask, "codex-1"); st != domain.LaneLanding || len(e.journals(t)) != 1 {
		t.Fatalf("after the stop the lane is %s, with journals %v", st, e.journals(t))
	}
	before := len(e.externals(t))

	e.m = e.monitor(t)
	want := map[string]string{"a.txt": "A\n", "b.txt": "B\n",
		"f.go": strings.Replace(strings.Replace(goBase, "return 1", "return 10", 1), "return 2", "return 20", 1)}
	if got := e.wsTree(t); !mapsEqual(got, want) {
		t.Fatalf("workspace %v, want %v", got, want)
	}
	if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeLanded {
		t.Fatalf("the change set is %s", got.State)
	}
	if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive || len(e.journals(t)) != 0 {
		t.Fatalf("the lane is %s, with journals %v", st, e.journals(t))
	}
	landed, _ := e.calls()
	if len(landed) != 1 || !slices.Equal(landed[0].rep.Merged, []string{"f.go"}) ||
		!slices.Equal(landed[0].rep.Removed, []string{"c.txt"}) {
		t.Fatalf("told %+v", landed)
	}
	if base := mustBaseline(t, e, "codex-1"); base.Entries["a.txt"].Hash != HashOf([]byte("A\n")) {
		t.Fatal("the lane's baseline was not moved on")
	}
	if cs := end(t, begin(t, e.m, writing(laneTask, "opus", "TURN-W"))); cs != nil || len(e.externals(t)) != before {
		t.Fatal("what the recovered landing wrote was taken for a change")
	}
}

// TestLandRecoveryTakesBack: a landing stopped while it was being taken
// back is taken back whole at the next start; one whose file someone
// changed while ritam was stopped is taken back, and its change set
// conflicted. Either way the lane is active again and no journal is left.
func TestLandRecoveryTakesBack(t *testing.T) {
	t.Run("stopped while taken back", func(t *testing.T) {
		e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}, nil)
		cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "b.txt": "B\n", "c.txt": "C\n"})
		onLandStep = func(jn *Journal, i int) bool {
			if jn.State == JournalApplying && i == 2 {
				writeTree(t, e.root, map[string]string{"c.txt": "someone else\n"})
			}
			return jn.State == JournalUndoing
		}
		t.Cleanup(func() { onLandStep = nil })
		if _, err := e.land(t, cs.ID); !errors.Is(err, errStopped) {
			t.Fatalf("the stopped landing: %v", err)
		}
		onLandStep = nil
		if readFile(t, e.root, "a.txt") != "A\n" {
			t.Fatal("the landing was not stopped while taken back")
		}
		e.m = e.monitor(t)
		want := map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "someone else\n"}
		if got := e.wsTree(t); !mapsEqual(got, want) {
			t.Fatalf("workspace %v, want %v", got, want)
		}
		if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeApproved {
			t.Fatalf("the change set is %s", got.State)
		}
		if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive || len(e.journals(t)) != 0 {
			t.Fatalf("the lane is %s, with journals %v", st, e.journals(t))
		}
	})
	t.Run("a file changed while stopped", func(t *testing.T) {
		// The journal says the two steps made are done, as one written
		// after them does; the second's file is changed while ritam is
		// stopped, and the third's is someone else's too.
		e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}, nil)
		cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "b.txt": "B\n", "c.txt": "C\n"})
		stopLandingAt(t, 2)
		if _, err := e.land(t, cs.ID); !errors.Is(err, errStopped) {
			t.Fatalf("the stopped landing: %v", err)
		}
		onLandStep = nil
		file := filepath.Join(e.root, ".ritam", "journal", "LAND-"+string(cs.ID)+".json")
		editJournal(t, file, func(jn *Journal) { jn.Steps[0].Done, jn.Steps[1].Done = true, true })
		writeTree(t, e.root, map[string]string{"b.txt": "someone else\n"})
		e.m = e.monitor(t)
		want := map[string]string{"a.txt": "a\n", "b.txt": "someone else\n", "c.txt": "c\n"}
		if got := e.wsTree(t); !mapsEqual(got, want) {
			t.Fatalf("workspace %v, want %v", got, want)
		}
		if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeConflicted {
			t.Fatalf("the change set is %s", got.State)
		}
		_, notLanded := e.calls()
		if len(notLanded) != 1 || !slices.Equal(notLanded[0].rep.Conflicts, []string{"b.txt"}) {
			t.Fatalf("told %+v", notLanded)
		}
		if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive || len(e.journals(t)) != 0 {
			t.Fatalf("the lane is %s, with journals %v", st, e.journals(t))
		}
	})
}

// TestLandRecoveryTakesBackWhatNoLongerLands: a landing stopped part-way
// whose change set is no longer approved when ritam starts again is taken
// back, the steps it made but had not marked done included.
func TestLandRecoveryTakesBackWhatNoLongerLands(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}, nil)
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "b.txt": "B\n", "c.txt": "C\n"})
	stopLandingAt(t, 2)
	if _, err := e.land(t, cs.ID); !errors.Is(err, errStopped) {
		t.Fatalf("the stopped landing: %v", err)
	}
	onLandStep = nil
	e.setChange(t, cs.ID, domain.ChangeSuperseded)
	e.m = e.monitor(t)
	want := map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}
	if got := e.wsTree(t); !mapsEqual(got, want) {
		t.Fatalf("workspace %v, want %v", got, want)
	}
	if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeSuperseded {
		t.Fatalf("the change set is %s", got.State)
	}
	if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive || len(e.journals(t)) != 0 {
		t.Fatalf("the lane is %s, with journals %v", st, e.journals(t))
	}
}

// TestALandingJournalIsCheckedBeforeReplay: a landing's journal sits where
// an agent can write. One with a step no landing of its change set makes
// is set aside, never replayed, and its change set conflicted, as the
// workspace may hold part of it; one whose lane is not landing is set
// aside too; a lane left landing with no journal is put back.
func TestALandingJournalIsCheckedBeforeReplay(t *testing.T) {
	t.Run("a forged step", func(t *testing.T) {
		e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, nil)
		cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "b.txt": "B\n"})
		stopLandingAt(t, 1)
		if _, err := e.land(t, cs.ID); !errors.Is(err, errStopped) {
			t.Fatalf("the stopped landing: %v", err)
		}
		onLandStep = nil
		evil, _, err := e.blobs.Put(strings.NewReader("evil\n"))
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(e.root, ".ritam", "journal", "LAND-"+string(cs.ID)+".json")
		editJournal(t, file, func(jn *Journal) { jn.Steps[1].Write = evil })
		e.m = e.monitor(t)
		if readFile(t, e.root, "b.txt") != "b\n" {
			t.Fatal("a forged step was replayed")
		}
		if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeConflicted {
			t.Fatalf("the change set is %s", got.State)
		}
		aside, _ := filepath.Glob(file + ".bad-*")
		if len(aside) != 1 || exists(e.root, ".ritam/journal/LAND-"+string(cs.ID)+".json") {
			t.Fatalf("the journal was not set aside: %v", e.journals(t))
		}
		if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive {
			t.Fatalf("the lane is %s", st)
		}
	})
	t.Run("no landing under way", func(t *testing.T) {
		e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, nil)
		cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "b.txt": "B\n"})
		stopLandingAt(t, 1)
		if _, err := e.land(t, cs.ID); !errors.Is(err, errStopped) {
			t.Fatalf("the stopped landing: %v", err)
		}
		onLandStep = nil
		e.setState(t, laneTask, "codex-1", domain.LaneActive)
		e.m = e.monitor(t)
		if readFile(t, e.root, "b.txt") != "b\n" {
			t.Fatal("a journal with no landing under way was replayed")
		}
		if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeApproved {
			t.Fatalf("the change set is %s", got.State)
		}
		file := filepath.Join(e.root, ".ritam", "journal", "LAND-"+string(cs.ID)+".json")
		if aside, _ := filepath.Glob(file + ".bad-*"); len(aside) != 1 {
			t.Fatalf("the journal was not set aside: %v", e.journals(t))
		}
	})
	t.Run("a lane left landing", func(t *testing.T) {
		e := newLandEnv(t, map[string]string{"a.txt": "a\n"}, nil)
		e.lane(t, "codex-1")
		e.setState(t, laneTask, "codex-1", domain.LaneLanding)
		e.m = e.monitor(t)
		if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive {
			t.Fatalf("the lane is %s", st)
		}
	})
}

func editJournal(t *testing.T, file string, edit func(*Journal)) {
	t.Helper()
	jn, err := loadJournal(file)
	if err != nil {
		t.Fatal(err)
	}
	edit(jn)
	data, err := json.Marshal(jn)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLandSkipsIgnoredFiles: a file .gitignore ignores, of which no copy
// was kept, is never written, and does not keep the rest from landing.
func TestLandSkipsIgnoredFiles(t *testing.T) {
	e := newLandEnv(t, map[string]string{".gitignore": "*.log\n", "a.txt": "a\n"}, nil)
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "run.log": "log\n"})
	rep, err := e.land(t, cs.ID)
	if err != nil || !slices.Equal(rep.Written, []string{"a.txt"}) || !slices.Equal(rep.Skipped, []string{"run.log"}) {
		t.Fatalf("%+v, %v", rep, err)
	}
	if exists(e.root, "run.log") || readFile(t, e.root, "a.txt") != "A\n" {
		t.Fatal("an ignored file was written, or the rest was not")
	}
}

// TestALandingThatCannotBeTakenBackLeavesItsJournal: a landing taken back
// after a file changed under it, whose undo then finds another file
// changed, stops there: the journal is left failed, for the human, named
// in the report; the change set is conflicted, the lane active, and the
// next start leaves the journal as it is.
func TestALandingThatCannotBeTakenBackLeavesItsJournal(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}, nil)
	cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n", "b.txt": "B\n", "c.txt": "C\n"})
	onLandStep = func(jn *Journal, i int) bool {
		switch {
		case jn.State == JournalApplying && i == 2:
			writeTree(t, e.root, map[string]string{"c.txt": "someone else\n"})
		case jn.State == JournalUndoing && i == 1:
			writeTree(t, e.root, map[string]string{"b.txt": "and another\n"})
		}
		return false
	}
	t.Cleanup(func() { onLandStep = nil })
	rep, err := e.land(t, cs.ID)
	onLandStep = nil
	if err == nil || errors.Is(err, ports.ErrLandConflict) || rep.Journal != "LAND-"+string(cs.ID) ||
		!slices.Equal(rep.Conflicts, []string{"b.txt", "c.txt"}) {
		t.Fatalf("report %+v, %v", rep, err)
	}
	file := filepath.Join(e.root, ".ritam", "journal", "LAND-"+string(cs.ID)+".json")
	jn, err := loadJournal(file)
	if err != nil || jn.State != JournalFailed {
		t.Fatalf("the journal: %+v, %v", jn, err)
	}
	if readFile(t, e.root, "a.txt") != "A\n" || readFile(t, e.root, "b.txt") != "and another\n" {
		t.Fatal("the undo did not stop where the file changed")
	}
	if got := storedSet(t, e.laneEnv, cs.ID); got.State != domain.ChangeConflicted {
		t.Fatalf("the change set is %s", got.State)
	}
	if st := e.state(t, laneTask, "codex-1"); st != domain.LaneActive {
		t.Fatalf("the lane is %s", st)
	}
	_, notLanded := e.calls()
	if len(notLanded) != 1 || notLanded[0].rep.Journal == "" {
		t.Fatalf("told %+v", notLanded)
	}
	e.m = e.monitor(t)
	if j := e.journals(t); len(j) != 1 || j[0] != file {
		t.Fatalf("the next start did not leave the journal: %v", j)
	}
}

// TestResolveDecidesContentAndPermissionsApart: content and permission
// bits each take the side that changed them; bits both changed apart
// conflict, and so does a text too long to merge.
func TestResolveDecidesContentAndPermissionsApart(t *testing.T) {
	m := NewMonitor(MonitorOptions{MaxDiffLines: 8})
	texts := map[string][]byte{}
	side := func(text string, perm uint32) landSide {
		h := HashOf([]byte(text))
		texts[h] = []byte(text)
		return landSide{hash: h, size: int64(len(text)), mode: fs.FileMode(perm)}
	}
	read := func(s landSide) ([]byte, bool) { data, ok := texts[s.hash]; return data, ok }
	base := side("1\n2\n3\n", 0o644)

	r, merged, why := m.resolve(base, side("1\n2\n3\n", 0o755), side("1\n2\nthree\n", 0o644), read)
	if why != "" || r.hash != HashOf([]byte("1\n2\nthree\n")) || r.perm() != 0o755 || merged != nil {
		t.Fatalf("the lane's content with the workspace's bits: %+v %q", r, why)
	}
	r, merged, why = m.resolve(base, side("one\n2\n3\n", 0o644), side("1\n2\nthree\n", 0o600), read)
	if why != "" || string(merged) != "one\n2\nthree\n" || r.perm() != 0o600 || r.hash != HashOf(merged) {
		t.Fatalf("a merge with the lane's bits: %+v %q %q", r, merged, why)
	}
	r, merged, why = m.resolve(base, side("one\n2\n3\n", 0o755), side("1\n2\nthree\n", 0o755), read)
	if why != "" || string(merged) != "one\n2\nthree\n" || r.perm() != 0o755 {
		t.Fatalf("bits both changed alike: %+v %q %q", r, merged, why)
	}
	if _, _, why = m.resolve(base, side("one\n2\n3\n", 0o755), side("1\n2\nthree\n", 0o600), read); why != "both changed its permissions" {
		t.Fatalf("bits both changed apart: %q", why)
	}
	long := side("1\n2\n3\n4\n5\n6\n", 0o644)
	if _, _, why = m.resolve(base, long, side("1\n2\nthree\n", 0o644), read); why != "changed on both sides, and too long to merge" {
		t.Fatalf("a text too long to merge: %q", why)
	}
	if _, _, why = m.resolve(base, side("1\n2\nthree\n", 0o644), long, read); why != "changed on both sides, and too long to merge" {
		t.Fatalf("a lane's text too long to merge: %q", why)
	}
}

// TestLandPlanRefusesWhatItCannotWrite: a path named twice, and a side
// that is not a file, conflict; so does a file whose lane baseline moved
// on since the change set was made.
func TestLandPlanRefusesWhatItCannotWrite(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n"}, nil)
	add := domain.FileChange{Path: "x", Op: domain.FileAdded, NewHash: HashOf([]byte("x")), NewSize: 1, NewMode: 0o644}
	link := domain.FileChange{Path: "l", Op: domain.FileAdded, NewHash: HashOf([]byte("t")), NewSize: 1,
		NewMode: uint32(fs.ModeSymlink | 0o777)}
	plan := e.m.plan(&domain.ChangeSet{ID: "CS-009", Files: []domain.FileChange{add, add, link}},
		mustRoot(t, e.root), &Manifest{Entries: map[string]Entry{}}, nil)
	if !slices.Equal(plan.rep.Conflicts, []string{"l", "x"}) || !strings.Contains(plan.rep.Reason["x"], "named twice") ||
		!strings.Contains(plan.rep.Reason["l"], "not a file") {
		t.Fatalf("report %+v", plan.rep)
	}

	cs := e.change(t, "codex-1", map[string]string{"a.txt": "A\n"})
	if err := e.mgr.landBaseline(laneTask, "codex-1", []landFile{{path: "a.txt",
		lane: landSide{hash: HashOf([]byte("moved\n")), size: 6, mode: 0o600}}}); err != nil {
		t.Fatal(err)
	}
	rep, err := e.land(t, cs.ID)
	if !errors.Is(err, ports.ErrLandConflict) || !strings.Contains(rep.Reason["a.txt"], "baseline changed") {
		t.Fatalf("a baseline moved on: %+v, %v", rep, err)
	}
}

// TestLandKeepsWhatItReplaces: before a journal runs, each content it
// replaces that no copy was kept of is kept from the workspace, and one
// that is no longer what the plan decided on conflicts.
func TestLandKeepsWhatItReplaces(t *testing.T) {
	e := newLandEnv(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, nil)
	writeTree(t, e.root, map[string]string{"a.txt": "kept now\n", "b.txt": "changed since\n"})
	p := &landPlan{jn: &Journal{Steps: []JournalStep{
		{Path: "a.txt", Expect: HashOf([]byte("kept now\n"))},
		{Path: "b.txt", Expect: HashOf([]byte("what the plan read\n"))},
	}}, rep: ports.LandReport{Reason: map[string]string{}}}
	e.m.keep(p, mustRoot(t, e.root), e.blobs, e.mgr, nil)
	if !e.blobs.Has(HashOf([]byte("kept now\n"))) {
		t.Fatal("the content a step replaces was not kept")
	}
	if !slices.Equal(p.rep.Conflicts, []string{"b.txt"}) || !strings.HasPrefix(p.rep.Reason["b.txt"], "changed while the landing ran") {
		t.Fatalf("report %+v", p.rep)
	}
}
