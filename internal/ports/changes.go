package ports

import (
	"context"

	"ritam/internal/domain"
)

// ChangeMonitor records what each turn of an agent that may write changes
// in the workspace. An adapter opens a ChangeTurn before its CLI runs and
// ends it once the CLI and everything it started have exited, whatever the
// outcome.
type ChangeMonitor interface {
	// BeginTurn snapshots what a write-enabled turn may change. For a
	// read-only turn (scope.Writes false), or with capture turned off, it
	// returns a ChangeTurn that records nothing. With changes.serializeWriters
	// it first waits until no other write-enabled turn runs in the same
	// workspace, or ctx ends. Changes found in the workspace since the last
	// turn are stored as an external change set, never the agent's.
	//
	// An error means the turn cannot be recorded, and the adapter must not
	// run it.
	BeginTurn(ctx context.Context, scope TurnScope) (ChangeTurn, error)
}

// ChangeTurn is one turn as the change monitor sees it.
type ChangeTurn interface {
	// End snapshots again, stores a change set when anything changed, and
	// releases the writer lock. It returns nil when nothing changed. Only
	// the first call does anything; later calls return its result.
	End(ctx context.Context) (*domain.ChangeSet, error)
}

// ChangeSetRepository persists change sets (domain.ChangeSet).
type ChangeSetRepository interface {
	// Create stores a new change set at Version 1 and sets cs.Version to it.
	// An id already stored is ErrAlreadyExists.
	Create(ctx context.Context, cs *domain.ChangeSet) error
	Get(ctx context.Context, id domain.ChangeSetID) (*domain.ChangeSet, error)
	// Update writes cs only if the stored change set is still at
	// cs.Version, and then sets cs.Version to the new one; one that moved on
	// is ErrConflict (see TaskRepository.Update).
	Update(ctx context.Context, cs *domain.ChangeSet) error
	// ListByTask returns a task's change sets in the order they were made.
	ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.ChangeSet, error)
	// NextSequence returns the next number for a "CS-00N" id.
	NextSequence(ctx context.Context) (int, error)
}
