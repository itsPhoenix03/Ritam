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
// change sets
// ---------------------------------------------------------------------------

type sqlChangeSets struct{ db dbtx }

var _ ports.ChangeSetRepository = (*sqlChangeSets)(nil)

func (r *sqlChangeSets) Create(ctx context.Context, cs *domain.ChangeSet) error {
	data, err := encode(cs)
	if err != nil {
		return err
	}
	if err := insert(ctx, r.db, "change set", string(cs.ID),
		`INSERT INTO changesets(id, task_id, agent_id, turn_id, state, hash, version, created_at, updated_at, data)
		 VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
		string(cs.ID), string(cs.TaskID), string(cs.AgentID), string(cs.TurnID), string(cs.State), cs.Hash,
		formatTime(cs.CreatedAt), formatTime(cs.UpdatedAt), data); err != nil {
		return err
	}
	cs.Version = 1
	return nil
}

// Update is a compare-and-swap on the version cs was read at (see
// ports.ChangeSetRepository).
func (r *sqlChangeSets) Update(ctx context.Context, cs *domain.ChangeSet) error {
	data, err := encode(cs)
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE changesets SET task_id = ?, agent_id = ?, turn_id = ?, state = ?, hash = ?, updated_at = ?, data = ?,
		 version = version + 1 WHERE id = ? AND version = ?`,
		string(cs.TaskID), string(cs.AgentID), string(cs.TurnID), string(cs.State), cs.Hash, formatTime(cs.UpdatedAt),
		data, string(cs.ID), cs.Version)
	if err != nil {
		return fmt.Errorf("sqlite: update change set %s: %w", cs.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("sqlite: update change set %s: %w", cs.ID, err)
	}
	if n == 0 {
		var stored int64
		err := r.db.QueryRowContext(ctx, `SELECT version FROM changesets WHERE id = ?`, string(cs.ID)).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: change set %s", ports.ErrNotFound, cs.ID)
		}
		if err != nil {
			return fmt.Errorf("sqlite: update change set %s: %w", cs.ID, err)
		}
		return fmt.Errorf("%w: change set %s is at version %d, the copy written was read at %d",
			ports.ErrConflict, cs.ID, stored, cs.Version)
	}
	cs.Version++
	return nil
}

// scanChangeSet decodes a row's document and attaches its version, which is
// kept beside the document rather than in it.
func scanChangeSet(sc interface{ Scan(...any) error }) (*domain.ChangeSet, error) {
	var (
		data    string
		version int64
	)
	if err := sc.Scan(&data, &version); err != nil {
		return nil, err
	}
	cs := new(domain.ChangeSet)
	if err := json.Unmarshal([]byte(data), cs); err != nil {
		return nil, fmt.Errorf("sqlite: decode change set: %w", err)
	}
	cs.Version = version
	return cs, nil
}

func (r *sqlChangeSets) Get(ctx context.Context, id domain.ChangeSetID) (*domain.ChangeSet, error) {
	cs, err := scanChangeSet(r.db.QueryRowContext(ctx, `SELECT data, version FROM changesets WHERE id = ?`, string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: change set %s", ports.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: get change set %s: %w", id, err)
	}
	return cs, nil
}

func (r *sqlChangeSets) ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.ChangeSet, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT data, version FROM changesets WHERE task_id = ? ORDER BY seq`, string(task))
	if err != nil {
		return nil, fmt.Errorf("sqlite: list change sets: %w", err)
	}
	defer rows.Close()
	out := []*domain.ChangeSet{}
	for rows.Next() {
		cs, err := scanChangeSet(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cs)
	}
	return out, rows.Err()
}

func (r *sqlChangeSets) NextSequence(ctx context.Context) (int, error) {
	return nextSequence(ctx, r.db, "changeset")
}
