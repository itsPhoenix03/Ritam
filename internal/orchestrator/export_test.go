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
