package storage

import (
	"context"
	"fmt"
	"maps"
	"sync"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// laneKey is a lane's identity: one per task and agent.
type laneKey struct {
	task  domain.TaskID
	agent domain.AgentID
}

// MemLaneRepository is an in-memory, goroutine-safe ports.LaneRepository.
type MemLaneRepository struct {
	mu    sync.RWMutex
	byKey map[laneKey]*domain.Lane
	// order records creation order, as the SQLite table's seq does.
	order []laneKey
}

// NewMemLaneRepository constructs an empty lane repository.
func NewMemLaneRepository() *MemLaneRepository {
	return &MemLaneRepository{byKey: map[laneKey]*domain.Lane{}}
}

// Create stores a new lane at version 1.
func (r *MemLaneRepository) Create(_ context.Context, l *domain.Lane) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := laneKey{l.TaskID, l.AgentID}
	if _, ok := r.byKey[k]; ok {
		return fmt.Errorf("%w: lane %s/%s", ports.ErrAlreadyExists, l.TaskID, l.AgentID)
	}
	cp := l.Clone()
	cp.Version = 1
	r.byKey[k] = cp
	r.order = append(r.order[:len(r.order):len(r.order)], k)
	l.Version = 1
	return nil
}

// Update overwrites a stored lane if it is still at the version l was read
// at (see ports.LaneRepository).
func (r *MemLaneRepository) Update(_ context.Context, l *domain.Lane) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := laneKey{l.TaskID, l.AgentID}
	stored, ok := r.byKey[k]
	if !ok {
		return fmt.Errorf("%w: lane %s/%s", ports.ErrNotFound, l.TaskID, l.AgentID)
	}
	if stored.Version != l.Version {
		return fmt.Errorf("%w: lane %s/%s is at version %d, the copy written was read at %d",
			ports.ErrConflict, l.TaskID, l.AgentID, stored.Version, l.Version)
	}
	cp := l.Clone()
	cp.Version = l.Version + 1
	r.byKey[k] = cp
	l.Version = cp.Version
	return nil
}

// Get returns a copy of the lane of agent on task.
func (r *MemLaneRepository) Get(_ context.Context, task domain.TaskID, agent domain.AgentID) (*domain.Lane, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	l, ok := r.byKey[laneKey{task, agent}]
	if !ok {
		return nil, fmt.Errorf("%w: lane %s/%s", ports.ErrNotFound, task, agent)
	}
	return l.Clone(), nil
}

// ListByTask returns a task's lanes in the order they were made.
func (r *MemLaneRepository) ListByTask(_ context.Context, task domain.TaskID) ([]*domain.Lane, error) {
	return r.list(func(k laneKey) bool { return k.task == task }), nil
}

// List returns every lane in the order they were made.
func (r *MemLaneRepository) List(context.Context) ([]*domain.Lane, error) {
	return r.list(func(laneKey) bool { return true }), nil
}

func (r *MemLaneRepository) list(keep func(laneKey) bool) []*domain.Lane {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := []*domain.Lane{}
	for _, k := range r.order {
		if keep(k) {
			out = append(out, r.byKey[k].Clone())
		}
	}
	return out
}

func (r *MemLaneRepository) snapshot() func() {
	r.mu.RLock()
	byKey, order := maps.Clone(r.byKey), r.order
	r.mu.RUnlock()
	return func() {
		r.mu.Lock()
		r.byKey, r.order = byKey, order
		r.mu.Unlock()
	}
}

type gatedLanes struct {
	d memDoor
	r *MemLaneRepository
}

func (g *gatedLanes) Create(ctx context.Context, l *domain.Lane) error {
	return through0(g.d, func() error { return g.r.Create(ctx, l) })
}
func (g *gatedLanes) Get(ctx context.Context, task domain.TaskID, agent domain.AgentID) (*domain.Lane, error) {
	return through(g.d, func() (*domain.Lane, error) { return g.r.Get(ctx, task, agent) })
}
func (g *gatedLanes) Update(ctx context.Context, l *domain.Lane) error {
	return through0(g.d, func() error { return g.r.Update(ctx, l) })
}
func (g *gatedLanes) ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.Lane, error) {
	return through(g.d, func() ([]*domain.Lane, error) { return g.r.ListByTask(ctx, task) })
}
func (g *gatedLanes) List(ctx context.Context) ([]*domain.Lane, error) {
	return through(g.d, func() ([]*domain.Lane, error) { return g.r.List(ctx) })
}

var _ ports.LaneRepository = (*gatedLanes)(nil)
