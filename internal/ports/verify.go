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

// VerificationRunRepository keeps every run of a verification command
// (domain.VerificationRun): the runs are what a verification gate is
// worked out from, so a run is stored when it starts and again when it
// ends.
type VerificationRunRepository interface {
	// Create stores a new run. An id already stored is ErrAlreadyExists.
	Create(ctx context.Context, r *domain.VerificationRun) error
	// Update rewrites a stored run: its status, counts and end.
	Update(ctx context.Context, r *domain.VerificationRun) error
	Get(ctx context.Context, id domain.VerificationRunID) (*domain.VerificationRun, error)
	// ListByTask returns a task's runs in the order they were stored.
	ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.VerificationRun, error)
	// NextSequence returns the next number for a "VR-00N" id.
	NextSequence(ctx context.Context) (int, error)
}

// The points at which a verification command may run, as the settings
// name them in a command's when.
const (
	// VerifyAfterChange runs on each change set an agent or the human
	// makes, once its checks have passed.
	VerifyAfterChange = "after-change"
	// VerifyBeforeLand runs before a change set lands; it needs lanes.
	VerifyBeforeLand = "before-land"
	// VerifyBeforeDecision runs on the workspace as it stands before the
	// task's decision is accepted.
	VerifyBeforeDecision = "before-decision"
)

// VerifyCommand is what the orchestrator knows of a verification command
// that may run: when, on which paths, and whether its gate binds. What it
// runs stays with the Verifier.
type VerifyCommand struct {
	Name string
	// When are the points it runs at (VerifyAfterChange and the others).
	When []string
	// Required says a run that does not pass fails the gate; a command
	// that is not required runs and is reported, and binds nothing.
	Required bool
	// Watches reports whether a change to the path (slash-separated,
	// relative to the workspace) is one the command verifies; nil means
	// every path.
	Watches func(path string) bool
}

// RunsAt reports whether the command runs at the point.
func (c VerifyCommand) RunsAt(point string) bool {
	for _, w := range c.When {
		if w == point {
			return true
		}
	}
	return false
}

// VerifyPlan says which verification commands are in force: the global
// ones and the project's approved ones. A project command held for
// approval, or changed since it was approved, is in force too: its runs
// end as errors that say why, so its gate fails rather than quietly
// passing.
type VerifyPlan interface {
	VerifyCommands() []VerifyCommand
}
