package changes

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// laneTurn is one writing turn run in a lane, as the monitor sees it. Its
// change set is the lane's whole change since its baseline, not the
// turn's alone, so a reviewer always sees all that the agent proposes.
type laneTurn struct {
	m     *Monitor
	scope ports.TurnScope
	opts  ScanOptions
	// base is the lane's baseline; before is the lane as the turn began.
	base, before *Manifest
	began        time.Time
	// lane names the lane as its change sets do: "<task>/<agent>".
	lane string

	once sync.Once
	cs   *domain.ChangeSet
	err  error
}

// beginLane opens a turn run in scope.Lane: no writer lock, since no other
// agent writes there, and no look at the workspace. The lane is
// snapshotted as the turn begins, so its end can tell whether the turn
// changed anything. A lane whose baseline cannot be read, or was taken of
// another folder, is refused: its changes could not be told. So is a lane a
// change is landing from: the landing reads it, and the turn would change
// what lands.
func (m *Monitor) beginLane(ctx context.Context, scope ports.TurnScope) (ports.ChangeTurn, error) {
	if m.o.Baseline == nil {
		return nil, fmt.Errorf("changes: %s's turn runs in a lane, and this monitor reads no lane's baseline", scope.Agent)
	}
	base, err := m.o.Baseline(scope.Task, scope.Agent)
	if err != nil {
		return nil, fmt.Errorf("changes: %s's lane: %w", scope.Agent, err)
	}
	if !sameFolder(base.Root, scope.Lane) {
		return nil, fmt.Errorf("changes: %s's lane is %s, but its baseline was taken of %s", scope.Agent,
			scope.Lane, base.Root)
	}
	opts, err := m.laneScanOptions()
	if err != nil {
		return nil, err
	}
	so := opts
	so.Prev = base
	before, err := Scan(ctx, scope.Lane, so)
	if err != nil {
		return nil, err
	}
	lane := laneID(scope.Task, scope.Agent)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.landing[lane] {
		return nil, fmt.Errorf("changes: %s's lane is landing a change, and takes no writing turn until it has", scope.Agent)
	}
	m.laneTurns++
	m.inLane[lane]++
	return &laneTurn{m: m, scope: scope, opts: opts, base: base, before: before, began: time.Now(), lane: lane}, nil
}

// laneID names agent's lane on task as its change sets do.
func laneID(task domain.TaskID, agent domain.AgentID) string {
	return string(task) + "/" + string(agent)
}

// laneScanOptions are the snapshot options of a lane: a turn's, with
// ritam's own folder and .git always left out, as the lane manager leaves
// them out of a lane (laneExcludeDirs).
func (m *Monitor) laneScanOptions() (ScanOptions, error) {
	o, err := m.scanOptions()
	if err != nil {
		return o, err
	}
	o.ExcludeDirs = laneExcludeDirs(o.ExcludeDirs)
	return o, nil
}

// End records the turn (ports.ChangeTurn).
func (t *laneTurn) End(ctx context.Context) (*domain.ChangeSet, error) {
	t.once.Do(func() {
		t.cs, t.err = t.end(ctx)
		m := t.m
		m.mu.Lock()
		if m.laneTurns--; m.laneTurns == 0 && len(m.open) == 0 {
			clear(m.restored)
		}
		if m.inLane[t.lane]--; m.inLane[t.lane] <= 0 {
			delete(m.inLane, t.lane)
		}
		m.mu.Unlock()
	})
	return t.cs, t.err
}

// end snapshots the lane again, with the .gitignore rules it had as the
// turn began, so the turn's own edits to them hide nothing. A turn that
// changed nothing stores nothing. Otherwise what the lane holds changed
// since its baseline is stored, superseding the agent's open sets of the
// lane (storeLane).
func (t *laneTurn) end(ctx context.Context) (*domain.ChangeSet, error) {
	m := t.m
	so := t.opts
	so.Prev, so.RulesOf = t.before, t.before
	after, err := Scan(ctx, t.scope.Lane, so)
	if err != nil {
		return nil, fmt.Errorf("changes: snapshot %s's lane: %w", t.scope.Agent, err)
	}
	if len(m.dropRestored(Compare(t.before, after), t.began, t.scope.Lane)) == 0 {
		return nil, nil
	}
	base := m.visible(t.base, t.opts, after)
	files := m.dropRestored(Compare(base, after), t.began, t.scope.Lane)
	return m.storeLane(ctx, t.scope, files, base)
}

// storeLane stores files, all that the lane holds changed since its
// baseline, as the change set of the turn in scope, and marks the agent's
// open change sets of the lane superseded, the newest named by the new
// set's Supersedes: the newest set is always the whole proposed change.
// When the lane holds no change any more, the open sets are superseded by
// none, and nil is returned. A set another writer moved on meanwhile is
// read again.
func (m *Monitor) storeLane(ctx context.Context, scope ports.TurnScope, files []domain.FileChange, base *Manifest) (*domain.ChangeSet, error) {
	var cs *domain.ChangeSet
	if len(files) > 0 {
		cs = m.newChangeSet(scope.Task, scope.TurnID, scope.Agent, files, "", base)
		cs.Root, cs.Lane = scope.Lane, laneID(scope.Task, scope.Agent)
	}
	for try := 0; ; try++ {
		err := m.o.Store.WithTx(ctx, func(tx *ports.Storage) error {
			open, err := openLaneSets(ctx, tx, scope)
			if err != nil {
				return err
			}
			now := time.Now()
			if cs != nil {
				n, err := tx.ChangeSets.NextSequence(ctx)
				if err != nil {
					return err
				}
				cs.ID, cs.Supersedes = domain.FormatChangeSetID(n), ""
				if len(open) > 0 {
					cs.Supersedes = open[len(open)-1].ID
				}
				if err := tx.ChangeSets.Create(ctx, cs); err != nil {
					return err
				}
			}
			for _, o := range open {
				o.State, o.UpdatedAt = domain.ChangeSuperseded, now
				if err := tx.ChangeSets.Update(ctx, o); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			return cs, nil
		}
		if !errors.Is(err, ports.ErrConflict) || try == 2 {
			return nil, fmt.Errorf("changes: record %s's lane: %w", scope.Agent, err)
		}
	}
}

// openLaneSets are the agent's change sets of the lane in scope that a
// later one may still supersede, oldest first.
func openLaneSets(ctx context.Context, tx *ports.Storage, scope ports.TurnScope) ([]*domain.ChangeSet, error) {
	sets, err := tx.ChangeSets.ListByTask(ctx, scope.Task)
	if err != nil {
		return nil, err
	}
	var out []*domain.ChangeSet
	for _, cs := range sets {
		if cs.AgentID == scope.Agent && sameFolder(cs.Root, scope.Lane) &&
			domain.CanTransitionChange(cs.State, domain.ChangeSuperseded) {
			out = append(out, cs)
		}
	}
	return out, nil
}
