package orchestrator_test

import (
	"context"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// A follow-up is the human's direction, like a resume: every agent gets a
// fresh chance, whatever happened to it in the run that completed.

// completedWithoutARun moves a new task straight to COMPLETED, as a finished
// run leaves it.
func completedWithoutARun(t *testing.T, h *harness, id domain.TaskID) {
	t.Helper()
	for _, s := range []domain.TaskState{domain.TaskPlanning, domain.TaskAwaitingDecision, domain.TaskCompleted} {
		if _, err := h.orch.Tasks.Transition(context.Background(), id, s, domain.HumanAgentID, "setup"); err != nil {
			t.Fatal(err)
		}
	}
}

func promptTeam(t *testing.T, backoff []time.Duration) (*harness, *domain.Task, *promptAgent, *promptAgent) {
	t.Helper()
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarnessWith(t, defaultLimits(), time.Minute, gw, backoff)
	return h, createTask(t, h, "opus", "opus", "codex"), opus, codex
}

// TestAFollowUpToADroppedAgentReachesIt: a task keeps its drops after it
// completes. Reopen checked that the agent asked was a participant, not that
// it was still on the task, so a follow-up to an agent dropped in the run
// was accepted, recorded and handed to nobody, and nothing told the human.
func TestAFollowUpToADroppedAgentReachesIt(t *testing.T) {
	h, task, _, codex := promptTeam(t, []time.Duration{20 * time.Millisecond})
	ctx := context.Background()
	completedWithoutARun(t, h, task.ID)
	if _, err := h.orch.Tasks.DropAgent(ctx, task.ID, "codex", "codex's turn failed 4 times in a row"); err != nil {
		t.Fatal(err)
	}
	if err := h.orch.Reopen(ctx, task.ID, "codex", "FOLLOWUP-Q: did logout clear the cookie?"); err != nil {
		t.Fatal(err)
	}
	done := runInBackground(h, task.ID) // what Service.FollowUp does
	waitFor(t, func() bool { return containing(codex.deliveries(), "FOLLOWUP-Q") == 1 })
	if cur, _ := h.orch.Tasks.Get(ctx, task.ID); cur.IsDropped("codex") {
		t.Fatalf("codex is still dropped: %v", cur.Dropped)
	}
	endRun(t, h, task.ID, done)
}

// TestAFollowUpLetsTheAuthorityDelegateToAFormerlyDroppedAgent: with the
// drop kept, the authority's own DELEGATE in the follow-up was refused and
// closed back to it, so the human could not reach that agent through the
// authority either.
func TestAFollowUpLetsTheAuthorityDelegateToAFormerlyDroppedAgent(t *testing.T) {
	h, task, opus, codex := promptTeam(t, []time.Duration{20 * time.Millisecond})
	ctx := context.Background()
	completedWithoutARun(t, h, task.ID)
	if _, err := h.orch.Tasks.DropAgent(ctx, task.ID, "codex", "codex's turn failed 4 times in a row"); err != nil {
		t.Fatal(err)
	}
	if err := h.orch.Reopen(ctx, task.ID, "opus", "FOLLOWUP-Q: have codex check the logout path"); err != nil {
		t.Fatal(err)
	}
	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return containing(opus.deliveries(), "FOLLOWUP-Q") == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "CHECK-LOGOUT"}}
	waitFor(t, func() bool {
		return containing(codex.deliveries(), "CHECK-LOGOUT") == 1 || len(h.eventsFor(domain.EvtRequestAbandoned, task.ID)) > 0
	})
	if evs := h.eventsFor(domain.EvtRequestAbandoned, task.ID); len(evs) > 0 {
		t.Fatalf("opus's DELEGATE to codex was closed instead of delivered: %s", evs[0].Summary)
	}
	endRun(t, h, task.ID, done)
}

// TestAFollowUpClearsFailureCounts: an agent's run of failed turns outlived
// the run that completed. codex failed twice, its second retry said nothing,
// and opus decided. The human then asked opus, who handed codex the work;
// codex's first failure on it was counted as its third and dropped it, with
// two retries allowed, instead of being retried. The agent asked is not the
// only one whose count goes.
func TestAFollowUpClearsFailureCounts(t *testing.T) {
	h, task, opus, codex := promptTeam(t, []time.Duration{20 * time.Millisecond, 20 * time.Millisecond})
	ctx := context.Background()
	overloaded := ports.Outbound{AgentID: "codex", Err: domain.NewFailure(domain.FailureOverloaded, "529 overloaded", nil)}

	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "JOB-1"}}
	opus.finish()
	for i := 1; i <= 2; i++ {
		waitFor(t, func() bool { return len(codex.deliveries()) == i })
		codex.out <- overloaded
		codex.finish()
	}
	// The second retry: codex says nothing, which does not end its run of
	// failures, and opus decides without it. A decision taken while the
	// retry is still marked pending would be deferred.
	waitFor(t, func() bool {
		return len(codex.deliveries()) == 3 && !h.orch.RetryPendingForTest(task.ID, "codex")
	})
	codex.finish()
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: domain.BroadcastAgentID, Type: domain.MsgFinalDecision, Content: "Decided without codex."}}
	waitRun(t, done)
	if first, _ := h.orch.Tasks.Get(ctx, task.ID); first.State != domain.TaskCompleted || first.IsDropped("codex") {
		t.Fatalf("the first run ended %s with drops %v; want COMPLETED with codex on the task", first.State, first.Dropped)
	}

	if err := h.orch.Reopen(ctx, task.ID, "opus", "FOLLOWUP-Q: have codex check the logout path"); err != nil {
		t.Fatal(err)
	}
	done = runInBackground(h, task.ID)
	waitFor(t, func() bool { return containing(opus.deliveries(), "FOLLOWUP-Q") == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "JOB-2"}}
	waitFor(t, func() bool { return containing(codex.deliveries(), "JOB-2") == 1 })
	codex.out <- overloaded
	codex.finish()
	waitFor(t, func() bool {
		return len(h.eventsFor(domain.EvtAgentRetried, task.ID)) == 3 || len(h.eventsFor(domain.EvtAgentDropped, task.ID)) > 0
	})
	if evs := h.eventsFor(domain.EvtAgentDropped, task.ID); len(evs) > 0 {
		t.Fatalf("codex's first failure in the follow-up was counted with the run before it: %s", evs[0].Summary)
	}
	waitFor(t, func() bool { return containing(codex.deliveries(), "JOB-2") == 2 })
	endRun(t, h, task.ID, done)
}

// TestAFollowUpClearsUnreadableReplyCounts: the run of unreadable replies is
// stored with the task, and it outlived the run too. With one counted when
// the task completed, codex's first unreadable reply in the follow-up was
// taken as its second in a row and dropped it, where it should have been
// asked again.
func TestAFollowUpClearsUnreadableReplyCounts(t *testing.T) {
	h, task, _, codex := promptTeam(t, []time.Duration{20 * time.Millisecond})
	ctx := context.Background()
	completedWithoutARun(t, h, task.ID)
	if _, err := h.orch.Tasks.NoteMalformed(ctx, task.ID, "codex"); err != nil {
		t.Fatal(err)
	}
	if err := h.orch.Reopen(ctx, task.ID, "codex", "FOLLOWUP-Q: did logout clear the cookie?"); err != nil {
		t.Fatal(err)
	}
	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return containing(codex.deliveries(), "FOLLOWUP-Q") == 1 })
	codex.out <- ports.Outbound{AgentID: "codex", Err: domain.NewFailure(domain.FailureMalformed, "a reply with no header", nil)}
	codex.finish()
	waitFor(t, func() bool {
		return len(codex.deliveries()) == 2 || len(h.eventsFor(domain.EvtAgentDropped, task.ID)) > 0
	})
	if evs := h.eventsFor(domain.EvtAgentDropped, task.ID); len(evs) > 0 {
		t.Fatalf("codex's first unreadable reply in the follow-up was counted with the run before it: %s", evs[0].Summary)
	}
	endRun(t, h, task.ID, done)
}
