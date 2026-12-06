package orchestrator_test

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// sumTurns adds up what the turns were billed.
func sumTurns(turns []*domain.Turn) (cost float64, in, out int64) {
	for _, tr := range turns {
		cost += tr.CostUSD
		in += tr.InputTokens
		out += tr.OutputTokens
	}
	return cost, in, out
}

// TestEveryTurnOfAShortTaskIsRecordedWithWhatItCarriedAndCost: nothing said
// which messages went into which turn, so the history could not show what an
// agent was actually given. After a three-turn task each turn is on record
// with the messages it carried, its outcome and its usage -- the deciding
// turn's, billed after the run ended, too -- and the turns add up to what
// the task was billed.
func TestEveryTurnOfAShortTaskIsRecordedWithWhatItCarriedAndCost(t *testing.T) {
	authority := func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return fake.Turn{Reply: fake.Header(domain.MsgDelegate, "codex", "Look at the cookie handling."),
				Usage: &ports.Usage{InputTokens: 300, OutputTokens: 40, CostUSD: 0.03}}
		case strings.Contains(in.Content, "Logout clears"):
			return fake.Turn{Reply: fake.Header(domain.MsgFinalDecision, "*", "Clear the cookie with Path=/."),
				Usage: &ports.Usage{InputTokens: 500, OutputTokens: 60, CostUSD: 0.05}}
		}
		return fake.Turn{}
	}
	codex := fake.New("codex", fake.Steps(fake.Turn{Reply: codexAnswer.Reply,
		Usage: &ports.Usage{InputTokens: 900, OutputTokens: 120, CostUSD: 0.11}}))
	gw := newGateway()
	gw.add(fake.New("opus", authority), domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 5*time.Second, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := h.orch.RunTask(runCtx, task.ID); err != nil {
		t.Fatal(err)
	}
	final, _ := h.orch.Tasks.Get(ctx, task.ID)
	if final.State != domain.TaskCompleted {
		t.Fatalf("state = %s, want COMPLETED", final.State)
	}

	turns, err := h.store.Turns.ListByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var agents []domain.AgentID
	for _, tr := range turns {
		agents = append(agents, tr.AgentID)
		if tr.Outcome != domain.TurnCompleted || tr.EndedAt == nil || tr.EndedAt.Before(tr.StartedAt) ||
			tr.InputTokens == 0 || tr.CostUSD == 0 || len(tr.Messages) == 0 {
			t.Errorf("an incomplete record: %+v", tr)
		}
		for _, id := range tr.Messages {
			if m, err := h.store.Messages.Get(ctx, id); err != nil || m.ToAgent != tr.AgentID {
				t.Errorf("turn %s of %s carried %s, which is not a message to it: %v %+v", tr.ID, tr.AgentID, id, err, m)
			}
		}
	}
	if len(turns) != 3 || agents[0] != "opus" || agents[1] != "codex" || agents[2] != "opus" {
		t.Fatalf("want opus, codex, opus in the order they started, got %v", agents)
	}
	cost, in, out := sumTurns(turns)
	if math.Abs(cost-final.CostUSD) > 1e-9 || in != final.InputTokens || out != final.OutputTokens {
		t.Errorf("the turns add up to $%.4f, %d in, %d out; the task was billed $%.4f, %d in, %d out",
			cost, in, out, final.CostUSD, final.InputTokens, final.OutputTokens)
	}
}

// TestAKilledTurnIsRecordedAsKilledWithItsPartialUsage: codex was working
// when the task was paused. Its turn is recorded as killed, with the tokens
// it reported before it was stopped, which the task was billed too.
func TestAKilledTurnIsRecordedAsKilledWithItsPartialUsage(t *testing.T) {
	codex := fake.New("codex", fake.Steps(fake.Turn{Latency: 10 * time.Second,
		KilledUsage: &ports.Usage{InputTokens: 7, OutputTokens: 1, CostUSD: 0.01}}))
	gw := newGateway()
	gw.add(fake.New("opus", fakeAuthority()), domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 5*time.Second, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return codex.Turns() == 1 })
	endRun(t, h, task.ID, done)

	turns, _ := h.store.Turns.ListByTask(ctx, task.ID)
	var killed *domain.Turn
	for _, tr := range turns {
		if tr.AgentID == "codex" {
			killed = tr
		}
	}
	if killed == nil || killed.Outcome != domain.TurnKilled || killed.EndedAt == nil ||
		killed.InputTokens != 7 || killed.CostUSD != 0.01 || len(killed.Messages) != 1 {
		t.Fatalf("codex's turn must be recorded killed, with its partial usage: %+v", killed)
	}
	final, _ := h.orch.Tasks.Get(ctx, task.ID)
	if cost, in, _ := sumTurns(turns); math.Abs(cost-final.CostUSD) > 1e-9 || in != final.InputTokens {
		t.Errorf("the turns add up to $%.4f and %d in; the task was billed $%.4f and %d in",
			cost, in, final.CostUSD, final.InputTokens)
	}
}

// lateUsageRace runs the race behind a late usage report: codex answers Q1
// and reports its usage, but the run loop sees it idle first and hands it
// INFO-2, which waited, as its next turn. It returns once codex has been
// billed one turn, with INFO-2's turn still running.
func lateUsageRace(t *testing.T, codex domain.AgentID, agent *promptAgent, h *harness, opus *promptAgent, task domain.TaskID) {
	t.Helper()
	ctx := context.Background()
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: codex, Type: domain.MsgDelegate, Content: "Q1: look at the cookie."}}
	waitFor(t, func() bool { return len(agent.deliveries()) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: codex, Type: domain.MsgInformation, Content: "INFO-2: also check logout."}}
	waitFor(t, func() bool { return h.orch.Backlog(task)["codex"] == 1 })

	// The adapters' order is reply, usage, then idle; the run loop can see
	// codex idle before it has read either.
	agent.finish()
	agent.out <- ports.Outbound{AgentID: codex, Message: domain.Message{ToAgent: "opus", Type: domain.MsgAnswer, Content: "A1: Path=/api."}}
	agent.out <- ports.Outbound{AgentID: codex, Usage: &ports.Usage{InputTokens: 111, OutputTokens: 11, CostUSD: 0.01}}
	waitFor(t, func() bool { return len(agent.deliveries()) == 2 }) // INFO-2's turn
	waitFor(t, func() bool {
		cur, _ := h.orch.Tasks.Get(ctx, task)
		return cur.AgentUsage["codex"].Turns == 1
	})
}

// TestALateUsageReportDoesNotEndTheNextTurn: turns are matched to usage
// reports by position, and an agent's first turn of a run was not kept
// waiting for its report. Seen idle first, codex was handed INFO-2, and
// the late report for its first turn ended INFO-2's turn and acknowledged
// its delivery while codex still worked on it: a pause then lost it.
func TestALateUsageReportDoesNotEndTheNextTurn(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(usageReporting{codex}, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), time.Minute, gw)
	task := createTask(t, h, "opus", "opus", "codex")

	done := runInBackground(h, task.ID)
	lateUsageRace(t, "codex", codex, h, opus, task.ID)
	if d := deliveryOf(t, h, task.ID, "codex", "INFO-2"); d == nil || d.Status != domain.DeliverySent {
		t.Fatalf("INFO-2's turn is still running, so its delivery should be sent: %+v", d)
	}
	endRun(t, h, task.ID, done) // the pause kills INFO-2's turn
	if d := deliveryOf(t, h, task.ID, "codex", "INFO-2"); d == nil || d.Status != domain.DeliveryQueued {
		t.Fatalf("a killed turn's message must go back to the queue: %+v", d)
	}
}

// turnCarrying returns agent's turn record that carried the message whose
// content holds text.
func turnCarrying(t *testing.T, h *harness, task domain.TaskID, agent domain.AgentID, text string) *domain.Turn {
	t.Helper()
	ctx := context.Background()
	turns, err := h.store.Turns.ListByTask(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range turns {
		if tr.AgentID != agent {
			continue
		}
		for _, id := range tr.Messages {
			if m, err := h.store.Messages.Get(ctx, id); err == nil && strings.Contains(m.Content, text) {
				return tr
			}
		}
	}
	return nil
}

// TestALateUsageReportIsBilledToItsOwnTurn: the late report of codex's
// first turn was billed to the next turn, INFO-2's, which it also ended
// while codex still worked on it, and Q1's turn was recorded as costing
// nothing. The report is Q1's turn's, and INFO-2's turn runs on.
func TestALateUsageReportIsBilledToItsOwnTurn(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(usageReporting{codex}, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), time.Minute, gw)
	task := createTask(t, h, "opus", "opus", "codex")

	done := runInBackground(h, task.ID)
	lateUsageRace(t, "codex", codex, h, opus, task.ID)
	if q1 := turnCarrying(t, h, task.ID, "codex", "Q1"); q1 == nil || q1.InputTokens != 111 || q1.EndedAt == nil {
		t.Errorf("Q1's turn must be billed its own report: %+v", q1)
	}
	if info := turnCarrying(t, h, task.ID, "codex", "INFO-2"); info == nil || info.InputTokens != 0 || info.EndedAt != nil {
		t.Errorf("INFO-2's turn is still running, unbilled: %+v", info)
	}
	endRun(t, h, task.ID, done)
}

// TestAMockAgentsTurnEndsWhenSeenIdle: an agent whose adapter sends no usage
// reports (the mock) keeps no place for one. Its turn ends when it is seen
// idle and what the turn carried is acknowledged, as before; a failure after
// that is its next turn's, which is what is retried. Kept waiting for a
// report, the ended turn would be taken for the failed one.
func TestAMockAgentsTurnEndsWhenSeenIdle(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), time.Minute, gw)
	task := createTask(t, h, "opus", "opus", "codex")

	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "Q1: look at the cookie."}}
	waitFor(t, func() bool { return len(codex.deliveries()) == 1 })
	codex.out <- ports.Outbound{AgentID: "codex", Message: domain.Message{ToAgent: "opus", Type: domain.MsgAnswer, Content: "A1: Path=/api."}}
	codex.finish()
	waitFor(t, func() bool {
		d := deliveryOf(t, h, task.ID, "codex", "Q1")
		return d != nil && d.Status == domain.DeliveryAcknowledged
	})
	if q1 := turnCarrying(t, h, task.ID, "codex", "Q1"); q1 == nil || q1.EndedAt == nil || q1.Outcome != domain.TurnCompleted {
		t.Errorf("codex's turn must end when it is seen idle: %+v", q1)
	}

	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "Q2: and the logout?"}}
	waitFor(t, func() bool { return len(codex.deliveries()) == 2 })
	codex.out <- ports.Outbound{AgentID: "codex", Err: domain.NewFailure(domain.FailureCrash, "the CLI exited with code 1", nil)}
	waitFor(t, func() bool { return len(codex.deliveries()) == 3 }) // the retry, after 20ms
	if retry := codex.deliveries()[2]; !strings.Contains(retry.Content, "Q2") || strings.Contains(retry.Content, "Q1") {
		t.Fatalf("the failure is Q2's turn's, so Q2 is retried, got:\n%s", retry.Content)
	}
	if q1 := turnCarrying(t, h, task.ID, "codex", "Q1"); q1 == nil || q1.Outcome != domain.TurnCompleted {
		t.Errorf("Q1's turn ended before the failure and stays completed: %+v", q1)
	}
	endRun(t, h, task.ID, done)
}
