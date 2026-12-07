package orchestrator_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// Only the human moves a task out of PAUSED, or brings an ended one back.

// TestAnAgentMessageNeverMovesAPausedTask: a pause landed after the run loop
// had read the task, and the state the agent's message implied was applied
// to the task as it then was. Every working state is a legal move from
// PAUSED, which Resume needs, so the message took the task out of PAUSED:
// a budget pause undone without the human, and a task in a working state
// with no run behind it, which Resume refused because it was not PAUSED.
func TestAnAgentMessageNeverMovesAPausedTask(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	store := storage.NewInMemory()
	tasks := &staleOnceTasks{TaskRepository: store.Tasks}
	store.Tasks = tasks
	h := newHarnessOn(t, gw, gw, store, nil)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	_ = opus.Start(ctx)
	_ = codex.Start(ctx)
	if _, err := h.orch.Tasks.Transition(ctx, task.ID, domain.TaskPlanning, domain.HumanAgentID, "start"); err != nil {
		t.Fatal(err)
	}
	before, _ := h.orch.Tasks.Get(ctx, task.ID)
	// The budget pause lands after the run loop has read the task.
	if _, err := h.orch.Tasks.Pause(ctx, task.ID, domain.HumanAgentID, domain.PauseReasonBudget); err != nil {
		t.Fatal(err)
	}
	tasks.mu.Lock()
	tasks.stale = before
	tasks.mu.Unlock()
	if _, err := h.orch.HandleOutboundForTest(ctx, task.ID, ports.Outbound{AgentID: "codex",
		Message: domain.Message{ToAgent: "opus", Type: domain.MsgQuestion, Content: "Which path?"}}); err != nil {
		t.Fatal(err)
	}
	if cur, _ := h.orch.Tasks.Get(ctx, task.ID); cur.State != domain.TaskPaused {
		t.Fatalf("an agent's message moved the paused task to %s", cur.State)
	}
}

// TestABudgetPauseDuringRoutingIsNeverUndone: the whole path, on the memory
// store, whose writes go through after the run is cancelled. opus has spent
// $0.97 of a $1.00 budget and delegates to codex. Handing codex its turn
// finds less than a turn needs, so the task is paused and the run cancelled,
// all within the routing of the DELEGATE, which then moved the paused task
// to INVESTIGATING.
func TestABudgetPauseDuringRoutingIsNeverUndone(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	limits := defaultLimits()
	limits.MaxCostUSD = 1.0
	h := newHarness(t, limits, time.Minute, gw)
	task := createTask(t, h, "opus", "opus", "codex")

	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Usage: &ports.Usage{CostUSD: 0.97}}
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate,
		Content: "Look at the cookie handling."}}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the run never ended")
	}

	final, _ := h.orch.Tasks.Get(context.Background(), task.ID)
	if final.State != domain.TaskPaused || !strings.HasPrefix(final.PauseReason, domain.PauseReasonBudget) {
		t.Fatalf("the task is %s (%q), want PAUSED for its budget", final.State, final.PauseReason)
	}
	for _, e := range h.eventsFor(domain.EvtTaskStateChanged, task.ID) {
		if e.Details["from"] == string(domain.TaskPaused) {
			t.Errorf("nobody resumed the task, yet it left PAUSED: %s", e.Summary)
		}
	}
}

// TestAMessageAfterTheTaskEndedChangesNothing: the same stale read with the
// task completed meanwhile. The authority's FINAL_DECISION, read against the
// copy from before, was taken up: a decision proposed for a task that had
// already ended.
func TestAMessageAfterTheTaskEndedChangesNothing(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	store := storage.NewInMemory()
	tasks := &staleOnceTasks{TaskRepository: store.Tasks}
	store.Tasks = tasks
	h := newHarnessOn(t, gw, gw, store, nil)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	_ = opus.Start(ctx)
	_ = codex.Start(ctx)
	if _, err := h.orch.Tasks.Transition(ctx, task.ID, domain.TaskPlanning, domain.HumanAgentID, "start"); err != nil {
		t.Fatal(err)
	}
	before, _ := h.orch.Tasks.Get(ctx, task.ID)
	for _, s := range []domain.TaskState{domain.TaskAwaitingDecision, domain.TaskCompleted} {
		if _, err := h.orch.Tasks.Transition(ctx, task.ID, s, domain.HumanAgentID, "ended"); err != nil {
			t.Fatal(err)
		}
	}
	tasks.mu.Lock()
	tasks.stale = before
	tasks.mu.Unlock()
	done, err := h.orch.HandleOutboundForTest(ctx, task.ID, ports.Outbound{AgentID: "opus",
		Message: domain.Message{ToAgent: domain.BroadcastAgentID, Type: domain.MsgFinalDecision, Content: "Ship it."}})
	if err != nil {
		t.Fatal(err)
	}
	if !done {
		t.Error("the run loop must stop for a task that has ended")
	}
	if cur, _ := h.orch.Tasks.Get(ctx, task.ID); cur.State != domain.TaskCompleted {
		t.Fatalf("an agent's message moved the completed task to %s", cur.State)
	}
	if evs := h.eventsFor(domain.EvtDecisionCreated, task.ID); len(evs) > 0 {
		t.Errorf("a decision was proposed for a task that had ended: %s", evs[0].Summary)
	}
}

// TestAChallengeToAPausedTaskIsStillOnRecord: a message that reaches a task
// paused while it was routed moves the task nowhere, but what it says is
// kept: a CHALLENGE still opens its disagreement and goes into the shared
// knowledge, as it would have in a run.
func TestAChallengeToAPausedTaskIsStillOnRecord(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	store := storage.NewInMemory()
	tasks := &staleOnceTasks{TaskRepository: store.Tasks}
	store.Tasks = tasks
	h := newHarnessOn(t, gw, gw, store, nil)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	_ = opus.Start(ctx)
	_ = codex.Start(ctx)
	if _, err := h.orch.Tasks.Transition(ctx, task.ID, domain.TaskPlanning, domain.HumanAgentID, "start"); err != nil {
		t.Fatal(err)
	}
	before, _ := h.orch.Tasks.Get(ctx, task.ID)
	if _, err := h.orch.Tasks.Pause(ctx, task.ID, domain.HumanAgentID, domain.PauseReasonHuman); err != nil {
		t.Fatal(err)
	}
	tasks.mu.Lock()
	tasks.stale = before
	tasks.mu.Unlock()
	done, err := h.orch.HandleOutboundForTest(ctx, task.ID, ports.Outbound{AgentID: "codex",
		Message: domain.Message{ToAgent: "opus", Type: domain.MsgChallenge, Content: "The cookie path is wrong: logout must clear Path=/."}})
	if err != nil {
		t.Fatal(err)
	}
	if !done {
		t.Error("the run loop must stop for a paused task")
	}
	if cur, _ := h.orch.Tasks.Get(ctx, task.ID); cur.State != domain.TaskPaused {
		t.Fatalf("an agent's message moved the paused task to %s", cur.State)
	}
	if ds, _ := h.store.Disagreements.ListByTask(ctx, task.ID); len(ds) != 1 {
		t.Errorf("the CHALLENGE must open its disagreement, got %d", len(ds))
	}
	if hits, _ := h.store.Knowledge.Search(ctx, domain.KnowledgeQuery{Text: "cookie", TaskID: task.ID, AgentID: "codex", Limit: 10}); len(hits) == 0 {
		t.Error("the CHALLENGE must go into the shared knowledge")
	}
}
