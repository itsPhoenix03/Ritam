package orchestrator

import (
	"context"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// SetFollowUpSettleInterval shortens the follow-up settle check for tests.
func SetFollowUpSettleInterval(d time.Duration) { followUpSettleInterval = d }

// SetHumanAnswerGrace shortens the wait before reminding an agent of the
// human's unanswered question, for tests.
func SetHumanAnswerGrace(d time.Duration) { humanAnswerGrace = d }

// IsProgress exposes the stall classifier for tests.
func (o *Orchestrator) IsProgress(ctx context.Context, t *domain.Task, m *domain.Message) Progress {
	return o.isProgress(ctx, t, m)
}

// OpenInbox starts holding messages for a task without running it, so tests
// can drive delivery step by step.
func (o *Orchestrator) OpenInbox(id domain.TaskID) { o.openInbox(id) }

// Dispatch hands over every inbox whose agent is free and not held.
func (o *Orchestrator) Dispatch(ctx context.Context, id domain.TaskID) { o.dispatch(ctx, id) }

// SetMaxHold shortens how long a hold may last, for tests.
func SetMaxHold(d time.Duration) { maxHold = d }

// Assign sends the authority its opening brief, for tests.
func (o *Orchestrator) Assign(ctx context.Context, t *domain.Task) error { return o.assign(ctx, t) }

// RetryPendingForTest reports whether a retry of agent's turn is still to be
// sent. The retry's goroutine clears it only after handing the turn over.
func (o *Orchestrator) RetryPendingForTest(id domain.TaskID, agent domain.AgentID) bool {
	return o.isRetrying(id, agent)
}

// HandleOutboundForTest takes one adapter output as the run loop would.
func (o *Orchestrator) HandleOutboundForTest(ctx context.Context, id domain.TaskID, out ports.Outbound) (bool, error) {
	return o.handleOutbound(ctx, id, out)
}

// TurnsHeldForTest is what the turns of task id hold in reserve.
func (o *Orchestrator) TurnsHeldForTest(id domain.TaskID) float64 {
	o.turns.mu.Lock()
	defer o.turns.mu.Unlock()
	sum := 0.0
	for _, s := range o.turns.slots[id] {
		sum += s.usd
	}
	return sum
}

// AttachRecapForTest exposes the session recap for tests.
func AttachRecapForTest(o *Orchestrator, ctx context.Context, t *domain.Task, m *domain.Message) {
	o.attachRecap(ctx, t, m)
}

// SetCommunicationForTest sets how messages are shown to agents, as
// Deps.Communication does, before a run starts.
func SetCommunicationForTest(o *Orchestrator, c Communication) { o.comm = c }

// ApplyCheckForTest applies what the checks of change set cs of task id came
// back with, as the run loop does: findings, or the error that stopped them,
// for the change set as it was at hash.
func (o *Orchestrator) ApplyCheckForTest(ctx context.Context, id domain.TaskID, cs domain.ChangeSetID, hash string,
	found []domain.ChangeFinding, err error) (bool, error) {
	rc := &runChecks{ctx: ctx, out: make(chan checkOutcome), pending: map[domain.ChangeSetID]bool{}}
	return o.applyCheck(ctx, id, rc, checkOutcome{id: cs, hash: hash, findings: found, err: err})
}

// SetDispatchInterval sets how often a running task's inboxes are handed
// over, for tests; it returns the interval it replaced.
func SetDispatchInterval(d time.Duration) time.Duration {
	old := dispatchInterval
	dispatchInterval = d
	return old
}

// FlushPassiveIfQuiet applies the quiescence rule to task id, as the run
// loop does on its dispatch tick (idle false) or before an idle pause
// (idle true), and reports whether it started a turn.
func (o *Orchestrator) FlushPassiveIfQuiet(ctx context.Context, id domain.TaskID, idle bool) bool {
	return o.flushPassiveIfQuiet(ctx, id, idle)
}

// FlushTurnForTest hands agent's inbox over as flush does, or as the
// quiescence rule does when quiet is set, and reports whether it started a
// turn.
func (o *Orchestrator) FlushTurnForTest(ctx context.Context, id domain.TaskID, agent domain.AgentID, quiet bool) bool {
	t, err := o.Tasks.Get(ctx, id)
	if err != nil {
		return false
	}
	ledger, err := o.ledger(ctx, id)
	if err != nil {
		return false
	}
	return o.flushTurn(ctx, t, ledger, o.inbox(id), agent, quiet)
}

// SetBatchClockForTest sets the clock the batch boundary and the settle
// window are measured by, and returns a function that puts the real one
// back.
func SetBatchClockForTest(now func() time.Time) func() {
	old := batchNow
	batchNow = now
	return func() { batchNow = old }
}

// BusyForTest reports whether anyone on task id is at work, as the idle
// timer, a follow-up's end and the chase see it.
func (o *Orchestrator) BusyForTest(ctx context.Context, id domain.TaskID) bool {
	t, err := o.Tasks.Get(ctx, id)
	return err == nil && o.busy(id, t)
}

// KillTurnsForTest ends task id's open turns as a stopping run does.
func (o *Orchestrator) KillTurnsForTest(ctx context.Context, id domain.TaskID) { o.killTurns(ctx, id) }

// ReviewersToAskForTest are the agents that may be asked to review change
// set id, in the order they are asked; nil when it cannot be read.
func (o *Orchestrator) ReviewersToAskForTest(ctx context.Context, id domain.ChangeSetID) []domain.AgentID {
	cs, err := o.storage.ChangeSets.Get(ctx, id)
	if err != nil {
		return nil
	}
	t, err := o.Tasks.Get(ctx, cs.TaskID)
	if err != nil {
		return nil
	}
	return o.reviewersToAsk(t, cs)
}

// NoteFailureForTest counts one more failed turn of kind for agent on task
// id, as a failed turn does.
func (o *Orchestrator) NoteFailureForTest(id domain.TaskID, agent domain.AgentID, kind domain.FailureKind) {
	o.noteFailure(id, agent, kind)
}
