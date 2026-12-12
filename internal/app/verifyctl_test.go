package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
)

var (
	buildCommand = config.VerifyCommand{Name: "build", Run: []string{"go", "build", "./..."}}
	lintCommand  = config.VerifyCommand{Name: "lint", Run: []string{"golangci-lint", "run"}, Writes: []string{"out"}}
)

// heldVerifyConfig is a configuration whose global settings run build and
// whose project holds lint for approval, with an app home for approvals.
func heldVerifyConfig(t *testing.T) (cfg *config.Config, root, approvals string) {
	t.Helper()
	cfg = config.Default()
	cfg.Runtime.HomeDir = t.TempDir()
	cfg.Verify.Commands = []config.VerifyCommand{buildCommand}
	cfg.Runtime.HeldVerify = []config.HeldVerify{{Command: lintCommand}}
	return cfg, t.TempDir(), filepath.Join(cfg.Runtime.HomeDir, config.HookApprovalsFile)
}

// TestApprovingAVerifyCommand: a held command does not run; approved, it
// runs as it stood, the approval is kept for the next start, the open tasks
// record it with its fingerprint and what it covers, and it needs no
// second approval. The global settings' command needs none.
func TestApprovingAVerifyCommand(t *testing.T) {
	cfg, root, file := heldVerifyConfig(t)
	c := newVerifyControl(cfg, root)
	var events []domain.Event
	c.publish = func(e domain.Event) { events = append(events, e) }
	c.openTasks = func(context.Context) []domain.TaskID { return []domain.TaskID{"TASK-001"} }
	ctx := context.Background()

	if lines := c.heldLines(); len(lines) != 1 || !strings.HasPrefix(lines[0], "lint (golangci-lint run; writes out): waits") {
		t.Errorf("held: %v", lines)
	}
	if _, _, err := c.command("lint"); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Errorf("a held command does not run: %v", err)
	}
	if cmd, fp, err := c.command("build"); err != nil || cmd.Name != "build" || fp != config.VerifyFingerprint(buildCommand, root) {
		t.Errorf("the global command runs: %+v %s %v", cmd, fp, err)
	}
	if err := c.approve(ctx, "lint"); err != nil {
		t.Fatal(err)
	}
	cmd, fp, err := c.command("lint")
	if err != nil || !cmd.Same(lintCommand) || fp != config.VerifyFingerprint(lintCommand, root) {
		t.Errorf("approved, it runs as it stood: %+v %s %v", cmd, fp, err)
	}
	if len(c.heldLines()) != 0 {
		t.Errorf("nothing is held: %v", c.heldLines())
	}
	a, err := config.LoadHookApprovals(file)
	if err != nil || a.Verify(lintCommand, root) != config.VerifyApproved {
		t.Errorf("the approval is kept for the next start: %v", err)
	}
	if len(events) != 1 || events[0].TaskID != "TASK-001" || events[0].Details["verify"] != "lint" ||
		events[0].Details["fingerprint"] != fp || !strings.Contains(events[0].Summary, config.VerifyApprovalNote) {
		t.Errorf("the open task records the approval: %+v", events)
	}
	for name, want := range map[string]string{"lint": "approved already", "build": "your global settings",
		"nothing": "waits for approval as \"nothing\""} {
		if err := c.approve(ctx, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("approving %s: want %q, got %v", name, want, err)
		}
	}
	if _, _, err := c.command("nothing"); err == nil {
		t.Error("an unknown command does not run")
	}
}

// TestARefusedVerifyCommandCannotBeApproved: a command only the global
// settings may run stays held, and nothing is written.
func TestARefusedVerifyCommandCannotBeApproved(t *testing.T) {
	cfg, root, file := heldVerifyConfig(t)
	cfg.Runtime.HeldVerify[0].Refused = "sandbox: off is for your global settings only"
	c := newVerifyControl(cfg, root)
	if err := c.approve(context.Background(), "lint"); err == nil || !strings.Contains(err.Error(), "cannot be approved: sandbox: off") {
		t.Errorf("refused: %v", err)
	}
	if _, _, err := c.command("lint"); err == nil {
		t.Error("it stays held")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("nothing is written: %v", err)
	}
}

// TestAVerifyApprovalThatCannotBeSavedApprovesNothing: with an approvals
// file that cannot be read, the approval is refused and the command stays
// held, rather than running for this run only.
func TestAVerifyApprovalThatCannotBeSavedApprovesNothing(t *testing.T) {
	cfg, root, file := heldVerifyConfig(t)
	if err := os.WriteFile(file, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newVerifyControl(cfg, root)
	if err := c.approve(context.Background(), "lint"); err == nil || !strings.Contains(err.Error(), "was not approved") {
		t.Errorf("an approval that cannot be saved is refused: %v", err)
	}
	if _, _, err := c.command("lint"); err == nil || len(c.heldLines()) != 1 {
		t.Errorf("it stays held: %v %v", err, c.heldLines())
	}
}

// TestAChangedVerifyCommandIsHeldAgain: a project's command that no longer
// has the fingerprint it was approved at does not run: it is held again,
// as changed, and runs once approved again.
func TestAChangedVerifyCommandIsHeldAgain(t *testing.T) {
	cfg, root, _ := heldVerifyConfig(t)
	cfg.Runtime.HeldVerify = nil
	cfg.Verify.Commands = append(cfg.Verify.Commands, lintCommand)
	cfg.Runtime.ProjectVerify = []config.VerifyCommand{lintCommand}
	c := newVerifyControl(cfg, root)
	if _, _, err := c.command("lint"); err != nil {
		t.Fatalf("approved, it runs: %v", err)
	}
	c.commands[1].Run = []string{"golangci-lint", "run", "--fix"}
	_, _, err := c.command("lint")
	if err == nil || !strings.Contains(err.Error(), "verify command lint changed since you approved it") {
		t.Fatalf("changed, it is held again: %v", err)
	}
	if lines := c.heldLines(); len(lines) != 1 || !strings.Contains(lines[0], "--fix") {
		t.Errorf("held as it stands now: %v", lines)
	}
	if _, _, err := c.command("lint"); err == nil {
		t.Error("and stays held")
	}
	if err := c.approve(context.Background(), "lint"); err != nil {
		t.Fatal(err)
	}
	if cmd, _, err := c.command("lint"); err != nil || len(cmd.Run) != 3 {
		t.Errorf("approved again, it runs as it now stands: %+v %v", cmd, err)
	}
}

// TestTheServiceApprovesAVerifyCommand: the settings tab's review info lists
// the held commands with why, and the service approves one.
func TestTheServiceApprovesAVerifyCommand(t *testing.T) {
	cfg, root, _ := heldVerifyConfig(t)
	cfg.Storage.Backend = "memory"
	cfg.Runtime.HookRoot = root
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	ctx := context.Background()
	info, err := sys.Service.Review(ctx)
	if err != nil || len(info.HeldVerify) != 1 || !strings.Contains(info.HeldVerify[0], ":verify approve lint") {
		t.Fatalf("the held command is listed: %+v %v", info.HeldVerify, err)
	}
	if _, err := sys.Service.ApproveVerify(ctx, "nothing"); err == nil {
		t.Error("an unknown command is not approved")
	}
	info, err = sys.Service.ApproveVerify(ctx, " lint ")
	if err != nil || len(info.HeldVerify) != 0 {
		t.Errorf("approved, nothing is held: %+v %v", info.HeldVerify, err)
	}
}
