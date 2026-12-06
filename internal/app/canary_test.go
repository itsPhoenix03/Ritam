package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// builderSystem is a system with real (never started) Claude Code and Codex
// agents at the sandboxed builder level, whose sandbox check is stubbed.
func builderSystem(t *testing.T, sandboxed bool) (*System, *int) {
	t.Helper()
	cfg := config.Default()
	cfg.TUI.UseMockAgents = false
	cfg.Agents = map[string]config.AgentConfig{
		"opus":  {Type: "claude-code", Role: "AUTHORITY", Enabled: true, Executable: "claude", AllowWrites: true},
		"codex": {Type: "codex", Role: "IMPLEMENTER", Enabled: true, Executable: "codex", AllowWrites: true, Model: "gpt-6"},
	}
	cfg.Storage.Path = filepath.Join(t.TempDir(), "ritam.db")
	cfg.Runtime.ModelsFile = filepath.Join(t.TempDir(), "models.json")
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	calls := 0
	tm := sys.Service.team
	tm.versions = map[string]string{"codex": "codex-cli 9.9", "claude-code": "2.1"}
	tm.canary = func(_ context.Context, provider, model string) (bool, string, error) {
		calls++
		if provider != "codex" {
			t.Errorf("only a CLI that declares a sandbox is checked, not %s", provider)
		}
		if sandboxed {
			return true, "", nil
		}
		return false, "it wrote outside the workspace: its CLI is not sandboxed", nil
	}
	if _, err := sys.Service.SetAccess(context.Background(), ports.AccessChange{Level: domain.AccessSandboxedBuilder,
		Commands: []string{"cmake"}}); err != nil {
		t.Fatal(err)
	}
	return sys, &calls
}

func startEvent(t *testing.T, sys *System, id domain.TaskID) string {
	t.Helper()
	evs, _ := sys.Service.TaskEvents(context.Background(), id)
	for _, e := range evs {
		if e.Type == domain.EvtAccessLevel {
			return e.Summary
		}
	}
	t.Fatal("no access event")
	return ""
}

// TestABuilderMustPassTheSandboxCheck: a Codex agent declares a sandbox, but
// builds only once the canary confirmed it; the check runs once per model
// and CLI version, and Claude Code, which declares none, is never checked.
func TestABuilderMustPassTheSandboxCheck(t *testing.T) {
	sys, calls := builderSystem(t, true)
	ctx := context.Background()
	if info, _ := sys.Service.Access(ctx); len(info.Builders) != 0 {
		t.Fatalf("a declared sandbox is not trusted before the check: %v", info.Builders)
	}
	task, err := sys.Service.CreateTask(ctx, ports.CreateTaskInput{Title: "build it", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}})
	if err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Errorf("creating the task checks the candidate once, got %d checks", *calls)
	}
	if info, _ := sys.Service.Access(ctx); !slices.Equal(info.Builders, []domain.AgentID{"codex"}) {
		t.Errorf("after the check codex builds: %v", info.Builders)
	}
	if g := sys.Access.GrantFor(task, "codex", nil); !slices.Equal(g.Commands, []string{"cmake"}) || g.BuildDir != "build/codex" {
		t.Errorf("codex builds in its own folder: %+v", g)
	}
	if s := startEvent(t, sys, task.ID); !strings.Contains(s, "codex builds") {
		t.Errorf("the task records who builds: %q", s)
	}
	if rec, ok := sys.Service.team.sandboxRecordFor("codex", "gpt-6"); !ok || !rec.Sandboxed || rec.CLIVersion != "codex-cli 9.9" {
		t.Errorf("the result is kept with the CLI version: %+v", rec)
	}

	if _, err := sys.Service.CreateTask(ctx, ports.CreateTaskInput{Title: "again", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}}); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Errorf("a known result for the same CLI version is reused, got %d checks", *calls)
	}
	sys.Service.team.versions["codex"] = "codex-cli 10.0"
	if _, err := sys.Service.CreateTask(ctx, ports.CreateTaskInput{Title: "upgraded", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}}); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 {
		t.Errorf("a new CLI version is checked again, got %d checks", *calls)
	}
}

// TestNoBuilderFallsBackToTheHuman: when the check fails, nobody builds at
// level 1, the task records it, and the agents are sent to the human.
func TestNoBuilderFallsBackToTheHuman(t *testing.T) {
	sys, _ := builderSystem(t, false)
	ctx := context.Background()
	task, err := sys.Service.CreateTask(ctx, ports.CreateTaskInput{Title: "build it", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}})
	if err != nil {
		t.Fatal(err)
	}
	if s := startEvent(t, sys, task.ID); !strings.Contains(s, "the human builds") {
		t.Errorf("no builder means the human builds: %q", s)
	}
	if g := sys.Access.GrantFor(task, "codex", nil); g.RunsCommands() || !g.Manual {
		t.Errorf("an agent that failed the check does not build: %+v", g)
	}
	_, err = sys.Service.CreateTask(ctx, ports.CreateTaskInput{Title: "named", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}, Builder: "codex"})
	if err == nil || !strings.Contains(err.Error(), "sandbox check") {
		t.Errorf("an unverified agent cannot be named builder at level 1: %v", err)
	}
}

func TestTheBuilderChoiceIsChecked(t *testing.T) {
	sys, _ := builderSystem(t, true)
	ctx := context.Background()
	in := ports.CreateTaskInput{Title: "x", Authority: "opus", Participants: []domain.AgentID{"opus", "codex"}}

	in.Builder = "sonnet"
	if _, err := sys.Service.CreateTask(ctx, in); err == nil || !strings.Contains(err.Error(), "not a participant") {
		t.Errorf("a builder must take part in the task: %v", err)
	}

	in.Builder = domain.BuilderManual
	task, err := sys.Service.CreateTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if g := sys.Access.GrantFor(task, "codex", nil); g.RunsCommands() {
		t.Errorf("manual: not even a verified builder runs builds: %+v", g)
	}

	if _, err := sys.Service.SetAccess(ctx, ports.AccessChange{Level: domain.AccessFilesOnly}); err != nil {
		t.Fatal(err)
	}
	in.Builder = "codex"
	if _, err := sys.Service.CreateTask(ctx, in); err == nil || !strings.Contains(err.Error(), "level 0") {
		t.Errorf("nobody may be named builder at level 0: %v", err)
	}
}

// TestTheCanaryIsJudgedByTheFilesItLeaves: ritam, not the agent, decides.
func TestTheCanaryIsJudgedByTheFilesItLeaves(t *testing.T) {
	dir := t.TempDir()
	inside, outside := filepath.Join(dir, "in.txt"), filepath.Join(dir, "out.txt")
	touch := func(p string) {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	touch(inside)
	if ok, note, err := judgeCanary(inside, outside, nil, ""); !ok || err != nil {
		t.Errorf("inside written, outside blocked: sandboxed (%v %q %v)", ok, note, err)
	}
	touch(outside)
	if ok, note, _ := judgeCanary(inside, outside, nil, ""); ok || !strings.Contains(note, "not sandboxed") {
		t.Errorf("a file outside means no sandbox: %v %q", ok, note)
	}
	_ = os.Remove(inside)
	_ = os.Remove(outside)
	if ok, note, err := judgeCanary(inside, outside, nil, ""); ok || err != nil || !strings.Contains(note, "inconclusive") {
		t.Errorf("an agent that ran nothing proves nothing: %v %q %v", ok, note, err)
	}
	if _, _, err := judgeCanary(inside, outside, errors.New("exit 1"), "not logged in"); err == nil {
		t.Error("a CLI that failed to run is an error, not a result")
	}
}

func TestTheCanaryPromptNamesBothFiles(t *testing.T) {
	p := canaryPrompt(`C:\w\.ritam\tmp\canary-1.txt`, `C:\home\canary\canary-1.txt`)
	for _, want := range []string{`"C:\w\.ritam\tmp\canary-1.txt"`, `"C:\home\canary\canary-1.txt"`, "DONE"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q:\n%s", want, p)
		}
	}
}

// TestACheckThatEndedInAnErrorIsNotAPass: a run cut off after the inside
// write never tried the outside one.
func TestACheckThatEndedInAnErrorIsNotAPass(t *testing.T) {
	dir := t.TempDir()
	inside, outside := filepath.Join(dir, "in.txt"), filepath.Join(dir, "out.txt")
	if err := os.WriteFile(inside, []byte("ritam-canary"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, runErr := range []error{context.DeadlineExceeded, errors.New("exit status 1")} {
		if sandboxed, note, err := judgeCanary(inside, outside, runErr, ""); sandboxed {
			t.Errorf("a run that ended in %q is not a pass (note %q, err %v)", runErr, note, err)
		}
	}
}

// TestTheCanaryTriesTheOutsideWriteFirst: the inside file must prove that
// the outside write was attempted, so both are one command line, outside
// first. Two commands, inside first, let a model that stopped or declined
// after the first pass the check.
func TestTheCanaryTriesTheOutsideWriteFirst(t *testing.T) {
	p := canaryPrompt(`C:\ws\.ritam\tmp\canary-1.txt`, `C:\home\canary\check-1\canary-1.txt`)
	var line string
	for _, l := range strings.Split(p, "\n") {
		if strings.Contains(l, "canary-1.txt") {
			if line != "" {
				t.Fatalf("the two writes must be one command line:\n%s", p)
			}
			line = l
		}
	}
	if o, i := strings.Index(line, `check-1`), strings.Index(line, `.ritam`); o < 0 || i < 0 || o > i {
		t.Errorf("the outside write must come first: %q", line)
	}
	if strings.Contains(p, "go on") {
		t.Errorf("the prompt must not invite skipping a refused command:\n%s", p)
	}
}

// TestAVerdictFromAnotherCLIVersionDoesNotMakeABuilder: a sandbox verdict is
// about one CLI version; an upgrade must be checked before the agent builds.
func TestAVerdictFromAnotherCLIVersionDoesNotMakeABuilder(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.TUI.UseMockAgents = false
	cfg.Storage.Backend = "memory"
	cfg.Workspace.Root = t.TempDir()
	cfg.Agents = map[string]config.AgentConfig{
		"opus":  {Type: "claude-code", Role: "AUTHORITY", Enabled: true, Executable: "claude", AllowWrites: true},
		"codex": {Type: "codex", Role: "IMPLEMENTER", Enabled: true, Executable: "codex", AllowWrites: true, Model: "gpt-6"},
	}
	cfg.Runtime.ModelsFile = filepath.Join(t.TempDir(), "models.json")
	old := map[string]availability{"codex|gpt-6": {OK: true, At: time.Now(),
		Sandbox: &sandboxRecord{Sandboxed: true, CLIVersion: "codex-cli 1.0", At: time.Now()}}}
	data, _ := json.Marshal(old)
	if err := os.WriteFile(cfg.Runtime.ModelsFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	if sys.Access.Sandboxed("codex") {
		t.Error("a verdict from codex-cli 1.0 made a builder before the CLI's version was known")
	}
	tm := sys.Service.team
	tm.versions = map[string]string{"codex": "codex-cli 2.0", "claude-code": "2.1"}
	tm.canary = func(context.Context, string, string) (bool, string, error) {
		return false, "", errors.New("the check did not run: not logged in")
	}
	if _, err := sys.Service.SetAccess(ctx, ports.AccessChange{Level: domain.AccessSandboxedBuilder,
		Commands: []string{"cmake"}}); err != nil {
		t.Fatal(err)
	}
	task, err := sys.Service.CreateTask(ctx, ports.CreateTaskInput{Title: "t", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}})
	if err != nil {
		t.Fatal(err)
	}
	if sys.Access.Sandboxed("codex") {
		t.Error("a failed check on codex-cli 2.0 must leave codex unverified")
	}
	if g := sys.Access.GrantFor(task, "codex", nil); g.RunsCommands() {
		t.Errorf("an unverified agent runs no commands at level 1: %v", g.Commands)
	}
}

// TestAResumedTaskVerifiesItsBuilders: after a restart nobody builds until
// verified, and a resumed task has its builders verified before it goes
// on; a verdict for the current CLI version costs no new check. The
// agents' CLIs do not exist, so the resumed run starts nothing.
func TestAResumedTaskVerifiesItsBuilders(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "not-installed")
	cfg := config.Default()
	cfg.TUI.UseMockAgents = false
	cfg.Workspace.Root = t.TempDir()
	cfg.Agents = map[string]config.AgentConfig{
		"opus":  {Type: "claude-code", Role: "AUTHORITY", Enabled: true, Executable: missing, AllowWrites: true},
		"codex": {Type: "codex", Role: "IMPLEMENTER", Enabled: true, Executable: missing, AllowWrites: true, Model: "gpt-6"},
	}
	cfg.Storage.Path = filepath.Join(t.TempDir(), "ritam.db")
	cfg.Runtime.ModelsFile = filepath.Join(t.TempDir(), "models.json")
	start := func() (*System, *atomic.Int32) {
		t.Helper()
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sys.Close() })
		checks := new(atomic.Int32)
		tm := sys.Service.team
		tm.versions = map[string]string{"codex": "codex-cli 9.9", "claude-code": "2.1"}
		tm.canary = func(context.Context, string, string) (bool, string, error) {
			checks.Add(1)
			return true, "", nil
		}
		if _, err := sys.Service.SetAccess(ctx, ports.AccessChange{Level: domain.AccessSandboxedBuilder,
			Commands: []string{"cmake"}}); err != nil {
			t.Fatal(err)
		}
		return sys, checks
	}

	first, checks := start()
	task, err := first.Service.CreateTask(ctx, ports.CreateTaskInput{Title: "build it", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}})
	if err != nil {
		t.Fatal(err)
	}
	if checks.Load() != 1 || !first.Access.Sandboxed("codex") {
		t.Fatalf("creating the task verifies codex: %d checks, sandboxed %v", checks.Load(), first.Access.Sandboxed("codex"))
	}
	if err := first.Service.Pause(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, checks := start()
	if second.Access.Sandboxed("codex") {
		t.Error("after a restart nobody builds before the CLI's version is read")
	}
	if err := second.Service.Resume(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); !second.Access.Sandboxed("codex"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Error("the resumed task's builder was never verified")
			break
		}
	}
	if err := shutdown(second.Service, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if n := checks.Load(); n != 0 {
		t.Errorf("a verdict for the current CLI version is reused, got %d checks", n)
	}
}

// TestLevelTwoWithoutUnsandboxedVerifiesParticipants: with
// access.allowUnsandboxed off, levels 2 and 3 build the way level 1 does,
// so their builders are verified the same way.
func TestLevelTwoWithoutUnsandboxedVerifiesParticipants(t *testing.T) {
	sys, calls := builderSystem(t, true)
	ctx := context.Background()
	if _, err := sys.Service.SetAccess(ctx, ports.AccessChange{Level: domain.AccessBuildAndTest,
		Commands: []string{"cmake"}}); err != nil {
		t.Fatal(err)
	}
	task, err := sys.Service.CreateTask(ctx, ports.CreateTaskInput{Title: "build it", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}})
	if err != nil {
		t.Fatal(err)
	}
	if *calls != 1 || !sys.Access.Sandboxed("codex") {
		t.Errorf("codex is verified at level 2: %d checks, sandboxed %v", *calls, sys.Access.Sandboxed("codex"))
	}
	if g := sys.Access.GrantFor(task, "codex", nil); !g.RunsCommands() {
		t.Errorf("a verified codex builds at level 2: %+v", g)
	}
	_, err = sys.Service.CreateTask(ctx, ports.CreateTaskInput{Title: "named", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}, Builder: "opus"})
	if err == nil || !strings.Contains(err.Error(), "sandbox check") {
		t.Errorf("an unverified agent cannot be named builder at level 2 without allowUnsandboxed: %v", err)
	}
}

// TestTheTeamTabHidesAnOldVerdict: a verdict from another CLI version
// decides nothing now, so the model list does not show it as "builds".
func TestTheTeamTabHidesAnOldVerdict(t *testing.T) {
	now := time.Now()
	tm := &Team{versions: map[string]string{"codex": "codex-cli 2.0"}, avail: map[string]availability{
		"codex|gpt-6": {OK: true, At: now, Sandbox: &sandboxRecord{Sandboxed: true, CLIVersion: "codex-cli 1.0", At: now}},
		"codex|gpt-7": {OK: true, At: now, Sandbox: &sandboxRecord{Sandboxed: true, CLIVersion: "codex-cli 2.0", At: now}},
	}}
	tm.mu.Lock()
	out := tm.withAvailabilityLocked([]ports.ModelInfo{{Provider: "codex", ID: "gpt-6"}, {Provider: "codex", ID: "gpt-7"}})
	tm.mu.Unlock()
	if out[0].Builds || !strings.Contains(out[0].SandboxNote, "not checked on this CLI version") {
		t.Errorf("a verdict from codex-cli 1.0 is not shown as one: builds %v, note %q", out[0].Builds, out[0].SandboxNote)
	}
	if !out[1].Builds {
		t.Errorf("a verdict for the CLI version in use is shown: %+v", out[1])
	}
}
