package orchestrator_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/agents/fake"
	mockagent "ritam/internal/agents/mock"
	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// The adapters' dialects, as their protocol.go files declare them.
var (
	claudeDialect = core.Dialect{Marker: "@@ORCH"}
	codexDialect  = core.Dialect{Marker: "##CODEX", UpperKeys: true}
)

// newPassiveRig is the inbox rig with passive deliveries on, scout given
// role.
func newPassiveRig(t *testing.T, scoutRole domain.AgentRole, c orchestrator.Communication) *inboxRig {
	t.Helper()
	r := &inboxRig{opus: newPromptAgent("opus"), codex: newPromptAgent("codex"), scout: newPromptAgent("scout")}
	gw := newGateway()
	gw.add(r.opus, domain.RoleAuthority)
	gw.add(r.codex, domain.RoleImplementer)
	gw.add(r.scout, scoutRole)
	r.h = newHarness(t, defaultLimits(), time.Minute, gw)
	orchestrator.SetCommunicationForTest(r.h.orch, c)
	r.task = createTask(t, r.h, "opus", "opus", "codex", "scout")
	ctx := context.Background()
	for _, a := range []*promptAgent{r.opus, r.codex, r.scout} {
		_ = a.Start(ctx)
	}
	r.h.orch.OpenInbox(r.task.ID)
	return r
}

// quiet applies the quiescence rule as the dispatch tick does.
func (r *inboxRig) quiet() bool {
	return r.h.orch.FlushPassiveIfQuiet(context.Background(), r.task.ID, false)
}

// turnsOf are agent's recorded turns, oldest first.
func turnsOf(t *testing.T, h *harness, id domain.TaskID, agent domain.AgentID) []*domain.Turn {
	t.Helper()
	all, err := h.store.Turns.ListByTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []*domain.Turn
	for _, tr := range all {
		if tr.AgentID == agent {
			out = append(out, tr)
		}
	}
	return out
}

// fyiAfter reports whether, in text, first comes before the FYI heading and
// each of then after it.
func fyiAfter(text, first string, then ...string) bool {
	f, h := strings.Index(text, first), strings.Index(text, ports.FYIHeading)
	if f < 0 || h < f || strings.Count(text, ports.FYIHeading) != 1 {
		return false
	}
	for _, s := range then {
		if i := strings.Index(text, s); i < h {
			return false
		}
	}
	return true
}

// TestPassiveRidesAlongWithWake: a status update waits for codex's next
// turn instead of starting one; the question that does start it carries the
// update along, after the question, under FYI, in either CLI's prompt.
func TestPassiveRidesAlongWithWake(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true})
	r.send(t, "scout", "codex", domain.MsgStatusUpdate, "Still reading the heap code.")
	r.dispatch()
	if got := len(r.codex.deliveries()); got != 0 {
		t.Fatalf("a status update woke codex: %d deliveries", got)
	}
	if b := r.h.orch.Backlog(r.task.ID); b["codex"] != 1 {
		t.Fatalf("the update must wait for codex: backlog %v", b)
	}
	if d := deliveryOf(t, r.h, r.task.ID, "codex", "Still reading"); d == nil || d.Mode != domain.DeliveryPassive {
		t.Fatalf("the update is queued passive: %+v", d)
	}

	r.send(t, "opus", "codex", domain.MsgQuestion, "Which revision has the two-heap design?")
	got := r.codex.deliveries()
	if len(got) != 1 || got[0].Metadata[ports.BatchMetadataKey] != "2" {
		t.Fatalf("the question and the update come in one turn: %d deliveries %+v", len(got), got)
	}
	batch := got[0]
	if !fyiAfter(batch.Content, "two-heap design", "Still reading") {
		t.Errorf("the question first, then the update under FYI:\n%s", batch.Content)
	}
	if batch.Metadata[ports.PassiveMetadataKey] == "" {
		t.Error("the prompt must say how to read FYI")
	}
	for _, d := range []core.Dialect{claudeDialect, codexDialect} {
		task, _ := r.h.orch.Tasks.Get(context.Background(), r.task.ID)
		p := core.RenderTurn(task, batch, d, "", domain.RoleImplementer)
		if !fyiAfter(p, "two-heap design", "Still reading", core.FYIRule) {
			t.Errorf("%s: the FYI heading must follow what woke codex:\n%s", d.Marker, p)
		}
	}
	turns := turnsOf(t, r.h, r.task.ID, "codex")
	if len(turns) != 1 || len(turns[0].Messages) != 2 || turns[0].Passive {
		t.Fatalf("one turn that woke codex, carrying both: %+v", turns)
	}
	received := 0
	for _, e := range r.h.snapshot() {
		if e.Type == domain.EvtAgentMessageReceived && e.AgentID == "codex" {
			received++
			if passive := e.Details["mode"] == string(domain.DeliveryPassive); passive != strings.Contains(e.Summary, "STATUS_UPDATE") {
				t.Errorf("only the update is marked passive: %s %v", e.Summary, e.Details)
			}
		}
	}
	if received != 2 {
		t.Errorf("%d received events, want 2", received)
	}
}

// TestAPassiveDeliveryWaitsForTheTurnRunning: what is passive for an agent
// whose turn is running waits for it, even when nothing else does, and is
// handed over once the turn is over and the task quiet.
func TestAPassiveDeliveryWaitsForTheTurnRunning(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true})
	r.send(t, "opus", "codex", domain.MsgImplement, "Write rev 1.")
	r.send(t, "scout", "codex", domain.MsgInformation, "The heap moved to heap.go.")
	r.dispatch()
	if r.quiet() || len(r.codex.deliveries()) != 1 {
		t.Fatalf("nothing may reach codex mid-turn: %d deliveries", len(r.codex.deliveries()))
	}
	r.codex.finish()
	r.dispatch()
	if len(r.codex.deliveries()) != 1 {
		t.Fatal("the note alone must not wake codex")
	}
	if !r.quiet() || len(r.codex.deliveries()) != 2 {
		t.Fatalf("with the task quiet the note is handed over: %d deliveries", len(r.codex.deliveries()))
	}
	if turns := turnsOf(t, r.h, r.task.ID, "codex"); len(turns) != 2 || turns[0].Passive || !turns[1].Passive {
		t.Errorf("the implement woke codex, the note's turn is the quiescence rule's: %+v", turns)
	}
}

// TestQuiescenceFlushesPassiveToAuthority: with nothing running and only
// passive deliveries waiting, one turn is started at a time: the
// authority's first, though another's has waited longer, then the agent
// whose delivery has waited longest.
func TestQuiescenceFlushesPassiveToAuthority(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true})
	r.send(t, "codex", "scout", domain.MsgInformation, "The heap moved to heap.go.")
	time.Sleep(5 * time.Millisecond)
	r.send(t, "scout", "codex", domain.MsgInformation, "I am reading heap.go now.")
	time.Sleep(5 * time.Millisecond)
	r.send(t, "codex", "opus", domain.MsgStatusUpdate, "Halfway through rev 4.")
	r.dispatch()
	if n := len(r.opus.deliveries()) + len(r.codex.deliveries()) + len(r.scout.deliveries()); n != 0 {
		t.Fatalf("notes woke %d agents", n)
	}

	if !r.quiet() || len(r.opus.deliveries()) != 1 || len(r.scout.deliveries())+len(r.codex.deliveries()) != 0 {
		t.Fatalf("the authority's turn first: opus %d, scout %d, codex %d", len(r.opus.deliveries()),
			len(r.scout.deliveries()), len(r.codex.deliveries()))
	}
	if m := r.opus.deliveries()[0]; m.Metadata[ports.FYIMetadataKey] == "" || !strings.Contains(m.Content, "Halfway") {
		t.Errorf("opus is handed the update under FYI: %+v", m)
	}
	if r.quiet() {
		t.Fatal("a second turn started while opus works")
	}
	r.opus.finish()
	// Seen idle but not yet seen to end, opus's turn may still have output
	// on its way; the idle timer, which has seen none for its whole
	// length, does not wait for it.
	if r.quiet() {
		t.Fatal("a turn started before opus's turn was over")
	}
	if !r.h.orch.FlushPassiveIfQuiet(context.Background(), r.task.ID, true) ||
		len(r.scout.deliveries()) != 1 || len(r.codex.deliveries()) != 0 {
		t.Fatalf("then scout's, whose note has waited longest: scout %d, codex %d",
			len(r.scout.deliveries()), len(r.codex.deliveries()))
	}
	r.scout.finish()
	r.dispatch()
	if !r.quiet() || len(r.codex.deliveries()) != 1 {
		t.Fatalf("then codex's: %d", len(r.codex.deliveries()))
	}
	r.codex.finish()
	r.dispatch()
	if r.quiet() {
		t.Error("nothing is left to hand over")
	}
	for _, a := range []domain.AgentID{"opus", "scout", "codex"} {
		if turns := turnsOf(t, r.h, r.task.ID, a); len(turns) != 1 || !turns[0].Passive {
			t.Errorf("%s: one turn, marked as the quiescence rule's: %+v", a, turns)
		}
	}
}

// TestAWakeDeliveryKeepsTheTaskFromQuiescence: a delivery that wakes its
// agent, held or not, comes first; the quiescence rule starts nothing
// while one waits, and a turn it started with one in the inbox is an
// ordinary turn.
func TestAWakeDeliveryKeepsTheTaskFromQuiescence(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true})
	ctx := context.Background()
	r.send(t, "scout", "codex", domain.MsgQuestion, "Which revision?")
	r.send(t, "codex", "opus", domain.MsgStatusUpdate, "Reading.")
	// scout waits on codex, so opus's challenge to scout is held.
	r.send(t, "opus", "scout", domain.MsgChallenge, "Rev 3 is not the one.")
	if len(r.scout.deliveries()) != 0 || !r.h.hasEvent(domain.EvtDeliveryHeld) {
		t.Fatal("the challenge is held while codex works")
	}
	r.codex.finish()
	// The idle pause does not wait for output owed, so only the held
	// challenge keeps opus's update back.
	if r.h.orch.FlushPassiveIfQuiet(ctx, r.task.ID, true) || len(r.opus.deliveries()) != 0 {
		t.Fatal("the quiescence rule ran with a wake delivery waiting")
	}
	r.dispatch()
	if len(r.scout.deliveries()) != 1 {
		t.Fatal("the challenge goes through once codex is done")
	}
	r.scout.finish()
	r.dispatch()
	if !r.quiet() || len(r.opus.deliveries()) != 1 {
		t.Fatal("then the task is quiet, and opus is handed the update")
	}

	// A delivery that wakes its agent, found in the inbox the quiescence
	// rule hands over (it came in between), makes the turn an ordinary one.
	r.opus.finish()
	r.dispatch()
	r.send(t, "opus", "codex", domain.MsgImplement, "Write rev 2.")
	r.send(t, "scout", "codex", domain.MsgInformation, "FYI: heap.go.")
	r.send(t, "opus", "codex", domain.MsgQuestion, "And rev 4?")
	r.codex.finish()
	if !r.h.orch.FlushTurnForTest(ctx, r.task.ID, "codex", true) {
		t.Fatal("codex's inbox is handed over")
	}
	turns := turnsOf(t, r.h, r.task.ID, "codex")
	if last := turns[len(turns)-1]; last.Passive || len(last.Messages) != 2 {
		t.Errorf("a turn carrying a question is not the quiescence rule's: %+v", last)
	}
}

// TestPassiveAgesIntoWake: a passive delivery that has waited longer than
// maxPassiveAge wakes its agent, still shown under FYI.
func TestPassiveAgesIntoWake(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true, MaxPassiveAge: 100 * time.Millisecond})
	r.send(t, "scout", "codex", domain.MsgInformation, "The heap moved to heap.go.")
	r.dispatch()
	if len(r.codex.deliveries()) != 0 {
		t.Fatal("a fresh note woke codex")
	}
	time.Sleep(150 * time.Millisecond)
	r.dispatch()
	got := r.codex.deliveries()
	if len(got) != 1 || got[0].Metadata[ports.FYIMetadataKey] == "" {
		t.Fatalf("the aged note wakes codex, under FYI: %+v", got)
	}
	if turns := turnsOf(t, r.h, r.task.ID, "codex"); len(turns) != 1 || turns[0].Passive {
		t.Errorf("an aged note wakes its agent like any other: %+v", turns)
	}
}

// TestObserverNeverWoken: nothing wakes an observer -- a question, the
// human, a note however old -- and what it is sent waits for a quiet task.
func TestObserverNeverWoken(t *testing.T) {
	r := newPassiveRig(t, domain.RoleObserver, orchestrator.Communication{Passive: true, MaxPassiveAge: 20 * time.Millisecond})
	r.send(t, "opus", "scout", domain.MsgQuestion, "What did the logs show?")
	r.send(t, domain.HumanAgentID, "scout", domain.MsgInformation, "Keep an eye on the cookie.")
	r.send(t, "opus", "codex", domain.MsgImplement, "Write rev 1.")
	time.Sleep(50 * time.Millisecond)
	r.dispatch()
	if got := len(r.scout.deliveries()); got != 0 {
		t.Fatalf("the observer was woken: %d deliveries", got)
	}
	if r.quiet() || r.h.orch.FlushPassiveIfQuiet(context.Background(), r.task.ID, true) {
		t.Fatal("the quiescence rule ran while codex works")
	}
	r.codex.finish()
	r.dispatch()
	if !r.quiet() {
		t.Fatal("the quiet task hands the observer what waits")
	}
	got := r.scout.deliveries()
	if len(got) != 1 || got[0].Metadata[ports.BatchMetadataKey] != "2" || !strings.HasPrefix(got[0].Content, ports.FYIHeading) ||
		strings.Count(got[0].Content, ports.FYIHeading) != 1 {
		t.Fatalf("both messages, under one FYI heading: %+v", got)
	}
	if turns := turnsOf(t, r.h, r.task.ID, "scout"); len(turns) != 1 || !turns[0].Passive {
		t.Errorf("the observer's turn is the quiescence rule's: %+v", turns)
	}
}

// TestIdleTimerFlushesPassiveBeforePause: with no dispatch tick to apply
// the quiescence rule, the idle timer hands over what is passive before it
// pauses the task, and pauses it only when that turn too comes to nothing.
func TestIdleTimerFlushesPassiveBeforePause(t *testing.T) {
	old := orchestrator.SetDispatchInterval(time.Hour)
	t.Cleanup(func() { orchestrator.SetDispatchInterval(old) })
	opus := mockagent.New("opus", domain.AgentKindMock, func(_ domain.AgentID, _ *domain.Task, in domain.Message) []domain.Message {
		if in.Type == domain.MsgTaskAssignment {
			return []domain.Message{{ToAgent: "codex", Type: domain.MsgInformation, Content: "The cookie is set in auth.go."}}
		}
		return nil
	})
	codex := mockagent.New("codex", domain.AgentKindMock, mockagent.SilentBehavior())
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 300*time.Millisecond, gw)
	orchestrator.SetCommunicationForTest(h.orch, orchestrator.Communication{Passive: true})
	task := createTask(t, h, "opus", "opus", "codex")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = h.orch.RunTask(ctx, task.ID)

	sent := codex.Sent()
	if len(sent) != 1 || !strings.Contains(sent[0].Content, "auth.go") || sent[0].Metadata[ports.FYIMetadataKey] == "" {
		t.Fatalf("codex must be handed the note before the pause: %+v", sent)
	}
	if turns := turnsOf(t, h, task.ID, "codex"); len(turns) != 1 || !turns[0].Passive {
		t.Errorf("the note's turn is the quiescence rule's: %+v", turns)
	}
	final, _ := h.orch.Tasks.Get(context.Background(), task.ID)
	if final.State != domain.TaskPaused || !strings.Contains(final.PauseReason, "TIMEOUT") {
		t.Errorf("then, with nothing left, the task pauses: %s %q", final.State, final.PauseReason)
	}
}

// TestPassiveSwitchOff: with communication.passive off every delivery
// wakes its agent as before, unmarked, and one stored as passive before
// the switch went off wakes it too; on, that one waits for a quiet task.
func TestPassiveSwitchOff(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{})
	r.send(t, "scout", "codex", domain.MsgStatusUpdate, "Still reading the heap code.")
	got := r.codex.deliveries()
	if len(got) != 1 {
		t.Fatalf("off, a status update wakes codex: %d deliveries", len(got))
	}
	for _, k := range []string{ports.FYIMetadataKey, ports.PassiveMetadataKey} {
		if got[0].Metadata[k] != "" {
			t.Errorf("off, a delivery carries %s", k)
		}
	}
	if d := deliveryOf(t, r.h, r.task.ID, "codex", "Still reading"); d == nil || d.Mode != domain.DeliveryWake {
		t.Errorf("off, deliveries are queued to wake: %+v", d)
	}
	if turns := turnsOf(t, r.h, r.task.ID, "codex"); len(turns) != 1 || turns[0].Passive {
		t.Errorf("off, no turn is the quiescence rule's: %+v", turns)
	}

	for _, on := range []bool{false, true} {
		codex := mockagent.New("codex", domain.AgentKindMock, mockagent.SilentBehavior())
		gw := newGateway()
		gw.add(mockagent.New("opus", domain.AgentKindMock, mockagent.SilentBehavior()), domain.RoleAuthority)
		gw.add(codex, domain.RoleImplementer)
		h := newHarness(t, defaultLimits(), 400*time.Millisecond, gw)
		orchestrator.SetCommunicationForTest(h.orch, orchestrator.Communication{Passive: on})
		task := createTask(t, h, "opus", "opus", "codex")
		ctx := context.Background()
		m := &domain.Message{ID: domain.NewMessageID(), TaskID: task.ID, FromAgent: "opus", ToAgent: "codex",
			Type: domain.MsgInformation, Content: "Queued as passive.", Timestamp: time.Now()}
		if err := h.store.Messages.Append(ctx, m); err != nil {
			t.Fatal(err)
		}
		if err := h.store.Deliveries.Enqueue(ctx, &domain.Delivery{MessageID: m.ID, Recipient: "codex", TaskID: task.ID,
			QueuedAt: time.Now(), Mode: domain.DeliveryPassive}); err != nil {
			t.Fatal(err)
		}
		runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_ = h.orch.RunTask(runCtx, task.ID)
		cancel()
		sent := codex.Sent()
		if len(sent) != 1 || !strings.Contains(sent[0].Content, "Queued as passive.") {
			t.Fatalf("on=%v: the stored delivery is handed over: %+v", on, sent)
		}
		if marked := sent[0].Metadata[ports.FYIMetadataKey] != ""; marked != on {
			t.Errorf("on=%v: shown under FYI = %v", on, marked)
		}
		if turns := turnsOf(t, h, task.ID, "codex"); len(turns) != 1 || turns[0].Passive != on {
			t.Errorf("on=%v: the quiescence rule's turn only when on: %+v", on, turns)
		}
	}
}

// fyiAuthority asks codex a question with a note before it, and decides on
// codex's answer.
func fyiAuthority() fake.Script {
	return func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return fake.Reply(fake.Header(domain.MsgInformation, "codex", "NOTE: the heap moved to heap.go.") + "\n" +
				fake.Header(domain.MsgQuestion, "codex", "Where is the cookie cleared?"))
		case strings.Contains(in.Content, "ANSWER from codex") || (in.FromAgent == "codex" && in.Type == domain.MsgAnswer):
			return fake.Reply(fake.Header(domain.MsgFinalDecision, "*", "Clear the cookie with Path=/."))
		}
		return fake.Turn{}
	}
}

// TestAPassiveDeliveryOfAFailedTurnIsNotLost: the note rode along with
// codex's question. A turn that failed and is retried carries it again; one
// cut off by a pause puts it back in the queue, still passive, and the next
// run hands it over again, after the question.
func TestAPassiveDeliveryOfAFailedTurnIsNotLost(t *testing.T) {
	t.Run("retried", func(t *testing.T) {
		codex := fake.New("codex", fake.Steps(fake.Failing(domain.FailureOverloaded), codexAnswer))
		gw := newGateway()
		gw.add(fake.New("opus", fyiAuthority()), domain.RoleAuthority)
		gw.add(codex, domain.RoleImplementer)
		h := newHarness(t, defaultLimits(), 5*time.Second, gw)
		orchestrator.SetCommunicationForTest(h.orch, orchestrator.Communication{Passive: true})
		task := createTask(t, h, "opus", "opus", "codex")
		waitRun(t, runInBackground(h, task.ID))
		if cur, _ := h.orch.Tasks.Get(context.Background(), task.ID); cur.State != domain.TaskCompleted {
			t.Fatalf("state %s (%s)", cur.State, cur.PauseReason)
		}
		got := codex.Received()
		if len(got) != 2 {
			t.Fatalf("the failed turn and its retry: %d", len(got))
		}
		for i, m := range got {
			if !fyiAfter(m.Content, "cookie cleared", "NOTE: the heap") {
				t.Errorf("delivery %d must carry the note under FYI:\n%s", i, m.Content)
			}
		}
		turns := turnsOf(t, h, task.ID, "codex")
		if len(turns) != 2 || turns[0].Passive || turns[1].Passive {
			t.Errorf("a retry of a turn that woke codex woke it too: %+v", turns)
		}
	})

	t.Run("cut off", func(t *testing.T) {
		codex := fake.New("codex", fake.Steps(fake.Turn{Latency: 10 * time.Second}, codexAnswer))
		gw := newGateway()
		gw.add(fake.New("opus", fyiAuthority()), domain.RoleAuthority)
		gw.add(codex, domain.RoleImplementer)
		h := newHarness(t, defaultLimits(), 5*time.Second, gw)
		orchestrator.SetCommunicationForTest(h.orch, orchestrator.Communication{Passive: true})
		task := createTask(t, h, "opus", "opus", "codex")
		done := runInBackground(h, task.ID)
		waitFor(t, func() bool { return codex.Turns() == 1 })
		endRun(t, h, task.ID, done)

		note, q := deliveryOf(t, h, task.ID, "codex", "NOTE: the heap"), deliveryOf(t, h, task.ID, "codex", "cookie cleared")
		if note == nil || note.Status != domain.DeliveryQueued || note.Mode != domain.DeliveryPassive {
			t.Fatalf("the note goes back to the queue, passive: %+v", note)
		}
		if q == nil || q.Status != domain.DeliveryQueued || q.Mode != domain.DeliveryWake {
			t.Fatalf("the question goes back to the queue, to wake: %+v", q)
		}
		if err := h.orch.Resume(context.Background(), task.ID); err != nil {
			t.Fatal(err)
		}
		waitRun(t, runInBackground(h, task.ID))
		if cur, _ := h.orch.Tasks.Get(context.Background(), task.ID); cur.State != domain.TaskCompleted {
			t.Fatalf("state %s (%s)", cur.State, cur.PauseReason)
		}
		got := codex.Received()
		if len(got) != 2 || !fyiAfter(got[1].Content, "cookie cleared", "NOTE: the heap") {
			t.Fatalf("the next run hands both over again, the note under FYI: %+v", got)
		}
	})
}

// TestTheChasesRemindersStillWake: with passive deliveries on, the
// reminder to an agent that owes the human an answer is handed over as a
// turn of its own, not left to wait as information.
func TestTheChasesRemindersStillWake(t *testing.T) {
	codexFollow := func(_ domain.AgentID, _ *domain.Task, in domain.Message) []domain.Message {
		if (in.FromAgent == domain.HumanAgentID || in.FromAgent == domain.OrchestratorID) && in.Type == domain.MsgInformation {
			return []domain.Message{{ToAgent: "opus", Type: domain.MsgInformation, Content: "noted " + string(in.ID)}}
		}
		return nil
	}
	rig := followUpRig(t, nil, codexFollow, 5*time.Second)
	orchestrator.SetCommunicationForTest(rig.h.orch, orchestrator.Communication{Passive: true})
	final := rig.followUp(t, "codex", "is the fix safe?")

	reminders := 0
	rig.mu.Lock()
	for _, m := range rig.delivered {
		if m.Metadata["orchestrator"] == "reminder" && m.ToAgent == "codex" {
			reminders++
			if m.Metadata[ports.FYIMetadataKey] != "" {
				t.Errorf("the reminder was shown under FYI: %+v", m)
			}
		}
	}
	rig.mu.Unlock()
	if reminders != 1 {
		t.Errorf("want exactly one reminder to codex, got %d", reminders)
	}
	rows, err := rig.h.store.Deliveries.ListByTask(context.Background(), rig.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range rows {
		if m, err := rig.h.store.Messages.Get(context.Background(), d.MessageID); err == nil &&
			m.Metadata["orchestrator"] == "reminder" && d.Mode != domain.DeliveryWake {
			t.Errorf("the reminder is queued to wake: %+v", d)
		}
	}
	if final.State != domain.TaskPaused || !strings.Contains(final.PauseReason, "waiting for an answer to your question to codex") {
		t.Errorf("the pause must say what is missing: %s (%q)", final.State, final.PauseReason)
	}
}
