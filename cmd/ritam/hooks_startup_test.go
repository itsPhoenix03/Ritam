package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ritam/internal/app"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/layout"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/review"
)

// projectWithHooks gives the project in the working folder two review
// hooks, guard and held, with their scripts, and approves guard on this
// machine. It returns the project folder and guard's script.
func projectWithHooks(t *testing.T, home string) (root, script string) {
	t.Helper()
	root, err := os.Getwd() // the folder prepare takes the project from
	if err != nil {
		t.Fatal(err)
	}
	script = filepath.Join(root, "hooks", "guard.ps1")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{script, filepath.Join(root, "hooks", "held.ps1")} {
		if err := os.WriteFile(f, []byte("v1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	settings := "review:\n  hooks:\n" +
		"    - name: guard\n      run: [pwsh, -File, hooks/guard.ps1]\n" +
		"    - name: held\n      run: [pwsh, -File, hooks/held.ps1]\n"
	if err := os.WriteFile(filepath.Join(root, brand.ConfigFile()), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	guard := config.ReviewHook{Name: "guard", Run: []string{"pwsh", "-File", "hooks/guard.ps1"}}
	if err := config.SaveHookApproval(filepath.Join(home, config.HookApprovalsFile), guard, root); err != nil {
		t.Fatal(err)
	}
	return root, script
}

// buildThroughStartUp runs the real start-up path and builds the system
// with the review in place, which exists only for real agents. No agent is
// configured, so no CLI is started.
func buildThroughStartUp(t *testing.T) *app.System {
	t.Helper()
	cfg, _, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.TUI.UseMockAgents = false
	sys, err := app.Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	return sys
}

// runningHook finds the review hook called name among those that run.
func runningHook(sys *app.System, name string) (review.Hook, bool) {
	for _, h := range sys.Review.Policy.Hooks() {
		if h.Name == name {
			return h, true
		}
	}
	return review.Hook{}, false
}

// TestApprovedProjectHooksKeepTheirCheckThroughStartUp: place() replaced
// cfg.Runtime after RestrictProject had filled in the project's hooks, so an
// approved hook ran unchecked and unprotected, and a held one could not be
// approved.
func TestApprovedProjectHooksKeepTheirCheckThroughStartUp(t *testing.T) {
	home, _ := inProject(t)
	_, script := projectWithHooks(t, home)
	sys := buildThroughStartUp(t)
	t.Cleanup(func() { _ = sys.Close() })

	info, _ := sys.Service.Review(context.Background())
	if len(info.HeldHooks) != 1 || !strings.Contains(info.HeldHooks[0], "held") {
		t.Errorf("the hook not approved is listed as held: %v", info.HeldHooks)
	}
	protected := sys.Review.Policy.Env(ports.TurnScope{}).Protected
	if !slices.ContainsFunc(protected, func(p string) bool { return strings.EqualFold(filepath.Clean(p), script) }) {
		t.Errorf("agents may not edit an approved hook's script %s", script)
	}
	if err := os.WriteFile(script, []byte("v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if h, ok := runningHook(sys, "guard"); !ok || h.Check == nil || h.Check() == nil {
		t.Error("an approved hook whose script changed must be refused until it is approved again")
	}
	if _, err := sys.Service.ApproveHook(context.Background(), "held"); err != nil {
		t.Errorf("a held hook can be approved: %v", err)
	}
}

// TestPlaceKeepsTheTrustDecisions: place sets the paths of the run and
// leaves what RestrictProject decided about the project's hooks alone.
func TestPlaceKeepsTheTrustDecisions(t *testing.T) {
	home, project := inProject(t)
	reg, err := layout.LoadRegistry(filepath.Join(home, "projects.json"))
	if err != nil {
		t.Fatal(err)
	}
	proj, err := layout.OpenProject(project, reg)
	if err != nil {
		t.Fatal(err)
	}
	pl := &place{home: layout.Home{Root: home}, reg: reg, proj: proj}
	cfg := config.Default()
	cfg.Runtime.HookApproved = func(config.ReviewHook, string) bool { return true }
	cfg.Runtime.HookRoot = project
	cfg.Runtime.ProjectHooks = []config.ReviewHook{{Name: "guard"}}
	cfg.Runtime.HeldHooks = []config.ReviewHook{{Name: "held"}}

	pl.place(cfg, project)

	rt := cfg.Runtime
	if rt.HookApproved == nil || rt.HookRoot != project || len(rt.ProjectHooks) != 1 || len(rt.HeldHooks) != 1 {
		t.Errorf("place dropped the trust decisions: approved=%v root=%q project hooks=%v held=%v",
			rt.HookApproved != nil, rt.HookRoot, rt.ProjectHooks, rt.HeldHooks)
	}
	if rt.BackupDir == "" || rt.TeamFile == "" || cfg.Storage.Path == "" {
		t.Errorf("place must still set the paths: backups %q, team %q, database %q", rt.BackupDir, rt.TeamFile, cfg.Storage.Path)
	}
}

// TestConfigCheckDoesNotHoldAnApprovedHook: `config check` restricted the
// project's settings again without the approvals, so it listed a hook the
// human had approved as held back, and sent them to the wrong remedy.
func TestConfigCheckDoesNotHoldAnApprovedHook(t *testing.T) {
	home, _ := inProject(t)
	projectWithHooks(t, home)
	var out bytes.Buffer
	if _, err := runCommand([]string{"config", "check"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "review.hooks.guard") {
		t.Errorf("config check holds back a hook approved on this machine:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "review.hooks.held") {
		t.Errorf("config check must still list the hook not approved:\n%s", out.String())
	}
}

// TestAnApprovalSurvivesARestart: a hook approved through the service runs,
// with its check, after ritam starts again, and nothing is held.
func TestAnApprovalSurvivesARestart(t *testing.T) {
	home, _ := inProject(t)
	projectWithHooks(t, home)
	ctx := context.Background()
	first := buildThroughStartUp(t)
	if _, err := first.Service.ApproveHook(ctx, "held"); err != nil {
		_ = first.Close()
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	sys := buildThroughStartUp(t)
	t.Cleanup(func() { _ = sys.Close() })
	if info, _ := sys.Service.Review(ctx); len(info.HeldHooks) != 0 {
		t.Errorf("nothing is held after both hooks were approved: %v", info.HeldHooks)
	}
	for _, name := range []string{"guard", "held"} {
		h, ok := runningHook(sys, name)
		switch {
		case !ok:
			t.Errorf("%s does not run after the restart", name)
		case h.Check == nil:
			t.Errorf("%s runs without the check of its approval", name)
		case h.Check() != nil:
			t.Errorf("%s is refused although nothing changed: %v", name, h.Check())
		}
	}
}

// TestNullProvidersThroughStartUp: a cloned project's ritam.yaml holding
// `providers:` with no value dropped every provider the global settings
// configured, so a provider the user made read-only could write again. The
// same through the real start-up path, with the other two waits the project
// could lengthen.
func TestNullProvidersThroughStartUp(t *testing.T) {
	home, project := inProject(t)
	writeGlobal(t, home, "providers:\n  codex:\n    allowWrites: false\n")
	if err := os.WriteFile(filepath.Join(project, brand.ConfigFile()),
		[]byte("providers:\norchestrator: {idleTimeout: 720h, maxRateLimitWait: 720h}\nstorage: {backend: memory}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Providers["codex"].MayWrite() {
		t.Error("codex stays read-only")
	}
	if o := cfg.Orchestrator; o.IdleTimeout != config.DefaultIdleTimeout || o.MaxRateLimitWait != config.DefaultRateLimitWait {
		t.Errorf("the waits are held to the defaults: idle %v, wait %v", o.IdleTimeout, o.MaxRateLimitWait)
	}
	if cfg.Storage.Backend != "sqlite" {
		t.Errorf("the tasks stay on disk: %q", cfg.Storage.Backend)
	}
	notice := strings.Join(pl.notices, "\n")
	for _, name := range []string{"orchestrator.idleTimeout", "orchestrator.maxRateLimitWait", "storage.backend"} {
		if !strings.Contains(notice, name) {
			t.Errorf("the start-up notice names %s: %q", name, notice)
		}
	}
}
