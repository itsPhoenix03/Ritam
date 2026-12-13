package ports

import (
	"context"

	"ritam/internal/domain"
)

// Verifier runs the verification commands the settings configure: one
// command against one target, in the sandbox, with its output condensed.
type Verifier interface {
	// Run runs the command req names and returns how it went. A command
	// that cannot be run as configured (held for approval, no sandbox,
	// a setting not built yet) is not run: the run comes back with status
	// error and the reason, never as passed. The error is only for a
	// request no run can be recorded for: no task, an id not in the VR-n
	// form, or an id already running.
	Run(ctx context.Context, req VerifyRequest) (*domain.VerificationRun, error)
	// Cancel ends the run id if it is running; it ends as cancelled.
	Cancel(id domain.VerificationRunID)
}

// VerifyRequest is one verification run to make.
type VerifyRequest struct {
	// ID is the run's id, from the store that keeps the runs: it names the
	// log, and Cancel takes it.
	ID   domain.VerificationRunID
	Task domain.TaskID
	// Name is the verification command's name. The command itself is
	// taken from the commands that may run, never from the caller.
	Name string
	// ChangeSet is the change set verified, "" for the workspace as it
	// stands; Hash is the change set's or the workspace manifest's hash,
	// recorded with the run for the gate to compare.
	ChangeSet domain.ChangeSetID
	Hash      string
}
