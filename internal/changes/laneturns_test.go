package changes

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// laneMonitor is a change monitor on e's workspace, store and blob store,
// reading the baselines of e's lanes.
func laneMonitor(t *testing.T, e *laneEnv) *Monitor {
	t.Helper()
	m := NewMonitor(MonitorOptions{Root: e.root, Enabled: true, SerializeWriters: true,
		Scan: ScanOptions{RespectGitignore: true}, Blobs: e.blobs, Store: e.store,
		StateDir: filepath.Join(e.root, ".ritam", "changes"), Baseline: e.mgr.Baseline})
	if err := m.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m
}

// inLane is a writing turn of agent on task run in lane.
func inLane(task domain.TaskID, agent domain.AgentID, turn domain.TurnID, lane string) ports.TurnScope {
	s := writing(task, agent, turn)
	s.Lane = lane
	return s
}

func storedSet(t *testing.T, e *laneEnv, id domain.ChangeSetID) *domain.ChangeSet {
	t.Helper()
	cs, err := e.store.ChangeSets.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

// TestLaneForMakesALaneOnlyForAWritingTurn: with lanes off no turn gets a
// lane. With them on, a turn that does not write gets none, and the first
// that writes gets one, at the agent's place under .ritam/lanes; from then
// on every turn of the agent on the task runs there, writing or not. A
// lane a change is landing from, or whose change landed, takes no writing
// turn. A lane whose folder is gone is made again for a writing turn and
// refuses any other; a removed one is made again for a writing turn only;
// a record pointing anywhere else is refused.
func TestLaneForMakesALaneOnlyForAWritingTurn(t *testing.T) {
	c := context.Background()
	off := newLaneEnv(t, map[string]string{"a.txt": "a"}, func(o *LaneOptions) { o.Enabled = false })
	if lane, err := off.mgr.LaneFor(c, laneTask, "codex-1", true); lane != "" || err != nil {
		t.Fatalf("lanes off: %q %v", lane, err)
	}
	if _, err := off.store.Lanes.Get(c, laneTask, "codex-1"); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("lanes off made a lane: %v", err)
	}

	e := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
	if lane, err := e.mgr.LaneFor(c, laneTask, "codex-1", false); lane != "" || err != nil {
		t.Fatalf("a turn that does not write: %q %v", lane, err)
	}
	if _, err := e.store.Lanes.Get(c, laneTask, "codex-1"); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("a turn that does not write made a lane: %v", err)
	}
	want := e.lanePath(laneTask, "codex-1")
	for i, wants := range []bool{true, true, false, true} {
		lane, err := e.mgr.LaneFor(c, laneTask, "codex-1", wants)
		if err != nil || !sameFolder(lane, want) {
			t.Fatalf("turn %d (writes %v): %q %v, want %s", i, wants, lane, err, want)
		}
	}
	if n := len(e.eventsOf(domain.EvtLaneCreated)); n != 1 {
		t.Fatalf("one lane for the task's life, %d made", n)
	}
	if readFile(t, want, "a.txt") != "a" {
		t.Fatal("the lane holds the workspace's files")
	}

	for _, state := range []domain.LaneState{domain.LaneLanding, domain.LaneFinished} {
		e.setState(t, laneTask, "codex-1", state)
		if _, err := e.mgr.LaneFor(c, laneTask, "codex-1", true); err == nil || !strings.Contains(err.Error(), string(state)) {
			t.Fatalf("a %s lane took a writing turn: %v", state, err)
		}
		if lane, err := e.mgr.LaneFor(c, laneTask, "codex-1", false); err != nil || !sameFolder(lane, want) {
			t.Fatalf("a %s lane refused a turn that does not write: %q %v", state, lane, err)
		}
	}
	e.setState(t, laneTask, "codex-1", domain.LaneActive)

	// The folder gone: refused, then made again for a writing turn.
	if err := os.RemoveAll(want); err != nil {
		t.Fatal(err)
	}
	if _, err := e.mgr.LaneFor(c, laneTask, "codex-1", false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a lane whose folder is gone, for a turn that does not write: %v", err)
	}
	lane, err := e.mgr.LaneFor(c, laneTask, "codex-1", true)
	if err != nil || !sameFolder(lane, want) || readFile(t, want, "a.txt") != "a" {
		t.Fatalf("a lane whose folder is gone is made again: %q %v", lane, err)
	}
	if rm := e.eventsOf(domain.EvtLaneRemoved); len(rm) != 1 || rm[0].Details["reason"] != "its folder was gone" {
		t.Fatalf("removed events %+v", rm)
	}

	// Removed: a turn that does not write runs in the workspace again.
	if err := e.mgr.Remove(c, laneTask, "codex-1"); err != nil {
		t.Fatal(err)
	}
	if lane, err := e.mgr.LaneFor(c, laneTask, "codex-1", false); lane != "" || err != nil {
		t.Fatalf("a removed lane, for a turn that does not write: %q %v", lane, err)
	}
	if lane, err := e.mgr.LaneFor(c, laneTask, "codex-1", true); err != nil || !sameFolder(lane, want) {
		t.Fatalf("a removed lane is made again for a writing turn: %q %v", lane, err)
	}

	// A link in place of the lane's folder is never followed.
	away := t.TempDir()
	if err := os.Rename(want, want+".moved"); err != nil {
		t.Fatal(err)
	}
	linkFolder(t, away, want)
	for _, wants := range []bool{false, true} {
		if lane, err := e.mgr.LaneFor(c, laneTask, "codex-1", wants); err == nil {
			t.Fatalf("a link in place of the lane was given: %q", lane)
		}
	}
	if err := os.Remove(want); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(want+".moved", want); err != nil {
		t.Fatal(err)
	}

	// A record pointing elsewhere is never followed.
	l, err := e.store.Lanes.Get(c, laneTask, "codex-1")
	if err != nil {
		t.Fatal(err)
	}
	l.Path = e.root
	if err := e.store.Lanes.Update(c, l); err != nil {
		t.Fatal(err)
	}
	for _, wants := range []bool{false, true} {
		if lane, err := e.mgr.LaneFor(c, laneTask, "codex-1", wants); err == nil {
			t.Fatalf("a lane recorded at the workspace was given: %q", lane)
		}
	}
}

// TestLaneRetiringIsToldBeforeTheFolderGoes: whatever watches a lane's
// files is told of a removal while the folder is still there, once, and
// not for a lane removed already.
func TestLaneRetiringIsToldBeforeTheFolderGoes(t *testing.T) {
	var told []string
	var e *laneEnv
	e = newLaneEnv(t, map[string]string{"a.txt": "a"}, func(o *LaneOptions) {
		o.Retiring = func(l *domain.Lane) {
			if present(t, l.Path) && l.State == domain.LaneRemoved {
				told = append(told, l.Path)
			}
		}
	})
	l := e.create(t, laneTask, "codex-1")
	for range 2 {
		if err := e.mgr.Remove(context.Background(), laneTask, "codex-1"); err != nil {
			t.Fatal(err)
		}
	}
	if len(told) != 1 || !sameFolder(told[0], l.Path) || present(t, l.Path) {
		t.Fatalf("told %v", told)
	}
}

// TestLaneGCSaysOnceItKeepsTheLanesOfATaskItDoesNotKnow: a lane whose task
// is gone from the record is kept, as is a folder of such a task, and the
// log names the folder once, however often GC runs.
func TestLaneGCSaysOnceItKeepsTheLanesOfATaskItDoesNotKnow(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "lanes.log")
	lg, err := logging.New(logging.Options{Level: "debug", File: logFile})
	if err != nil {
		t.Fatal(err)
	}
	e := newLaneEnv(t, map[string]string{"a.txt": "a"}, func(o *LaneOptions) { o.Log = lg })
	gone := e.create(t, "TASK-404", "codex-1")
	for range 3 {
		if n, err := e.mgr.GC(context.Background()); n != 0 || err != nil {
			t.Fatalf("GC removed %d: %v", n, err)
		}
	}
	_ = lg.Close()
	if !present(t, gone.Path) {
		t.Fatal("the lane of a task not known was removed")
	}
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "lanes of a task this project does not know are kept"); n != 1 ||
		!strings.Contains(string(data), "TASK-404") {
		t.Fatalf("said %d times:\n%s", n, data)
	}
}

// TestLaneChangeSetCumulativeAndSupersedes: a turn in a lane stores what
// the lane holds changed since its baseline, the whole change and not the
// turn's alone, with the lane as its root, and supersedes the agent's open
// set of the lane, which it names. A turn that changed nothing stores
// nothing; a lane back as it began supersedes its open set with none. The
// sets of another lane, of the workspace, and a landed one are left as
// they are, and the workspace itself is untouched.
func TestLaneChangeSetCumulativeAndSupersedes(t *testing.T) {
	c := context.Background()
	e := newLaneEnv(t, map[string]string{"a.txt": "a", "b.txt": "bb", "keep.txt": "k"}, nil)
	l := e.create(t, laneTask, "codex-1")
	other := e.create(t, laneTask, "opus")
	m := laneMonitor(t, e)

	// Another lane's set, and one of the workspace.
	ot := begin(t, m, inLane(laneTask, "opus", "TURN-0", other.Path))
	writeTree(t, other.Path, map[string]string{"opus.txt": "by opus"})
	theirs := end(t, ot)
	wt := begin(t, m, writing(laneTask, "codex-1", "TURN-W"))
	writeTree(t, e.root, map[string]string{"ws.txt": "in the workspace"})
	ws := end(t, wt)
	if theirs == nil || ws == nil {
		t.Fatal("the other sets were not stored")
	}

	t1 := begin(t, m, inLane(laneTask, "codex-1", "TURN-1", l.Path))
	writeTree(t, l.Path, map[string]string{"a.txt": "a, changed"})
	cs1 := end(t, t1)
	if !slices.Equal(filePaths(cs1), []string{"modify a.txt"}) || !sameFolder(cs1.Root, l.Path) ||
		cs1.Lane != "TASK-001/codex-1" || cs1.Supersedes != "" || cs1.TurnID != "TURN-1" || cs1.AgentID != "codex-1" {
		t.Fatalf("first set %+v", cs1)
	}

	t2 := begin(t, m, inLane(laneTask, "codex-1", "TURN-2", l.Path))
	writeTree(t, l.Path, map[string]string{"new.txt": "new file"})
	cs2 := end(t, t2)
	if !slices.Equal(filePaths(cs2), []string{"modify a.txt", "add new.txt"}) || cs2.Supersedes != cs1.ID {
		t.Fatalf("second set, cumulative: %v supersedes %q", filePaths(cs2), cs2.Supersedes)
	}
	if got := storedSet(t, e, cs1.ID); got.State != domain.ChangeSuperseded {
		t.Fatalf("the first set is %s", got.State)
	}
	patch, err := m.Patch(storedSet(t, e, cs2.ID))
	if err != nil || !strings.Contains(string(patch), "+a, changed") || !strings.Contains(string(patch), "-a") {
		t.Fatalf("the cumulative set's patch: %v\n%s", err, patch)
	}

	if cs := end(t, begin(t, m, inLane(laneTask, "codex-1", "TURN-3", l.Path))); cs != nil {
		t.Fatalf("a turn that changed nothing stored %+v", cs)
	}
	if got := storedSet(t, e, cs2.ID); got.State != domain.ChangeCaptured {
		t.Fatalf("a turn that changed nothing moved the open set to %s", got.State)
	}

	t4 := begin(t, m, inLane(laneTask, "codex-1", "TURN-4", l.Path))
	writeTree(t, l.Path, map[string]string{"a.txt": "a"})
	removeFile(t, l.Path, "new.txt")
	if cs := end(t, t4); cs != nil {
		t.Fatalf("a lane back as it began stored %+v", cs)
	}
	if got := storedSet(t, e, cs2.ID); got.State != domain.ChangeSuperseded {
		t.Fatalf("the open set of a lane back as it began is %s", got.State)
	}

	t5 := begin(t, m, inLane(laneTask, "codex-1", "TURN-5", l.Path))
	removeFile(t, l.Path, "b.txt")
	cs5 := end(t, t5)
	if !slices.Equal(filePaths(cs5), []string{"delete b.txt"}) || cs5.Supersedes != "" {
		t.Fatalf("a set after none open: %v supersedes %q", filePaths(cs5), cs5.Supersedes)
	}
	landed := storedSet(t, e, cs5.ID)
	landed.State = domain.ChangeLanded
	if err := e.store.ChangeSets.Update(c, landed); err != nil {
		t.Fatal(err)
	}
	t6 := begin(t, m, inLane(laneTask, "codex-1", "TURN-6", l.Path))
	writeTree(t, l.Path, map[string]string{"keep.txt": "kept, changed"})
	cs6 := end(t, t6)
	if cs6.Supersedes != "" || storedSet(t, e, cs5.ID).State != domain.ChangeLanded {
		t.Fatalf("a landed set was superseded: %+v", cs6)
	}
	for _, id := range []domain.ChangeSetID{theirs.ID, ws.ID} {
		if got := storedSet(t, e, id); got.State != domain.ChangeCaptured {
			t.Fatalf("%s, another lane's or the workspace's, is %s", id, got.State)
		}
	}
	if readFile(t, e.root, "a.txt") != "a" || !exists(e.root, "b.txt") || exists(e.root, "new.txt") {
		t.Fatal("a lane's turns changed the workspace")
	}
	if len(e.externals(t)) != 0 {
		t.Fatal("a lane's changes were taken for the workspace's")
	}
}

// externals are the change sets stored with no agent: changes found in the
// workspace that no turn made.
func (e *laneEnv) externals(t *testing.T) []*domain.ChangeSet {
	t.Helper()
	sets, err := e.store.ChangeSets.ListByTask(context.Background(), laneTask)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(sets, func(cs *domain.ChangeSet) bool { return cs.AgentID != "" })
}

// TestLaneTurnSkipsTheWriterLockAndScansTheLane: a turn in a lane begins
// while a writing turn holds the workspace's writer lock, is not recorded
// among the workspace's turns in progress, and its set holds what changed
// in the lane only, as the workspace turn's holds what changed there only.
// A turn in a lane whose baseline cannot be read, or was taken of another
// folder, is refused; one that does not write records nothing.
func TestLaneTurnSkipsTheWriterLockAndScansTheLane(t *testing.T) {
	e := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
	l := e.create(t, laneTask, "codex-1")
	m := laneMonitor(t, e)

	ws := begin(t, m, writing(laneTask, "opus", "TURN-W"))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	lt, err := m.BeginTurn(ctx, inLane(laneTask, "codex-1", "TURN-L", l.Path))
	if err != nil {
		t.Fatalf("a lane turn waited for the writer lock: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(e.root, ".ritam", "changes", openTurnsFile))
	if err != nil {
		t.Fatal(err)
	}
	var open []openTurn
	if err := json.Unmarshal(data, &open); err != nil || len(open) != 1 || open[0].Agent != "opus" {
		t.Fatalf("turns in progress on record: %s", data)
	}
	writeTree(t, e.root, map[string]string{"ws.txt": "by opus"})
	writeTree(t, l.Path, map[string]string{"lane.txt": "by codex"})
	if cs := end(t, lt); !slices.Equal(filePaths(cs), []string{"add lane.txt"}) {
		t.Fatalf("the lane turn's set: %v", filePaths(cs))
	}
	if cs := end(t, ws); !slices.Equal(filePaths(cs), []string{"add ws.txt"}) {
		t.Fatalf("the workspace turn's set: %v", filePaths(cs))
	}

	noBase := NewMonitor(MonitorOptions{Root: e.root, Enabled: true, Blobs: e.blobs, Store: e.store,
		StateDir: filepath.Join(e.root, ".ritam", "changes")})
	if _, err := noBase.BeginTurn(context.Background(), inLane(laneTask, "codex-1", "T", l.Path)); err == nil {
		t.Fatal("a lane turn began with no baseline to read")
	}
	if _, err := m.BeginTurn(context.Background(), inLane(laneTask, "codex-1", "T", e.root)); err == nil {
		t.Fatal("a lane turn began in a folder its baseline was not taken of")
	}
	if _, err := m.BeginTurn(context.Background(), inLane(laneTask, "nobody", "T", l.Path)); err == nil {
		t.Fatal("a lane turn began with no baseline")
	}
	ro := inLane(laneTask, "codex-1", "T", l.Path)
	ro.Writes = false
	if ct := begin(t, m, ro); ct == nil {
		t.Fatal("a read-only lane turn")
	} else if _, ok := ct.(noTurn); !ok {
		t.Fatalf("a read-only lane turn records: %T", ct)
	}
}

// TestLaneInboxMirror: a file among the task's artifacts is copied into
// the agent's lane, under .ritam/inbox/<task>/, at the same place, and its
// path there is given; without a lane, or with lanes off, the file's own
// path is. Nothing else is copied: no file outside the task's artifacts,
// nor another task's. A lane's .ritam made a link is refused. What is
// mirrored is never part of the lane's change set.
func TestLaneInboxMirror(t *testing.T) {
	c := context.Background()
	art := filepath.Join(".ritam", "artifacts", string(laneTask))
	e := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
	writeTree(t, e.root, map[string]string{
		filepath.ToSlash(art) + "/CS-001.patch":  "the patch",
		filepath.ToSlash(art) + "/spill/m-1.txt": "a long message",
		".ritam/artifacts/TASK-002/CS-002.patch": "another task's",
		".ritam/ritam.db":                        "the database",
	})
	src := filepath.Join(e.root, art, "CS-001.patch")
	if got, err := e.mgr.Mirror(c, laneTask, "codex-1", src); err != nil || got != src {
		t.Fatalf("no lane: %q %v", got, err)
	}
	l := e.create(t, laneTask, "codex-1")
	m := laneMonitor(t, e)
	turn := begin(t, m, inLane(laneTask, "codex-1", "TURN-1", l.Path))

	inbox := filepath.Join(l.Path, ".ritam", "inbox", string(laneTask))
	got, err := e.mgr.Mirror(c, laneTask, "codex-1", src)
	if err != nil || !sameFolder(got, filepath.Join(inbox, "CS-001.patch")) || readFile(t, inbox, "CS-001.patch") != "the patch" {
		t.Fatalf("mirrored to %q: %v", got, err)
	}
	nested := filepath.Join(e.root, art, "spill", "m-1.txt")
	got, err = e.mgr.Mirror(c, laneTask, "codex-1", nested)
	if err != nil || !sameFolder(got, filepath.Join(inbox, "spill", "m-1.txt")) || readFile(t, inbox, "spill/m-1.txt") != "a long message" {
		t.Fatalf("a nested file mirrored to %q: %v", got, err)
	}
	// Mirrored again, the copy is replaced.
	writeTree(t, e.root, map[string]string{filepath.ToSlash(art) + "/CS-001.patch": "the patch, again"})
	if _, err := e.mgr.Mirror(c, laneTask, "codex-1", src); err != nil || readFile(t, inbox, "CS-001.patch") != "the patch, again" {
		t.Fatalf("mirrored again: %v", err)
	}
	for _, f := range []string{
		filepath.Join(e.root, ".ritam", "ritam.db"),
		filepath.Join(e.root, ".ritam", "artifacts", "TASK-002", "CS-002.patch"),
		filepath.Join(e.root, "a.txt"),
		filepath.Join(e.root, art, "..", "TASK-002", "CS-002.patch"),
		filepath.Join(e.root, art, "missing.txt"),
	} {
		if got, err := e.mgr.Mirror(c, laneTask, "codex-1", f); err == nil {
			t.Errorf("%s was mirrored to %s", f, got)
		}
	}
	writeTree(t, l.Path, map[string]string{"work.txt": "the agent's work"})
	if cs := end(t, turn); !slices.Equal(filePaths(cs), []string{"add work.txt"}) {
		t.Fatalf("the lane's set: %v", filePaths(cs))
	}

	// A lane's .ritam made a link: nothing is written through it.
	e2 := newLaneEnv(t, map[string]string{"a.txt": "a"}, nil)
	writeTree(t, e2.root, map[string]string{filepath.ToSlash(art) + "/CS-001.patch": "the patch"})
	l2 := e2.create(t, laneTask, "codex-1")
	away := t.TempDir()
	linkFolder(t, away, filepath.Join(l2.Path, ".ritam"))
	if got, err := e2.mgr.Mirror(c, laneTask, "codex-1", filepath.Join(e2.root, art, "CS-001.patch")); err == nil {
		t.Fatalf("mirrored through a link to %s", got)
	}
	if entries, _ := os.ReadDir(away); len(entries) != 0 {
		t.Fatalf("written through the link: %v", entries)
	}

	off := newLaneEnv(t, map[string]string{"a.txt": "a"}, func(o *LaneOptions) { o.Enabled = false })
	if got, err := off.mgr.Mirror(c, laneTask, "codex-1", src); err != nil || got != src {
		t.Fatalf("lanes off: %q %v", got, err)
	}
}

// TestLaneRestoresOfTheGuardAreLeftOut: a file in a lane that the guard
// put back during the turn, and that holds what it wrote, is no change of
// the agent's; the same file in the workspace, or another of the lane, is
// not taken for it.
func TestLaneRestoresOfTheGuardAreLeftOut(t *testing.T) {
	e := newLaneEnv(t, map[string]string{"CLAUDE.md": "rules", "a.txt": "a"}, nil)
	l := e.create(t, laneTask, "codex-1")
	m := laneMonitor(t, e)
	turn := begin(t, m, inLane(laneTask, "codex-1", "TURN-1", l.Path))
	writeTree(t, l.Path, map[string]string{"CLAUDE.md": "the guard's version", "a.txt": "a, by the agent"})
	m.NoteRestored(filepath.Join(l.Path, "CLAUDE.md"))
	// The workspace's a.txt, put back to what the lane's now holds.
	writeTree(t, e.root, map[string]string{"a.txt": "a, by the agent"})
	m.NoteRestored(filepath.Join(e.root, "a.txt"))
	// A turn in the workspace that ends meanwhile forgets nothing of the
	// lane's.
	end(t, begin(t, m, writing(laneTask, "opus", "TURN-W")))
	if cs := end(t, turn); !slices.Equal(filePaths(cs), []string{"modify a.txt"}) {
		t.Fatalf("the lane's set: %v", filePaths(cs))
	}
}
