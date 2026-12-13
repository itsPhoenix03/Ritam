package storage

import (
	"context"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// ---------------------------------------------------------------------------
// verification runs
// ---------------------------------------------------------------------------

type sqlVerificationRuns struct{ db dbtx }

var _ ports.VerificationRunRepository = (*sqlVerificationRuns)(nil)

// verificationEnded is a run's end as stored: "" while it runs, so a run
// left running by a stopped process can be found by its row alone.
func verificationEnded(r *domain.VerificationRun) string {
	if r.EndedAt.IsZero() {
		return ""
	}
	return formatTime(r.EndedAt)
}

func (r *sqlVerificationRuns) Create(ctx context.Context, run *domain.VerificationRun) error {
	data, err := encode(run)
	if err != nil {
		return err
	}
	return insert(ctx, r.db, "verification run", string(run.ID),
		`INSERT INTO verification_runs(id, task_id, change_set, hash, name, status, started_at, ended_at, data)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(run.ID), string(run.TaskID), string(run.ChangeSet), run.Hash, run.Name, string(run.Status),
		formatTime(run.StartedAt), verificationEnded(run), data)
}

func (r *sqlVerificationRuns) Update(ctx context.Context, run *domain.VerificationRun) error {
	data, err := encode(run)
	if err != nil {
		return err
	}
	return update(ctx, r.db, "verification run", string(run.ID),
		`UPDATE verification_runs SET task_id = ?, change_set = ?, hash = ?, name = ?, status = ?, started_at = ?,
		 ended_at = ?, data = ? WHERE id = ?`,
		string(run.TaskID), string(run.ChangeSet), run.Hash, run.Name, string(run.Status), formatTime(run.StartedAt),
		verificationEnded(run), data, string(run.ID))
}

func (r *sqlVerificationRuns) Get(ctx context.Context, id domain.VerificationRunID) (*domain.VerificationRun, error) {
	return getJSON[domain.VerificationRun](ctx, r.db, "verification run", string(id),
		`SELECT data FROM verification_runs WHERE id = ?`, string(id))
}

func (r *sqlVerificationRuns) ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.VerificationRun, error) {
	return listJSON[domain.VerificationRun](ctx, r.db, "verification runs",
		`SELECT data FROM verification_runs WHERE task_id = ? ORDER BY seq`, string(task))
}

func (r *sqlVerificationRuns) NextSequence(ctx context.Context) (int, error) {
	return nextSequence(ctx, r.db, "verification")
}
