package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/sandbox"
	"ritam/internal/verify"
)

// TestTheRunnerTakesItsCommandsFromTheVerifyControl: the runner asks the
// verify control for each command, so a project's command held for
// approval, or changed since it was approved, is refused with why before
// anything runs, and the global settings' command goes on to the sandbox.
// Here no backend confines writes, so that one is refused there in turn:
// nothing in this test starts a program.
func TestTheRunnerTakesItsCommandsFromTheVerifyControl(t *testing.T) {
	cfg, root, _ := heldVerifyConfig(t)
	c := newVerifyControl(cfg, root)
	home := t.TempDir()
	m := sandbox.NewManager(sandbox.Config{Backend: sandbox.Auto, Guarded: sandbox.Guarded{UserHome: home,
		AppHome: filepath.Join(home, "ritam")}}, nil, nil, sandbox.None())
	r, err := verify.New(verify.Options{Root: root, Commands: c.command, Isolation: "workspace", Network: "off", Sandbox: m})
	if err != nil {
		t.Fatal(err)
	}
	run := func(n int, name string) *domain.VerificationRun {
		t.Helper()
		got, err := r.Run(context.Background(), ports.VerifyRequest{ID: domain.FormatVerificationRunID(n), Task: "TASK-001", Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if got := run(1, "lint"); got.Status != domain.VerificationError || !strings.Contains(got.Reason, "does not run") ||
		got.Fingerprint != "" || got.Attempts != 0 {
		t.Errorf("a held command is refused: %+v", got)
	}
	if got := run(2, "build"); got.Status != domain.VerificationError || got.Fingerprint == "" ||
		!strings.HasPrefix(got.Reason, "no sandbox available for verification") {
		t.Errorf("the global command goes on to the sandbox, which has none to give: %+v", got)
	}

	if err := c.approve(context.Background(), "lint"); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.commands[1].Run = []string{"golangci-lint", "run", "--fix"}
	c.mu.Unlock()
	if got := run(3, "lint"); got.Status != domain.VerificationError ||
		!strings.Contains(got.Reason, "changed since you approved it") || got.Attempts != 0 {
		t.Errorf("a changed command is refused: %+v", got)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("nothing was made in the project: %v %v", entries, err)
	}
}

// TestTheVerifyPointsAreTheSettings: the orchestrator's names for when a
// command runs are the settings' own.
func TestTheVerifyPointsAreTheSettings(t *testing.T) {
	if ports.VerifyAfterChange != config.VerifyAfterChange || ports.VerifyBeforeLand != config.VerifyBeforeLand ||
		ports.VerifyBeforeDecision != config.VerifyBeforeDecision {
		t.Fatal("the orchestrator and the settings name the verify points differently")
	}
}

// TestTheVerifyControlIsThePlan: the orchestrator sees every command in
// force, held ones too, with when it runs, whether it binds and which
// paths it watches; an approved command is there once.
func TestTheVerifyControlIsThePlan(t *testing.T) {
	cfg, root, _ := heldVerifyConfig(t)
	optional := false
	cfg.Verify.Commands = []config.VerifyCommand{{Name: "build", Run: []string{"go", "build"},
		When: []string{config.VerifyAfterChange}, Paths: []string{"**/*.go"}},
		{Name: "docs", Run: []string{"mdlint"}, When: []string{config.VerifyBeforeDecision}, Required: &optional}}
	c := newVerifyControl(cfg, root)
	got := c.VerifyCommands()
	if len(got) != 3 || got[0].Name != "build" || got[1].Name != "docs" || got[2].Name != "lint" {
		t.Fatalf("plan %+v", got)
	}
	if !got[0].Required || !got[0].RunsAt(ports.VerifyAfterChange) || got[0].RunsAt(ports.VerifyBeforeDecision) ||
		got[0].Watches == nil || !got[0].Watches("a/b.go") || got[0].Watches("README.md") {
		t.Errorf("build %+v", got[0])
	}
	if got[1].Required || !got[1].RunsAt(ports.VerifyBeforeDecision) || got[1].Watches != nil {
		t.Errorf("docs %+v", got[1])
	}
	if !got[2].Required || len(got[2].When) != 0 {
		t.Errorf("the held lint %+v", got[2])
	}
	if err := c.approve(context.Background(), "lint"); err != nil {
		t.Fatal(err)
	}
	if got := c.VerifyCommands(); len(got) != 3 {
		t.Errorf("approved, lint is there once: %+v", got)
	}
}

// TestTheVerifierRefusesWhatCannotRunHere: the runner the app builds takes
// its commands from the verify control and its sandbox from the settings.
// A held command is refused with why; one that needs a sandbox is refused
// when this machine has no verified one; nothing starts. Verification
// turned off builds no runner, and one that cannot be built refuses each
// run with why.
func TestTheVerifierRefusesWhatCannotRunHere(t *testing.T) {
	cfg, root, _ := heldVerifyConfig(t)
	ctl := newVerifyControl(cfg, root)
	v := newVerifier(cfg, root, ctl, nil, nil, logging.NewDiscard())
	if v == nil {
		t.Fatal("no runner with verification on")
	}
	run := func(v ports.Verifier, n int, name string) *domain.VerificationRun {
		t.Helper()
		got, err := v.Run(context.Background(), ports.VerifyRequest{ID: domain.FormatVerificationRunID(n),
			Task: "TASK-001", Name: name, ChangeSet: "CS-001", Hash: "sha256:1"})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := run(v, 1, "lint"); got.Status != domain.VerificationError || !strings.Contains(got.Reason, "does not run") ||
		got.Attempts != 0 {
		t.Errorf("a held command %+v", got)
	}
	if got := run(v, 2, "build"); got.Status != domain.VerificationError || got.Attempts != 0 ||
		!strings.HasPrefix(got.Reason, "no sandbox available for verification") {
		t.Errorf("a command that needs a sandbox, on a machine with none verified: %+v", got)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("nothing was made in the project: %v %v", entries, err)
	}

	bad := newVerifier(cfg, "relative", ctl, nil, nil, logging.NewDiscard())
	if got := run(bad, 3, "build"); got.Status != domain.VerificationError || got.ID != "VR-003" ||
		got.ChangeSet != "CS-001" || !strings.Contains(got.Reason, "cannot run") {
		t.Errorf("a runner that could not be built %+v", got)
	}
	cfg.Verify.Enabled = false
	if newVerifier(cfg, root, ctl, nil, nil, logging.NewDiscard()) != nil {
		t.Error("a runner with verification off")
	}
}

// TestSandboxLimitsFromTheSettings: the settings' megabytes are the
// sandbox's bytes, and a negative setting is no limit.
func TestSandboxLimitsFromTheSettings(t *testing.T) {
	got := sandboxLimits(config.SandboxLimits{Timeout: time.Minute, MemoryMB: 512, Processes: 64, CPUPercent: 50,
		OutputMB: 8, DiskMB: 1024})
	want := sandbox.Limits{Timeout: time.Minute, MemoryBytes: 512 << 20, MaxProcesses: 64, CPUPercent: 50,
		OutputBytes: 8 << 20, DiskBytes: 1 << 30}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := sandboxLimits(config.SandboxLimits{Timeout: -1, MemoryMB: -1, Processes: -1, CPUPercent: -1,
		OutputMB: -1, DiskMB: -1}); got != (sandbox.Limits{}) {
		t.Errorf("negative limits %+v", got)
	}
}
