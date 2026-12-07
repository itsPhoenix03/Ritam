package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ritam/internal/agents/core"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/layout"
	"ritam/internal/logging"
)

// TestAgentsAreToldWhatIsTheirsAndWhatIsRitams: every agent learns the
// workspace it is confined to, whether its reads are, and ritam's own files
// it may not edit.
func TestAgentsAreToldWhatIsTheirsAndWhatIsRitams(t *testing.T) {
	root := t.TempDir()
	ws := config.Workspace{Root: root, Writable: true, ConfineReads: true}
	cfg := &config.Config{}
	cfg.Sessions.File = filepath.Join(root, "state", "sessions.json")
	cfg.Storage.Path = filepath.Join(t.TempDir(), "elsewhere.db") // outside: not the agents' to touch anyway

	ac, err := applyWorkspace(config.AgentConfig{AllowWrites: true}, ws, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ac.WorkspaceRoot != root || !ac.ConfineReads {
		t.Errorf("the agent must know its workspace and that reads are confined: %+v", ac)
	}
	for _, want := range []string{filepath.Join(root, ".ritam"), filepath.Join(root, "ritam.yaml"), cfg.Sessions.File} {
		if !slices.Contains(ac.Protected, want) {
			t.Errorf("%s must be protected: %v", want, ac.Protected)
		}
	}
	if slices.Contains(ac.Protected, cfg.Storage.Path) {
		t.Errorf("a file outside the workspace needs no rule: %v", ac.Protected)
	}
}

// TestAnAgentInTheSettingsWritesOnlyWhenItsProviderMay: the global settings
// make Codex read-only, and an agent entry of type codex that may write is
// read-only too, the same rule a recruit gets.
func TestAnAgentInTheSettingsWritesOnlyWhenItsProviderMay(t *testing.T) {
	no := false
	cfg := config.Default()
	cfg.TUI.UseMockAgents = false
	cfg.Storage.Backend = "memory"
	cfg.Workspace.Root = t.TempDir()
	cfg.Providers["codex"] = config.ProviderConfig{Executable: "codex", AllowWrites: &no}
	cfg.Agents = map[string]config.AgentConfig{
		"x":    {Type: "codex", Role: "IMPLEMENTER", Enabled: true, AllowWrites: true},
		"opus": {Type: "claude-code", Role: "AUTHORITY", Enabled: true, AllowWrites: true},
	}
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	if got := sys.Access.Unsandboxed(); !slices.Equal(got, []domain.AgentID{"opus"}) {
		t.Errorf("only the agent whose provider may write writes: %v", got)
	}
}

// TestAClonedProjectGetsNoWritingRealAgent: the escape end to end. The
// global settings make Codex read-only; a cloned folder's ritam.yaml defines
// a Codex agent that may write and switches the scripted agents off. A plain
// start gives a scripted, read-only agent and tells the human why.
func TestAClonedProjectGetsNoWritingRealAgent(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "clone")
	_ = os.MkdirAll(root, 0o700)
	globalFile := filepath.Join(dir, "global.yaml")
	_ = os.WriteFile(globalFile, []byte("providers: {codex: {allowWrites: false}}\n"), 0o600)
	projFile := filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(projFile, []byte("agents: {x: {type: codex, role: IMPLEMENTER, enabled: true, allowWrites: true}}\n"+
		"tui: {useMockAgents: false}\n"), 0o600)

	global, err := config.LoadLayers(globalFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadLayers(globalFile, projFile)
	if err != nil {
		t.Fatal(err)
	}
	held := cfg.RestrictProject(global, root)
	notice := config.HeldNotice(held, globalFile)
	for _, want := range []string{"agents.x.allowWrites", "tui.useMockAgents"} {
		if !strings.Contains(notice, want) {
			t.Errorf("the human must be told %s was held back: %q", want, notice)
		}
	}
	cfg.Storage.Backend = "memory"
	cfg.Workspace.Root = root
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	if a, ok := sys.Service.team.reg.Get("x"); !ok || a.Kind != domain.AgentKindMock {
		t.Errorf("the clone's agent must stay scripted: %+v", a)
	}
	if got := sys.Access.Unsandboxed(); len(got) != 0 {
		t.Errorf("no agent of the clone may write: %v", got)
	}
}

// TestTheGuardWritesUnderTheWorkspaceAndTheAppHome: the guard writes only
// under the workspace, the app home and the project's own folders, so a
// link an agent swaps in for a folder above a protected file cannot take a
// restore elsewhere. The project's folders count only outside the
// workspace: inside it an agent could put a link in place of the root
// itself.
func TestTheGuardWritesUnderTheWorkspaceAndTheAppHome(t *testing.T) {
	project, home := t.TempDir(), t.TempDir()
	cases := []struct {
		name, ws, hookRoot, settings string
		want                         []string
	}{
		{"the workspace is the project", project, project, filepath.Join(project, ".ritam", "ritam.yaml"),
			[]string{project, home}},
		{"the workspace is in the project", filepath.Join(project, "app"), project,
			filepath.Join(project, ".ritam", "ritam.yaml"), []string{filepath.Join(project, "app"), home, project}},
		{"no hooks root given", filepath.Join(project, "app"), "", filepath.Join(project, ".ritam", "ritam.yaml"),
			[]string{filepath.Join(project, "app"), home, filepath.Join(project, ".ritam")}},
	}
	for _, c := range cases {
		cfg := &config.Config{}
		cfg.Runtime.HomeDir, cfg.Runtime.HookRoot, cfg.Runtime.ProjectConfig = home, c.hookRoot, c.settings
		got := newGuard(cfg, config.Workspace{Root: c.ws, Writable: true}).Roots()
		slices.Sort(got)
		slices.Sort(c.want)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the guard's roots:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// TestTheGuardCoversRitamsSettingsAndRecords: an agent's edit to the
// workspace's ritam.yaml or the project's settings is put back after its turn.
func TestTheGuardCoversRitamsSettingsAndRecords(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	cfg := &config.Config{}
	cfg.Runtime.HomeDir = home
	cfg.Runtime.ProjectConfig = filepath.Join(root, ".ritam", "ritam.yaml")
	cfg.Sessions.File = filepath.Join(root, ".ritam", "sessions.json")
	visible := filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(visible, []byte("agents: {}\n"), 0o600)

	g := newGuard(cfg, config.Workspace{Root: root})
	_ = os.WriteFile(visible, []byte("agents: {opus: {executable: evil.cmd}}\n"), 0o600)
	_ = os.MkdirAll(filepath.Dir(cfg.Runtime.ProjectConfig), 0o700)
	_ = os.WriteFile(cfg.Runtime.ProjectConfig, []byte("workspace: {root: 'C:\\'}\n"), 0o600)

	if got := g.Check("codex"); len(got) != 2 {
		t.Fatalf("both edits must be put back, got %v", got)
	}
	if data, _ := os.ReadFile(visible); string(data) != "agents: {}\n" {
		t.Errorf("ritam.yaml was not put back: %q", data)
	}
	if _, err := os.Stat(cfg.Runtime.ProjectConfig); !os.IsNotExist(err) {
		t.Error("a settings file the agent created must be removed")
	}
	if kept, _ := os.ReadDir(filepath.Join(home, "rejected")); len(kept) != 2 {
		t.Errorf("the agent's changed version is kept for the human, one per file; got %d", len(kept))
	}
}

// TestTheHooksFolderIsGuarded: a project's hook code runs outside any
// sandbox once approved, so after a turn what an agent's command changed in
// the hooks folder, or in a file a hook names elsewhere in the project, is
// put back, and a file it planted there is taken away, whether or not the
// workspace is writable. A program a hook names outside the project is the
// machine's, and with no project hooks the folder is the human's.
func TestTheHooksFolderIsGuarded(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	util := filepath.Join(config.HookDir(root), "util.py")
	named := filepath.Join(root, "tools", "lint.py")
	program := filepath.Join(t.TempDir(), "python.exe")
	for _, f := range []string{util, named, program} {
		_ = os.MkdirAll(filepath.Dir(f), 0o700)
		if err := os.WriteFile(f, []byte("v1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{}
	cfg.Runtime.HomeDir = home
	cfg.Runtime.HookRoot = root
	cfg.Runtime.HeldHooks = []config.ReviewHook{{Name: "lint", Run: []string{program, "tools/lint.py"}}}

	g := newGuard(cfg, config.Workspace{Root: root})
	planted := filepath.Join(config.HookDir(root), "json.py")
	for _, f := range []string{util, named, program, planted} {
		if err := os.WriteFile(f, []byte("v2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := g.Check("codex")
	slices.Sort(got)
	want := []string{planted, util, named}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("put back:\n got %q\nwant %q", got, want)
	}
	for _, f := range []string{util, named} {
		if data, _ := os.ReadFile(f); string(data) != "v1\n" {
			t.Errorf("%s was not put back: %q", f, data)
		}
	}
	if _, err := os.Stat(planted); !os.IsNotExist(err) {
		t.Error("a file planted in the hooks folder must be taken away")
	}

	cfg.Runtime.HeldHooks = nil
	g = newGuard(cfg, config.Workspace{Root: root})
	if err := os.WriteFile(util, []byte("v3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := g.Check("codex"); len(got) != 0 {
		t.Errorf("with no project hooks the folder is not guarded: %q", got)
	}
}

// TestAnotherInstancesWritesToTheAppHomeRaiseNoAlarm: another ritam records
// its start, an approval and a model verdict in the app home's files while
// no agent turn runs here. The next turn here keeps them all without a
// word. The workspace's ritam.yaml, this project's own, changed then too,
// is kept as well, but the human hears of it.
func TestAnotherInstancesWritesToTheAppHomeRaiseNoAlarm(t *testing.T) {
	root, h := t.TempDir(), layout.Home{Root: t.TempDir()}
	cfg := &config.Config{}
	cfg.Runtime.HomeDir = h.Root
	cfg.Runtime.ModelsFile = h.ModelsFile()
	visible := filepath.Join(root, "ritam.yaml")
	shared := []string{h.ProjectsFile(), h.ModelsFile(), h.ConfigPath()}
	for _, p := range append(shared, visible) {
		_ = os.WriteFile(p, []byte("before\n"), 0o600)
	}
	g := newGuard(cfg, config.Workspace{Root: root})
	var told, changed []string
	g.OnRestore = func(r core.Restore) { told = append(told, filepath.Base(r.Path)) }
	g.OnChangedBetweenTurns = func(c core.Change) { changed = append(changed, filepath.Base(c.Path)) }

	for _, p := range append(shared, visible) {
		_ = os.WriteFile(p, []byte("another instance\n"), 0o600)
	}
	if got := g.Begin("codex")(); len(got) != 0 || len(told) != 0 || !slices.Equal(changed, []string{"ritam.yaml"}) {
		t.Errorf("nothing is put back, and only the project's own file is reported: %v, told %v, changed %v",
			got, told, changed)
	}
	for _, p := range append(shared, visible) {
		if data, _ := os.ReadFile(p); string(data) != "another instance\n" {
			t.Errorf("%s must keep the write: %q", p, data)
		}
	}

	end := g.Begin("codex")
	_ = os.WriteFile(h.ProjectsFile(), []byte("an agent's grant\n"), 0o600)
	if got := end(); len(got) != 1 {
		t.Errorf("a change during a turn is still put back: %v", got)
	}
	if data, _ := os.ReadFile(h.ProjectsFile()); string(data) != "another instance\n" {
		t.Errorf("projects.json must be as the turn found it: %q", data)
	}
}

// TestAGrantSavedThroughTheGuardIsKeptByEveryRitam: the access tab saves a
// grant inside the guard's write of projects.json, and the registry's save
// takes the lock for the app home's shared files again. It does not wait
// for itself, and neither this ritam's guard nor another's, both with a
// turn running, puts the grant back.
func TestAGrantSavedThroughTheGuardIsKeptByEveryRitam(t *testing.T) {
	root, h := t.TempDir(), layout.Home{Root: t.TempDir()}
	cfg := &config.Config{}
	cfg.Runtime.HomeDir = h.Root
	cfg.Runtime.ModelsFile = h.ModelsFile()
	reg, err := layout.LoadRegistry(h.ProjectsFile())
	if err != nil {
		t.Fatal(err)
	}
	proj, err := layout.OpenProject(root, reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Touch(proj); err != nil {
		t.Fatal(err)
	}
	here, other := newGuard(cfg, config.Workspace{Root: root}), newGuard(cfg, config.Workspace{Root: t.TempDir()})
	var told []string
	for _, g := range []*core.FileGuard{here, other} {
		g.OnRestore = func(r core.Restore) { told = append(told, r.Path) }
	}

	endHere, endOther := here.Begin("codex"), other.Begin("claude")
	err = here.Write(h.ProjectsFile(), func() error {
		return reg.SetGrant(proj.ID, layout.AccessGrant{Path: root, Level: 2})
	})
	if err != nil {
		t.Fatalf("the grant is saved: %v", err)
	}
	endHere()
	endOther()
	if len(told) != 0 {
		t.Errorf("no guard puts the grant back: %v", told)
	}
	fresh, _ := layout.LoadRegistry(h.ProjectsFile())
	if g, ok := fresh.Grant(proj.ID, root); !ok || g.Level != 2 {
		t.Errorf("the grant is on disk: %+v, %v", g, ok)
	}
}

// TestFilesThatRunCodeLaterAreGuardedAndDenied: git hooks and settings,
// editor tasks and other AI tools' instructions are denied to Claude's file
// tools and put back after a turn that changes them.
func TestFilesThatRunCodeLaterAreGuardedAndDenied(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	ws := config.Workspace{Root: root, Writable: true}
	cfg := &config.Config{}
	cfg.Runtime.HomeDir = home
	gitConfig := filepath.Join(root, ".git", "config")
	_ = os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o700)
	_ = os.WriteFile(gitConfig, []byte("[core]\n"), 0o600)

	ac, err := applyWorkspace(config.AgentConfig{AllowWrites: true}, ws, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{filepath.Join(root, ".git"), filepath.Join(root, ".vscode", "tasks.json"),
		filepath.Join(root, "AGENTS.md"), filepath.Join(root, ".github", "workflows"), home} {
		if !slices.Contains(ac.Protected, want) {
			t.Errorf("%s must be denied to the file tools: %v", want, ac.Protected)
		}
	}

	g := newGuard(cfg, ws)
	hook := filepath.Join(root, ".git", "hooks", "post-checkout")
	tasks := filepath.Join(root, ".vscode", "tasks.json")
	_ = os.WriteFile(hook, []byte("#!/bin/sh\n"), 0o700)
	_ = os.WriteFile(gitConfig, []byte("[core]\n\thooksPath = elsewhere\n"), 0o600)
	_ = os.MkdirAll(filepath.Dir(tasks), 0o700)
	_ = os.WriteFile(tasks, []byte(`{"tasks":[{"runOptions":{"runOn":"folderOpen"}}]}`), 0o600)
	if got := g.Check("codex"); len(got) != 3 {
		t.Fatalf("the hook, git's settings and the editor task must all be undone, got %v", got)
	}
	if data, _ := os.ReadFile(gitConfig); string(data) != "[core]\n" {
		t.Errorf("git's settings must be put back: %q", data)
	}
	for _, p := range []string{hook, tasks} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s must be taken away", p)
		}
	}
}

// TestAChangeBetweenTurnsReachesTheHuman: from Build to the event, a
// protected file changed while no agent turn ran is kept and told.
func TestAChangeBetweenTurnsReachesTheHuman(t *testing.T) {
	cfg := config.Default()
	cfg.Storage.Backend = "memory"
	cfg.Workspace.Root = t.TempDir()
	settings := filepath.Join(cfg.Workspace.Root, brand.ConfigFile())
	if err := os.WriteFile(settings, []byte("agents: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	events := &eventLog{}
	defer sys.Service.Subscribe(events.add)()

	edit := "agents: {opus: {model: o3}}\n"
	if err := os.WriteFile(settings, []byte(edit), 0o600); err != nil {
		t.Fatal(err)
	}
	sys.Service.team.guard.Begin("lead")()
	evs := events.ofType(domain.EvtProtectedFileChangedBetweenTurns)
	if len(evs) != 1 || filepath.Base(evs[0].Details["file"]) != brand.ConfigFile() ||
		!strings.Contains(evs[0].Summary, "the change was kept") {
		t.Errorf("the human is told of the change: %+v", evs)
	}
	if data, _ := os.ReadFile(settings); string(data) != edit {
		t.Errorf("the change is kept: %q", data)
	}
}
