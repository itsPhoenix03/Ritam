package storage

import (
	"context"
	"encoding/json"
	"fmt"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// ---------------------------------------------------------------------------
// change reviews
// ---------------------------------------------------------------------------

type sqlChangeReviews struct{ db dbtx }

var _ ports.ChangeReviewRepository = (*sqlChangeReviews)(nil)

func (r *sqlChangeReviews) Create(ctx context.Context, cr *domain.ChangeReview) error {
	data, err := encode(cr)
	if err != nil {
		return err
	}
	return insert(ctx, r.db, "change review", string(cr.MessageID),
		`INSERT INTO change_reviews(task_id, change_set, reviewer, message_id, data) VALUES (?, ?, ?, ?, ?)`,
		string(cr.TaskID), string(cr.ChangeSet), string(cr.Reviewer), string(cr.MessageID), data)
}

func (r *sqlChangeReviews) ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.ChangeReview, error) {
	return listJSON[domain.ChangeReview](ctx, r.db, "change reviews",
		`SELECT data FROM change_reviews WHERE task_id = ? ORDER BY seq`, string(task))
}

func (r *sqlChangeReviews) ListByChangeSet(ctx context.Context, cs domain.ChangeSetID) ([]*domain.ChangeReview, error) {
	return listJSON[domain.ChangeReview](ctx, r.db, "change reviews",
		`SELECT data FROM change_reviews WHERE change_set = ? ORDER BY seq`, string(cs))
}

// MarkStale reads the change set's reviews and writes back, row by row,
// those not stale yet. Run in a transaction, it sees and keeps or drops
// them with the rest of it.
func (r *sqlChangeReviews) MarkStale(ctx context.Context, cs domain.ChangeSetID) ([]*domain.ChangeReview, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT seq, data FROM change_reviews WHERE change_set = ? ORDER BY seq`,
		string(cs))
	if err != nil {
		return nil, fmt.Errorf("sqlite: list change reviews: %w", err)
	}
	type row struct {
		seq int64
		cr  *domain.ChangeReview
	}
	var fresh []row
	for rows.Next() {
		var (
			seq  int64
			data string
		)
		if err := rows.Scan(&seq, &data); err != nil {
			_ = rows.Close()
			return nil, err
		}
		cr := new(domain.ChangeReview)
		if err := json.Unmarshal([]byte(data), cr); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("sqlite: decode change review: %w", err)
		}
		if !cr.Stale {
			fresh = append(fresh, row{seq, cr})
		}
	}
	err = rows.Err()
	// The rows are closed before the updates: on a single connection an
	// open result set would hold it.
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	out := []*domain.ChangeReview{}
	for _, f := range fresh {
		f.cr.Stale = true
		data, err := encode(f.cr)
		if err != nil {
			return nil, err
		}
		if err := update(ctx, r.db, "change review", string(f.cr.MessageID),
			`UPDATE change_reviews SET data = ? WHERE seq = ?`, data, f.seq); err != nil {
			return nil, err
		}
		out = append(out, f.cr)
	}
	return out, nil
}
