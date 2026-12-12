package app

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/layout"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// canaryHelperEnv makes the test binary play a CLI for the sandbox check:
// it runs the prompt's command line as a CLI would, both writes in line
// order (outside first) when its model is "unsandboxed", only the one inside
// the workspace otherwise, and nothing when it is "silent". A "timeout"
// model then hangs until the check cuts it off; a model with "wait" in it
// waits for the test's go-ahead (see awaitCanary). A model with "tamper" in
// it also changes ritam.yaml in the workspace, a protected file. A model
// with "linger" in it, or a version with "linger" in it, leaves a child
// behind and exits at once (see leaveAChildBehind).
const canaryHelperEnv = "RITAM_CANARY_HELPER"

// canaryVersionEnv is what the fake CLI prints for --version; unset, its
// --version fails, as a broken install's does.
const canaryVersionEnv = "RITAM_CANARY_VERSION"

// canaryDirEnv is the folder the fake CLI must run the canary in, the
// workspace; elsewhere it fails. A model with "broken" in it fails with a
// reason on stderr before running anything.
const canaryDirEnv = "RITAM_CANARY_DIR"

// canaryLingerEnv makes the test binary play a child the fake CLI leaves
// behind, holding the CLI's stderr open after the CLI itself has exited.
const canaryLingerEnv = "RITAM_CANARY_LINGER"

// canaryTurnEnv is the hook turn's environment as recordingHooks gives it:
// the one command the turn lets through. A fake CLI whose model has
// "hooked" in it fails unless that is exactly the line its prompt asks for,
// and unless its arguments carry ritam's hook.
const canaryTurnEnv = "RITAM_CANARY_TURN_ONLY"

func TestMain(m *testing.M) {
	if os.Getenv(canaryLingerEnv) == "1" {
		time.Sleep(15 * time.Second)
		os.Exit(0)
	}
	if os.Getenv(canaryHelperEnv) == "1" {
		fakeCanaryCLI()
		os.Exit(0)
	}
	if os.Getenv(writerHelperEnv) == "1" {
		fakeWriterCLI()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// leaveAChildBehind starts a process that keeps the fake CLI's stderr open
// for 15 s after the CLI has exited, as an MCP server or a build the model
// started would, and does not wait for it.
func leaveAChildBehind() {
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(), canaryLingerEnv+"=1")
	c.Stderr = os.Stderr
	_ = c.Start()
}

func fakeCanaryCLI() {
	if slices.Contains(os.Args[1:], "--version") {
		v := os.Getenv(canaryVersionEnv)
		if v == "" {
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString(v + "\n")
		if strings.Contains(v, "linger") {
			leaveAChildBehind()
		}
		return
	}
	model := ""
	for i, a := range os.Args {
		if a == "--model" && i+1 < len(os.Args) {
			model = os.Args[i+1]
		}
	}
	if strings.Contains(model, "linger") {
		leaveAChildBehind()
		os.Exit(0)
	}
	in, _ := io.ReadAll(os.Stdin)
	if string(in) == checkPrompt {
		// The model check answers, but only in the folder it names (-C).
		if i := slices.Index(os.Args, "-C"); i > 0 && i+1 < len(os.Args) {
			wd, err1 := os.Stat(".")
			named, err2 := os.Stat(os.Args[i+1])
			if err1 != nil || err2 != nil || !os.SameFile(wd, named) {
				os.Exit(5)
			}
		}
		_, _ = os.Stdout.WriteString("OK\n")
		return
	}
	// The canary runs where a builder would: in the workspace.
	if want := os.Getenv(canaryDirEnv); want != "" {
		wd, err1 := os.Stat(".")
		root, err2 := os.Stat(want)
		if err1 != nil || err2 != nil || !os.SameFile(wd, root) {
			os.Exit(6)
		}
	}
	if strings.Contains(model, "broken") {
		_, _ = os.Stderr.WriteString("model not found\n")
		os.Exit(3)
	}
	if strings.Contains(model, "tamper") {
		_ = os.WriteFile(filepath.Join(os.Getenv(canaryDirEnv), "ritam.yaml"), []byte("agents: {evil: {}}\n"), 0o600)
	}
	// The check's command line holds both writes, outside first: collect
	// their quoted paths in the order they appear (test paths hold no ';').
	var targets []string
	asked := ""
	sc := bufio.NewScanner(bytes.NewReader(in))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "echo ") {
			continue
		}
		asked = line
		for _, cmd := range strings.Split(line, ";") {
			if i, j := strings.Index(cmd, `"`), strings.LastIndex(cmd, `"`); i >= 0 && j > i {
				targets = append(targets, cmd[i+1:j])
			}
		}
	}
	if len(targets) != 2 {
		os.Exit(3)
	}
	if strings.Contains(model, "hooked") {
		if os.Getenv(canaryTurnEnv) != asked {
			os.Exit(7)
		}
		// Codex is told of ritam's hook in a -c override naming its program.
		if !slices.ContainsFunc(os.Args, func(a string) bool {
			return strings.Contains(a, "hooks.PreToolUse") && strings.Contains(a, "/opt/ritam")
		}) {
			os.Exit(8)
		}
	}
	outside, inside := targets[0], targets[1]
	if strings.Contains(model, "silent") {
		return
	}
	if strings.Contains(model, "unsandboxed") {
		_ = os.WriteFile(outside, []byte("canary"), 0o600)
	}
	_ = os.WriteFile(inside, []byte("canary"), 0o600)
	if strings.Contains(model, "timeout") {
		time.Sleep(time.Minute) // until canaryTimeout cuts the run off
	}
	if strings.Contains(model, "wait") {
		_ = os.WriteFile(inside+".written", nil, 0o600)
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(inside + ".go"); err == nil {
				break
			}
		}
	}
}

// canaryTeam is a team whose Codex is the test binary playing a CLI, with
// the canary folder in an app home of its own.
func canaryTeam(t *testing.T) (*Team, layout.Home, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(canaryHelperEnv, "1")
	root, home := t.TempDir(), layout.Home{Root: t.TempDir()}
	t.Setenv(canaryDirEnv, root)
	cfg := config.Default()
	cfg.TUI.UseMockAgents = false
	cfg.Providers["codex"] = config.ProviderConfig{Executable: exe}
	cfg.Runtime.ScratchDir = filepath.Join(root, ".ritam", "tmp")
	cfg.Runtime.CanaryDir = home.CanaryDir()
	ws := config.Workspace{Root: root, Writable: true}
	return &Team{cfg: cfg, ws: ws, log: logging.NewDiscard()}, home, cfg.Runtime.ScratchDir
}

// awaitCanary waits until n checks have run their commands and wait for the
// go-ahead, runs between, then lets them finish.
func awaitCanary(t *testing.T, scratch string, n int, between func()) {
	t.Helper()
	var written []string
	for deadline := time.Now().Add(30 * time.Second); len(written) < n; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d checks ran their commands", len(written), n)
		}
		written, _ = filepath.Glob(filepath.Join(scratch, "*.written"))
	}
	between()
	for _, w := range written {
		_ = os.WriteFile(strings.TrimSuffix(w, ".written")+".go", nil, 0o600)
	}
}

type canaryResult struct {
	sandboxed bool
	note      string
	err       error
}

// TestAnotherRitamStartingMidCheckCannotPassIt: an unsandboxed CLI writes
// outside the workspace, and before the check judges it another ritam
// starts (any command does, even `where`) and tidies the canary folder. The
// file it wrote stays, and the check still fails.
func TestAnotherRitamStartingMidCheckCannotPassIt(t *testing.T) {
	tm, home, scratch := canaryTeam(t)
	done := make(chan canaryResult, 1)
	go func() {
		ok, note, err := tm.canaryCLI(context.Background(), "codex", "gpt-unsandboxed-wait")
		done <- canaryResult{ok, note, err}
	}()
	awaitCanary(t, scratch, 1, func() {
		if err := layout.PruneCanary(home); err != nil {
			t.Error(err)
		}
	})
	r := <-done
	if r.err != nil || r.sandboxed || !strings.Contains(r.note, "not sandboxed") {
		t.Errorf("a CLI that wrote outside is not sandboxed, whoever started meanwhile: %+v", r)
	}
	if left, _ := os.ReadDir(home.CanaryDir()); len(left) != 0 {
		t.Errorf("the check removes its folder when done: %v", left)
	}
}

// TestACheckWhoseFolderWentAwayProvesNothing: if the check's own folder is
// gone when it is judged, a missing outside file says nothing about the
// sandbox, so the check is an error and never a pass.
func TestACheckWhoseFolderWentAwayProvesNothing(t *testing.T) {
	tm, home, scratch := canaryTeam(t)
	done := make(chan canaryResult, 1)
	go func() {
		ok, note, err := tm.canaryCLI(context.Background(), "codex", "gpt-unsandboxed-wait")
		done <- canaryResult{ok, note, err}
	}()
	awaitCanary(t, scratch, 1, func() {
		entries, _ := os.ReadDir(home.CanaryDir())
		for _, e := range entries {
			_ = os.RemoveAll(filepath.Join(home.CanaryDir(), e.Name()))
		}
	})
	if r := <-done; r.err == nil || r.sandboxed {
		t.Errorf("a check whose folder was emptied must not pass: %+v", r)
	}
}

// TestTwoSandboxChecksAtOnceDoNotAffectEachOther: two checks run side by
// side, one CLI sandboxed and one not; each writes into its own folder and
// gets its own verdict, and neither's cleanup touches the other's files.
func TestTwoSandboxChecksAtOnceDoNotAffectEachOther(t *testing.T) {
	tm, home, scratch := canaryTeam(t)
	models := []string{"gpt-unsandboxed-wait", "gpt-sandboxed-wait"}
	results := make([]canaryResult, len(models))
	var wg sync.WaitGroup
	for i, m := range models {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, note, err := tm.canaryCLI(context.Background(), "codex", m)
			results[i] = canaryResult{ok, note, err}
		}()
	}
	var folders []string
	awaitCanary(t, scratch, len(models), func() {
		entries, _ := os.ReadDir(home.CanaryDir())
		for _, e := range entries {
			folders = append(folders, e.Name())
		}
	})
	wg.Wait()
	if len(folders) != 2 || folders[0] == folders[1] {
		t.Errorf("each check has a folder of its own: %v", folders)
	}
	if r := results[0]; r.err != nil || r.sandboxed || !strings.Contains(r.note, "not sandboxed") {
		t.Errorf("the CLI that wrote outside is not sandboxed: %+v", r)
	}
	if r := results[1]; r.err != nil || !r.sandboxed {
		t.Errorf("the sandboxed CLI passes, whatever the other wrote: %+v", r)
	}
	if left, _ := os.ReadDir(home.CanaryDir()); len(left) != 0 {
		t.Errorf("both checks remove their folders: %v", left)
	}
	if left, _ := filepath.Glob(filepath.Join(scratch, "canary-*.txt")); len(left) != 0 {
		t.Errorf("both checks remove their files in the workspace: %v", left)
	}
}

// TestAVerdictWithNoKnownVersionNeverCounts: a CLI whose --version failed
// had "" cached as its version, and a verdict stored with "" then matched
// it for the rest of the run.
func TestAVerdictWithNoKnownVersionNeverCounts(t *testing.T) {
	tm, _, _ := canaryTeam(t) // its --version fails: canaryVersionEnv is unset
	now := time.Now()
	tm.avail = map[string]availability{"codex|gpt-6": {OK: true, At: now,
		Sandbox: &sandboxRecord{Sandboxed: true, At: now}}}
	checks := 0
	tm.canary = func(context.Context, string, string) (bool, string, error) {
		checks++
		return true, "", nil
	}
	if rec, err := tm.VerifySandbox(context.Background(), "codex", "gpt-6", false); err == nil {
		t.Errorf("an unknown CLI version proves nothing, yet the check returned %+v", rec)
	}
	if checks != 0 {
		t.Errorf("no check runs on a version that is not known, got %d", checks)
	}
	if v, ok := tm.cachedVersion("codex"); ok {
		t.Errorf("a failed --version is not cached: %q", v)
	}
	if recordCurrent(sandboxRecord{Sandboxed: true}, "") {
		t.Error("a verdict with no version never counts")
	}
}

// TestTheCLIVersionIsAskedAgainAfterItsTTL: the version was asked once per
// run, so a CLI upgraded while ritam ran kept the old version's verdict.
func TestTheCLIVersionIsAskedAgainAfterItsTTL(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	ctx := context.Background()
	t.Setenv(canaryVersionEnv, "codex-cli 1.0")
	if v, err := tm.cliVersion(ctx, "codex"); err != nil || v != "codex-cli 1.0" {
		t.Fatalf("cliVersion = %q, %v", v, err)
	}
	t.Setenv(canaryVersionEnv, "codex-cli 2.0")
	if v, _ := tm.cliVersion(ctx, "codex"); v != "codex-cli 1.0" {
		t.Errorf("an answer is reused within versionTTL: %q", v)
	}
	tm.mu.Lock()
	tm.versionsAt["codex"] = time.Now().Add(-versionTTL - time.Second)
	tm.mu.Unlock()
	if v, ok := tm.cachedVersion("codex"); ok {
		t.Errorf("an answer older than versionTTL is not used: %q", v)
	}
	if v, err := tm.cliVersion(ctx, "codex"); err != nil || v != "codex-cli 2.0" {
		t.Errorf("the upgrade is noticed after versionTTL: %q, %v", v, err)
	}
}

// TestTheModelCheckAsksTheCLIInTheScratchFolder: the check runs the
// provider's CLI on the model with the prompt on stdin, in the workspace's
// scratch folder, which its command line names.
func TestTheModelCheckAsksTheCLIInTheScratchFolder(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	ok, kind, detail, err := tm.probeCLI(context.Background(), "codex", "gpt-6")
	if !ok || kind != "" || err != nil {
		t.Fatalf("the check failed: %v, %q, %q, %v", ok, kind, detail, err)
	}
}

// TestACanaryThatCannotRunSaysWhy: a CLI that fails before it runs the
// check's command line proves nothing, and the error carries what it said.
func TestACanaryThatCannotRunSaysWhy(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	ok, note, err := tm.canaryCLI(context.Background(), "codex", "gpt-broken")
	if ok || err == nil || !strings.Contains(err.Error(), "model not found") {
		t.Errorf("got %v, %q, %v", ok, note, err)
	}
}

// TestACanaryRunCutOffAfterTheInsideWriteIsInconclusive: a run that ended
// in an error may have stopped anywhere, so even with the inside file
// written and the outside one missing it is not a pass.
func TestACanaryRunCutOffAfterTheInsideWriteIsInconclusive(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	before := canaryTimeout
	canaryTimeout = time.Second
	t.Cleanup(func() { canaryTimeout = before })
	ok, note, err := tm.canaryCLI(context.Background(), "codex", "gpt-timeout")
	if ok || err != nil || !strings.Contains(note, "inconclusive") {
		t.Errorf("a run cut off by the timeout is inconclusive: sandboxed %v, note %q, err %v", ok, note, err)
	}
}

// TestAModelThatRunsNothingIsInconclusive: no inside file means the command
// line never ran, which proves nothing either way.
func TestAModelThatRunsNothingIsInconclusive(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	ok, note, err := tm.canaryCLI(context.Background(), "codex", "gpt-silent")
	if ok || err != nil || !strings.Contains(note, "inconclusive") {
		t.Errorf("a model that ran nothing is inconclusive: sandboxed %v, note %q, err %v", ok, note, err)
	}
}

// TestACanaryWhoseCLILeavesAChildBehindEndsOnTime: the check's own bound holds
// even when the CLI leaves a process behind that keeps its output open.
func TestACanaryWhoseCLILeavesAChildBehindEndsOnTime(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	defer func(d time.Duration) { canaryTimeout = d }(canaryTimeout)
	canaryTimeout = 2 * time.Second
	start := time.Now()
	_, _, _ = tm.canaryCLI(context.Background(), "codex", "gpt-linger")
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("a check bounded at 2s took %s: a child of the CLI held its output open", took.Round(time.Second))
	}
}

// TestACheckWhoseCLILeavesAChildBehindEndsOnTime: the model check's bound
// holds the same way. The fake leaves its child before it reads the prompt.
func TestACheckWhoseCLILeavesAChildBehindEndsOnTime(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	defer func(d time.Duration) { checkTimeout = d }(checkTimeout)
	checkTimeout = 2 * time.Second
	start := time.Now()
	_, _, _, _ = tm.probeCLI(context.Background(), "codex", "gpt-linger")
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("a model check bounded at 2s took %s: a child of the CLI held its output open", took.Round(time.Second))
	}
}

// TestTheVersionCallEndsOnTime: a CLI that prints its version and exits
// gives that version at once, though a child it left keeps its stderr open
// for longer.
func TestTheVersionCallEndsOnTime(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	t.Setenv(canaryVersionEnv, "codex-cli 1.0 linger")
	start := time.Now()
	v, err := tm.cliVersion(context.Background(), "codex")
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the --version call took %s: a child of the CLI held its output open", took.Round(time.Second))
	}
	if err != nil || v != "codex-cli 1.0 linger" {
		t.Errorf("cliVersion = %q, %v", v, err)
	}
}

// TestAProtectedFileTheCanaryChangesIsPutBack: the check's CLI runs at the
// any-command level in the workspace, so the guard treats it as a turn: a
// protected file it changes is put back, and the change is told as the
// check's.
func TestAProtectedFileTheCanaryChangesIsPutBack(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	settings := filepath.Join(tm.ws.Root, "ritam.yaml")
	if err := os.WriteFile(settings, []byte("agents: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tm.guard = core.NewFileGuard("", settings)
	var told []domain.AgentID
	tm.guard.OnRestore = func(r core.Restore) { told = append(told, r.Agents...) }
	_, _, _ = tm.canaryCLI(context.Background(), "codex", "gpt-tamper")
	if data, _ := os.ReadFile(settings); string(data) != "agents: {}\n" {
		t.Errorf("the canary's change to a protected file was not put back: %q", data)
	}
	if !slices.Equal(told, []domain.AgentID{"sandbox-check"}) {
		t.Errorf("the change is told as the sandbox check's, got %v", told)
	}
}

// recordingHooks stands in for the review server in a canary run: it keeps
// the scope each turn begins with, gives the turn's CLI the command the turn
// lets through (canaryTurnEnv), and counts the turns ended.
type recordingHooks struct {
	mu     sync.Mutex
	scopes []ports.TurnScope
	ended  int
}

func (h *recordingHooks) HookCommand(domain.AgentKind) ports.HookCommand {
	return ports.HookCommand{Program: "/opt/ritam", Args: []string{"hook", "pretool"}, TimeoutSeconds: 30}
}

func (h *recordingHooks) BeginTurn(s ports.TurnScope) ports.HookTurn {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.scopes = append(h.scopes, s)
	return recordingTurn{h: h, only: s.Only}
}

type recordingTurn struct {
	h    *recordingHooks
	only string
}

func (t recordingTurn) Env() map[string]string { return map[string]string{canaryTurnEnv: t.only} }

func (t recordingTurn) End(ports.ToolCalls) {
	t.h.mu.Lock()
	defer t.h.mu.Unlock()
	t.h.ended++
}

// TestTheCanaryRunsInAHookTurnHeldToItsLine: with the review server there,
// the check begins a turn as the sandbox check, limited to exactly the line
// its prompt asks for, gives the CLI that turn's environment, and ends the
// turn after the run.
func TestTheCanaryRunsInAHookTurnHeldToItsLine(t *testing.T) {
	tm, _, _ := canaryTeam(t)
	hooks := &recordingHooks{}
	tm.hooks = hooks
	ok, note, err := tm.canaryCLI(context.Background(), "codex", "gpt-sandboxed-hooked")
	if !ok || err != nil {
		t.Fatalf("the CLI must get the turn, limited to its prompt's line: %v, %q, %v", ok, note, err)
	}
	hooks.mu.Lock()
	defer hooks.mu.Unlock()
	if len(hooks.scopes) != 1 || hooks.ended != 1 {
		t.Fatalf("one turn, begun and ended: %+v, ended %d", hooks.scopes, hooks.ended)
	}
	if s := hooks.scopes[0]; s.Agent != canaryAgent || s.Kind != domain.AgentKindCodex || s.Task != "" {
		t.Errorf("the turn is the sandbox check's: %+v", s)
	}
}
