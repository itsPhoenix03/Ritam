package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// policySystem builds roleConfig's team, scripted, with the settings'
// review.changes changed by edit.
func policySystem(t *testing.T, edit func(*config.ReviewChangesConfig)) *System {
	t.Helper()
	cfg := roleConfig(t)
	cfg.TUI.UseMockAgents = true
	cfg.Agents["impl"] = config.AgentConfig{Type: "claude-code", Role: "IMPLEMENTER", Enabled: true, AllowWrites: true}
	if edit != nil {
		edit(&cfg.Review.Changes)
	}
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	return sys
}

// TestReviewPolicyDefaultsFromConfig: a new task's review policy is the
// settings' review.changes -- approvals, the human's, the author as a
// reviewer -- with the settings' reviewers that take part in the task, in
// their order. A reviewer the team does not have refuses the task; a
// policy asked for is kept as asked, but never lets the author review its
// own change where the settings do not.
func TestReviewPolicyDefaultsFromConfig(t *testing.T) {
	ctx := context.Background()
	in := ports.CreateTaskInput{Title: "t", Authority: "opus", Participants: []domain.AgentID{"impl", "rev"}}

	sys := policySystem(t, nil)
	task, err := sys.Service.CreateTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if want := domain.DefaultReviewPolicy(); task.Review.Required != want.Required || len(task.Review.Reviewers) != 0 ||
		task.Review.Human || task.Review.AllowSelf || task.Review.Scope != domain.ReviewScopeChanges {
		t.Errorf("with nothing set: %+v", task.Review)
	}

	sys = policySystem(t, func(rc *config.ReviewChangesConfig) {
		rc.Required, rc.Human, rc.Reviewers = 2, true, config.ReviewerList{"watch", "rev", "opus"}
	})
	task, err = sys.Service.CreateTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if r := task.Review; r.Required != 2 || !r.Human || r.AllowSelf || r.Scope != domain.ReviewScopeChanges ||
		!slices.Equal(r.Reviewers, []domain.AgentID{"rev", "opus"}) {
		t.Errorf("from the settings: %+v", r)
	}
	stored, _ := sys.Service.GetTask(ctx, task.ID)
	if stored.Review.Required != 2 || !slices.Equal(stored.Review.Reviewers, []domain.AgentID{"rev", "opus"}) {
		t.Errorf("stored: %+v", stored.Review)
	}
	asked := in
	asked.Review = &domain.ReviewPolicy{Required: 0}
	if task, err := sys.Service.CreateTask(ctx, asked); err != nil || task.Review.Required != 0 || task.Review.Human {
		t.Errorf("a policy asked for is kept: %v, %+v", err, task)
	}
	asked.Review = &domain.ReviewPolicy{Required: 1, AllowSelf: true}
	if _, err := sys.Service.CreateTask(ctx, asked); !errors.Is(err, errAllowSelf) {
		t.Errorf("allowSelf the settings do not allow: %v", err)
	}
	err = sys.Service.SetReviewPolicy(ctx, task.ID, domain.ReviewPolicy{Required: 1, AllowSelf: true})
	if !errors.Is(err, errAllowSelf) {
		t.Errorf("allowSelf on a running task: %v", err)
	}
	if err := sys.Service.SetReviewPolicy(ctx, task.ID, domain.ReviewPolicy{Required: 3}); err != nil {
		t.Fatal(err)
	}
	if stored, _ := sys.Service.GetTask(ctx, task.ID); stored.Review.Required != 3 || stored.Review.Human {
		t.Errorf("the human's change: %+v", stored.Review)
	}

	sys = policySystem(t, func(rc *config.ReviewChangesConfig) { rc.AllowSelf = true })
	if task, err := sys.Service.CreateTask(ctx, asked); err != nil || !task.Review.AllowSelf {
		t.Errorf("the settings allow the author: %v", err)
	}
	if task, err := sys.Service.CreateTask(ctx, in); err != nil || !task.Review.AllowSelf {
		t.Errorf("and a new task takes it from them: %v", err)
	}

	sys = policySystem(t, func(rc *config.ReviewChangesConfig) { rc.Reviewers = config.ReviewerList{"rev", "ghost"} })
	before, _ := sys.Service.ListTasks(ctx)
	if _, err := sys.Service.CreateTask(ctx, in); err == nil ||
		!strings.Contains(err.Error(), "review.changes.reviewers names ghost, which the team does not have") {
		t.Errorf("a reviewer the team does not have: %v", err)
	}
	if after, _ := sys.Service.ListTasks(ctx); len(after) != len(before) {
		t.Error("the refused task was created")
	}
}

// writerSystem is roleConfig's team of real agents, none started, with an
// implementer, impl, that writes, at the widest level, and a task on
// which impl works.
func writerSystem(t *testing.T) (*System, *domain.Task) {
	t.Helper()
	cfg := roleConfig(t)
	cfg.Agents["impl"] = config.AgentConfig{Type: "claude-code", Role: "IMPLEMENTER", Enabled: true, AllowWrites: true}
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	if sys.Review == nil {
		t.Fatal("real agents need the review server")
	}
	sys.Access.Set(domain.AccessAnyCommand, nil)
	sys.Access.SetAllowUnsandboxed(true)
	task, err := sys.Service.CreateTask(context.Background(), ports.CreateTaskInput{Title: "t", Authority: "opus",
		Participants: []domain.AgentID{"impl", "rev"}})
	if err != nil {
		t.Fatal(err)
	}
	return sys, task
}

// TestARoleNarrowedWhileATurnRunsStopsItsWrites: an implementer's turn
// that started able to write keeps the tools its CLI started with. Made a
// reviewer on the task while such turns run, the review refuses their
// edits and commands from then on, saying why, and lets them read and
// search; its role given back, they write again. A turn begun read-only is
// not touched, and a turn whose task cannot be read changes nothing. (A
// turn refused three times is stopped by the review's own rule, so the
// refusals are spread over turns that all began before the change.)
func TestARoleNarrowedWhileATurnRunsStopsItsWrites(t *testing.T) {
	sys, task := writerSystem(t)
	ctx := context.Background()
	ws := sys.Config.Workspace.Root
	write, _ := json.Marshal(map[string]string{"file_path": filepath.Join(ws, "main.go"), "content": "package main"})
	edit, _ := json.Marshal(map[string]string{"file_path": filepath.Join(ws, "main.go"), "old_string": "a",
		"new_string": "b"})
	read, _ := json.Marshal(map[string]string{"file_path": filepath.Join(ws, "main.go")})
	changes := map[string]string{"Write": string(write), "Edit": string(edit), "Bash": `{"command":"go build ./..."}`}
	reads := map[string]string{"Read": string(read), "Grep": `{"pattern":"main"}`}

	turns := map[string]ports.HookTurn{}
	for tool, input := range changes {
		turn := sys.Review.BeginTurn(ports.TurnScope{Task: task.ID, Agent: "impl", Kind: domain.AgentKindClaudeCode,
			Writes: true})
		defer turn.End(ports.ToolCalls{})
		turns[tool] = turn
		if code, msg := hookRun(t, turn, tool, input); code != 0 {
			t.Fatalf("an implementer's %s: exit %d: %s", tool, code, msg)
		}
	}

	if err := sys.Service.SetRole(ctx, task.ID, "impl", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	for tool, input := range changes {
		if code, msg := hookRun(t, turns[tool], tool, input); code != 2 || !strings.Contains(msg, "not allowed by your role") ||
			!strings.Contains(msg, "is now REVIEWER") || !strings.Contains(msg, "read, and reply") {
			t.Errorf("made a reviewer, its running turn's %s: exit %d: %s", tool, code, msg)
		}
		for r, in := range reads {
			if code, msg := hookRun(t, turns[tool], r, in); code != 0 {
				t.Errorf("made a reviewer, its turn still reads: %s: exit %d: %s", r, code, msg)
			}
		}
	}

	if err := sys.Service.SetRole(ctx, task.ID, "impl", domain.RoleImplementer); err != nil {
		t.Fatal(err)
	}
	for tool, input := range changes {
		if code, msg := hookRun(t, turns[tool], tool, input); code != 0 {
			t.Errorf("its role given back, %s: exit %d: %s", tool, code, msg)
		}
	}
	sys.Access.SetWrites("impl", false)
	if code, msg := hookRun(t, turns["Write"], "Write", string(write)); code != 2 ||
		!strings.Contains(msg, "may no longer change files") {
		t.Errorf("its write access taken away: exit %d: %s", code, msg)
	}

	readOnly := sys.Review.BeginTurn(ports.TurnScope{Task: task.ID, Agent: "rev", Kind: domain.AgentKindClaudeCode})
	defer readOnly.End(ports.ToolCalls{})
	if code, msg := hookRun(t, readOnly, "Read", string(read)); code != 0 {
		t.Errorf("a reviewer's turn reads: exit %d: %s", code, msg)
	}

	lost := sys.Review.BeginTurn(ports.TurnScope{Task: "TASK-999", Agent: "opus", Kind: domain.AgentKindClaudeCode,
		Writes: true})
	defer lost.End(ports.ToolCalls{})
	if code, msg := hookRun(t, lost, "Write", string(write)); code != 2 || !strings.Contains(msg, "could not be read") {
		t.Errorf("a task that cannot be read: exit %d: %s", code, msg)
	}
}

// TestAReviewerOnTheTaskIsAskedToImplementNothing: once the human makes an
// implementer a reviewer on a task, its rights there are none, an IMPLEMENT
// sent to it is refused as one to a read-only agent is, and it is granted
// files only; on another task it keeps what it had.
func TestAReviewerOnTheTaskIsAskedToImplementNothing(t *testing.T) {
	sys, task := writerSystem(t)
	ctx := context.Background()
	if err := sys.Service.SetRole(ctx, task.ID, "impl", "reviewer"); err != nil {
		t.Fatal(err)
	}
	task, _ = sys.Service.GetTask(ctx, task.ID)
	if got, known := sys.Agents.AgentRights(task, "impl"); !known || got != (ports.AgentRights{}) {
		t.Errorf("rights %+v (known %v)", got, known)
	}
	err := sys.Orchestrator.Authority.Authorize(task, &domain.Message{FromAgent: "opus", ToAgent: "impl",
		Type: domain.MsgImplement})
	var v *orchestrator.Violation
	if !errors.As(err, &v) || v.Kind != orchestrator.ViolationRouting || !strings.Contains(v.Reason, "impl is read-only") {
		t.Errorf("an IMPLEMENT to a reviewer on the task: %v", err)
	}
	if g := sys.Access.GrantFor(task, "impl", nil); g.Level != domain.AccessFilesOnly || g.RunsCommands() {
		t.Errorf("grant %+v", g)
	}
	other := &domain.Task{ID: "TASK-002", AuthorityAgent: "opus", Participants: []domain.AgentID{"opus", "impl"}}
	if got, _ := sys.Agents.AgentRights(other, "impl"); !got.Writes {
		t.Errorf("on another task: %+v", got)
	}
}
