package orchestrator_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// meteredUsage is a usage report as an adapter sends it with what the
// prompt was made of and how full the context was.
func meteredUsage(mode string, total, window int64) *ports.Usage {
	half := int(total / 2)
	return &ports.Usage{InputTokens: 300, OutputTokens: 40, CacheReadTokens: 2000, CacheWriteTokens: 120,
		CostUSD: 0.02, ContextTokens: 2300 + total, ContextWindow: window,
		Prompt: &ports.PromptStats{Mode: mode, Total: int(total), System: 7, BriefVersion: "v1",
			Sections: map[string]int{"incoming": half, "rules": int(total) - half}}}
}

// codexTurns returns codex's turn records, in the order they started.
func codexTurns(t *testing.T, h *harness, id domain.TaskID) []*domain.Turn {
	t.Helper()
	turns, err := h.store.Turns.ListByTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []*domain.Turn
	for _, tr := range turns {
		if tr.AgentID == "codex" {
			out = append(out, tr)
		}
	}
	return out
}

// TestTurnMetricsStored: each turn's record keeps what its adapter reported
// of the prompt (mode, bytes, bytes by section, system bytes, brief version),
// the cache writes and how full the context was, and says what the turn's
// reply amounted to. codex's turns are, in order: a crash (failed), its
// retry with a reply that cannot be read (malformed), an answer (message), a
// reply whose only message is refused (malformed), and another answer
// (message). The authority's turns each route a message.
func TestTurnMetricsStored(t *testing.T) {
	authority := func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return fake.Turn{Reply: fake.Header(domain.MsgDelegate, "codex", "Look at the cookie handling."),
				Usage: meteredUsage(ports.PromptBrief, 5000, 200000)}
		case strings.Contains(in.Content, "Logout clears"):
			return fake.Turn{Reply: fake.Header(domain.MsgQuestion, "codex", "Does the admin page log out the same way?"),
				Usage: meteredUsage(ports.PromptTurn, 4000, 200000)}
		case strings.Contains(in.Content, "same handler"):
			return fake.Turn{Reply: fake.Header(domain.MsgFinalDecision, "*", "Clear the cookie with Path=/."),
				Usage: meteredUsage(ports.PromptTurn, 4000, 200000)}
		}
		return fake.Turn{}
	}
	// Each of codex's turns takes a moment, as a CLI's does. A turn over
	// before the orchestrator has taken in the previous turn's usage report
	// is seen idle and ended first, and the report then bills it: a report
	// goes to the agent's last ended turn while that turn waits for one.
	const moment = 30 * time.Millisecond
	codex := fake.New("codex", fake.Steps(
		fake.Turn{Fail: domain.FailureCrash, Usage: meteredUsage(ports.PromptBrief, 4100, 0), Latency: moment},
		fake.Turn{Reply: fake.Header(domain.MsgAnswer, "", "Logout clears the wrong path."),
			Usage: meteredUsage(ports.PromptRebuilt, 4200, 0), Latency: moment},
		fake.Turn{Reply: codexAnswer.Reply, Usage: meteredUsage(ports.PromptTurn, 4300, 0), Latency: moment},
		fake.Turn{Reply: fake.Header(domain.MsgFinalDecision, "*", "I decide: ship it."),
			Usage: meteredUsage(ports.PromptTurn, 4400, 0), Latency: moment},
		fake.Turn{Reply: fake.Header(domain.MsgAnswer, "opus", "Yes: the admin page uses the same handler."),
			Usage: meteredUsage(ports.PromptTurn, 4500, 0), Latency: moment},
	))
	gw := newGateway()
	gw.add(fake.New("opus", authority), domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 5*time.Second, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h.orch.RunTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if final, _ := h.orch.Tasks.Get(context.Background(), task.ID); final.State != domain.TaskCompleted {
		t.Fatalf("state = %s (%s), want COMPLETED", final.State, final.PauseReason)
	}

	turns, _ := h.store.Turns.ListByTask(context.Background(), task.ID)
	if len(turns) == 0 || turns[0].AgentID != "opus" {
		t.Fatalf("the authority's opening turn comes first: %+v", turns)
	}
	first := turns[0]
	if first.PromptMode != ports.PromptBrief || first.PromptBytes != 5000 || first.PromptSystem != 7 ||
		first.BriefVersion != "v1" || first.PromptSections["incoming"] != 2500 || first.PromptSections["rules"] != 2500 ||
		first.CacheWriteTokens != 120 || first.ContextTokens != 7300 || first.ContextWindow != 200000 ||
		first.InputTokens != 300 || first.CacheReadTokens != 2000 {
		t.Errorf("the opening turn's metrics: %+v", first)
	}
	if first.ReplyKind != domain.ReplyMessage || first.Passive {
		t.Errorf("the opening turn woke opus and routed a DELEGATE: kind %q passive %v", first.ReplyKind, first.Passive)
	}

	got := codexTurns(t, h, task.ID)
	want := []struct {
		kind  domain.ReplyKind
		mode  string
		bytes int
	}{
		{domain.ReplyFailed, ports.PromptBrief, 4100},
		{domain.ReplyMalformed, ports.PromptRebuilt, 4200},
		{domain.ReplyMessage, ports.PromptTurn, 4300},
		{domain.ReplyMalformed, ports.PromptTurn, 4400},
		{domain.ReplyMessage, ports.PromptTurn, 4500},
	}
	if len(got) != len(want) {
		t.Fatalf("codex took %d turns, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].ReplyKind != w.kind || got[i].PromptMode != w.mode || got[i].PromptBytes != w.bytes ||
			got[i].ContextTokens != 2300+int64(w.bytes) {
			t.Errorf("codex's turn %d: kind %q mode %q bytes %d context %d, want %q %q %d",
				i+1, got[i].ReplyKind, got[i].PromptMode, got[i].PromptBytes, got[i].ContextTokens, w.kind, w.mode, w.bytes)
		}
	}
}

// TestATurnThatSaysNothingIsRecordedAsNoReply: a turn the agent ends with
// NO_REPLY is the wasted turn the measures count, and a turn still running
// when the run stops has no kind of reply yet to show.
func TestATurnThatSaysNothingIsRecordedAsNoReply(t *testing.T) {
	authority := func(n int, _ *domain.Task, in domain.Message) fake.Turn {
		if in.Type == domain.MsgTaskAssignment {
			return fake.Reply(fake.Header(domain.MsgInformation, "codex", "FYI: the cookie is set in auth/login.go.") +
				fake.Header(domain.MsgDelegate, "sonnet", "Find where the cookie is cleared."))
		}
		return fake.Turn{}
	}
	codex := fake.New("codex", fake.Steps(fake.Reply("NO_REPLY")))
	sonnet := fake.New("sonnet", fake.Steps(fake.Turn{Latency: 10 * time.Second}))
	gw := newGateway()
	gw.add(fake.New("opus", authority), domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	gw.add(sonnet, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), time.Minute, gw)
	task := createTask(t, h, "opus", "opus", "codex", "sonnet")
	done := runInBackground(h, task.ID)
	waitFor(t, func() bool {
		got := codexTurns(t, h, task.ID)
		return len(got) == 1 && got[0].EndedAt != nil && got[0].InputTokens > 0
	})
	waitFor(t, func() bool { return sonnet.Turns() == 1 })
	if got := codexTurns(t, h, task.ID); got[0].ReplyKind != domain.ReplyNone || got[0].Outcome != domain.TurnCompleted {
		t.Errorf("codex said nothing: kind %q outcome %q", got[0].ReplyKind, got[0].Outcome)
	}
	turns, _ := h.store.Turns.ListByTask(context.Background(), task.ID)
	for _, tr := range turns {
		if tr.AgentID == "sonnet" && (tr.Outcome != domain.TurnRunning || tr.ReplyKind != domain.ReplyUnknown) {
			t.Errorf("sonnet's turn is still running: %+v", tr)
		}
	}
	endRun(t, h, task.ID, done)
	turns, _ = h.store.Turns.ListByTask(context.Background(), task.ID)
	for _, tr := range turns {
		if tr.AgentID == "sonnet" && (tr.Outcome != domain.TurnKilled || tr.ReplyKind != domain.ReplyFailed) {
			t.Errorf("sonnet's turn was killed before it replied: %+v", tr)
		}
	}
}

// TestAUsageReportNoTurnCouldTakeHasNoReplyKind: a report that arrives with
// no turn handed over in this run is recorded on its own, and says nothing
// of a reply: it would count as a wasted turn otherwise.
func TestAUsageReportNoTurnCouldTakeHasNoReplyKind(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(usageReporting{codex}, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), time.Minute, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	codex.out <- ports.Outbound{AgentID: "codex", Usage: &ports.Usage{InputTokens: 5}}
	waitFor(t, func() bool { return len(codexTurns(t, h, task.ID)) == 1 })
	if got := codexTurns(t, h, task.ID)[0]; got.ReplyKind != domain.ReplyUnknown || got.InputTokens != 5 {
		t.Errorf("a report with no turn: %+v", got)
	}
	endRun(t, h, task.ID, done)
}

// TestALateUsageReportKeepsTheReadingsItLacks: a second report billed to a
// turn already recorded adds its tokens to the turn's. How full the context
// was, and what the prompt was made of, are readings the second report does
// not carry, so the turn keeps the first report's.
func TestALateUsageReportKeepsTheReadingsItLacks(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(usageReporting{codex}, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), time.Minute, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgQuestion,
		Content: "Where is the cookie cleared?"}}
	waitFor(t, func() bool { return len(codex.deliveries()) == 1 })
	codex.out <- ports.Outbound{AgentID: "codex", Usage: meteredUsage(ports.PromptTurn, 4000, 200000)}
	codex.out <- ports.Outbound{AgentID: "codex", Usage: &ports.Usage{InputTokens: 5}}
	waitFor(t, func() bool {
		got := codexTurns(t, h, task.ID)
		return len(got) == 1 && got[0].InputTokens == 305
	})
	got := codexTurns(t, h, task.ID)[0]
	if got.ContextTokens != 6300 || got.ContextWindow != 200000 || got.PromptMode != ports.PromptTurn ||
		got.PromptBytes != 4000 || got.PromptSections["rules"] != 2000 || got.CacheReadTokens != 2000 {
		t.Errorf("the late report took the turn's readings away: %+v", got)
	}
	endRun(t, h, task.ID, done)
}

// TestAReplyRoutedAfterItsTurnEndedCountsAsAMessage: an agent whose adapter
// reports no usage can be seen idle, and its turn recorded as ended, while
// the message it sent is still being routed. The record is written again
// once the message is routed, so the turn counts as one that said something
// rather than as one whose reply could not be used.
func TestAReplyRoutedAfterItsTurnEndedCountsAsAMessage(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), time.Minute, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	// codex goes idle as its answer is handed over, so the hand-over, which
	// ends the turns of idle agents, ends codex's before the routing is done.
	enrich := h.orch.Bus.Enrich
	h.orch.Bus.Enrich = func(ctx context.Context, t *domain.Task, m *domain.Message) {
		if m.FromAgent == "codex" {
			codex.finish()
		}
		enrich(ctx, t, m)
	}
	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgQuestion,
		Content: "Where is the cookie cleared?"}}
	waitFor(t, func() bool { return len(codex.deliveries()) == 1 })
	opus.finish()
	codex.out <- ports.Outbound{AgentID: "codex", Message: domain.Message{ToAgent: "opus", Type: domain.MsgAnswer,
		Content: "In auth/logout.go."}}
	waitFor(t, func() bool { return len(opus.deliveries()) == 2 })
	waitFor(t, func() bool {
		got := codexTurns(t, h, task.ID)
		return len(got) == 1 && got[0].EndedAt != nil && got[0].ReplyKind == domain.ReplyMessage
	})
	endRun(t, h, task.ID, done)
}
