package orchestrator_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	mockagent "ritam/internal/agents/mock"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// refusedDecision is a FINAL_DECISION from a supporting agent, which only the
// authority may send: refused (AUTHORITY_VIOLATION) every time.
func refusedDecision(from domain.AgentID) ports.Outbound {
	return ports.Outbound{AgentID: from, Message: domain.Message{
		ToAgent: domain.BroadcastAgentID, Type: domain.MsgFinalDecision, Content: "Ship it."}}
}

// toStranger is a QUESTION, which any participant may send, to an agent that
// is not on the task: refused (ROUTING_VIOLATION).
func toStranger(from domain.AgentID) ports.Outbound {
	return ports.Outbound{AgentID: from, Message: domain.Message{
		ToAgent: "stranger", Type: domain.MsgQuestion, Content: "Can you help with this task?"}}
}

// refusalTeam is opus, the authority, and codex, neither of which says
// anything: the tests hand the orchestrator the replies themselves.
func refusalTeam() *testGateway {
	gw := newGateway()
	gw.add(mockagent.New("opus", domain.AgentKindMock, silent), domain.RoleAuthority)
	gw.add(mockagent.New("codex", domain.AgentKindMock, silent), domain.RoleImplementer)
	return gw
}

// errorsTo counts the ERROR notices recorded for agent.
func errorsTo(t *testing.T, h *harness, id domain.TaskID, agent domain.AgentID) int {
	t.Helper()
	msgs, err := h.store.Messages.ListByTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range msgs {
		if m.ToAgent == agent && m.Type == domain.MsgError {
			n++
		}
	}
	return n
}

// TestTheAuthoritysRefusedRepliesPauseTheTask: opus addresses an agent that
// is not on the task, is told so, and does it again. Nothing can be decided
// without the authority, so the task is paused for the human, saying what
// was refused.
func TestTheAuthoritysRefusedRepliesPauseTheTask(t *testing.T) {
	opus := fake.New("opus", func(int, *domain.Task, domain.Message) fake.Turn {
		return fake.Reply(fake.Header(domain.MsgDelegate, "stranger", "Please help with this task."))
	})
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(fake.New("codex", fake.Steps()), domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 5*time.Second, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.orch.RunTask(ctx, task.ID); err != nil {
		t.Fatalf("run: %v", err)
	}

	got, _ := h.orch.Tasks.Get(context.Background(), task.ID)
	if got.State != domain.TaskPaused ||
		!strings.HasPrefix(got.PauseReason, "the authority's replies were refused: opus sent 2 refused replies in a row") ||
		!strings.Contains(got.PauseReason, `recipient "stranger" is not a participant`) {
		t.Fatalf("state %s (%q): want PAUSED for refused replies, saying what was refused", got.State, got.PauseReason)
	}
	if n := opus.Turns(); n != 2 {
		t.Errorf("opus took %d turns, want 2", n)
	}
	limits := h.eventsFor(domain.EvtLimitReached, task.ID)
	if len(limits) != 1 || limits[0].Details["kind"] != "REFUSED_REPLIES" || limits[0].Details["count"] != "2" {
		t.Errorf("want one LimitReached of kind REFUSED_REPLIES, count 2: %+v", limits)
	}
}

// TestAReadableReplyResetsTheRefusalCount: refused, routed, refused, each in
// a turn of its own. Refused and unreadable replies share one count, which
// the routed message clears, so the second refusal is again codex's first
// in a row and it stays on the task.
func TestAReadableReplyResetsTheRefusalCount(t *testing.T) {
	authority := func(_ domain.AgentID, _ *domain.Task, in domain.Message) []domain.Message {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return []domain.Message{{ToAgent: "codex", Type: domain.MsgDelegate, Content: "Look at the cookie handling."}}
		case in.FromAgent == "codex" && in.Type == domain.MsgAnswer:
			return []domain.Message{{ToAgent: "codex", Type: domain.MsgDelegate, Content: "Now look at the logout path."}}
		}
		return nil
	}
	codex := newPromptAgent("codex")
	gw := newGateway()
	gw.add(mockagent.New("opus", domain.AgentKindMock, authority), domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 5*time.Second, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	done := runInBackground(h, task.ID)
	count := func() int {
		got, _ := h.orch.Tasks.Get(ctx, task.ID)
		return got.MalformedCount["codex"]
	}

	waitFor(t, func() bool { return len(codex.deliveries()) == 1 })
	codex.out <- refusedDecision("codex")
	waitFor(t, func() bool { return count() == 1 })
	codex.finish() // the refusal's notice comes in the next turn
	waitFor(t, func() bool { return len(codex.deliveries()) == 2 })
	codex.out <- ports.Outbound{AgentID: "codex", Message: domain.Message{
		ToAgent: "opus", Type: domain.MsgAnswer, Content: "The cookie is never cleared on logout."}}
	waitFor(t, func() bool { return count() == 0 })
	codex.finish() // opus's next DELEGATE comes in the turn after
	waitFor(t, func() bool { return len(codex.deliveries()) == 3 })
	codex.out <- refusedDecision("codex")
	waitFor(t, func() bool { return count() == 1 })

	if got, _ := h.orch.Tasks.Get(ctx, task.ID); got.IsDropped("codex") {
		t.Errorf("codex must stay on the task: %v", got.Dropped)
	}
	endRun(t, h, task.ID, done)
}

// TestTwoRefusalsInOneReplyCountOnce: codex's first reply oversteps twice,
// and its next one is good. A reply is one reply however many of its
// messages were refused: codex stays on the task, and each refused message
// still gets its notice.
func TestTwoRefusalsInOneReplyCountOnce(t *testing.T) {
	codex := fake.New("codex", fake.Steps(
		fake.Reply(fake.Header(domain.MsgFinalDecision, "*", "Ship it.")+
			fake.Header(domain.MsgQuestion, "stranger", "Can you help with this task?")),
		// The answer takes a moment, as a real turn does. The turn records
		// keep one turn per agent waiting for its usage report, so a turn
		// started by the first notice and over before the rest of the first
		// reply is read would be taken as the turn that reply came from.
		fake.Turn{Latency: 50 * time.Millisecond, Reply: codexAnswer.Reply},
	))
	h, final := runFake(t, codex, 5*time.Second)
	if final.State != domain.TaskCompleted || final.IsDropped("codex") {
		t.Fatalf("state %s (%s), dropped %v: codex must stay on the task and the task complete",
			final.State, final.PauseReason, final.Dropped)
	}
	msgs, _ := h.store.Messages.ListByTask(context.Background(), final.ID)
	var notices []string
	for _, m := range msgs {
		if m.ToAgent == "codex" && m.Type == domain.MsgError {
			notices = append(notices, m.Metadata[domain.MetaViolation])
		}
	}
	if want := []string{"AUTHORITY_VIOLATION", "ROUTING_VIOLATION"}; !slices.Equal(notices, want) {
		t.Errorf("notices to codex = %v, want one for each refused message: %v", notices, want)
	}
}

// TestARefusedReplyCountsOnceWhenItIsRead: a reply with two refused messages
// counts once, whether it is read while its turn runs or after the turn was
// seen to end. A turn is taken as over once its agent is idle, which can be
// before its reply has been read; an adapter that reports usage keeps that
// turn waiting for its report, and the messages read meanwhile are still the
// turn's, though the first one's notice starts the agent's next turn before
// the second is read.
func TestARefusedReplyCountsOnceWhenItIsRead(t *testing.T) {
	for _, ended := range []bool{false, true} {
		name := "while its turn runs"
		if ended {
			name = "after its turn was seen to end"
		}
		t.Run(name, func(t *testing.T) {
			codex := newPromptAgent("codex")
			gw := newGateway()
			gw.add(mockagent.New("opus", domain.AgentKindMock, delegateToCodex()), domain.RoleAuthority)
			gw.add(usageReporting{codex}, domain.RoleImplementer)
			h := newHarness(t, defaultLimits(), 5*time.Second, gw)
			task := createTask(t, h, "opus", "opus", "codex")
			ctx := context.Background()
			done := runInBackground(h, task.ID)

			waitFor(t, func() bool { return len(codex.deliveries()) == 1 })
			turns := 1 // the notices wait for the turn to end
			if ended {
				codex.finish()
				waitFor(t, func() bool { // seen to end; its usage report is still to come
					recs, _ := h.store.Turns.ListByTask(ctx, task.ID)
					for _, tr := range recs {
						if tr.AgentID == "codex" && tr.Outcome == domain.TurnCompleted {
							return true
						}
					}
					return false
				})
				turns = 2 // the first notice starts the next turn at once
			}
			codex.out <- refusedDecision("codex")
			codex.out <- toStranger("codex")
			waitFor(t, func() bool {
				got, _ := h.orch.Tasks.Get(ctx, task.ID)
				return got.IsDropped("codex") || errorsTo(t, h, task.ID, "codex") == 2
			})

			got, _ := h.orch.Tasks.Get(ctx, task.ID)
			if got.IsDropped("codex") || got.MalformedCount["codex"] != 1 {
				t.Errorf("one reply counts once: count %d, dropped %v", got.MalformedCount["codex"], got.Dropped)
			}
			if n := len(codex.deliveries()); n != turns {
				t.Errorf("codex was handed %d turns, want %d", n, turns)
			}
			endRun(t, h, task.ID, done)
		})
	}
}

// TestAStateViolationIsNotCounted: a message reaching a task that is paused
// or has ended is refused for the task's state, which is not the agent's
// doing, and counts nothing against it; nor does one refused for something
// else on such a task, as a message of an unknown type is.
func TestAStateViolationIsNotCounted(t *testing.T) {
	pause := func(ctx context.Context, h *harness, id domain.TaskID) error {
		_, err := h.orch.Tasks.Pause(ctx, id, domain.HumanAgentID, "paused by the human")
		return err
	}
	cancel := func(ctx context.Context, h *harness, id domain.TaskID) error {
		_, err := h.orch.Tasks.Cancel(ctx, id, domain.HumanAgentID, "cancelled by the human")
		return err
	}
	for _, tc := range []struct {
		name string
		stop func(context.Context, *harness, domain.TaskID) error
		typ  domain.MessageType
	}{
		{"paused", pause, domain.MsgFinalDecision},
		{"cancelled", cancel, domain.MsgFinalDecision},
		{"paused, of an unknown type", pause, "SHRUG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, defaultLimits(), time.Minute, refusalTeam())
			task := createTask(t, h, "opus", "opus", "codex")
			ctx := context.Background()
			if err := tc.stop(ctx, h, task.ID); err != nil {
				t.Fatal(err)
			}
			out := ports.Outbound{AgentID: "codex", Message: domain.Message{ToAgent: "opus", Type: tc.typ, Content: "Ship it."}}
			for range 2 {
				if _, err := h.orch.HandleOutboundForTest(ctx, task.ID, out); err != nil {
					t.Fatal(err)
				}
			}
			got, _ := h.orch.Tasks.Get(ctx, task.ID)
			if n := got.MalformedCount["codex"]; n != 0 || got.IsDropped("codex") {
				t.Errorf("count %d, dropped %v: a refusal for the task's state counts nothing", n, got.Dropped)
			}
		})
	}
}

// TestARefusalThatStartsNoTurnIsNotCounted: the cap is there because a
// refusal's notice starts the agent's next turn. A refused ERROR is never
// answered, an agent that is not on the task is never written to, and a
// dropped agent's notice is never handed over, so none of those refusals
// can loop, and none is counted.
func TestARefusalThatStartsNoTurnIsNotCounted(t *testing.T) {
	drop := func(ctx context.Context, h *harness, id domain.TaskID) error {
		_, err := h.orch.Tasks.DropAgent(ctx, id, "codex", "codex was dropped earlier")
		return err
	}
	for _, tc := range []struct {
		name  string
		setup func(context.Context, *harness, domain.TaskID) error
		out   ports.Outbound
	}{
		{"an ERROR", nil, ports.Outbound{AgentID: "codex", Message: domain.Message{
			ToAgent: domain.OrchestratorID, Type: domain.MsgError, Content: "I cannot reach the repository."}}},
		{"from an agent not on the task", nil, refusedDecision("stranger")},
		{"from a dropped agent", drop, refusedDecision("codex")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, defaultLimits(), time.Minute, refusalTeam())
			task := createTask(t, h, "opus", "opus", "codex")
			ctx := context.Background()
			if tc.setup != nil {
				if err := tc.setup(ctx, h, task.ID); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if _, err := h.orch.HandleOutboundForTest(ctx, task.ID, tc.out); err != nil {
					t.Fatal(err)
				}
			}
			got, _ := h.orch.Tasks.Get(ctx, task.ID)
			if n := got.MalformedCount[tc.out.AgentID]; n != 0 {
				t.Errorf("count %d: want none", n)
			}
			if drops := h.eventsFor(domain.EvtAgentDropped, task.ID); len(drops) != 0 {
				t.Errorf("nobody is dropped for it: %+v", drops)
			}
		})
	}
}

// TestRefusedRepliesAreCheckedAgainstTheLimits: a refused reply moves the
// work no further than an unreadable one, and counts toward the stall limit
// as one does. One that is not counted still meets the duration and budget
// limits, which nothing else checks on a message that is never routed.
func TestRefusedRepliesAreCheckedAgainstTheLimits(t *testing.T) {
	stall := defaultLimits()
	stall.StallMessages = 1
	late := defaultLimits()
	late.MaxDuration = 20 * time.Millisecond
	for _, tc := range []struct {
		name   string
		limits domain.TaskLimits
		wait   time.Duration
		out    ports.Outbound
		reason string
	}{
		{"counted, at the stall limit", stall, 0, toStranger("codex"), domain.PauseReasonStalled},
		{"not counted, past the duration limit", late, 2 * late.MaxDuration, ports.Outbound{AgentID: "codex",
			Message: domain.Message{ToAgent: domain.OrchestratorID, Type: domain.MsgError, Content: "I cannot reach the repository."}},
			domain.PauseReasonMaxDuration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.limits, time.Minute, refusalTeam())
			task := createTask(t, h, "opus", "opus", "codex")
			ctx := context.Background()
			time.Sleep(tc.wait)
			done, err := h.orch.HandleOutboundForTest(ctx, task.ID, tc.out)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := h.orch.Tasks.Get(ctx, task.ID)
			if !done || got.State != domain.TaskPaused || got.PauseReason != tc.reason {
				t.Errorf("done %v, state %s (%q): want PAUSED with %q", done, got.State, got.PauseReason, tc.reason)
			}
		})
	}
}

// TestAPauseForTheAuthoritysBadRepliesNamesTheirKind: an authority given up
// on pauses the task, and the pause and its LimitReached event say whether
// its replies could not be read or were refused.
func TestAPauseForTheAuthoritysBadRepliesNamesTheirKind(t *testing.T) {
	for _, tc := range []struct {
		name, kind, reason string
		out                ports.Outbound
	}{
		{"unreadable", "MALFORMED_REPLIES", "the authority's replies could not be read: opus sent 2 unreadable replies",
			ports.Outbound{AgentID: "opus", Err: malformed(noHeaderErr)}},
		{"refused", "REFUSED_REPLIES", "the authority's replies were refused: opus sent 2 refused replies",
			toStranger("opus")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, defaultLimits(), time.Minute, refusalTeam())
			task := createTask(t, h, "opus", "opus", "codex")
			ctx := context.Background()
			for range 2 {
				if _, err := h.orch.HandleOutboundForTest(ctx, task.ID, tc.out); err != nil {
					t.Fatal(err)
				}
			}
			got, _ := h.orch.Tasks.Get(ctx, task.ID)
			if got.State != domain.TaskPaused || !strings.HasPrefix(got.PauseReason, tc.reason) {
				t.Errorf("state %s (%q): want PAUSED with %q", got.State, got.PauseReason, tc.reason)
			}
			limits := h.eventsFor(domain.EvtLimitReached, task.ID)
			if len(limits) != 1 || limits[0].Details["kind"] != tc.kind {
				t.Errorf("want one LimitReached of kind %s: %+v", tc.kind, limits)
			}
		})
	}
}

// TestADroppedAgentsReasonSaysHowItsRepliesFailed: a supporting agent dropped
// after two bad replies in a row is reported with what was wrong with them
// and the last one: what an unreadable reply said, quoted, in the wording
// the unreadable-reply tests match, or what a refused one was refused for.
// It was told about its first bad reply, and is not asked again after its
// second.
func TestADroppedAgentsReasonSaysHowItsRepliesFailed(t *testing.T) {
	const noHeader = "codex adapter: agent codex replied without a ##CODEX header"
	unreadable := ports.Outbound{AgentID: "codex", Err: malformed(noHeader)}
	for _, tc := range []struct {
		word       string
		outs       []ports.Outbound
		kind, meta string
		why        string
	}{
		{"unreadable", []ports.Outbound{unreadable, unreadable}, "MALFORMED_REPLIES", "unreadable",
			`codex could not produce a valid reply (2 unreadable replies in a row; the last: "` + noHeader + `")`},
		{"refused", []ports.Outbound{refusedDecision("codex"), toStranger("codex")}, "REFUSED_REPLIES", "refused",
			`codex could not produce a valid reply (2 refused replies in a row; the last: ` +
				`QUESTION (ROUTING_VIOLATION): recipient "stranger" is not a participant of this task)`},
	} {
		t.Run(tc.word, func(t *testing.T) {
			h := newHarness(t, defaultLimits(), time.Minute, refusalTeam())
			task := createTask(t, h, "opus", "opus", "codex")
			ctx := context.Background()
			for _, out := range tc.outs {
				if _, err := h.orch.HandleOutboundForTest(ctx, task.ID, out); err != nil {
					t.Fatal(err)
				}
			}

			var given []string
			for _, e := range h.eventsFor(domain.EvtValidationRejected, task.ID) {
				if e.Details["kind"] == tc.kind {
					given = append(given, e.Summary)
				}
			}
			want := "codex sent 2 " + tc.word + " replies in a row; it is no longer asked to reply again"
			if len(given) != 1 || given[0] != want {
				t.Errorf("events of kind %s = %q, want one: %q", tc.kind, given, want)
			}
			dropped := h.eventsFor(domain.EvtAgentDropped, task.ID)
			if len(dropped) != 1 || dropped[0].Summary != "codex was dropped from the task: "+tc.why {
				t.Errorf("drop = %+v, want the reason %q", dropped, tc.why)
			}
			msgs, _ := h.store.Messages.ListByTask(ctx, task.ID)
			told := false
			for _, m := range msgs {
				if m.ToAgent == "opus" && m.Metadata[domain.MetaOrchestrator] == tc.meta && strings.HasPrefix(m.Content, tc.why) {
					told = true
				}
			}
			if !told {
				t.Errorf("opus must be told why, in a notice marked %q", tc.meta)
			}
			if n := errorsTo(t, h, task.ID, "codex"); n != 1 {
				t.Errorf("codex got %d notices, want 1", n)
			}
		})
	}
}
