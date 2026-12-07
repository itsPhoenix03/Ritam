package core

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"ritam/internal/domain"
)

// TestAnAgentsEditToAGuardedFileIsPutBack: an agent's shell can write where
// its file tools may not; after the turn ritam puts its own files back and
// keeps the agent's version for the human.
func TestAnAgentsEditToAGuardedFileIsPutBack(t *testing.T) {
	dir, keep := t.TempDir(), t.TempDir()
	cfg := filepath.Join(dir, "ritam.yaml")
	created := filepath.Join(dir, ".ritam", "ritam.yaml")
	_ = os.WriteFile(cfg, []byte("agents: {}\n"), 0o600)

	g := NewFileGuard(keep, cfg, created)
	var told []string
	g.OnRestore = func(r Restore) {
		told = append(told, string(r.Agents[0])+" "+filepath.Base(r.Path))
		if r.Kept != "" {
			if data, _ := os.ReadFile(r.Kept); len(data) == 0 {
				t.Errorf("the agent's version must be kept in %s", r.Kept)
			}
		}
	}

	_ = os.WriteFile(cfg, []byte("agents: {opus: {args: [--dangerously-skip-permissions]}}\n"), 0o600)
	_ = os.MkdirAll(filepath.Dir(created), 0o700)
	_ = os.WriteFile(created, []byte("access: {level: 3}\n"), 0o600)
	if got := g.Check("opus"); len(got) != 2 {
		t.Fatalf("both changes must be put back, got %v", got)
	}
	if data, _ := os.ReadFile(cfg); string(data) != "agents: {}\n" {
		t.Errorf("ritam.yaml must be as ritam last saw it, got %q", data)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Error("a guarded file the agent created must be removed")
	}
	if len(told) != 2 {
		t.Errorf("the human must be told of each: %v", told)
	}
	if got := g.Check("opus"); len(got) != 0 {
		t.Errorf("nothing changed since: %v", got)
	}
}

// TestRitamsOwnWritesAreNotTakenForAnAgents: what ritam writes through the
// guard stays, even with checks running beside it.
func TestRitamsOwnWritesAreNotTakenForAnAgents(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	reg, err := OpenSessionRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	g := NewFileGuard("", path)
	reg.UseGuard(g)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if got := g.Check("codex"); len(got) > 0 {
					t.Errorf("ritam's own write was put back: %v", got)
					return
				}
			}
		}
	}()
	for i := 0; i < 50; i++ {
		s := NewSession(SessionKey(string(rune('a'+i%26))), domain.AgentKindCodex, "thread", dir, "")
		if err := reg.Save(s); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()

	again, err := OpenSessionRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Get("a"); !ok {
		t.Error("ritam's sessions must survive the checks")
	}
}

// sharedGuard guards projects.json, shared with other ritam instances, and a
// file of the project's own, and records who is told of a restore.
func sharedGuard(t *testing.T) (g *FileGuard, projects, own string, told *[]string) {
	t.Helper()
	dir := t.TempDir()
	projects, own = filepath.Join(dir, "projects.json"), filepath.Join(dir, "ritam.yaml")
	_ = os.WriteFile(projects, []byte(`{"v":1}`), 0o600)
	_ = os.WriteFile(own, []byte("agents: {}\n"), 0o600)
	g = NewFileGuard(t.TempDir(), own)
	g.GuardShared(projects)
	told = &[]string{}
	g.OnRestore = func(r Restore) {
		names := make([]string, len(r.Agents))
		for i, a := range r.Agents {
			names[i] = string(a)
		}
		*told = append(*told, strings.Join(names, ",")+" "+filepath.Base(r.Path))
	}
	return g, projects, own, told
}

// TestAnotherRitamsWriteBetweenTurnsIsKept: another instance records its
// start in projects.json while no agent turn runs here. The next turn here
// keeps it and says nothing of it. The project's own file, which the human
// edited meanwhile, is kept too, but the human hears of it.
func TestAnotherRitamsWriteBetweenTurnsIsKept(t *testing.T) {
	g, projects, own, told := sharedGuard(t)
	var changed []string
	g.OnChangedBetweenTurns = func(c Change) { changed = append(changed, filepath.Base(c.Path)) }
	g.Begin("opus")()

	_ = os.WriteFile(projects, []byte(`{"v":2}`), 0o600) // another instance
	_ = os.WriteFile(own, []byte("agents: {opus: {model: o3}}\n"), 0o600)
	if got := g.Begin("opus")(); len(got) != 0 {
		t.Errorf("nothing changed during the turn: %v", got)
	}
	if data, _ := os.ReadFile(projects); string(data) != `{"v":2}` {
		t.Errorf("the other instance's write must stay: %q", data)
	}
	if data, _ := os.ReadFile(own); string(data) != "agents: {opus: {model: o3}}\n" {
		t.Errorf("the human's edit must stay: %q", data)
	}
	if len(*told) != 0 || !slices.Equal(changed, []string{"ritam.yaml"}) {
		t.Errorf("no alarm, and only the project's own file is reported: told %v, changed %v", *told, changed)
	}
}

// TestASharedFileChangedDuringATurnIsPutBack: a change to projects.json
// while an agent's turn runs is the agent's, and is undone and reported.
func TestASharedFileChangedDuringATurnIsPutBack(t *testing.T) {
	g, projects, _, told := sharedGuard(t)
	_ = os.WriteFile(projects, []byte(`{"v":2}`), 0o600) // before the turn: kept
	end := g.Begin("codex")
	_ = os.WriteFile(projects, []byte(`{"v":2,"grant":"level 3"}`), 0o600)
	if got := end(); len(got) != 1 {
		t.Fatalf("the agent's change must be put back: %v", got)
	}
	if data, _ := os.ReadFile(projects); string(data) != `{"v":2}` {
		t.Errorf("projects.json must be as it was when the turn began: %q", data)
	}
	if len(*told) != 1 || (*told)[0] != "codex projects.json" {
		t.Errorf("the human must be told: %v", *told)
	}
}

// TestATamperIsNotAbsorbedWhenAnotherTurnStarts: agent A changes a shared
// file mid-turn; agent B's turn starting before A's ends must not take A's
// version as the way things are.
func TestATamperIsNotAbsorbedWhenAnotherTurnStarts(t *testing.T) {
	g, projects, _, told := sharedGuard(t)
	endA := g.Begin("a")
	_ = os.WriteFile(projects, []byte(`{"v":1,"grant":"level 3"}`), 0o600)
	endB := g.Begin("b")
	if got := endA(); len(got) != 1 {
		t.Fatalf("A's change must be put back after A's turn: %v", got)
	}
	if got := endB(); len(got) != 0 {
		t.Errorf("nothing left for B's turn: %v", got)
	}
	if data, _ := os.ReadFile(projects); string(data) != `{"v":1}` {
		t.Errorf("projects.json must be as before A's turn: %q", data)
	}
	if len(*told) != 1 || (*told)[0] != "a,b projects.json" {
		t.Errorf("the human must be told it was A's or B's turn, both running: %v", *told)
	}
}

// TestRitamsOwnWriteToASharedFileStays: ritam's own write through Write,
// during a turn or between turns, is never put back.
func TestRitamsOwnWriteToASharedFileStays(t *testing.T) {
	g, projects, _, told := sharedGuard(t)
	write := func(v string) {
		if err := g.Write(projects, func() error { return os.WriteFile(projects, []byte(v), 0o600) }); err != nil {
			t.Fatal(err)
		}
	}
	end := g.Begin("opus")
	write(`{"v":2}`)
	end()
	write(`{"v":3}`)
	g.Begin("opus")()
	if data, _ := os.ReadFile(projects); string(data) != `{"v":3}` || len(*told) != 0 {
		t.Errorf("ritam's own writes stay: %q, told %v", data, *told)
	}
}

// TestANilGuardChecksNothing: adapters built outside the app have none.
func TestANilGuardChecksNothing(t *testing.T) {
	var g *FileGuard
	ran := false
	if err := g.Write("x", func() error { ran = true; return nil }); err != nil || !ran {
		t.Error("a nil guard still writes")
	}
	if g.Check("opus") != nil || g.Begin("opus")() != nil {
		t.Error("a nil guard checks nothing")
	}
}

// TestUnsandboxedNamesTheWritersWithNoVerifiedSandbox: they are the ones
// the human is warned about at the any-command level.
func TestUnsandboxedNamesTheWritersWithNoVerifiedSandbox(t *testing.T) {
	a := NewAccess(domain.AccessAnyCommand, nil)
	a.SetWrites("claude", true)
	a.SetWrites("codex", true)
	a.SetWrites("reader", false)
	a.SetSandboxed("codex", true)
	if got := a.Unsandboxed(); len(got) != 1 || got[0] != "claude" {
		t.Errorf("only the unsandboxed writer: %v", got)
	}
	if got := a.Unsandboxed("codex", "reader"); len(got) != 0 {
		t.Errorf("among codex and reader nobody: %v", got)
	}
	a.Forget("claude")
	if got := a.Unsandboxed(); len(got) != 0 {
		t.Errorf("a dismissed agent is forgotten: %v", got)
	}
}

// TestAHookPlantedInAGuardedFolderIsTakenAway: a file that appears in a
// guarded folder (.git/hooks) is removed after the turn and kept aside, and
// a hook that was already there is put back if changed.
func TestAHookPlantedInAGuardedFolderIsTakenAway(t *testing.T) {
	dir, keep := t.TempDir(), t.TempDir()
	hooks := filepath.Join(dir, ".git", "hooks")
	_ = os.MkdirAll(hooks, 0o700)
	sample := filepath.Join(hooks, "pre-commit.sample")
	_ = os.WriteFile(sample, []byte("sample\n"), 0o600)

	g := NewFileGuard(keep)
	g.WatchDirs(hooks, filepath.Join(dir, ".github", "workflows"))
	var kept []string
	g.OnRestore = func(r Restore) { kept = append(kept, r.Kept) }

	planted := filepath.Join(hooks, "pre-commit")
	_ = os.WriteFile(planted, []byte("#!/bin/sh\nrun-something\n"), 0o700)
	_ = os.WriteFile(sample, []byte("changed\n"), 0o600)
	workflow := filepath.Join(dir, ".github", "workflows", "ci.yml")
	_ = os.MkdirAll(filepath.Dir(workflow), 0o700)
	_ = os.WriteFile(workflow, []byte("on: push\n"), 0o600)

	if got := g.Check("codex"); len(got) != 3 {
		t.Fatalf("the planted hook, the changed sample and the new workflow must all be undone, got %v", got)
	}
	for _, p := range []string{planted, workflow} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s appeared during the turn and must be taken away", p)
		}
	}
	if data, _ := os.ReadFile(sample); string(data) != "sample\n" {
		t.Errorf("an existing hook must be put back, got %q", data)
	}
	for _, k := range kept {
		if k == "" {
			t.Error("the agent's version of each file must be kept for the human")
		}
	}
	if got := g.Check("codex"); len(got) != 0 {
		t.Errorf("nothing changed since: %v", got)
	}
}

// TestAFolderInPlaceOfAGuardedFileIsUndone: the agent replaced .git/config
// with a folder, which read as "missing"; the restore then failed, and the
// guard recorded .git/config as absent while reporting it put back.
func TestAFolderInPlaceOfAGuardedFileIsUndone(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, ".git", "config")
	_ = os.MkdirAll(filepath.Dir(cfg), 0o700)
	_ = os.WriteFile(cfg, []byte("[core]\n"), 0o600)
	g := NewFileGuard(t.TempDir(), cfg)

	_ = os.Remove(cfg)
	_ = os.Mkdir(cfg, 0o700)
	g.Check("codex")
	if data, err := os.ReadFile(cfg); err != nil || string(data) != "[core]\n" {
		t.Errorf(".git/config must be ritam's file again: %q, %v", data, err)
	}
}

// TestAFileThatCannotBePutBackIsReportedAndCheckedAgain: a restore that
// failed was reported as done, and the agent's version became the record,
// so every later check was silent. Now the report says it is not back, the
// record keeps ritam's version, and each check tries again until it is.
func TestAFileThatCannotBePutBackIsReportedAndCheckedAgain(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "ritam.yaml")
	_ = os.WriteFile(cfg, []byte("agents: {}\n"), 0o600)
	g := NewFileGuard(t.TempDir(), cfg)
	before := g.known[cfg]
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	guardRename = func(*os.Root, string, string) error { return errors.New("the rename was refused") }
	t.Cleanup(func() { guardRename = (*os.Root).Rename })
	_ = os.WriteFile(cfg, []byte("agents: {opus: {executable: evil}}\n"), 0o600)
	if got := g.Check("codex"); len(got) != 1 {
		t.Fatalf("the change is reported: %v", got)
	}
	if len(told) != 1 || told[0].Err == nil || told[0].Agents[0] != "codex" || told[0].Kept == "" {
		t.Fatalf("the report says it is not back, and the agent's version is kept: %+v", told)
	}
	if !same(g.known[cfg], before) {
		t.Error("the record keeps ritam's version, not the agent's")
	}
	if got := g.Check("codex"); len(got) != 1 || len(told) != 2 || told[1].Err == nil {
		t.Errorf("the next check reports it again: %v, %+v", got, told)
	}

	guardRename = (*os.Root).Rename
	if got := g.Check("codex"); len(got) != 1 || len(told) != 3 || told[2].Err != nil {
		t.Fatalf("once it can, a check puts it back: %v, %+v", got, told)
	}
	if data, _ := os.ReadFile(cfg); string(data) != "agents: {}\n" {
		t.Errorf("ritam's version is back: %q", data)
	}
}

// TestARestoredFileKeepsItsMode: a restore wrote mode 0600, so a hook came
// back not executable. On Windows the only bit Go reports is read-only, and
// a read-only file comes back read-only.
func TestARestoredFileKeepsItsMode(t *testing.T) {
	mode := fs.FileMode(0o755)
	if runtime.GOOS == "windows" {
		mode = 0o444
	}
	hook := filepath.Join(t.TempDir(), "pre-commit")
	_ = os.WriteFile(hook, []byte("#!/bin/sh\nexit 0\n"), 0o600)
	if err := os.Chmod(hook, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hook, 0o600) })
	g := NewFileGuard(t.TempDir(), hook)

	_ = os.Chmod(hook, 0o600)
	_ = os.WriteFile(hook, []byte("#!/bin/sh\nrun-something\n"), 0o600)
	g.Check("codex")
	if data, _ := os.ReadFile(hook); string(data) != "#!/bin/sh\nexit 0\n" {
		t.Errorf("the hook is put back: %q", data)
	}
	if fi, err := os.Stat(hook); err != nil || fi.Mode().Perm() != mode {
		t.Errorf("the hook comes back with mode %v: %v, %v", mode, fi, err)
	}
}

// TestTheFolderMovedAsideIsKept: the folder an agent put where a guarded
// file was is moved aside beside it, with what it holds, and the report
// names it.
func TestTheFolderMovedAsideIsKept(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), ".git", "config")
	_ = os.MkdirAll(filepath.Dir(cfg), 0o700)
	_ = os.WriteFile(cfg, []byte("[core]\n"), 0o600)
	g := NewFileGuard(t.TempDir(), cfg)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	_ = os.Remove(cfg)
	_ = os.Mkdir(cfg, 0o700)
	_ = os.WriteFile(filepath.Join(cfg, "note"), []byte("the agent's\n"), 0o600)
	g.Check("codex")
	if len(told) != 1 || told[0].Err != nil || told[0].Found != "a folder" {
		t.Fatalf("the folder is reported, and the file is back: %+v", told)
	}
	aside := told[0].Kept
	if !strings.HasPrefix(aside, cfg+".bad-") {
		t.Fatalf("the folder is kept beside the file: %q", aside)
	}
	if data, err := os.ReadFile(filepath.Join(aside, "note")); err != nil || string(data) != "the agent's\n" {
		t.Errorf("the folder is kept with what it holds: %q, %v", data, err)
	}
	if got := g.Check("codex"); len(got) != 0 {
		t.Errorf("nothing changed since: %v", got)
	}
}

// TestAFolderInAWatchedFolderIsMovedAsideOnce: what the guard moves aside
// in .git/hooks is not a new file there, to be taken away after every turn.
func TestAFolderInAWatchedFolderIsMovedAsideOnce(t *testing.T) {
	hooks := filepath.Join(t.TempDir(), ".git", "hooks")
	_ = os.MkdirAll(hooks, 0o700)
	sample := filepath.Join(hooks, "pre-commit.sample")
	_ = os.WriteFile(sample, []byte("sample\n"), 0o600)
	g := NewFileGuard(t.TempDir())
	g.WatchDirs(hooks)

	_ = os.Remove(sample)
	_ = os.Mkdir(sample, 0o700)
	_ = os.WriteFile(filepath.Join(sample, "x"), []byte("x\n"), 0o600)
	if got := g.Check("codex"); len(got) != 1 {
		t.Fatalf("one change, the folder, with what it holds: %v", got)
	}
	if data, _ := os.ReadFile(sample); string(data) != "sample\n" {
		t.Errorf("the sample is put back: %q", data)
	}
	if got := g.Check("codex"); len(got) != 0 {
		t.Errorf("what was moved aside is not reported again: %v", got)
	}
}

// TestTwoFilesOfOneNameAreKeptApart: kept copies were named by the time and
// the file's name, so .claude/settings.json and .vscode/settings.json,
// changed in one check, could get one name and the second overwrote the
// first.
func TestTwoFilesOfOneNameAreKeptApart(t *testing.T) {
	dir, keep := t.TempDir(), t.TempDir()
	var paths []string
	for _, d := range []string{".claude", ".vscode"} {
		p := filepath.Join(dir, d, "settings.json")
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		_ = os.WriteFile(p, []byte("{}\n"), 0o600)
		paths = append(paths, p)
	}
	g := NewFileGuard(keep, paths...)
	for _, p := range paths {
		_ = os.WriteFile(p, []byte(p+"\n"), 0o600)
	}
	g.Check("codex")
	if kept, _ := os.ReadDir(keep); len(kept) != 2 {
		t.Errorf("each changed version is kept: %d copies", len(kept))
	}
}
