package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// ---------------------------------------------------------------------------
// lanes
// ---------------------------------------------------------------------------

type sqlLanes struct{ db dbtx }

var _ ports.LaneRepository = (*sqlLanes)(nil)

func (r *sqlLanes) Create(ctx context.Context, l *domain.Lane) error {
	data, err := encode(l)
	if err != nil {
		return err
	}
	if err := insert(ctx, r.db, "lane", string(l.TaskID)+"/"+string(l.AgentID),
		`INSERT INTO lanes(task_id, agent_id, state, version, data) VALUES (?, ?, ?, 1, ?)`,
		string(l.TaskID), string(l.AgentID), string(l.State), data); err != nil {
		return err
	}
	l.Version = 1
	return nil
}

// Update is a compare-and-swap on the version l was read at (see
// ports.LaneRepository).
func (r *sqlLanes) Update(ctx context.Context, l *domain.Lane) error {
	data, err := encode(l)
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE lanes SET state = ?, data = ?, version = version + 1 WHERE task_id = ? AND agent_id = ? AND version = ?`,
		string(l.State), data, string(l.TaskID), string(l.AgentID), l.Version)
	if err != nil {
		return fmt.Errorf("sqlite: update lane %s/%s: %w", l.TaskID, l.AgentID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("sqlite: update lane %s/%s: %w", l.TaskID, l.AgentID, err)
	}
	if n == 0 {
		var stored int64
		err := r.db.QueryRowContext(ctx, `SELECT version FROM lanes WHERE task_id = ? AND agent_id = ?`,
			string(l.TaskID), string(l.AgentID)).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: lane %s/%s", ports.ErrNotFound, l.TaskID, l.AgentID)
		}
		if err != nil {
			return fmt.Errorf("sqlite: update lane %s/%s: %w", l.TaskID, l.AgentID, err)
		}
		return fmt.Errorf("%w: lane %s/%s is at version %d, the copy written was read at %d",
			ports.ErrConflict, l.TaskID, l.AgentID, stored, l.Version)
	}
	l.Version++
	return nil
}

// scanLane decodes a row's document and attaches its version, which is kept
// beside the document rather than in it.
func scanLane(sc interface{ Scan(...any) error }) (*domain.Lane, error) {
	var (
		data    string
		version int64
	)
	if err := sc.Scan(&data, &version); err != nil {
		return nil, err
	}
	l := new(domain.Lane)
	if err := json.Unmarshal([]byte(data), l); err != nil {
		return nil, fmt.Errorf("sqlite: decode lane: %w", err)
	}
	l.Version = version
	return l, nil
}

func (r *sqlLanes) Get(ctx context.Context, task domain.TaskID, agent domain.AgentID) (*domain.Lane, error) {
	l, err := scanLane(r.db.QueryRowContext(ctx,
		`SELECT data, version FROM lanes WHERE task_id = ? AND agent_id = ?`, string(task), string(agent)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: lane %s/%s", ports.ErrNotFound, task, agent)
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: get lane %s/%s: %w", task, agent, err)
	}
	return l, nil
}

func (r *sqlLanes) ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.Lane, error) {
	return r.list(ctx, `SELECT data, version FROM lanes WHERE task_id = ? ORDER BY seq`, string(task))
}

func (r *sqlLanes) List(ctx context.Context) ([]*domain.Lane, error) {
	return r.list(ctx, `SELECT data, version FROM lanes ORDER BY seq`)
}

func (r *sqlLanes) list(ctx context.Context, query string, args ...any) ([]*domain.Lane, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list lanes: %w", err)
	}
	defer rows.Close()
	out := []*domain.Lane{}
	for rows.Next() {
		l, err := scanLane(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
