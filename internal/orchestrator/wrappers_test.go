package orchestrator_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ritam/internal/decisions"
	"ritam/internal/domain"
	"ritam/internal/knowledge"
	"ritam/internal/logging"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// The wrappers here reach paths the plain harness cannot: an agent that
// fails to start or is slow to stop, a task read that is stale, a count of
// history reads. Each orchestrator item's regression test that needs one
// uses them.

// startFailGateway is a testGateway whose agents can be made to fail to
// start (a CLI that is not installed), or to take a while to start or to
// stop.
type startFailGateway struct {
	*testGateway
	startDelay time.Duration
	stopDelay  time.Duration
	failStart  atomic.Bool
}

func (g *startFailGateway) StartFor(ctx context.Context, task domain.TaskID, id domain.AgentID) error {
	if g.failStart.Load() && id == "codex" {
		return errors.New("codex: executable file not found in %PATH%")
	}
	if g.startDelay > 0 {
		time.Sleep(g.startDelay)
	}
	return g.testGateway.StartFor(ctx, task, id)
}

func (g *startFailGateway) StopFor(ctx context.Context, task domain.TaskID, id domain.AgentID) error {
	if g.stopDelay > 0 {
		time.Sleep(g.stopDelay)
	}
	return g.testGateway.StopFor(ctx, task, id)
}

// newHarnessOn is newHarness over any AgentGateway (base is the testGateway
// it wraps) and, when store is not nil, over that store.
func newHarnessOn(t *testing.T, gw orchestrator.AgentGateway, base *testGateway, store *ports.Storage, backoff []time.Duration) *harness {
	t.Helper()
	return newHarnessOnWith(t, gw, base, store, backoff, nil)
}

// newHarnessOnWith is newHarnessOn with tweak, when not nil, applied to the
// orchestrator's dependencies before it is made.
func newHarnessOnWith(t *testing.T, gw orchestrator.AgentGateway, base *testGateway, store *ports.Storage, backoff []time.Duration, tweak func(*orchestrator.Deps)) *harness {
	t.Helper()
	if store == nil {
		store = storage.NewInMemory()
	}
	h := &harness{store: *store, gw: base}
	deps := orchestrator.Deps{
		Storage:            *store,
		Agents:             gw,
		Knowledge:          knowledge.New(store.Knowledge),
		Decisions:          decisions.New(store.Decisions),
		Logger:             logging.NewDiscard(),
		Limits:             defaultLimits(),
		MaxConcurrentTasks: 2,
		IdleTimeout:        time.Minute,
		RetryBackoff:       backoff,
	}
	if tweak != nil {
		tweak(&deps)
	}
	h.orch = orchestrator.New(deps)
	h.orch.Events.Subscribe(func(e domain.Event) {
		h.mu.Lock()
		h.events = append(h.events, e)
		h.mu.Unlock()
	})
	return h
}

// usageReporting is a promptAgent whose adapter reports usage after every
// turn, as the claude, codex and fake adapters do.
type usageReporting struct{ *promptAgent }

func (usageReporting) ReportsUsage() bool { return true }

// staleOnceTasks hands out, once, a copy of a task read before a change that
// happened since: the run loop's view when a pause lands between its read
// and its write.
type staleOnceTasks struct {
	ports.TaskRepository
	mu    sync.Mutex
	stale *domain.Task
}

func (s *staleOnceTasks) Get(ctx context.Context, id domain.TaskID) (*domain.Task, error) {
	s.mu.Lock()
	st := s.stale
	s.stale = nil
	s.mu.Unlock()
	if st != nil && st.ID == id {
		return st.Clone(), nil
	}
	return s.TaskRepository.Get(ctx, id)
}

// countingMessages counts full history reads.
type countingMessages struct {
	ports.MessageRepository
	lists atomic.Int64
}

func (c *countingMessages) ListByTask(ctx context.Context, id domain.TaskID) ([]*domain.Message, error) {
	c.lists.Add(1)
	return c.MessageRepository.ListByTask(ctx, id)
}

// failingGetTasks fails the next Get once armed: a store read that went
// wrong.
type failingGetTasks struct {
	ports.TaskRepository
	fail atomic.Bool
}

func (f *failingGetTasks) Get(ctx context.Context, id domain.TaskID) (*domain.Task, error) {
	if f.fail.CompareAndSwap(true, false) {
		return nil, errors.New("the store could not be read")
	}
	return f.TaskRepository.Get(ctx, id)
}
