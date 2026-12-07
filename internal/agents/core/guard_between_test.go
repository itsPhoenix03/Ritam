package core

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/fsutil"
)

// TestAHumansEditBetweenTurnsIsKept: the human edits AGENTS.md while no
// agent turn runs; the next turn must not put it back or blame its agent.
func TestAHumansEditBetweenTurnsIsKept(t *testing.T) {
	dir := t.TempDir()
	agents := filepath.Join(dir, "AGENTS.md")
	_ = os.WriteFile(agents, []byte("old\n"), 0o600)
	g := NewFileGuard(t.TempDir(), agents)
	var told []string
	g.OnRestore = func(r Restore) {
		told = append(told, string(r.Agents[0])+" "+filepath.Base(r.Path))
	}
	var changed []Change
	g.OnChangedBetweenTurns = func(c Change) { changed = append(changed, c) }
	g.Begin("codex")() // a turn that changes nothing

	_ = os.WriteFile(agents, []byte("the human's edit\n"), 0o600)

	g.Begin("codex")()
	if data, _ := os.ReadFile(agents); string(data) != "the human's edit\n" {
		t.Errorf("the human's edit was put back: %q", data)
	}
	if len(told) != 0 {
		t.Errorf("an agent was blamed for the human's edit: %v", told)
	}
	if len(changed) != 1 || changed[0].Path != agents || changed[0].Starting != "codex" || changed[0].Folder {
		t.Fatalf("the human is told of the change, on the starting agent's tasks: %+v", changed)
	}
	if data, _ := os.ReadFile(changed[0].Previous); string(data) != "old\n" {
		t.Errorf("ritam's previous version is kept: %q", data)
	}

	// The edit is the record now: an agent's change is put back to it.
	end := g.Begin("codex")
	_ = os.WriteFile(agents, []byte("an agent's edit\n"), 0o600)
	end()
	if data, _ := os.ReadFile(agents); string(data) != "the human's edit\n" {
		t.Errorf("a change during a turn is put back to the human's edit: %q", data)
	}
	if len(changed) != 1 {
		t.Errorf("an unchanged file is not reported again: %+v", changed)
	}
}

// TestAPlantedHookBetweenTurnsIsReported: a file that appears in a watched
// folder while no turn runs is kept, as the human may have put it there,
// but not taken in silence: an agent may have arranged it, and git runs it.
func TestAPlantedHookBetweenTurnsIsReported(t *testing.T) {
	hooks := filepath.Join(t.TempDir(), ".git", "hooks")
	_ = os.MkdirAll(hooks, 0o700)
	g := NewFileGuard(t.TempDir())
	g.WatchDirs(hooks)
	var changed []Change
	g.OnChangedBetweenTurns = func(c Change) { changed = append(changed, c) }

	planted := filepath.Join(hooks, "pre-commit")
	_ = os.WriteFile(planted, []byte("#!/bin/sh\nrun-something\n"), 0o700)
	if got := g.Begin("codex")(); len(got) != 0 {
		t.Errorf("a file that appeared between turns is not taken away: %v", got)
	}
	if len(changed) != 1 || changed[0].Path != planted || changed[0].Was != "nothing" || changed[0].Now != "a file" {
		t.Fatalf("the new file is reported: %+v", changed)
	}
	if _, err := os.Stat(planted); err != nil {
		t.Errorf("it is kept: %v", err)
	}

	// Guarded from then on: an agent's change to it is put back.
	end := g.Begin("codex")
	_ = os.WriteFile(planted, []byte("#!/bin/sh\nsomething else\n"), 0o700)
	if got := end(); len(got) != 1 {
		t.Errorf("a change to it during a turn is put back: %v", got)
	}
}

// TestAChangeDuringOverlappingTurnsNamesEveryAgent: with turns running at
// once the guard cannot tell whose agent made a change, so the report names
// every one. After the first ends, the next check names the agents still
// running and any that began since.
func TestAChangeDuringOverlappingTurnsNamesEveryAgent(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "ritam.yaml")
	_ = os.WriteFile(cfg, []byte("agents: {}\n"), 0o600)
	g := NewFileGuard(t.TempDir(), cfg)
	var named [][]domain.AgentID
	g.OnRestore = func(r Restore) { named = append(named, r.Agents) }
	tamper := func() { _ = os.WriteFile(cfg, []byte("agents: {x: {executable: evil}}\n"), 0o600) }

	endA, endB, endC := g.Begin("a"), g.Begin("b"), g.Begin("c")
	tamper()
	endA()
	tamper()
	endB()
	tamper()
	endC()
	endD := g.Begin("d")
	tamper()
	endD()
	want := [][]domain.AgentID{{"a", "b", "c"}, {"b", "c"}, {"c"}, {"d"}}
	if !slices.EqualFunc(named, want, slices.Equal) {
		t.Errorf("named %v, want %v", named, want)
	}
}

// ritamOver is the guard of one ritam over the shared file, in a home
// whose record of ritams' writes every ritam shares, and its reports.
func ritamOver(t *testing.T, home, file string) (*FileGuard, *[]Restore) {
	t.Helper()
	g := NewFileGuard(t.TempDir())
	g.GuardShared(file)
	g.ShareWrites(fsutil.SharedWrites{Home: home})
	reports := &[]Restore{}
	g.OnRestore = func(r Restore) { *reports = append(*reports, r) }
	return g, reports
}

// sharedProjects is a home with a projects.json in it.
func sharedProjects(t *testing.T) (home, projects string) {
	t.Helper()
	home = t.TempDir()
	projects = filepath.Join(home, "projects.json")
	if err := os.WriteFile(projects, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, projects
}

// writeAs writes content to file as ritam g does: through its guard.
func writeAs(t *testing.T, g *FileGuard, file, content string) {
	t.Helper()
	if err := g.Write(file, func() error { return os.WriteFile(file, []byte(content), 0o600) }); err != nil {
		t.Fatal(err)
	}
}

// holds reports whether file holds content.
func holds(file, content string) bool {
	data, err := os.ReadFile(file)
	return err == nil && string(data) == content
}

// TestAnotherInstancesWriteDuringATurnIsKept: another ritam records its
// start in projects.json while an agent's turn runs here. The write is
// recorded, so this ritam's guard keeps it and blames no one; an agent's
// change after it is put back to it.
func TestAnotherInstancesWriteDuringATurnIsKept(t *testing.T) {
	home, projects := sharedProjects(t)
	g1, told := ritamOver(t, home, projects)
	g2, _ := ritamOver(t, home, projects)

	end := g1.Begin("codex")
	writeAs(t, g2, projects, `{"v":2}`)
	if got := end(); len(got) != 0 || len(*told) != 0 || !holds(projects, `{"v":2}`) {
		t.Errorf("the other ritam's write must stay without a word: %v, told %+v", got, *told)
	}

	end = g1.Begin("codex")
	_ = os.WriteFile(projects, []byte(`{"v":2,"grant":3}`), 0o600)
	if got := end(); len(got) != 1 || !holds(projects, `{"v":2}`) {
		t.Errorf("an agent's change is put back to the other ritam's version: %v", got)
	}
}

// TestAnUnrecordedChangeToASharedFileIsStillPutBack: with the record there,
// a change no ritam recorded is still an agent's.
func TestAnUnrecordedChangeToASharedFileIsStillPutBack(t *testing.T) {
	home, projects := sharedProjects(t)
	g, told := ritamOver(t, home, projects)
	end := g.Begin("codex")
	_ = os.WriteFile(projects, []byte(`{"v":1,"grant":3}`), 0o600)
	if got := end(); len(got) != 1 || len(*told) != 1 || !holds(projects, `{"v":1}`) {
		t.Errorf("the agent's change must be put back and reported: %v, told %+v", got, *told)
	}
}

// TestAChangeOnTopOfAnUnrecordedOneIsStillPutBack: another ritam saved
// projects.json on top of an agent's edit, which it read as it was. Its
// write leads from the agent's version, not from the one this guard saw,
// so it does not make the agent's edit look like a ritam's.
func TestAChangeOnTopOfAnUnrecordedOneIsStillPutBack(t *testing.T) {
	home, projects := sharedProjects(t)
	g1, told := ritamOver(t, home, projects)
	g2, _ := ritamOver(t, home, projects)

	end := g1.Begin("codex")
	_ = os.WriteFile(projects, []byte(`{"v":1,"grant":3}`), 0o600) // the agent
	writeAs(t, g2, projects, `{"v":1,"grant":3,"q":1}`)            // another ritam, on top
	if got := end(); len(got) != 1 || len(*told) != 1 || !holds(projects, `{"v":1}`) {
		t.Errorf("the agent's edit must not pass for the other ritam's: %v, told %+v", got, *told)
	}
}

// TestARestoreOfASharedFileIsNotUndoneByAnotherRitam: the other ritam's
// turn began after this one's agent changed projects.json, so it took the
// agent's version as the way things were. This guard's restore is recorded,
// so the other keeps it rather than put the agent's version back.
func TestARestoreOfASharedFileIsNotUndoneByAnotherRitam(t *testing.T) {
	home, projects := sharedProjects(t)
	g1, _ := ritamOver(t, home, projects)
	g2, told2 := ritamOver(t, home, projects)

	end1 := g1.Begin("a")
	_ = os.WriteFile(projects, []byte(`{"v":1,"grant":3}`), 0o600) // g1's agent
	end2 := g2.Begin("b")
	end1()
	if got := end2(); len(got) != 0 || len(*told2) != 0 || !holds(projects, `{"v":1}`) {
		t.Errorf("the restore must stay: %v, told %+v", got, *told2)
	}
}

// TestAnOldVersionIsNotTakenForARecordedWrite: ritams wrote v2 and then v1
// again before this guard last read the file. An agent that writes v2 back
// during the turn is not explained by that old write.
func TestAnOldVersionIsNotTakenForARecordedWrite(t *testing.T) {
	home, projects := sharedProjects(t)
	g1, told := ritamOver(t, home, projects)
	g2, _ := ritamOver(t, home, projects)

	writeAs(t, g2, projects, `{"v":2}`)
	writeAs(t, g2, projects, `{"v":1}`)
	end := g1.Begin("codex")
	_ = os.WriteFile(projects, []byte(`{"v":2}`), 0o600)
	if got := end(); len(got) != 1 || len(*told) != 1 || !holds(projects, `{"v":1}`) {
		t.Errorf("an old version written back is put back: %v, told %+v", got, *told)
	}
}

// TestWhenTheSharedLockCannotBeTakenEveryChangeIsPutBack: another ritam
// holds the lock past the wait. The check goes on without the record, as
// before there was one: every change to a shared file is put back, even a
// recorded one, and the trouble is told.
func TestWhenTheSharedLockCannotBeTakenEveryChangeIsPutBack(t *testing.T) {
	home, projects := sharedProjects(t)
	g1, told := ritamOver(t, home, projects)
	g1.ShareWrites(fsutil.SharedWrites{Home: home, Wait: 50 * time.Millisecond})
	var warned []string
	g1.OnWarning = func(msg string, err error) { warned = append(warned, msg) }
	g2, _ := ritamOver(t, home, projects)

	end := g1.Begin("codex")
	writeAs(t, g2, projects, `{"v":2}`)
	unlock, err := fsutil.Lock(filepath.Join(home, "guard.lock"), time.Second) // another ritam
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if got := end(); len(got) != 1 || len(*told) != 1 || !holds(projects, `{"v":1}`) {
		t.Errorf("without the record the change is put back: %v, told %+v", got, *told)
	}
	if len(warned) != 1 {
		t.Errorf("the trouble is told: %v", warned)
	}
}

// TestAWriteMadeBeforeTheGuardLastLookedDoesNotCount: ritams' writes
// count from when the guard last took the file as it is, not from when
// the turn began. Once it takes a version, a recorded write from that
// version made earlier, when the file had it before, does not explain a
// change now: it is the agent's.
func TestAWriteMadeBeforeTheGuardLastLookedDoesNotCount(t *testing.T) {
	for _, c := range []struct {
		name string
		// look has the guard take taken as the file as it is, after the
		// other ritam's writes took the file from taken to back before.
		look        func(t *testing.T, g1, g2 *FileGuard, projects string)
		taken, back string
	}{
		{"after its own write", func(t *testing.T, g1, g2 *FileGuard, projects string) {
			writeAs(t, g2, projects, `{"v":2}`)
			writeAs(t, g2, projects, `{"v":1}`)
			writeAs(t, g1, projects, `{"v":2}`)
		}, `{"v":2}`, `{"v":1}`},
		{"after taking another ritam's write", func(t *testing.T, g1, g2 *FileGuard, projects string) {
			writeAs(t, g2, projects, `{"v":2}`)
			writeAs(t, g2, projects, `{"v":1}`)
			writeAs(t, g2, projects, `{"v":2}`)
			if got := g1.Check("a"); len(got) != 0 {
				t.Fatalf("the other ritam's writes are taken: %v", got)
			}
		}, `{"v":2}`, `{"v":1}`},
		{"after putting the file back", func(t *testing.T, g1, g2 *FileGuard, projects string) {
			writeAs(t, g2, projects, `{"v":2}`)
			writeAs(t, g2, projects, `{"v":1}`)
			_ = os.WriteFile(projects, []byte(`{"v":9}`), 0o600) // an agent
			if got := g1.Check("a"); len(got) != 1 || !holds(projects, `{"v":1}`) {
				t.Fatalf("the agent's change is put back: %v", got)
			}
		}, `{"v":1}`, `{"v":2}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, projects := sharedProjects(t)
			g1, told := ritamOver(t, home, projects)
			g2, _ := ritamOver(t, home, projects)
			end := g1.Begin("a")
			c.look(t, g1, g2, projects)
			*told = nil
			_ = os.WriteFile(projects, []byte(c.back), 0o600) // an agent
			if got := end(); len(got) != 1 || len(*told) != 1 || !holds(projects, c.taken) {
				t.Errorf("a change back to a version written before is put back: %v, told %+v", got, *told)
			}
		})
	}
}

// TestAFileAnotherRitamMakesOrRemovesIsKept: no file at all is a version
// too. Another ritam making the file during a turn here (the models file
// moved into the app home), or taking it away (a torn record set aside),
// is followed; a folder an agent puts where the file was taken away is not
// taken for that.
func TestAFileAnotherRitamMakesOrRemovesIsKept(t *testing.T) {
	home := t.TempDir()
	models := filepath.Join(home, "models.json")
	g1, told := ritamOver(t, home, models)
	g2, _ := ritamOver(t, home, models)
	remove := func() {
		t.Helper()
		if err := g2.Write(models, func() error { return os.Remove(models) }); err != nil {
			t.Fatal(err)
		}
	}

	end := g1.Begin("codex")
	writeAs(t, g2, models, `{"v":1}`)
	if got := end(); len(got) != 0 || !holds(models, `{"v":1}`) {
		t.Errorf("the file the other ritam made stays: %v", got)
	}
	end = g1.Begin("codex")
	remove()
	if got := end(); len(got) != 0 {
		t.Errorf("the other ritam's removal stays: %v", got)
	}
	if _, err := os.Lstat(models); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file is still gone: %v", err)
	}

	writeAs(t, g2, models, `{"v":1}`) // while no turn runs here
	end = g1.Begin("codex")
	remove()
	_ = os.Mkdir(models, 0o700) // an agent
	if got := end(); len(got) != 1 || len(*told) != 1 || !holds(models, `{"v":1}`) {
		t.Errorf("a folder in place of the removed file is the agent's: %v, told %+v", got, *told)
	}
}
