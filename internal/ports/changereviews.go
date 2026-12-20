package ports

import (
	"context"

	"ritam/internal/domain"
)

// ChangeReviewRepository persists the verdicts on change sets
// (domain.ChangeReview). A review is never changed once stored, except to
// mark it stale.
type ChangeReviewRepository interface {
	// Create stores a review. A second review of the same message
	// (MessageID) is ErrAlreadyExists.
	Create(ctx context.Context, r *domain.ChangeReview) error
	// ListByTask returns a task's reviews in the order they were stored.
	ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.ChangeReview, error)
	// ListByChangeSet returns a change set's reviews in the order they were
	// stored.
	ListByChangeSet(ctx context.Context, cs domain.ChangeSetID) ([]*domain.ChangeReview, error)
	// MarkStale marks every review of the change set that is not stale yet
	// as stale, and returns those it marked, in the order they were stored.
	MarkStale(ctx context.Context, cs domain.ChangeSetID) ([]*domain.ChangeReview, error)
}
