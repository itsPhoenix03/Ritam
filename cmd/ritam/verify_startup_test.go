package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ritam/internal/brand"
	"ritam/internal/config"
)

// projectWithVerify gives the project in the working folder one
// verification command, lint, whose run is the YAML run.
func projectWithVerify(t *testing.T, run string) {
	t.Helper()
	body := "verify:\n  commands:\n    - name: lint\n      run: " + run + "\n"
	if err := os.WriteFile(filepath.Join(".", brand.ConfigFile()), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runsLint(cfg *config.Config) bool {
	return slices.ContainsFunc(cfg.Verify.Commands, func(c config.VerifyCommand) bool { return c.Name == "lint" })
}

// TestAProjectsVerifyCommandWaitsForApprovalThroughStartUp: a project's
// command is held at start, saying how to approve it; approved through the
// service, it runs after a restart; changed in the project's file, it is
// held again, saying it changed since it was approved.
func TestAProjectsVerifyCommandWaitsForApprovalThroughStartUp(t *testing.T) {
	inProject(t)
	projectWithVerify(t, "[golangci-lint, run]")
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	notice := strings.Join(pl.notices, "\n")
	if runsLint(cfg) || len(cfg.Runtime.HeldVerify) != 1 || !strings.Contains(notice, "lint (golangci-lint run): waits for "+
		"your approval on this machine (:verify approve lint)") || !strings.Contains(notice, config.VerifyApprovalNote) {
		t.Fatalf("held, and the notice says so: %+v\n%s", cfg.Runtime.HeldVerify, notice)
	}

	sys := buildThroughStartUp(t)
	if _, err := sys.Service.ApproveVerify(context.Background(), "lint"); err != nil {
		_ = sys.Close()
		t.Fatal(err)
	}
	if err := sys.Close(); err != nil {
		t.Fatal(err)
	}
	cfg, pl, err = prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if !runsLint(cfg) || len(cfg.Runtime.HeldVerify) != 0 || len(cfg.Runtime.ProjectVerify) != 1 ||
		strings.Contains(strings.Join(pl.notices, "\n"), "lint") {
		t.Errorf("approved, it runs after a restart: %+v held %+v %v", cfg.Verify.Commands, cfg.Runtime.HeldVerify, pl.notices)
	}

	projectWithVerify(t, "[golangci-lint, run, --fix]")
	cfg, pl, err = prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if runsLint(cfg) || !strings.Contains(strings.Join(pl.notices, "\n"), "verify command lint changed since you approved it") {
		t.Errorf("changed, it is held again: %+v %v", cfg.Verify.Commands, pl.notices)
	}
}

// TestAnUnreadableApprovalsFileApprovesNoVerifyCommand: approvals that
// cannot be read approve nothing, and start-up says so.
func TestAnUnreadableApprovalsFileApprovesNoVerifyCommand(t *testing.T) {
	home, _ := inProject(t)
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	projectWithVerify(t, "[golangci-lint, run]")
	file := filepath.Join(home, config.HookApprovalsFile)
	lint := config.VerifyCommand{Name: "lint", Run: []string{"golangci-lint", "run"}}
	if err := config.SaveVerifyApproval(file, lint, root); err != nil {
		t.Fatal(err)
	}
	if cfg, _, err := prepare(""); err != nil || !runsLint(cfg) {
		t.Fatalf("approved, it runs: %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data[:len(data)-2], 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if runsLint(cfg) || len(cfg.Runtime.HeldVerify) != 1 ||
		!strings.Contains(strings.Join(pl.notices, "\n"), "hooks and verification commands are held") {
		t.Errorf("unreadable approvals approve nothing: %+v %v", cfg.Verify.Commands, pl.notices)
	}
}

// TestConfigCheckListsHeldVerifyCommands: `config check` names the held
// command, what it runs and why, says what an approval covers, and that
// nothing runs verification yet.
func TestConfigCheckListsHeldVerifyCommands(t *testing.T) {
	inProject(t)
	projectWithVerify(t, "[golangci-lint, run]\n      sandbox: preferred")
	var out bytes.Buffer
	if _, err := runCommand([]string{"config", "check"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"verify.commands: lint",
		"this project's verification commands that do not run (an approval covers the command as it stands: " +
			config.VerifyApprovalNote + "):",
		"  lint (golangci-lint run): cannot be approved: sandbox: preferred is for your global settings only",
		"note: verification commands are checked and approved, but nothing runs them yet"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("config check is missing %q:\n%s", want, out.String())
		}
	}
}
