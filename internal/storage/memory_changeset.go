package storage

import (
	"context"
	"fmt"
	"maps"
	"sync"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// MemChangeSetRepository is an in-memory, goroutine-safe
// ports.ChangeSetRepository.
type MemChangeSetRepository struct {
	mu     sync.RWMutex
	byID   map[domain.ChangeSetID]*domain.ChangeSet
	byTask map[domain.TaskID][]domain.ChangeSetID
	seq    int
}

// NewMemChangeSetRepository constructs an empty change-set repository.
func NewMemChangeSetRepository() *MemChangeSetRepository {
	return &MemChangeSetRepository{byID: map[domain.ChangeSetID]*domain.ChangeSet{},
		byTask: map[domain.TaskID][]domain.ChangeSetID{}}
}

// Create stores a new change set at version 1.
func (r *MemChangeSetRepository) Create(_ context.Context, cs *domain.ChangeSet) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[cs.ID]; ok {
		return fmt.Errorf("%w: change set %s", ports.ErrAlreadyExists, cs.ID)
	}
	cp := cs.Clone()
	cp.Version = 1
	r.byID[cs.ID] = cp
	ids := r.byTask[cs.TaskID]
	r.byTask[cs.TaskID] = append(ids[:len(ids):len(ids)], cs.ID)
	cs.Version = 1
	return nil
}

// Update overwrites a stored change set if it is still at the version cs
// was read at (see ports.ChangeSetRepository).
func (r *MemChangeSetRepository) Update(_ context.Context, cs *domain.ChangeSet) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.byID[cs.ID]
	if !ok {
		return fmt.Errorf("%w: change set %s", ports.ErrNotFound, cs.ID)
	}
	if stored.Version != cs.Version {
		return fmt.Errorf("%w: change set %s is at version %d, the copy written was read at %d",
			ports.ErrConflict, cs.ID, stored.Version, cs.Version)
	}
	cp := cs.Clone()
	cp.Version = cs.Version + 1
	if cp.TaskID != stored.TaskID {
		// The list per task follows the record, as the SQLite index does.
		old := r.byTask[stored.TaskID]
		kept := make([]domain.ChangeSetID, 0, len(old))
		for _, id := range old {
			if id != cs.ID {
				kept = append(kept, id)
			}
		}
		r.byTask[stored.TaskID] = kept
		ids := r.byTask[cp.TaskID]
		r.byTask[cp.TaskID] = append(ids[:len(ids):len(ids)], cs.ID)
	}
	r.byID[cs.ID] = cp
	cs.Version = cp.Version
	return nil
}

// Get returns a deep copy of the change set with the given id.
func (r *MemChangeSetRepository) Get(_ context.Context, id domain.ChangeSetID) (*domain.ChangeSet, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cs, ok := r.byID[id]
	if !ok {
		return nil, fmt.Errorf("%w: change set %s", ports.ErrNotFound, id)
	}
	return cs.Clone(), nil
}

// ListByTask returns a task's change sets in the order they were made.
func (r *MemChangeSetRepository) ListByTask(_ context.Context, task domain.TaskID) ([]*domain.ChangeSet, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := r.byTask[task]
	out := make([]*domain.ChangeSet, 0, len(ids))
	for _, id := range ids {
		out = append(out, r.byID[id].Clone())
	}
	return out, nil
}

// NextSequence returns 1, 2, 3, ... on successive calls.
func (r *MemChangeSetRepository) NextSequence(_ context.Context) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	return r.seq, nil
}

func (r *MemChangeSetRepository) snapshot() func() {
	r.mu.RLock()
	byID, byTask, seq := maps.Clone(r.byID), maps.Clone(r.byTask), r.seq
	r.mu.RUnlock()
	return func() {
		r.mu.Lock()
		r.byID, r.byTask, r.seq = byID, byTask, seq
		r.mu.Unlock()
	}
}

type gatedChangeSets struct {
	d memDoor
	r *MemChangeSetRepository
}

func (g *gatedChangeSets) Create(ctx context.Context, cs *domain.ChangeSet) error {
	return through0(g.d, func() error { return g.r.Create(ctx, cs) })
}
func (g *gatedChangeSets) Get(ctx context.Context, id domain.ChangeSetID) (*domain.ChangeSet, error) {
	return through(g.d, func() (*domain.ChangeSet, error) { return g.r.Get(ctx, id) })
}
func (g *gatedChangeSets) Update(ctx context.Context, cs *domain.ChangeSet) error {
	return through0(g.d, func() error { return g.r.Update(ctx, cs) })
}
func (g *gatedChangeSets) ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.ChangeSet, error) {
	return through(g.d, func() ([]*domain.ChangeSet, error) { return g.r.ListByTask(ctx, task) })
}
func (g *gatedChangeSets) NextSequence(ctx context.Context) (int, error) {
	return through(g.d, func() (int, error) { return g.r.NextSequence(ctx) })
}

var _ ports.ChangeSetRepository = (*gatedChangeSets)(nil)
