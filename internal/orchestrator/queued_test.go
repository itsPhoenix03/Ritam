package orchestrator_test

import (
	"context"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
)

// queueHarness has one slot, so a second task's run waits for the first.
// Task one is opus and codex, codex taking a while over its answer; task two
// is scout and bard, whose turns are counted to show they never ran.
func queueHarness(t *testing.T) (h *harness, scout, bard *fake.Agent, one, two *domain.Task) {
	t.Helper()
	gw := newGateway()
	gw.add(fake.New("opus", fakeAuthority()), domain.RoleAuthority)
	gw.add(fake.New("codex", fake.Steps(fake.Turn{Latency: 400 * time.Millisecond, Reply: codexAnswer.Reply})), domain.RoleImplementer)
	scout = fake.New("scout", fakeAuthority())
	bard = fake.New("bard", fake.Steps(codexAnswer))
	gw.add(scout, domain.RoleAuthority)
	gw.add(bard, domain.RoleImplementer)
	h = newHarnessSlots(t, defaultLimits(), 5*time.Second, gw, false,
		[]time.Duration{20 * time.Millisecond}, 1)
	one = createTask(t, h, "opus", "opus", "codex")
	two = createTask(t, h, "scout", "scout", "bard")
	return h, scout, bard, one, two
}

// startQueued runs task one, waits until it holds the slot, then starts task
// two and waits until its run reports that it is queued.
func startQueued(t *testing.T, h *harness, one, two *domain.Task) (doneOne, doneTwo chan error) {
	t.Helper()
	ctx := context.Background()
	doneOne, doneTwo = make(chan error, 1), make(chan error, 1)
	go func() { doneOne <- h.orch.RunTask(ctx, one.ID) }()
	waitFor(t, func() bool { return len(h.eventsFor(domain.EvtRunStarted, one.ID)) == 1 })
	go func() { doneTwo <- h.orch.RunTask(ctx, two.ID) }()
	waitFor(t, func() bool { return len(h.eventsFor(domain.EvtRunQueued, two.ID)) == 1 })
	if !h.orch.Queued(two.ID) || !h.orch.Running(two.ID) {
		t.Fatal("a run waiting for a slot must be seen, as queued")
	}
	return doneOne, doneTwo
}

func runResult(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the run never returned")
		return nil
	}
}

// TestARunQueuedBehindAnotherTaskCanBePausedAndNeverStarts: with one slot,
// a resumed task's run used to wait for it before it was registered. Pausing
// it found nothing to cancel, and once the first task ended the run started
// on the PAUSED task: the authority took a paid turn whose reply was refused
// as a state violation. Now the queued run is cancelled by the pause, and
// none of the second task's agents is ever started.
func TestARunQueuedBehindAnotherTaskCanBePausedAndNeverStarts(t *testing.T) {
	h, scout, bard, one, two := queueHarness(t)
	ctx := context.Background()
	doneOne, doneTwo := startQueued(t, h, one, two)

	if err := h.orch.Pause(ctx, two.ID, ""); err != nil {
		t.Fatal(err)
	}
	_ = runResult(t, doneTwo)
	if h.orch.Running(two.ID) {
		t.Error("the paused queued run must be gone")
	}
	_ = runResult(t, doneOne)

	if got, _ := h.orch.Tasks.Get(ctx, one.ID); got.State != domain.TaskCompleted {
		t.Errorf("the first task runs to the end: %s (%s)", got.State, got.PauseReason)
	}
	if got, _ := h.orch.Tasks.Get(ctx, two.ID); got.State != domain.TaskPaused {
		t.Errorf("the second task stays paused: %s", got.State)
	}
	if n := h.gw.started("scout") + h.gw.started("bard"); n != 0 || scout.Turns()+bard.Turns() != 0 {
		t.Errorf("no agent of the paused task may start: %d starts, %d turns", n, scout.Turns()+bard.Turns())
	}
	if len(h.eventsFor(domain.EvtRunStarted, two.ID)) != 0 || len(h.eventsFor(domain.EvtRunUnqueued, two.ID)) != 1 {
		t.Error("the queued run is recorded as ending without starting")
	}
}

// TestAQueuedRunWhoseTaskWasPausedMeanwhileDoesNotStart: the task is read
// again once the run has its slot. Paused while the run waited, by a path
// that did not cancel the run, it is left paused and no agent starts.
func TestAQueuedRunWhoseTaskWasPausedMeanwhileDoesNotStart(t *testing.T) {
	h, scout, bard, one, two := queueHarness(t)
	ctx := context.Background()
	doneOne, doneTwo := startQueued(t, h, one, two)

	if _, err := h.orch.Tasks.Pause(ctx, two.ID, domain.HumanAgentID, domain.PauseReasonHuman); err != nil {
		t.Fatal(err)
	}
	_ = runResult(t, doneOne)
	if err := runResult(t, doneTwo); err != nil {
		t.Errorf("finding its task paused is not an error: %v", err)
	}
	if got, _ := h.orch.Tasks.Get(ctx, two.ID); got.State != domain.TaskPaused {
		t.Errorf("the second task stays paused: %s", got.State)
	}
	if n := h.gw.started("scout") + h.gw.started("bard"); n != 0 || scout.Turns()+bard.Turns() != 0 {
		t.Errorf("no agent of the paused task may start: %d starts, %d turns", n, scout.Turns()+bard.Turns())
	}
}

// TestTwoRapidStartsMakeOneRun: a human action starts a run when it finds
// none, and two in quick succession could each start one; a second loop on
// the task would deliver everything twice.
func TestTwoRapidStartsMakeOneRun(t *testing.T) {
	gw := newGateway()
	opus := fake.New("opus", fakeAuthority())
	gw.add(opus, domain.RoleAuthority)
	gw.add(fake.New("codex", fake.Steps(codexAnswer)), domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), 5*time.Second, gw)
	task := createTask(t, h, "opus", "opus", "codex")

	ctx := context.Background()
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { done <- h.orch.RunTask(ctx, task.ID) }()
	}
	_, _ = runResult(t, done), runResult(t, done)

	if got, _ := h.orch.Tasks.Get(ctx, task.ID); got.State != domain.TaskCompleted {
		t.Errorf("the one run completes the task: %s (%s)", got.State, got.PauseReason)
	}
	if n := len(h.eventsFor(domain.EvtRunStarted, task.ID)); n != 1 {
		t.Errorf("%d runs started, want 1", n)
	}
	assignments := 0
	for _, m := range opus.Received() {
		if m.Type == domain.MsgTaskAssignment {
			assignments++
		}
	}
	if assignments != 1 || gw.started("opus") != 1 {
		t.Errorf("the authority is started and briefed once: %d starts, %d assignments", gw.started("opus"), assignments)
	}
}

// TestATaskQueuedWhenRitamQuitsIsPausedOnRecovery: a task whose run waited
// for a slot when ritam quit was still CREATED at the next start. Recovery
// skipped it as though it waited on the human, and nothing could start it:
// Resume refused a task that was not PAUSED.
func TestATaskQueuedWhenRitamQuitsIsPausedOnRecovery(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarnessSlots(t, defaultLimits(), time.Minute, gw, false, nil, 1) // one task at a time, the default
	a := createTask(t, h, "opus", "opus", "codex")
	b := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()

	doneA := runInBackground(h, a.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	quitCtx, quit := context.WithCancel(ctx)
	doneB := make(chan error, 1)
	go func() { doneB <- h.orch.RunTask(quitCtx, b.ID) }()
	waitFor(t, func() bool { return h.orch.Queued(b.ID) })
	quit() // ritam quits: every run is cancelled, the queued one with them
	<-doneB
	endRun(t, h, a.ID, doneA)

	if _, err := h.orch.RecoverInterrupted(ctx); err != nil { // the next start
		t.Fatal(err)
	}
	if cur, _ := h.orch.Tasks.Get(ctx, b.ID); cur.State != domain.TaskPaused {
		t.Fatalf("task B is %s after recovery; want PAUSED, so the human can resume it", cur.State)
	}
	if err := h.orch.Resume(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
}

// TestAResumedNeverStartedTaskGetsItsAssignment: a task paused as never
// started resumes to CREATED, and its run briefs the authority as it would a
// new task, once, with no note about a run that was lost.
func TestAResumedNeverStartedTaskGetsItsAssignment(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarness(t, defaultLimits(), time.Minute, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()

	recovered, err := h.orch.RecoverInterrupted(ctx) // the next start
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 1 || recovered[0] != task.ID {
		t.Fatalf("recovered %v, want [%s]", recovered, task.ID)
	}
	if cur, _ := h.orch.Tasks.Get(ctx, task.ID); cur.State != domain.TaskPaused || cur.PauseReason != domain.PauseReasonNeverStarted {
		t.Fatalf("after recovery the task is %s (%q), want PAUSED (%q)", cur.State, cur.PauseReason, domain.PauseReasonNeverStarted)
	}
	if err := h.orch.Resume(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	done := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	if got := opus.deliveries()[0]; got.Type != domain.MsgTaskAssignment {
		t.Errorf("the authority's first turn must be its brief, got a %s: %q", got.Type, got.Content)
	}
	msgs, err := h.store.Messages.ListByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Type != domain.MsgTaskAssignment {
		var got []string
		for _, m := range msgs {
			got = append(got, string(m.Type)+" to "+string(m.ToAgent))
		}
		t.Errorf("the run must send the brief once and nothing else, got %v", got)
	}
	endRun(t, h, task.ID, done)
}

// TestRecoveryLeavesTasksWithARunInThisProcessAlone: recovery is for runs
// lost with the last ritam. A task whose run is live in this one, or queued
// for a slot, has lost nothing, and pausing it would stop work the human
// started.
func TestRecoveryLeavesTasksWithARunInThisProcessAlone(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h := newHarnessSlots(t, defaultLimits(), time.Minute, gw, false, nil, 1)
	a := createTask(t, h, "opus", "opus", "codex")
	b := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()

	doneA := runInBackground(h, a.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	doneB := runInBackground(h, b.ID)
	waitFor(t, func() bool { return h.orch.Queued(b.ID) })

	recovered, err := h.orch.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 0 {
		t.Errorf("recovery paused %v, whose runs are in this process", recovered)
	}
	for _, id := range []domain.TaskID{a.ID, b.ID} {
		if cur, _ := h.orch.Tasks.Get(ctx, id); cur.State == domain.TaskPaused {
			t.Fatalf("%s was paused (%q) with its run in this process", id, cur.PauseReason)
		}
	}
	endRun(t, h, b.ID, doneB)
	endRun(t, h, a.ID, doneA)
}

// TestAResumeDuringWindDownRunsTheTaskOnceTheOldRunEnds: a run that was
// paused stays registered while it stops its agents. A resume in that window
// started a run that found the old one and stood down; when the old run left,
// nothing drove the task, and resume was refused because the task was no
// longer PAUSED. The new run now waits for the old one and takes over.
func TestAResumeDuringWindDownRunsTheTaskOnceTheOldRunEnds(t *testing.T) {
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	base := newGateway()
	base.add(opus, domain.RoleAuthority)
	base.add(codex, domain.RoleImplementer)
	gw := &startFailGateway{testGateway: base, stopDelay: 400 * time.Millisecond}
	h := newHarnessOn(t, gw, base, nil, nil)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()

	first := runInBackground(h, task.ID)
	waitFor(t, func() bool { return len(opus.deliveries()) == 1 })
	if err := h.orch.Pause(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	// The human resumes while the first run is still stopping its agents.
	if err := h.orch.Resume(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	second := runInBackground(h, task.ID) // what Service.Resume does
	<-first
	// The resumed task must be driven: opus is told to carry on.
	waitFor(t, func() bool { return len(opus.deliveries()) == 2 })
	endRun(t, h, task.ID, second)
}
