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

// The failure policy, on the scripted fake agent (failures.go has the table).

// failingCodex fails its first turn with first, then answers the authority.
func failingCodex(first fake.Turn) *fake.Agent {
	codex := fake.New("codex", fake.Steps(first, codexAnswer))
	codex.TurnLimit = 100 * time.Millisecond
	return codex
}

func countEvents(h *harness, tp domain.EventType) int {
	n := 0
	for _, e := range h.snapshot() {
		if e.Type == tp {
			n++
		}
	}
	return n
}

// TestEachFailureKindLeadsToItsDocumentedAction runs a supporting agent whose
// first turn fails with each kind in turn, and checks what the orchestrator
// did: ask again, retry, wait, drop, pause -- and never FAILED.
func TestEachFailureKindLeadsToItsDocumentedAction(t *testing.T) {
	type outcome struct {
		state   domain.TaskState
		retried bool
		dropped bool
		reason  string // in the pause reason
	}
	cases := map[string]struct {
		turn fake.Turn
		want outcome
	}{
		"malformed: asked again": {fake.Reply(fake.Header(domain.MsgAnswer, "", "no recipient")),
			outcome{state: domain.TaskCompleted}},
		"timeout: retried once": {fake.Failing(domain.FailureTimeout),
			outcome{state: domain.TaskCompleted, retried: true}},
		"overloaded: retried with backoff": {fake.Failing(domain.FailureOverloaded),
			outcome{state: domain.TaskCompleted, retried: true}},
		"crash: retried with backoff": {fake.Failing(domain.FailureCrash),
			outcome{state: domain.TaskCompleted, retried: true}},
		"session missing: retried": {fake.Failing(domain.FailureSessionMissing),
			outcome{state: domain.TaskCompleted, retried: true}},
		"rate limit resetting soon: waited out": {fake.RateLimited(100 * time.Millisecond),
			outcome{state: domain.TaskCompleted, retried: true}},
		"rate limit resetting late: paused with the time": {fake.RateLimited(3 * time.Hour),
			outcome{state: domain.TaskPaused, reason: "resets in 3h0m0s"}},
		"rate limit with no reset: dropped": {fake.RateLimited(0),
			outcome{state: domain.TaskPaused, dropped: true}},
		"auth: dropped":    {fake.Failing(domain.FailureAuth), outcome{state: domain.TaskPaused, dropped: true}},
		"billing: dropped": {fake.Failing(domain.FailureBilling), outcome{state: domain.TaskPaused, dropped: true}},
		"plan: dropped":    {fake.Failing(domain.FailurePlan), outcome{state: domain.TaskPaused, dropped: true}},
		"model: dropped": {fake.Failing(domain.FailureModelUnavailable),
			outcome{state: domain.TaskPaused, dropped: true}},
		"budget stop: paused for the budget": {fake.Failing(domain.FailureBudgetStop),
			outcome{state: domain.TaskPaused, reason: domain.PauseReasonBudget}},
		"cancelled: nothing": {fake.Failing(domain.FailureCancelled), outcome{state: domain.TaskPaused}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h, final := runFake(t, failingCodex(c.turn), 400*time.Millisecond)
			got := outcome{state: final.State, retried: h.hasEvent(domain.EvtAgentRetried), dropped: final.IsDropped("codex")}
			if got.state != c.want.state || got.retried != c.want.retried || got.dropped != c.want.dropped {
				t.Errorf("got %+v (%s), want %+v", got, final.PauseReason, c.want)
			}
			if c.want.reason != "" && !strings.Contains(final.PauseReason, c.want.reason) {
				t.Errorf("pause reason %q should contain %q", final.PauseReason, c.want.reason)
			}
		})
	}
}

// TestAnAuthorityThatKeepsFailingPausesTheTaskWithAReason: the authority
// cannot be dropped -- nothing could be decided without it -- so where a
// supporting agent would be, the task pauses saying why.
func TestAnAuthorityThatKeepsFailingPausesTheTaskWithAReason(t *testing.T) {
	cases := map[string]struct {
		turn   fake.Turn
		reason string
	}{
		"timeout":           {fake.Failing(domain.FailureTimeout), "opus's turn failed 2 times in a row (timeout"},
		"crash":             {fake.Failing(domain.FailureCrash), "opus's turn failed 4 times in a row (crash"},
		"rate limit":        {fake.RateLimited(0), "opus (the authority) hit a usage limit"},
		"auth":              {fake.Failing(domain.FailureAuth), "not logged in"},
		"rate limit, later": {fake.RateLimited(2 * time.Hour), "resets in 2h0m0s"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			opus := fake.New("opus", func(int, *domain.Task, domain.Message) fake.Turn { return c.turn })
			opus.TurnLimit = 50 * time.Millisecond
			gw := newGateway()
			gw.add(opus, domain.RoleAuthority)
			gw.add(fake.New("codex", fake.Steps(codexAnswer)), domain.RoleImplementer)
			h := newHarness(t, defaultLimits(), 5*time.Second, gw)
			task := createTask(t, h, "opus", "opus", "codex")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_ = h.orch.RunTask(ctx, task.ID)
			final, _ := h.orch.Tasks.Get(context.Background(), task.ID)
			if final.State != domain.TaskPaused || !strings.Contains(final.PauseReason, c.reason) {
				t.Errorf("want PAUSED with %q, got %s (%s)", c.reason, final.State, final.PauseReason)
			}
		})
	}
}

// TestASupportingAgentThatTimesOutOnceThenAnswersLetsTheTaskComplete: one
// slow turn used to end the task -- a timeout went straight to FAILED. It is
// now retried once in the same session, and the task completes.
func TestASupportingAgentThatTimesOutOnceThenAnswersLetsTheTaskComplete(t *testing.T) {
	codex := failingCodex(fake.Failing(domain.FailureTimeout))
	h, final := runFake(t, codex, 5*time.Second)
	if final.State != domain.TaskCompleted {
		t.Fatalf("state = %s (%s %s), want COMPLETED", final.State, final.PauseReason, final.FailureReason)
	}
	if n := countEvents(h, domain.EvtAgentRetried); n != 1 {
		t.Errorf("want exactly one retry recorded, got %d", n)
	}
	got := codex.Received()
	if len(got) != 2 || got[1].Type != domain.MsgDelegate || !strings.Contains(got[1].Content, "cut off") ||
		!strings.Contains(got[1].Content, "Look at the cookie handling.") {
		t.Errorf("the retry is the same delegation, with a note that the turn was cut off: %+v", got)
	}
}

// TestASupportingAgentThatCrashesThreeTimesIsDropped: dropping an agent was
// only a message to the authority; the agent stayed a participant and went
// on receiving work. With two retries allowed, codex's third crash drops it:
// it receives nothing more (not even the authority's new request, which is
// closed back to the authority), the authority is told, and the task
// continues to its decision.
func TestASupportingAgentThatCrashesThreeTimesIsDropped(t *testing.T) {
	codex := fake.New("codex", func(int, *domain.Task, domain.Message) fake.Turn {
		return fake.Failing(domain.FailureCrash)
	})
	var droppedNote, refusal bool
	authority := func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Look at the cookie handling."))
		case strings.Contains(in.Content, "taken off this task"):
			droppedNote = true
			// Asking the dropped agent again: it must not reach it.
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Try once more?"))
		case strings.Contains(in.Content, "was not delivered and is closed"):
			refusal = true
			return fake.Reply(fake.Header(domain.MsgFinalDecision, "*", "Decided without codex."))
		}
		return fake.Turn{}
	}
	gw := newGateway()
	gw.add(fake.New("opus", authority), domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarnessWith(t, defaultLimits(), 5*time.Second, gw, []time.Duration{20 * time.Millisecond, 20 * time.Millisecond})
	task := createTask(t, h, "opus", "opus", "codex")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = h.orch.RunTask(ctx, task.ID)
	final, _ := h.orch.Tasks.Get(context.Background(), task.ID)

	if n := codex.Turns(); n != 3 {
		t.Errorf("codex took %d turns, want 3: the first and two retries", n)
	}
	if n := len(codex.Received()); n != 3 {
		t.Errorf("codex received %d deliveries, want 3: nothing after it was dropped", n)
	}
	if !droppedNote || !refusal {
		t.Errorf("the authority must be told of the drop (%v) and of its undelivered request (%v)", droppedNote, refusal)
	}
	if !final.IsDropped("codex") || countEvents(h, domain.EvtAgentDropped) != 1 || countEvents(h, domain.EvtAgentRetried) != 2 {
		t.Errorf("two retries and one drop must be recorded on the task: dropped %v", final.Dropped)
	}
	if final.State != domain.TaskCompleted {
		t.Errorf("the task continues without codex: %s (%s)", final.State, final.PauseReason)
	}
}

// TestAnAuthorityRateLimitWithATwoSecondResetWaitsAndContinues: a limit that
// lifts in two seconds is waited out -- with the idle timeout shorter than
// the wait -- and the authority's turn is sent again.
func TestAnAuthorityRateLimitWithATwoSecondResetWaitsAndContinues(t *testing.T) {
	gw := newGateway()
	gw.add(fake.New("opus", fake.Then(fakeAuthority(), fake.RateLimited(2*time.Second))), domain.RoleAuthority)
	gw.add(fake.New("codex", fake.Steps(codexAnswer)), domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 500*time.Millisecond, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = h.orch.RunTask(ctx, task.ID)
	final, _ := h.orch.Tasks.Get(context.Background(), task.ID)

	if final.State != domain.TaskCompleted {
		t.Fatalf("state = %s (%s), want COMPLETED", final.State, final.PauseReason)
	}
	if took := time.Since(start); took < 2*time.Second {
		t.Errorf("the reset must be waited out: the task took %v", took)
	}
	if !strings.Contains(h.eventSummary(domain.EvtAgentRetried), "in 2s") {
		t.Errorf("the wait must be recorded: %q", h.eventSummary(domain.EvtAgentRetried))
	}
}

// TestATurnWorkingLongerThanTheIdleTimeoutDoesNotPauseTheTask: idle means
// nobody is working. A turn that runs past the idle timeout with nothing
// streamed is bounded by its response timeout, not paused as idle.
func TestATurnWorkingLongerThanTheIdleTimeoutDoesNotPauseTheTask(t *testing.T) {
	slow := codexAnswer
	slow.Latency = 800 * time.Millisecond
	_, final := runFake(t, fake.New("codex", fake.Steps(slow)), 200*time.Millisecond)
	if final.State != domain.TaskCompleted {
		t.Errorf("a working agent is not idle: %s (%s)", final.State, final.PauseReason)
	}
}

// TestRetryReturnsAFailedTaskToARunningState: FAILED was terminal, so a task
// failed by an older version of ritam could only be abandoned. Retry brings
// it back with the same participants, and the authority is told why.
func TestRetryReturnsAFailedTaskToARunningState(t *testing.T) {
	var resumeNote string
	authority := func(n int, tk *domain.Task, in domain.Message) fake.Turn {
		if strings.Contains(in.Content, "human has retried it") {
			resumeNote = in.Content
			return fake.Reply(fake.Header(domain.MsgFinalDecision, "*", "Done after the retry."))
		}
		return fakeAuthority()(n, tk, in)
	}
	gw := newGateway()
	gw.add(fake.New("opus", authority), domain.RoleAuthority)
	gw.add(fake.New("codex", fake.Steps(fake.Turn{Latency: time.Hour})), domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 5*time.Second, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()

	// Fail it as an older version did, mid-run.
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = h.orch.RunTask(runCtx, task.ID); close(done) }()
	waitFor(t, func() bool { return h.hasEvent(domain.EvtAgentMessageReceived) })
	if _, err := h.orch.Tasks.Fail(ctx, task.ID, "codex", "AGENT_ERROR: codex: agent CLI timed out after 5m0s"); err != nil {
		t.Fatal(err)
	}
	cancel()
	<-done

	if err := h.orch.Retry(ctx, task.ID); err != nil {
		t.Fatalf("retry: %v", err)
	}
	got, _ := h.orch.Tasks.Get(ctx, task.ID)
	if got.State.IsTerminal() || got.State == domain.TaskPaused || len(got.Participants) != 2 {
		t.Fatalf("a retried task is running again with its participants: %s %v", got.State, got.Participants)
	}
	runCtx, cancel = context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = h.orch.RunTask(runCtx, task.ID)
	final, _ := h.orch.Tasks.Get(ctx, task.ID)
	if final.State != domain.TaskCompleted || !strings.Contains(resumeNote, "timed out after 5m0s") {
		t.Errorf("the authority is told why it failed and carries on: %s, note %q", final.State, resumeNote)
	}
	if err := h.orch.Retry(ctx, task.ID); err == nil {
		t.Error("only a failed task can be retried")
	}
}

// TestADropSurvivesAPauseAndAHumanResumeGivesAFreshChance: the drop is kept
// on the task, so a pause does not quietly bring the agent back; the human
// resuming the task does.
func TestADropSurvivesAPauseAndAHumanResumeGivesAFreshChance(t *testing.T) {
	h, final := runFake(t, failingCodex(fake.Failing(domain.FailureAuth)), 300*time.Millisecond)
	if final.State != domain.TaskPaused || !final.IsDropped("codex") {
		t.Fatalf("codex is dropped and the task paused: %s %v", final.State, final.Dropped)
	}
	stored, _ := h.store.Tasks.Get(context.Background(), final.ID)
	if !stored.IsDropped("codex") {
		t.Fatal("the drop must be stored with the task")
	}
	if err := h.orch.Resume(context.Background(), final.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.orch.Tasks.Get(context.Background(), final.ID); got.IsDropped("codex") {
		t.Error("a human resume gives a dropped agent a fresh chance")
	}
}

// retryRace runs the race behind a retry of the wrong batch, up to the
// retry: codex's WORK-A turn fails, and the dispatch sees codex idle and
// hands it NOTE-B, which waited, before the run loop reads the failure. It
// returns once codex has been handed the retry, its last delivery.
//
// With first, WORK-A is codex's first turn of the run, and its adapter says
// it reports usage, as the real ones do. Without, codex has had a turn
// (WORK-0) before and reported its usage: that is how the run knows.
func retryRace(t *testing.T, first bool, failure error) (*harness, domain.TaskID, *promptAgent, chan error) {
	t.Helper()
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	if first {
		gw.add(usageReporting{codex}, domain.RoleImplementer)
	} else {
		gw.add(codex, domain.RoleImplementer)
	}
	h := newHarness(t, defaultLimits(), time.Minute, gw) // retries after 20ms
	task := createTask(t, h, "opus", "opus", "codex").ID
	ctx := context.Background()

	done := runInBackground(h, task)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	if !first {
		opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "WORK-0"}}
		waitFor(t, func() bool { return len(codex.deliveries()) == 1 })
		codex.out <- ports.Outbound{AgentID: "codex", Message: domain.Message{ToAgent: "opus", Type: domain.MsgAnswer, Content: "A0 done"}}
		codex.out <- ports.Outbound{AgentID: "codex", Usage: &ports.Usage{InputTokens: 5}}
		waitFor(t, func() bool {
			cur, _ := h.orch.Tasks.Get(ctx, task)
			return cur.AgentUsage["codex"].Turns == 1
		})
		codex.finish()
	}
	n := len(codex.deliveries())
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgImplement, Content: "WORK-A: write cancel()."}}
	waitFor(t, func() bool { return len(codex.deliveries()) == n+1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgInformation, Content: "NOTE-B: fyi."}}
	waitFor(t, func() bool { return h.orch.Backlog(task)["codex"] == 1 })

	// WORK-A's turn fails. The dispatch sees codex idle and hands it NOTE-B
	// before the run loop reads the failure.
	codex.finish()
	waitFor(t, func() bool { return len(codex.deliveries()) == n+2 })
	codex.out <- ports.Outbound{AgentID: "codex", Err: failure}
	waitFor(t, func() bool { return len(codex.deliveries()) == n+3 })
	return h, task, codex, done
}

// lastHanded is the last message p was handed.
func lastHanded(p *promptAgent) domain.Message {
	got := p.deliveries()
	return got[len(got)-1]
}

// TestARetrySendsTheFailedTurnsOwnBatch: a retry sent whatever was handed to
// the agent last. Seen idle before its failure was read, codex was handed
// NOTE-B, and the retry of its crashed WORK-A turn re-sent NOTE-B under a
// note saying it had failed, while WORK-A was never retried in this run.
func TestARetrySendsTheFailedTurnsOwnBatch(t *testing.T) {
	h, task, codex, done := retryRace(t, false, domain.NewFailure(domain.FailureCrash, "the CLI exited with code 1", nil))
	if retry := lastHanded(codex); !strings.Contains(retry.Content, "WORK-A") || strings.Contains(retry.Content, "NOTE-B") {
		t.Fatalf("the retry must re-send the failed turn (WORK-A), got:\n%s", retry.Content)
	}
	endRun(t, h, task, done)
}

// TestATimeoutRetrySendsTheTimedOutTurn: a turn cut off at its time limit
// is sent again at once, the agent told to continue it: the turn that timed
// out, not the batch handed over before its failure was read.
func TestATimeoutRetrySendsTheTimedOutTurn(t *testing.T) {
	h, task, codex, done := retryRace(t, false, domain.NewFailure(domain.FailureTimeout, "agent CLI timed out after 5m0s", nil))
	if retry := lastHanded(codex); !strings.Contains(retry.Content, "WORK-A") || !strings.Contains(retry.Content, "cut off") ||
		strings.Contains(retry.Content, "NOTE-B") {
		t.Fatalf("the retry must re-send the turn that timed out (WORK-A), got:\n%s", retry.Content)
	}
	endRun(t, h, task, done)
}

// TestASecondFailureRetriesTheOriginalWithOneNote: a retry that fails too is
// retried as the turn it retried, under one note. Kept with the note it went
// out with, each retry would add another.
func TestASecondFailureRetriesTheOriginalWithOneNote(t *testing.T) {
	crash := domain.NewFailure(domain.FailureCrash, "the CLI exited with code 1", nil)
	h, task, codex, done := retryRace(t, false, crash)
	n := len(codex.deliveries())

	// The adapter's order: WORK-A's usage follows its failure, NOTE-B's turn
	// ends with its own, and then the retry fails too.
	codex.out <- ports.Outbound{AgentID: "codex", Usage: &ports.Usage{InputTokens: 1}}
	codex.out <- ports.Outbound{AgentID: "codex", Usage: &ports.Usage{InputTokens: 2}}
	codex.out <- ports.Outbound{AgentID: "codex", Err: crash}
	waitFor(t, func() bool { return len(codex.deliveries()) == n+1 })
	again := lastHanded(codex)
	if !strings.Contains(again.Content, "WORK-A") || strings.Contains(again.Content, "NOTE-B") ||
		strings.Count(again.Content, "Note from the orchestrator") != 1 {
		t.Fatalf("the second retry must re-send WORK-A under one note, got:\n%s", again.Content)
	}
	endRun(t, h, task, done)
}

// TestAFailureWithNoTurnOnRecordAsksTheAgentToCarryOn: a failure of a turn
// this run has no record of (handed over before it started) leaves nothing
// to send again, so the agent is asked to carry on.
func TestAFailureWithNoTurnOnRecordAsksTheAgentToCarryOn(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), time.Minute, gw) // retries after 20ms
	task := createTask(t, h, "opus", "opus", "codex")

	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	codex.out <- ports.Outbound{AgentID: "codex", Err: domain.NewFailure(domain.FailureCrash, "the CLI exited with code 1", nil)}
	waitFor(t, func() bool { return len(codex.deliveries()) == 1 })
	if got := lastHanded(codex); !strings.Contains(got.Content, "failed (crash") ||
		!strings.Contains(got.Content, "Carry on with the task from where it stood.") {
		t.Fatalf("with nothing to send again, codex must be asked to carry on, got:\n%s", got.Content)
	}
	endRun(t, h, task.ID, done)
}

// TestARetryOfAnAgentsFirstTurnSendsItsOwnBatch: the same race on codex's
// first turn of the run. Its turn is found failed only because it kept a
// place for its usage report: known to report usage only from its first
// report, it kept none, and the failure was taken for NOTE-B's turn.
func TestARetryOfAnAgentsFirstTurnSendsItsOwnBatch(t *testing.T) {
	h, task, codex, done := retryRace(t, true, domain.NewFailure(domain.FailureCrash, "the CLI exited with code 1", nil))
	if retry := lastHanded(codex); !strings.Contains(retry.Content, "WORK-A") || strings.Contains(retry.Content, "NOTE-B") {
		t.Fatalf("the retry must re-send the failed turn (WORK-A), got:\n%s", retry.Content)
	}
	endRun(t, h, task, done)
}

// TestNoTurnStartsWhileARetryWaitsOutItsBackoff: an agent whose failed
// turn waits to be sent again takes nothing else first. flush handed codex
// the next message 10 ms after its turn failed with an overload: a paid
// turn against a server known to be failing, which counted as its second
// failure, and the retry then landed on top of it.
func TestNoTurnStartsWhileARetryWaitsOutItsBackoff(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarnessWith(t, defaultLimits(), time.Minute, gw, []time.Duration{time.Second, time.Second, time.Second})
	task := createTask(t, h, "opus", "opus", "codex")

	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "JOB-1"}}
	waitFor(t, func() bool { return len(codex.deliveries()) == 1 })
	codex.out <- ports.Outbound{AgentID: "codex", Err: domain.NewFailure(domain.FailureOverloaded, "529 overloaded", nil)}
	codex.finish()
	waitFor(t, func() bool { return len(h.eventsFor(domain.EvtAgentRetried, task.ID)) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgQuestion, Content: "PING-2?"}}
	time.Sleep(500 * time.Millisecond) // half the backoff
	if n := len(codex.deliveries()); n != 1 {
		t.Fatalf("codex was handed %d turn(s) during its backoff; want none before the retry", n-1)
	}
	waitFor(t, func() bool { return len(codex.deliveries()) == 2 })
	if got := codex.deliveries()[1].Content; !strings.Contains(got, "JOB-1") {
		t.Fatalf("the first turn after the backoff must be the retry of JOB-1, got %q", got)
	}
	endRun(t, h, task.ID, done)
}

// TestTheChaseLeavesAnAgentWaitingForItsRetryAlone: once nobody has worked
// for a while, the chase reminds the agent holding things up, and closes its
// request if the reminder goes unanswered too. It counted only agents at
// work, so codex, whose failed turn was waiting out its backoff, was
// reminded of the work it was about to be handed again and, a grace later,
// its request was closed as unanswered while the retry was still to come.
func TestTheChaseLeavesAnAgentWaitingForItsRetryAlone(t *testing.T) {
	orchestrator.SetHumanAnswerGrace(100 * time.Millisecond)
	orchestrator.SetFollowUpSettleInterval(20 * time.Millisecond)
	t.Cleanup(func() {
		orchestrator.SetHumanAnswerGrace(45 * time.Second)
		orchestrator.SetFollowUpSettleInterval(2 * time.Second)
	})
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarnessWith(t, defaultLimits(), time.Minute, gw, []time.Duration{time.Second, time.Second, time.Second})
	task := createTask(t, h, "opus", "opus", "codex")

	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "JOB-1"}}
	opus.finish()
	waitFor(t, func() bool { return len(codex.deliveries()) == 1 })
	codex.out <- ports.Outbound{AgentID: "codex", Err: domain.NewFailure(domain.FailureOverloaded, "529 overloaded", nil)}
	codex.finish()
	// opus is told that codex's turn is being tried again, and ends its turn
	// on the note at once: from here on nobody is working, and the chase has
	// ten times its grace before the retry goes out.
	waitFor(t, func() bool { return len(opus.deliveries()) == 2 })
	opus.finish()
	waitFor(t, func() bool { return len(codex.deliveries()) == 2 })

	for _, e := range h.eventsFor(domain.EvtHumanOverride, task.ID) {
		if strings.HasPrefix(e.Summary, "reminder:") {
			t.Errorf("codex was reminded while its retry waited out the backoff: %s", e.Summary)
		}
	}
	for _, e := range h.eventsFor(domain.EvtRequestAbandoned, task.ID) {
		t.Errorf("a request was closed while codex's retry waited out the backoff: %s", e.Summary)
	}
	if got := codex.deliveries()[1].Content; !strings.Contains(got, "JOB-1") {
		t.Errorf("the turn after the backoff must be the retry of JOB-1, got %q", got)
	}
	endRun(t, h, task.ID, done)
}

// TestAFollowUpIsNotCompletedWhileARetryIsDue: a reopened task completes
// again once no request is open and nobody is at work. A retry waiting out
// its backoff did not count as work, so the task completed in the middle of
// it, and the retry, finding the task completed, was dropped: codex never
// had the turn its failure was owed.
func TestAFollowUpIsNotCompletedWhileARetryIsDue(t *testing.T) {
	orchestrator.SetFollowUpSettleInterval(20 * time.Millisecond)
	t.Cleanup(func() { orchestrator.SetFollowUpSettleInterval(2 * time.Second) })

	const question = "Was Path=/api ever right?"
	authority := func(n int, tk *domain.Task, in domain.Message) fake.Turn {
		if in.FromAgent == domain.HumanAgentID && strings.Contains(in.Content, question) {
			return fake.Reply(fake.Header(domain.MsgInformation, "codex", "FYI: I told the human Path=/api was never right.") +
				fake.Header(domain.MsgAnswer, domain.HumanAgentID, "No: logout must clear the cookie with Path=/."))
		}
		return fakeAuthority()(n, tk, in)
	}
	// Each of codex's follow-up turns works a moment, so the run loop is
	// waiting when the turn ends and reads its outcome at once. An agent
	// shows idle as soon as its turn ends, before the run loop has read what
	// it sent, and a settle in that gap would find nothing outstanding.
	codex := fake.New("codex", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgDelegate:
			return codexAnswer
		case in.Metadata["retry"] != "":
			return fake.Turn{Latency: 50 * time.Millisecond, Reply: fake.Header(domain.MsgInformation, "opus", "Noted.")}
		case strings.Contains(in.Content, "FYI"):
			return fake.Turn{Latency: 50 * time.Millisecond, Fail: domain.FailureOverloaded}
		}
		return fake.Turn{}
	})
	gw := newGateway()
	gw.add(fake.New("opus", authority), domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarnessWith(t, defaultLimits(), 5*time.Second, gw, []time.Duration{500 * time.Millisecond, 500 * time.Millisecond})
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := h.orch.RunTask(runCtx, task.ID); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if first, _ := h.orch.Tasks.Get(ctx, task.ID); first.State != domain.TaskCompleted {
		t.Fatalf("the first run ended %s (%s), want COMPLETED", first.State, first.PauseReason)
	}

	if err := h.orch.Reopen(ctx, task.ID, "opus", question); err != nil {
		t.Fatal(err)
	}
	_ = h.orch.RunTask(runCtx, task.ID)
	final, _ := h.orch.Tasks.Get(ctx, task.ID)

	if final.State != domain.TaskCompleted {
		t.Fatalf("state = %s (%s), want COMPLETED", final.State, final.PauseReason)
	}
	// The delegation, the note whose turn failed, and its retry.
	if n := len(codex.Received()); n != 3 {
		t.Fatalf("codex was handed %d turns, want 3: the retry of its failed turn never reached it", n)
	}
	noted, completed := -1, -1
	for i, e := range h.snapshot() {
		switch {
		case e.Type == domain.EvtAgentMessageSent && e.AgentID == "codex" && e.Details["messageType"] == string(domain.MsgInformation):
			noted = i
		case e.Type == domain.EvtHumanOverride && strings.HasPrefix(e.Summary, "follow-up answered"):
			completed = i
		}
	}
	if noted < 0 || completed < noted {
		t.Errorf("the follow-up must complete after codex answers its retried turn: answered at event %d, completed at %d", noted, completed)
	}
}
