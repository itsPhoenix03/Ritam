package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ritam/internal/domain"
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
