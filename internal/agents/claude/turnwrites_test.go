package claude

import (
	"context"
	"testing"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
)

// TestATurnTellsTheReviewWhetherItWrites: the review is told whether a
// turn's CLI was given the tools to change files, read from the role its
// agent plays on the task, so that it can hold a turn whose agent is made
// read-only while it runs. On a task that makes the agent a reviewer, its
// turn writes nothing.
func TestATurnTellsTheReviewWhetherItWrites(t *testing.T) {
	a, rec, _, _ := hookedAdapter(t, "hooked")
	a.cfg.AllowWrites = true
	acc := core.NewAccess(domain.AccessAnyCommand, nil)
	acc.SetAllowUnsandboxed(true)
	acc.SetWrites("opus", true)
	a.UseAccess(acc)
	scopes := &scopeRecorder{HookMonitor: a.hooks}
	a.UseHooks(scopes)
	reviewer := testTask()
	reviewer.ID, reviewer.AuthorityAgent = "TASK-002", "codex"
	reviewer.Roles = map[domain.AgentID]domain.AgentRole{"opus": domain.RoleReviewer}
	for i, task := range []*domain.Task{testTask(), reviewer} {
		if err := a.SendTask(context.Background(), task, msg("Run the tests.")); err != nil {
			t.Fatal(err)
		}
		if o := nextOutbound(t, a); o.Err != nil {
			t.Fatalf("turn failed: %v", o.Err)
		}
		waitFor(t, "the turn's hook report", func() bool { _, reps := rec.snapshot(); return len(reps) == i+1 })
	}
	scopes.mu.Lock()
	defer scopes.mu.Unlock()
	if len(scopes.scopes) != 2 || !scopes.scopes[0].Writes || scopes.scopes[1].Writes {
		t.Errorf("the review must be told which turn writes: %+v", scopes.scopes)
	}
}
