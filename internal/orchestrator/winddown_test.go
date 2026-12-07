package orchestrator_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// A run stays registered after its loop returns, while it stops its agents
// and bills their last turns: up to stopDeadline. These tests act in that
// window, which the rig's slow stop holds open.

// windDownStop is how long the rig's agents take to stop.
const windDownStop = 400 * time.Millisecond

// windDownRig is a task of opus (the authority) and codex, whose agents
// take windDownStop to stop.
type windDownRig struct {
	h           *harness
	gw          *startFailGateway
	opus, codex *promptAgent
	task        *domain.Task
}

func newWindDownRig(t *testing.T, approval bool, limits *domain.TaskLimits) *windDownRig {
	t.Helper()
	w := &windDownRig{opus: newPromptAgent("opus"), codex: newPromptAgent("codex")}
	base := newGateway()
	base.add(w.opus, domain.RoleAuthority)
	base.add(w.codex, domain.RoleImplementer)
	w.gw = &startFailGateway{testGateway: base, stopDelay: windDownStop}
	w.h = newHarnessOnWith(t, w.gw, base, nil, nil, func(d *orchestrator.Deps) { d.RequireHumanApproval = approval })
	task, err := w.h.orch.CreateTask(context.Background(), ports.CreateTaskInput{
		Title:        "Fix the authentication cookie bug",
		Description:  "Logged-out users keep an authenticated session cookie.",
		Authority:    "opus",
		Participants: []domain.AgentID{"opus", "codex"},
		Limits:       limits,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.task = task
	return w
}

// start runs the task as the app does and waits for opus's assignment.
func (w *windDownRig) start(t *testing.T) chan error {
	t.Helper()
	done := runInBackground(w.h, w.task.ID)
	waitFor(t, func() bool { return len(w.opus.deliveries()) == 1 })
	return done
}

// say has opus finish its turn with m.
func (w *windDownRig) say(m domain.Message) {
	w.opus.finish()
	w.opus.out <- ports.Outbound{AgentID: "opus", Message: m}
}

func (w *windDownRig) waitState(t *testing.T, s domain.TaskState) {
	t.Helper()
	waitFor(t, func() bool {
		cur, err := w.h.orch.Tasks.Get(context.Background(), w.task.ID)
		return err == nil && cur.State == s
	})
}

func (w *windDownRig) state(t *testing.T) *domain.Task {
	t.Helper()
	cur, err := w.h.orch.Tasks.Get(context.Background(), w.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return cur
}

// runIfIdle is the app's rule after a rejection or an instruction
// (Service.Reject, Service.SendInstruction): start a run when none is alive
// or queued. A run that is stopping its agents must not count, or the app
// starts none and what the human sent waits for a run that never comes.
func (w *windDownRig) runIfIdle(t *testing.T) chan error {
	t.Helper()
	if w.h.orch.Running(w.task.ID) {
		t.Fatal("Running counts the run that is stopping its agents: the app would start no run for what the human sent")
	}
	return runInBackground(w.h, w.task.ID)
}

// stillStopping fails the test if run has already ended: the human's action
// must have come while it was on its way out.
func stillStopping(t *testing.T, run chan error) {
	t.Helper()
	select {
	case <-run:
		t.Fatal("the first run had already ended: the test acted too late to reach its wind-down")
	default:
	}
}

// waiting fails the test if run has returned: a start while the task's last
// run is on its way out waits for it.
func waiting(t *testing.T, run chan error) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
	select {
	case err := <-run:
		t.Fatalf("a start during the last run's wind-down returned at once (%v); it must wait for that run", err)
	default:
	}
}

// heldThenActed holds opus's decision for the human, which ends the run,
// and has the human act while the run stops its agents. What the human sent
// (marked by text) must not be handed to opus by that run, which is about to
// stop it, and must reach it in the run the app starts for it.
func heldThenActed(t *testing.T, act func(context.Context, *windDownRig) error, text string) {
	t.Helper()
	w := newWindDownRig(t, true, nil)
	ctx := context.Background()
	first := w.start(t)
	w.say(domain.Message{ToAgent: domain.BroadcastAgentID, Type: domain.MsgFinalDecision, Content: "Ship it."})
	w.waitState(t, domain.TaskAwaitingDecision)
	time.Sleep(50 * time.Millisecond) // the loop returns; the agents take windDownStop to stop

	if err := act(ctx, w); err != nil {
		t.Fatal(err)
	}
	if n := containing(w.opus.deliveries(), text); n != 0 {
		t.Fatal("what the human sent was handed to opus by the run that is stopping it; it must wait for the next run")
	}
	second := w.runIfIdle(t)
	stillStopping(t, first)
	<-first
	waitFor(t, func() bool { return containing(w.opus.deliveries(), text) == 1 })
	if n := w.gw.started("opus"); n != 2 {
		t.Errorf("opus was started %d times, want 2: the run started for the human's message delivers it", n)
	}
	endRun(t, w.h, w.task.ID, second)
}

// TestARejectDuringWindDownIsDelivered: a decision held for the human ends
// the run. A rejection while that run stopped its agents was routed into
// it, handed to an agent about to be stopped, and the app started no run
// because the old one still counted as running: the REJECT waited for a
// run that never came.
func TestARejectDuringWindDownIsDelivered(t *testing.T) {
	heldThenActed(t, func(ctx context.Context, w *windDownRig) error {
		return w.h.orch.Reject(ctx, w.task.ID, "NEEDS-TESTS-FIRST")
	}, "NEEDS-TESTS-FIRST")
}

// TestAnInstructionDuringWindDownIsDelivered: the same for an instruction
// sent while the decision waits for the human.
func TestAnInstructionDuringWindDownIsDelivered(t *testing.T) {
	heldThenActed(t, func(ctx context.Context, w *windDownRig) error {
		return w.h.orch.SendInstruction(ctx, w.task.ID, "opus", "ALSO-CHECK-LOGOUT")
	}, "ALSO-CHECK-LOGOUT")
}

// TestAResumeAfterALimitPauseDuringWindDownRuns: a limit pause ends the run
// by itself, so the run is never marked as stopping. A resume while it
// stopped its agents started a run that stood down for it.
func TestAResumeAfterALimitPauseDuringWindDownRuns(t *testing.T) {
	w := newWindDownRig(t, false, &domain.TaskLimits{MaxMessages: 1, MaxDuration: time.Minute})
	ctx := context.Background()
	first := w.start(t)
	w.say(domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "CHECK-LOGOUT"})
	w.waitState(t, domain.TaskPaused)
	if got := w.state(t).PauseReason; got != domain.PauseReasonMaxMessages {
		t.Fatalf("paused for %q, want the message limit", got)
	}
	time.Sleep(50 * time.Millisecond) // the loop returns; the agents take windDownStop to stop
	before := len(w.opus.deliveries()) + len(w.codex.deliveries())

	if err := w.h.orch.Resume(ctx, w.task.ID); err != nil {
		t.Fatal(err)
	}
	second := runInBackground(w.h, w.task.ID) // what Service.Resume does
	stillStopping(t, first)
	<-first
	waitFor(t, func() bool {
		return w.gw.started("opus") == 2 && len(w.opus.deliveries())+len(w.codex.deliveries()) > before
	})
	endRun(t, w.h, w.task.ID, second)
}

// TestAWaitingRunGivesUpWhenCancelled: a run waiting for the task's last
// run to let go is not registered, so a pause cannot reach it; its own
// context (ritam quitting) ends the wait, and it starts nothing.
func TestAWaitingRunGivesUpWhenCancelled(t *testing.T) {
	w := newWindDownRig(t, false, nil)
	ctx := context.Background()
	first := w.start(t)
	if err := w.h.orch.Pause(ctx, w.task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.h.orch.Resume(ctx, w.task.ID); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	second := make(chan error, 1)
	go func() { second <- w.h.orch.RunTask(waitCtx, w.task.ID) }()
	waiting(t, second)

	cancel()
	select {
	case err := <-second:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled wait returned %v, want context.Canceled", err)
		}
	case <-first:
		t.Fatal("the first run ended before the cancelled wait gave up")
	}
	<-first
	time.Sleep(100 * time.Millisecond) // time for a run that ignored the cancel to start
	if n, runs := w.gw.started("opus"), len(w.h.eventsFor(domain.EvtRunStarted, w.task.ID)); n != 1 || runs != 1 {
		t.Errorf("the cancelled run must start nothing: opus started %d times, %d runs started", n, runs)
	}
}

// TestAPauseWhileANewRunWaitsIsHonoured: a pause while the new run waits
// reaches the old run, the one still registered. The new one reads the
// task again once it has a slot, and returns on PAUSED without starting an
// agent.
func TestAPauseWhileANewRunWaitsIsHonoured(t *testing.T) {
	w := newWindDownRig(t, false, nil)
	ctx := context.Background()
	first := w.start(t)
	if err := w.h.orch.Pause(ctx, w.task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.h.orch.Resume(ctx, w.task.ID); err != nil {
		t.Fatal(err)
	}
	second := runInBackground(w.h, w.task.ID)
	waiting(t, second)

	if err := w.h.orch.Pause(ctx, w.task.ID, ""); err != nil {
		t.Fatal(err)
	}
	<-first
	waitRun(t, second)
	if cur := w.state(t); cur.State != domain.TaskPaused {
		t.Errorf("state = %s, want PAUSED", cur.State)
	}
	if n, runs := w.gw.started("opus"), len(w.h.eventsFor(domain.EvtRunStarted, w.task.ID)); n != 1 || runs != 1 ||
		len(w.opus.deliveries()) != 1 {
		t.Errorf("the run that waited must start nothing on a paused task: opus started %d times, %d runs, %d deliveries",
			n, runs, len(w.opus.deliveries()))
	}
}

// TestAResumeWhileAFailedStartStopsItsAgentsRuns: codex could not start,
// so the run paused the task and stopped the agents that had started. A
// resume while they stopped started a run that stood down for the failed
// one; and the failed one, returning its error, paused the task again and
// undid the resume.
func TestAResumeWhileAFailedStartStopsItsAgentsRuns(t *testing.T) {
	w := newWindDownRig(t, false, nil)
	ctx := context.Background()
	w.gw.failStart.Store(true)
	first := runInBackground(w.h, w.task.ID)
	w.waitState(t, domain.TaskPaused)

	w.gw.failStart.Store(false) // the human installs codex's CLI
	if err := w.h.orch.Resume(ctx, w.task.ID); err != nil {
		t.Fatal(err)
	}
	second := runInBackground(w.h, w.task.ID) // what Service.Resume does
	stillStopping(t, first)
	if err := <-first; err == nil || !strings.Contains(err.Error(), "start agent codex") {
		t.Errorf("the failed run returns its error to the caller, got %v", err)
	}
	waitFor(t, func() bool { return len(w.opus.deliveries()) == 1 })
	if cur := w.state(t); cur.State == domain.TaskPaused {
		t.Fatalf("the resumed task was paused again: %q", cur.PauseReason)
	}
	endRun(t, w.h, w.task.ID, second)
}

// TestARunOnItsWayOutStillHoldsItsAgents: a run that is stopping no longer
// counts as running for what the human sends, but its agents run until it
// has stopped them, and the team's checks (AgentInUse, TasksOf) still see
// them in use.
func TestARunOnItsWayOutStillHoldsItsAgents(t *testing.T) {
	w := newWindDownRig(t, false, nil)
	ctx := context.Background()
	first := w.start(t)
	if err := w.h.orch.Pause(ctx, w.task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if w.h.orch.Running(w.task.ID) {
		t.Error("a run that is stopping must not count as running")
	}
	if !w.h.orch.AgentInUse("codex") || !slices.Equal(w.h.orch.TasksOf("opus"), []domain.TaskID{w.task.ID}) {
		t.Error("the agents of a run that is stopping are still in use")
	}
	stillStopping(t, first)
	<-first
	if w.h.orch.AgentInUse("codex") || len(w.h.orch.TasksOf("opus")) != 0 {
		t.Error("once the run has stopped its agents they are free")
	}
}

// TestAnAuthorityChangeDuringWindDownIsNotAnnounced: the announcement goes
// to the agents of a live run. Those of a run on its way out would each be
// handed it as a turn the stop then kills; the next run's briefs say who
// holds the authority. The run here ended by itself, on a decision held for
// the human, so it is ending without having been cancelled, and the task
// is not paused: nothing else would keep the turn from starting.
func TestAnAuthorityChangeDuringWindDownIsNotAnnounced(t *testing.T) {
	w := newWindDownRig(t, true, nil)
	ctx := context.Background()
	first := w.start(t)
	w.say(domain.Message{ToAgent: domain.BroadcastAgentID, Type: domain.MsgFinalDecision, Content: "Ship it."})
	w.waitState(t, domain.TaskAwaitingDecision)
	time.Sleep(50 * time.Millisecond) // the loop returns; the agents take windDownStop to stop

	if err := w.h.orch.SetAuthority(ctx, w.task.ID, "codex"); err != nil {
		t.Fatal(err)
	}
	stillStopping(t, first)
	<-first
	if n := containing(w.opus.deliveries(), "authority") + containing(w.codex.deliveries(), "AUTHORITY"); n != 0 {
		t.Errorf("%d announcement(s) were handed to agents being stopped", n)
	}
	msgs, err := w.h.store.Messages.ListByTask(ctx, w.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Metadata[domain.MetaOrchestrator] == "authority" {
			t.Errorf("an announcement to %s was recorded, for the next run to hand over as well as its brief", m.ToAgent)
		}
	}
	if got := w.state(t).AuthorityAgent; got != "codex" {
		t.Errorf("authority = %s, want codex", got)
	}
}

// TestAResumeWhileAPausedRunStartsItsAgentsRuns: a run paused while its
// agents start is stopping before its loop has run, so it is not yet
// ending. It is on its way out all the same: it counts as running no more,
// and a resume's run waits for it.
func TestAResumeWhileAPausedRunStartsItsAgentsRuns(t *testing.T) {
	w := newWindDownRig(t, false, nil)
	w.gw.startDelay = 200 * time.Millisecond
	ctx := context.Background()
	first := runInBackground(w.h, w.task.ID)
	waitFor(t, func() bool { return len(w.h.eventsFor(domain.EvtRunStarted, w.task.ID)) == 1 })
	if err := w.h.orch.Pause(ctx, w.task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if w.h.orch.Running(w.task.ID) {
		t.Error("a run that was paused while its agents start must not count as running")
	}
	if err := w.h.orch.Resume(ctx, w.task.ID); err != nil {
		t.Fatal(err)
	}
	second := runInBackground(w.h, w.task.ID) // what Service.Resume does
	waiting(t, second)
	<-first
	waitFor(t, func() bool { return w.gw.started("opus") == 2 && len(w.opus.deliveries()) > 0 })
	endRun(t, w.h, w.task.ID, second)
}

// TestACancelWhileANewRunWaitsEndsItQuietly: the task is cancelled while a
// new run waits for the last one. Finding it ended is a normal end for the
// run that waited, as for one that waited for a slot: the app would
// otherwise report the run as failed.
func TestACancelWhileANewRunWaitsEndsItQuietly(t *testing.T) {
	w := newWindDownRig(t, false, nil)
	ctx := context.Background()
	first := w.start(t)
	if err := w.h.orch.Pause(ctx, w.task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.h.orch.Resume(ctx, w.task.ID); err != nil {
		t.Fatal(err)
	}
	second := runInBackground(w.h, w.task.ID)
	waiting(t, second)

	if err := w.h.orch.Cancel(ctx, w.task.ID, ""); err != nil {
		t.Fatal(err)
	}
	<-first
	waitRun(t, second)
	if cur := w.state(t); cur.State != domain.TaskCancelled {
		t.Errorf("state = %s, want CANCELLED", cur.State)
	}
	if n := w.gw.started("opus"); n != 1 {
		t.Errorf("opus was started %d times; the run that waited must start nothing", n)
	}
}

// gatedPrompt is a promptAgent whose deliveries wait at gate until it is
// closed, after closing held: the run loop handing one over is held up
// there.
type gatedPrompt struct {
	*promptAgent
	gate, held chan struct{}
	once       sync.Once
}

func (g *gatedPrompt) SendMessage(ctx context.Context, t *domain.Task, m domain.Message) error {
	g.once.Do(func() { close(g.held) })
	<-g.gate
	return g.promptAgent.SendMessage(ctx, t, m)
}

// TestAnAuthorityChangeWhileAPausedRunIsBusyIsNotAnnounced: a pause that
// lands while the run loop is busy with a message leaves the run stopping
// but not yet ending until the loop is done with it. A hand-over held up at
// codex stands in for that here (a real adapter returns from SendMessage at
// once). The run is not live from the pause on, so the change is not
// announced to agents about to be stopped.
func TestAnAuthorityChangeWhileAPausedRunIsBusyIsNotAnnounced(t *testing.T) {
	opus := newPromptAgent("opus")
	codex := &gatedPrompt{promptAgent: newPromptAgent("codex"), gate: make(chan struct{}), held: make(chan struct{})}
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarnessOn(t, gw, gw, nil, nil)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()

	first := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	opus.finish()
	opus.out <- ports.Outbound{AgentID: "opus", Message: domain.Message{ToAgent: "codex", Type: domain.MsgDelegate, Content: "CHECK-LOGOUT"}}
	select {
	case <-codex.held: // the loop is handing codex its turn
	case <-time.After(5 * time.Second):
		t.Fatal("codex was never handed its turn")
	}
	if err := h.orch.Pause(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := h.orch.SetAuthority(ctx, task.ID, "codex"); err != nil {
		t.Fatal(err)
	}
	close(codex.gate)
	<-first
	msgs, err := h.store.Messages.ListByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Metadata[domain.MetaOrchestrator] == "authority" {
			t.Errorf("the change was announced to %s, an agent of a run that is stopping", m.ToAgent)
		}
	}
}
