package storage

import (
	"context"
	"fmt"
	"maps"
	"sync"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// MemChangeReviewRepository is an in-memory, goroutine-safe
// ports.ChangeReviewRepository.
type MemChangeReviewRepository struct {
	mu sync.RWMutex
	// all holds every review in the order stored. A write replaces the
	// slice and the record it changes, never one in place, so a snapshot
	// of the slice header keeps what it saw.
	all   []*domain.ChangeReview
	byMsg map[domain.MessageID]bool
}

// NewMemChangeReviewRepository constructs an empty repository.
func NewMemChangeReviewRepository() *MemChangeReviewRepository {
	return &MemChangeReviewRepository{byMsg: map[domain.MessageID]bool{}}
}

func cloneReview(r *domain.ChangeReview) *domain.ChangeReview {
	cp := *r
	return &cp
}

// Create stores a review.
func (r *MemChangeReviewRepository) Create(_ context.Context, cr *domain.ChangeReview) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byMsg[cr.MessageID] {
		return fmt.Errorf("%w: change review %s", ports.ErrAlreadyExists, cr.MessageID)
	}
	byMsg := maps.Clone(r.byMsg)
	byMsg[cr.MessageID] = true
	r.all, r.byMsg = append(r.all[:len(r.all):len(r.all)], cloneReview(cr)), byMsg
	return nil
}

func (r *MemChangeReviewRepository) list(keep func(*domain.ChangeReview) bool) []*domain.ChangeReview {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := []*domain.ChangeReview{}
	for _, cr := range r.all {
		if keep(cr) {
			out = append(out, cloneReview(cr))
		}
	}
	return out
}

// ListByTask returns a task's reviews in the order they were stored.
func (r *MemChangeReviewRepository) ListByTask(_ context.Context, task domain.TaskID) ([]*domain.ChangeReview, error) {
	return r.list(func(cr *domain.ChangeReview) bool { return cr.TaskID == task }), nil
}

// ListByChangeSet returns a change set's reviews in the order they were
// stored.
func (r *MemChangeReviewRepository) ListByChangeSet(_ context.Context, cs domain.ChangeSetID) ([]*domain.ChangeReview, error) {
	return r.list(func(cr *domain.ChangeReview) bool { return cr.ChangeSet == cs }), nil
}

// MarkStale marks the change set's reviews not stale yet as stale.
func (r *MemChangeReviewRepository) MarkStale(_ context.Context, cs domain.ChangeSetID) ([]*domain.ChangeReview, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []*domain.ChangeReview{}
	var next []*domain.ChangeReview
	for i, cr := range r.all {
		if cr.ChangeSet != cs || cr.Stale {
			continue
		}
		if next == nil {
			next = append([]*domain.ChangeReview(nil), r.all...)
		}
		marked := cloneReview(cr)
		marked.Stale = true
		next[i] = marked
		out = append(out, cloneReview(marked))
	}
	if next != nil {
		r.all = next
	}
	return out, nil
}

func (r *MemChangeReviewRepository) snapshot() func() {
	r.mu.RLock()
	all, byMsg := r.all, r.byMsg
	r.mu.RUnlock()
	return func() {
		r.mu.Lock()
		r.all, r.byMsg = all, byMsg
		r.mu.Unlock()
	}
}

type gatedChangeReviews struct {
	d memDoor
	r *MemChangeReviewRepository
}

func (g *gatedChangeReviews) Create(ctx context.Context, cr *domain.ChangeReview) error {
	return through0(g.d, func() error { return g.r.Create(ctx, cr) })
}
func (g *gatedChangeReviews) ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.ChangeReview, error) {
	return through(g.d, func() ([]*domain.ChangeReview, error) { return g.r.ListByTask(ctx, task) })
}
func (g *gatedChangeReviews) ListByChangeSet(ctx context.Context, cs domain.ChangeSetID) ([]*domain.ChangeReview, error) {
	return through(g.d, func() ([]*domain.ChangeReview, error) { return g.r.ListByChangeSet(ctx, cs) })
}
func (g *gatedChangeReviews) MarkStale(ctx context.Context, cs domain.ChangeSetID) ([]*domain.ChangeReview, error) {
	return through(g.d, func() ([]*domain.ChangeReview, error) { return g.r.MarkStale(ctx, cs) })
}

var _ ports.ChangeReviewRepository = (*gatedChangeReviews)(nil)
