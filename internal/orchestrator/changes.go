package orchestrator

import (
	"context"
	"fmt"
	"strconv"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// metaChangeReverted marks the note telling an agent the human reverted
// its change.
const metaChangeReverted = "change-reverted"

// ChangeReverted records that the human reverted a change set, as an
// event, and tells the agent that made it, so that it does not put the
// change back of its own accord. A task that is not running gets the note
// at its next run; a cancelled one, which never runs again, only the event.
func (o *Orchestrator) ChangeReverted(ctx context.Context, cs *domain.ChangeSet, r ports.RevertReport) {
	what := fmt.Sprintf("%s (%s)", cs.ID, countFiles(r.Reverted()))
	them := "it"
	if len(r.Skipped) > 0 {
		what = fmt.Sprintf("%d of the %d files of %s", r.Reverted(), r.Reverted()+len(r.Skipped), cs.ID)
		them = "them"
	}
	o.Events.emit(ctx, domain.EvtChangeReverted, cs.TaskID, domain.HumanAgentID, "the human reverted "+what,
		map[string]string{
			"changeSet": string(cs.ID), "author": string(cs.AgentID), "state": string(cs.State),
			"restored": strconv.Itoa(len(r.Restored)), "removed": strconv.Itoa(len(r.Removed)),
			"skipped": strconv.Itoa(len(r.Skipped)),
		})
	// A change taken out of the workspace no longer holds a decision back.
	o.gatesMoved(ctx, cs.TaskID)
	if cs.External() || r.Reverted() == 0 {
		return
	}
	t, err := o.Tasks.Get(ctx, cs.TaskID)
	if err != nil {
		o.log.Warn("tell an agent its change was reverted", "taskId", string(cs.TaskID), "error", err)
		return
	}
	if t.State == domain.TaskCancelled || !t.HasParticipant(cs.AgentID) && t.AuthorityAgent != cs.AgentID {
		return
	}
	m := &domain.Message{
		FromAgent: domain.OrchestratorID,
		ToAgent:   cs.AgentID,
		Type:      domain.MsgInformation,
		Content:   fmt.Sprintf("The human reverted %s. Do not reapply %s unless asked.", what, them),
		Metadata:  map[string]string{domain.MetaOrchestrator: metaChangeReverted},
	}
	if err := o.deliverOrQueue(ctx, t, m); err != nil {
		o.log.Warn("tell an agent its change was reverted", "taskId", string(t.ID), "agentId", string(cs.AgentID),
			"error", err)
	}
}

func countFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return strconv.Itoa(n) + " files"
}
