package core

import (
	"context"

	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// ChangeScope is the change monitor's view of one delivery to agent id: the
// turn the orchestrator named on it (ports.TurnIDMetadataKey), and whether
// the agent may change the workspace. Only writes decides that: a CLI that
// may not write is given read-only tools and no commands whatever the
// access level, and the build commands of the lower levels run only for
// agents that write.
func ChangeScope(t *domain.Task, id domain.AgentID, kind domain.AgentKind, m domain.Message, writes bool) ports.TurnScope {
	s := ports.TurnScope{Agent: id, Kind: kind, TurnID: domain.TurnID(m.Metadata[ports.TurnIDMetadataKey]),
		Writes: writes}
	if t != nil {
		s.Task = t.ID
	}
	return s
}

// BeginChanges opens the change monitor's turn for a delivery, before the
// CLI runs. With no monitor, nothing is recorded. When the turn cannot be
// opened it returns the failure the turn ends with instead of running:
// Cancelled when ctx ended while it waited for another agent's writing turn
// to end; otherwise a Crash, because a turn whose changes cannot be recorded
// must not run at all.
func BeginChanges(ctx context.Context, mon ports.ChangeMonitor, scope ports.TurnScope) (ports.ChangeTurn, *domain.AgentFailure) {
	if mon == nil {
		return nil, nil
	}
	ct, err := mon.BeginTurn(ctx, scope)
	switch {
	case err == nil && ct != nil:
		return ct, nil
	case err == nil:
		return nil, domain.NewFailure(domain.FailureCrash, "change capture could not start: no turn was opened", nil)
	case ctx.Err() != nil:
		return nil, domain.NewFailure(domain.FailureCancelled, "stopped while waiting for another agent's turn to end", err)
	}
	return nil, domain.NewFailure(domain.FailureCrash, "change capture could not start: "+err.Error(), err)
}

// EndChanges ends ct once the CLI and everything it started have exited,
// whatever the outcome, and returns the id of the change set it stored, ""
// for none. It is not cut short by ctx: a turn stopped half-way changed what
// it changed, and the writer lock must be released. A failure is logged; the
// changes it leaves unrecorded are found at the next writing turn's start.
func EndChanges(ctx context.Context, ct ports.ChangeTurn, log *logging.Logger, id domain.AgentID) domain.ChangeSetID {
	if ct == nil {
		return ""
	}
	cs, err := ct.End(context.WithoutCancel(ctx))
	if err != nil {
		log.ForAgent(id).Error("the turn's changes could not be recorded", "error", logging.Redact(err.Error()))
	}
	if cs == nil {
		return ""
	}
	return cs.ID
}
