package orchestrator_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// reply is one message of from's reply, read as the run loop reads it.
func (r *inboxRig) reply(t *testing.T, from, to domain.AgentID, typ domain.MessageType, content string) {
	t.Helper()
	r.outbound(t, ports.Outbound{AgentID: from, Message: domain.Message{FromAgent: from, ToAgent: to, Type: typ, Content: content}})
}

// outbound takes out as the run loop does, which hands out what waits
// after each.
func (r *inboxRig) outbound(t *testing.T, out ports.Outbound) {
	t.Helper()
	if _, err := r.h.orch.HandleOutboundForTest(context.Background(), r.task.ID, out); err != nil {
		t.Fatal(err)
	}
	r.dispatch()
}

// usage is a usage report of agent's turn.
func usage(agent domain.AgentID) ports.Outbound {
	return ports.Outbound{AgentID: agent, Usage: &ports.Usage{InputTokens: 100, OutputTokens: 20}}
}

// batchClock sets the batch clock to start plus each offset in turn.
type batchClock struct{ start, now time.Time }

func newBatchClock(t *testing.T) *batchClock {
	c := &batchClock{start: time.Now()}
	c.now = c.start
	t.Cleanup(orchestrator.SetBatchClockForTest(func() time.Time { return c.now }))
	return c
}

func (c *batchClock) at(d time.Duration) { c.now = c.start.Add(d) }

// runTwoQuestions runs a task in which the authority's first reply is two
// questions to codex, under c, and returns codex.
func runTwoQuestions(t *testing.T, c orchestrator.Communication) (*fake.Agent, *harness, *domain.Task, error) {
	t.Helper()
	opus := fake.New("opus", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return fake.Reply(fake.Header(domain.MsgQuestion, "codex", "Which path does logout clear?") +
				fake.Header(domain.MsgQuestion, "codex", "Which path does login set?"))
		case strings.Contains(in.Content, "Logout clears"):
			return fake.Reply(fake.Header(domain.MsgFinalDecision, "*", "Clear the cookie with Path=/."))
		}
		return fake.Turn{}
	})
	codex := fake.New("codex", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		return fake.Reply(fake.Header(domain.MsgAnswer, "opus", "Logout clears Path=/api; login sets Path=/."))
	})
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 5*time.Second, gw)
	orchestrator.SetCommunicationForTest(h.orch, c)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := h.orch.RunTask(ctx, task.ID)
	return codex, h, task, err
}

// TestTwoMessagesOneTurn: the authority's reply is two questions to codex.
// codex was free when the first was read, and used to take a turn for it
// alone and another for the second; now its turn waits for the rest of the
// reply, and it gets both in one.
func TestTwoMessagesOneTurn(t *testing.T) {
	codex, h, task, err := runTwoQuestions(t, orchestrator.Communication{BatchBoundary: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	got := codex.Received()
	if len(got) != 1 || !strings.Contains(got[0].Content, "logout clear") || !strings.Contains(got[0].Content, "login set") {
		t.Fatalf("codex must get both questions in one turn, got %d turns: %+v", len(got), got)
	}
	if turns := turnsOf(t, h, task.ID, "codex"); len(turns) != 1 || len(turns[0].Messages) != 2 {
		t.Errorf("one turn carrying both is recorded: %+v", turns)
	}
	if final, _ := h.orch.Tasks.Get(context.Background(), task.ID); final.State != domain.TaskCompleted {
		t.Errorf("state %s (%s), want COMPLETED", final.State, final.PauseReason)
	}
}

// TestBoundaryOff: communication.batchBoundary 0 hands each message over as
// it comes, as before: codex's first turn has the first question alone.
func TestBoundaryOff(t *testing.T) {
	codex, _, _, _ := runTwoQuestions(t, orchestrator.Communication{})
	got := codex.Received()
	if len(got) < 2 || !strings.Contains(got[0].Content, "logout clear") || strings.Contains(got[0].Content, "login set") {
		t.Fatalf("with the boundary off codex's first turn is the first question alone: %+v", got)
	}
}

// TestBoundaryCapReleases: a sender whose usage report never comes holds
// nobody longer than the boundary. Until then the task is busy, since a
// turn is about to start.
func TestBoundaryCapReleases(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{BatchBoundary: 2 * time.Second})
	clock := newBatchClock(t)
	r.outbound(t, usage("codex")) // codex's adapter reports usage after each turn
	r.reply(t, "codex", "scout", domain.MsgQuestion, "Which revision has the two-heap design?")
	if n := len(r.scout.deliveries()); n != 0 {
		t.Fatalf("scout was handed a reply still being read: %d deliveries", n)
	}
	if !r.h.orch.BusyForTest(context.Background(), r.task.ID) {
		t.Error("a turn held at the boundary is about to start: the task is busy")
	}
	// A later message of the same reply does not move the bound.
	clock.at(time.Second)
	r.reply(t, "codex", "scout", domain.MsgQuestion, "Is the old heap still used?")
	clock.at(2*time.Second - time.Millisecond)
	r.dispatch()
	if n := len(r.scout.deliveries()); n != 0 {
		t.Fatalf("released before the boundary: %d deliveries", n)
	}
	clock.at(2 * time.Second)
	if r.h.orch.BusyForTest(context.Background(), r.task.ID) {
		t.Error("past the boundary nothing is held, so the task is not busy for it")
	}
	r.dispatch()
	if got := r.scout.deliveries(); len(got) != 1 || !strings.Contains(got[0].Content, "two-heap design") ||
		!strings.Contains(got[0].Content, "old heap") {
		t.Fatalf("the boundary must release scout with both: %+v", got)
	}
}

// reportingAgent is a prompt agent whose adapter says it reports usage after
// each turn, as the CLI adapters do.
type reportingAgent struct{ *promptAgent }

func (reportingAgent) ReportsUsage() bool { return true }

// newUsageRig is the inbox rig under c, codex's adapter reporting usage.
func newUsageRig(t *testing.T, c orchestrator.Communication) *inboxRig {
	t.Helper()
	r := &inboxRig{opus: newPromptAgent("opus"), codex: newPromptAgent("codex"), scout: newPromptAgent("scout")}
	gw := newGateway()
	gw.add(r.opus, domain.RoleAuthority)
	gw.add(reportingAgent{r.codex}, domain.RoleImplementer)
	gw.add(r.scout, domain.RoleImplementer)
	r.h = newHarness(t, defaultLimits(), time.Minute, gw)
	orchestrator.SetCommunicationForTest(r.h.orch, c)
	r.task = createTask(t, r.h, "opus", "opus", "codex", "scout")
	for _, a := range []*promptAgent{r.opus, r.codex, r.scout} {
		_ = a.Start(context.Background())
	}
	r.h.orch.OpenInbox(r.task.ID)
	return r
}

// TestABoundaryOpensForATurnThatReportsUsage: before its adapter has sent
// a usage report in this run, an agent's reply opens a boundary because its
// turn will end with one: while the turn runs, and once it is seen to end
// with the report still due.
func TestABoundaryOpensForATurnThatReportsUsage(t *testing.T) {
	for _, ended := range []bool{false, true} {
		r := newUsageRig(t, orchestrator.Communication{BatchBoundary: 2 * time.Second})
		newBatchClock(t)
		r.send(t, "opus", "codex", domain.MsgImplement, "Clear the cookie with Path=/.")
		if ended {
			r.codex.finish()
			r.dispatch() // codex is seen idle: its turn ended, its report still due
		}
		r.reply(t, "codex", "scout", domain.MsgQuestion, "Which revision has the two-heap design?")
		if n := len(r.scout.deliveries()); n != 0 {
			t.Fatalf("turn ended %v: scout was handed a reply still being read: %d deliveries", ended, n)
		}
		r.outbound(t, usage("codex"))
		if n := len(r.scout.deliveries()); n != 1 {
			t.Fatalf("turn ended %v: the report must release scout: %d deliveries", ended, n)
		}
	}
}

// TestABoundaryEndsWithTheReply: the reply ends with its usage report, a
// failure, a kill or the run stopping, and the recipient is handed the
// whole of it at once, never left held.
func TestABoundaryEndsWithTheReply(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(r *inboxRig)
	}{
		{"usage report", func(r *inboxRig) { r.outbound(t, usage("codex")) }},
		{"failure", func(r *inboxRig) {
			r.outbound(t, ports.Outbound{AgentID: "codex", Err: domain.NewFailure(domain.FailureMalformed, "no header", nil)})
		}},
		{"killed", func(r *inboxRig) {
			r.outbound(t, ports.Outbound{AgentID: "codex", Err: domain.NewFailure(domain.FailureCancelled, "cancelled", nil)})
		}},
		{"stopped run", func(r *inboxRig) {
			r.h.orch.KillTurnsForTest(context.Background(), r.task.ID)
			r.dispatch()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{BatchBoundary: 2 * time.Second})
			newBatchClock(t)
			r.outbound(t, usage("codex"))
			r.reply(t, "codex", "scout", domain.MsgQuestion, "Which revision has the two-heap design?")
			r.reply(t, "codex", "scout", domain.MsgQuestion, "Is the old heap still used?")
			if n := len(r.scout.deliveries()); n != 0 {
				t.Fatalf("scout was handed part of a reply: %d deliveries", n)
			}
			tc.end(r)
			got := r.scout.deliveries()
			if len(got) != 1 || !strings.Contains(got[0].Content, "two-heap design") || !strings.Contains(got[0].Content, "old heap") {
				t.Fatalf("scout must get the whole reply in one turn once it ends: %+v", got)
			}
		})
	}
}

// TestABoundaryHoldsOnlyItsSendersMessages: a recipient with nothing from a
// sender still replying is handed its inbox at once, and so is one whose
// sender's adapter sends no usage report to end its reply.
func TestABoundaryHoldsOnlyItsSendersMessages(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{BatchBoundary: 2 * time.Second})
	newBatchClock(t)
	r.outbound(t, usage("codex"))
	r.reply(t, "codex", "scout", domain.MsgQuestion, "Which revision has the two-heap design?")
	r.send(t, "scout", "opus", domain.MsgQuestion, "Is rev 4 the two-heap design?")
	if got := r.opus.deliveries(); len(got) != 1 {
		t.Errorf("opus waits for nobody's reply: %d deliveries", len(got))
	}
	// scout reports no usage: its replies open no boundary.
	r.reply(t, "scout", "opus", domain.MsgInformation, "Rev 4 has it.")
	r.opus.finish()
	r.dispatch()
	if got := r.opus.deliveries(); len(got) != 2 {
		t.Errorf("a sender with no usage report holds nobody: %d deliveries", len(got))
	}
	if n := len(r.scout.deliveries()); n != 0 {
		t.Errorf("scout is still held for codex's reply: %d deliveries", n)
	}
}

// TestSettleCombinesSenders: with a settle window, an idle agent's turn
// waits until no message has come for the window, so two senders' messages
// that come close together are read in one turn.
func TestSettleCombinesSenders(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Settle: 300 * time.Millisecond,
		MaxSettle: 2 * time.Second})
	clock := newBatchClock(t)
	at := func(d time.Duration, from domain.AgentID, content string) {
		clock.at(d)
		m := &domain.Message{FromAgent: from, ToAgent: "codex", Type: domain.MsgQuestion, Content: content,
			Timestamp: clock.now}
		if err := r.h.orch.Bus.Route(context.Background(), r.task, m); err != nil {
			t.Fatal(err)
		}
		r.dispatch()
	}
	at(0, "scout", "Which revision has the two-heap design?")
	if !r.h.orch.BusyForTest(context.Background(), r.task.ID) {
		t.Error("a turn in its settle window is about to start: the task is busy")
	}
	at(200*time.Millisecond, "opus", "Is the old heap still used?")
	clock.at(499 * time.Millisecond)
	r.dispatch()
	if n := len(r.codex.deliveries()); n != 0 {
		t.Fatalf("codex's turn started inside the settle window: %d deliveries", n)
	}
	clock.at(500 * time.Millisecond)
	r.dispatch()
	got := r.codex.deliveries()
	if len(got) != 1 || !strings.Contains(got[0].Content, "two-heap") || !strings.Contains(got[0].Content, "old heap") {
		t.Fatalf("both senders' messages share one turn: %+v", got)
	}
}

// TestMaxSettleCapsTheSettle: messages that keep coming hold the turn no
// longer than maxSettle after the oldest.
func TestMaxSettleCapsTheSettle(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Settle: 300 * time.Millisecond,
		MaxSettle: 500 * time.Millisecond})
	clock := newBatchClock(t)
	for i, d := range []time.Duration{0, 200 * time.Millisecond, 400 * time.Millisecond} {
		clock.at(d)
		m := &domain.Message{FromAgent: "scout", ToAgent: "codex", Type: domain.MsgQuestion,
			Content: "Question " + string(rune('A'+i)) + "?", Timestamp: clock.now}
		if err := r.h.orch.Bus.Route(context.Background(), r.task, m); err != nil {
			t.Fatal(err)
		}
	}
	clock.at(499 * time.Millisecond)
	r.dispatch()
	if n := len(r.codex.deliveries()); n != 0 {
		t.Fatalf("released before maxSettle: %d deliveries", n)
	}
	clock.at(500 * time.Millisecond)
	r.dispatch()
	if got := r.codex.deliveries(); len(got) != 1 || !strings.Contains(got[0].Content, "Question C") {
		t.Fatalf("maxSettle must release codex with all three: %+v", got)
	}
}

// TestMaxSettleIsFromTheOldest: the oldest message is the one routed
// first in time, whatever order the inbox holds them in, and an unset
// maxSettle is two seconds.
func TestMaxSettleIsFromTheOldest(t *testing.T) {
	route := func(r *inboxRig, at time.Time, content string) {
		m := &domain.Message{FromAgent: "scout", ToAgent: "codex", Type: domain.MsgQuestion, Content: content, Timestamp: at}
		if err := r.h.orch.Bus.Route(context.Background(), r.task, m); err != nil {
			t.Fatal(err)
		}
	}
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Settle: 400 * time.Millisecond,
		MaxSettle: 500 * time.Millisecond})
	clock := newBatchClock(t)
	clock.at(200 * time.Millisecond)
	route(r, clock.now, "Which revision has the two-heap design?")
	route(r, clock.start, "Is the old heap still used?") // queued second, routed first
	clock.at(499 * time.Millisecond)
	r.dispatch()
	if n := len(r.codex.deliveries()); n != 0 {
		t.Fatalf("released before maxSettle: %d deliveries", n)
	}
	clock.at(500 * time.Millisecond)
	r.dispatch()
	if n := len(r.codex.deliveries()); n != 1 {
		t.Fatalf("maxSettle runs from the oldest message: %d deliveries", n)
	}

	r = newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Settle: 3 * time.Second})
	clock = newBatchClock(t)
	route(r, clock.start, "Which revision has the two-heap design?")
	clock.at(2*time.Second - time.Millisecond)
	r.dispatch()
	if n := len(r.codex.deliveries()); n != 0 {
		t.Fatalf("released before the default maxSettle: %d deliveries", n)
	}
	clock.at(2 * time.Second)
	r.dispatch()
	if n := len(r.codex.deliveries()); n != 1 {
		t.Fatalf("an unset maxSettle releases at two seconds: %d deliveries", n)
	}
}

// TestSettleOffStartsAtOnce: with no settle window a turn starts as soon as
// its agent is free, as before; a passive delivery alone starts none.
func TestSettleOffStartsAtOnce(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true, Settle: 300 * time.Millisecond})
	newBatchClock(t)
	r.send(t, "scout", "codex", domain.MsgInformation, "The heap moved to heap.go.")
	if r.h.orch.BusyForTest(context.Background(), r.task.ID) {
		t.Error("a passive delivery alone opens no settle window")
	}
	r = newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{})
	r.send(t, "scout", "codex", domain.MsgQuestion, "Which revision has the two-heap design?")
	if n := len(r.codex.deliveries()); n != 1 {
		t.Errorf("with no settle window codex is handed the question at once: %d deliveries", n)
	}
}
