package storage

import (
	"context"
	"fmt"
	"maps"
	"sync"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// MemVerificationRunRepository is an in-memory, goroutine-safe
// ports.VerificationRunRepository.
type MemVerificationRunRepository struct {
	mu     sync.RWMutex
	byID   map[domain.VerificationRunID]*domain.VerificationRun
	byTask map[domain.TaskID][]domain.VerificationRunID
	seq    int
}

// NewMemVerificationRunRepository constructs an empty repository.
func NewMemVerificationRunRepository() *MemVerificationRunRepository {
	return &MemVerificationRunRepository{byID: map[domain.VerificationRunID]*domain.VerificationRun{},
		byTask: map[domain.TaskID][]domain.VerificationRunID{}}
}

// Create stores a new run.
func (r *MemVerificationRunRepository) Create(_ context.Context, run *domain.VerificationRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[run.ID]; ok {
		return fmt.Errorf("%w: verification run %s", ports.ErrAlreadyExists, run.ID)
	}
	r.byID[run.ID] = run.Clone()
	ids := r.byTask[run.TaskID]
	r.byTask[run.TaskID] = append(ids[:len(ids):len(ids)], run.ID)
	return nil
}

// Update rewrites a stored run.
func (r *MemVerificationRunRepository) Update(_ context.Context, run *domain.VerificationRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.byID[run.ID]
	if !ok {
		return fmt.Errorf("%w: verification run %s", ports.ErrNotFound, run.ID)
	}
	if run.TaskID != stored.TaskID {
		// The list per task follows the record, as the SQLite index does.
		old := r.byTask[stored.TaskID]
		kept := make([]domain.VerificationRunID, 0, len(old))
		for _, id := range old {
			if id != run.ID {
				kept = append(kept, id)
			}
		}
		r.byTask[stored.TaskID] = kept
		ids := r.byTask[run.TaskID]
		r.byTask[run.TaskID] = append(ids[:len(ids):len(ids)], run.ID)
	}
	r.byID[run.ID] = run.Clone()
	return nil
}

// Get returns a deep copy of the run with the given id.
func (r *MemVerificationRunRepository) Get(_ context.Context, id domain.VerificationRunID) (*domain.VerificationRun, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	run, ok := r.byID[id]
	if !ok {
		return nil, fmt.Errorf("%w: verification run %s", ports.ErrNotFound, id)
	}
	return run.Clone(), nil
}

// ListByTask returns a task's runs in the order they were stored.
func (r *MemVerificationRunRepository) ListByTask(_ context.Context, task domain.TaskID) ([]*domain.VerificationRun, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := r.byTask[task]
	out := make([]*domain.VerificationRun, 0, len(ids))
	for _, id := range ids {
		out = append(out, r.byID[id].Clone())
	}
	return out, nil
}

// NextSequence returns 1, 2, 3, ... on successive calls.
func (r *MemVerificationRunRepository) NextSequence(_ context.Context) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	return r.seq, nil
}

func (r *MemVerificationRunRepository) snapshot() func() {
	r.mu.RLock()
	byID, byTask, seq := maps.Clone(r.byID), maps.Clone(r.byTask), r.seq
	r.mu.RUnlock()
	return func() {
		r.mu.Lock()
		r.byID, r.byTask, r.seq = byID, byTask, seq
		r.mu.Unlock()
	}
}

type gatedVerificationRuns struct {
	d memDoor
	r *MemVerificationRunRepository
}

func (g *gatedVerificationRuns) Create(ctx context.Context, run *domain.VerificationRun) error {
	return through0(g.d, func() error { return g.r.Create(ctx, run) })
}
func (g *gatedVerificationRuns) Update(ctx context.Context, run *domain.VerificationRun) error {
	return through0(g.d, func() error { return g.r.Update(ctx, run) })
}
func (g *gatedVerificationRuns) Get(ctx context.Context, id domain.VerificationRunID) (*domain.VerificationRun, error) {
	return through(g.d, func() (*domain.VerificationRun, error) { return g.r.Get(ctx, id) })
}
func (g *gatedVerificationRuns) ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.VerificationRun, error) {
	return through(g.d, func() ([]*domain.VerificationRun, error) { return g.r.ListByTask(ctx, task) })
}
func (g *gatedVerificationRuns) NextSequence(ctx context.Context) (int, error) {
	return through(g.d, func() (int, error) { return g.r.NextSequence(ctx) })
}

var _ ports.VerificationRunRepository = (*gatedVerificationRuns)(nil)
