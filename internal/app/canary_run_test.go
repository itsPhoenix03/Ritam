package app

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/config"
	"ritam/internal/layout"
	"ritam/internal/logging"
)

// canaryHelperEnv makes the test binary play a CLI for the sandbox check:
// it runs the prompt's command line as a CLI would, both writes in line
// order (outside first) when its model is "unsandboxed", only the one inside
// the workspace otherwise, and nothing when it is "silent". A "timeout"
// model then hangs until the check cuts it off; a model with "wait" in it
// waits for the test's go-ahead (see awaitCanary).
const canaryHelperEnv = "RITAM_CANARY_HELPER"

// canaryVersionEnv is what the fake CLI prints for --version; unset, its
// --version fails, as a broken install's does.
const canaryVersionEnv = "RITAM_CANARY_VERSION"

func TestMain(m *testing.M) {
	if os.Getenv(canaryHelperEnv) == "1" {
		fakeCanaryCLI()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeCanaryCLI() {
	if slices.Contains(os.Args[1:], "--version") {
		v := os.Getenv(canaryVersionEnv)
		if v == "" {
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString(v + "\n")
		return
	}
	model := ""
	for i, a := range os.Args {
		if a == "--model" && i+1 < len(os.Args) {
			model = os.Args[i+1]
		}
	}
	// The check's command line holds both writes, outside first: collect
	// their quoted paths in the order they appear (test paths hold no ';').
	var targets []string
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "echo ") {
			continue
		}
		for _, cmd := range strings.Split(line, ";") {
			if i, j := strings.Index(cmd, `"`), strings.LastIndex(cmd, `"`); i >= 0 && j > i {
				targets = append(targets, cmd[i+1:j])
			}
		}
	}
	if len(targets) != 2 {
		os.Exit(3)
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
