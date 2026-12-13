package orchestrator

import (
	"context"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// commandsAt are the verification commands in force that run at point, on
// change set cs: those whose paths match a file it touches, or that have
// none. With cs nil, every one that runs at point.
func (o *Orchestrator) commandsAt(point string, cs *domain.ChangeSet) []ports.VerifyCommand {
	if o.verifier == nil || o.verifyPlan == nil {
		return nil
	}
	var out []ports.VerifyCommand
	for _, c := range o.verifyPlan.VerifyCommands() {
		if c.RunsAt(point) && (cs == nil || watchesChange(c, cs)) {
			out = append(out, c)
		}
	}
	return out
}

// watchesChange reports whether command c verifies a change to a file cs
// touches: a renamed file by its old name too.
func watchesChange(c ports.VerifyCommand, cs *domain.ChangeSet) bool {
	if c.Watches == nil {
		return true
	}
	for _, f := range cs.Files {
		if c.Watches(f.Path) || (f.OldPath != "" && c.Watches(f.OldPath)) {
			return true
		}
	}
	return false
}

// VerificationGate is the verification gate of change set id as it stands
// now: passed only when the latest run on its current hash of every
// required after-change command whose paths match it passed, failed when
// one of those failed, ended in an error or timed out, and pending
// otherwise. A change set ritam's own verification wrote is verified by no
// command, and one no required command applies to waits for none, so
// both pass it; the other gates still apply to them.
func (o *Orchestrator) VerificationGate(ctx context.Context, id domain.ChangeSetID) (domain.GateResult, error) {
	cs, err := o.storage.ChangeSets.Get(ctx, id)
	if err != nil {
		return domain.GateResult{}, err
	}
	var required []string
	if cs.AgentID != domain.OrchestratorID {
		for _, c := range o.commandsAt(ports.VerifyAfterChange, cs) {
			if c.Required {
				required = append(required, c.Name)
			}
		}
	}
	var runs []*domain.VerificationRun
	if len(required) > 0 && o.storage.VerificationRuns != nil {
		if runs, err = o.storage.VerificationRuns.ListByTask(ctx, cs.TaskID); err != nil {
			return domain.GateResult{}, err
		}
	}
	return domain.VerificationGate(cs.ID, cs.Hash, required, runs), nil
}
