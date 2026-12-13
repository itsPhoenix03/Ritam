package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

func sampleVerificationRun(id domain.VerificationRunID, task domain.TaskID, cs domain.ChangeSetID) *domain.VerificationRun {
	return &domain.VerificationRun{ID: id, TaskID: task, ChangeSet: cs, Hash: "sha256:0a", Name: "unit",
		Fingerprint: "sha256:fp", Argv: []string{"go", "test", "./..."}, Status: domain.VerificationRunning,
		StartedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
}

// TestConformance_VerificationRunsRoundTripInOrder: a run comes back as it
// was stored and as it was updated, a task's come back in the order they
// were stored, and the ids are numbered by a sequence of their own.
func TestConformance_VerificationRunsRoundTripInOrder(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		for i := 1; i <= 3; i++ {
			if n, err := s.VerificationRuns.NextSequence(c); err != nil || n != i {
				t.Fatalf("sequence %d: %d %v", i, n, err)
			}
		}
		if n, _ := s.ChangeSets.NextSequence(c); n != 1 {
			t.Fatalf("the verification sequence is its own, the change-set one is at %d", n)
		}
		second := sampleVerificationRun("VR-002", "T", "CS-001")
		if err := s.VerificationRuns.Create(c, second); err != nil {
			t.Fatal(err)
		}
		if err := s.VerificationRuns.Create(c, sampleVerificationRun("VR-002", "T", "")); !errors.Is(err, ports.ErrAlreadyExists) {
			t.Fatalf("the same id twice: %v", err)
		}
		first := sampleVerificationRun("VR-001", "T", "")
		first.Name = "lint"
		if err := s.VerificationRuns.Create(c, first); err != nil {
			t.Fatal(err)
		}
		if err := s.VerificationRuns.Create(c, sampleVerificationRun("VR-003", "OTHER", "CS-002")); err != nil {
			t.Fatal(err)
		}
		second.Argv[0] = "mutated"
		if got, err := s.VerificationRuns.Get(c, "VR-002"); err != nil || got.Argv[0] != "go" ||
			got.Status != domain.VerificationRunning || !got.EndedAt.IsZero() {
			t.Fatalf("a stored run is a copy: %v %+v", err, got)
		}

		second.Argv[0] = "go"
		second.Status, second.Reason, second.ExitCode = domain.VerificationFailed, "2 tests failed", 1
		second.Attempts, second.Flaky, second.Passed, second.Failed = 2, true, 40, 2
		second.Failures = []domain.TestFailure{{Name: "TestA", Package: "p", Output: "want 1"}}
		second.Notes = []string{"ran in the workspace"}
		second.Log, second.LogCut, second.Summary = "/ws/.ritam/artifacts/T/VR-002.log", true, "FAIL TestA"
		second.Backend, second.EndedAt = "none", second.StartedAt.Add(time.Minute)
		if err := s.VerificationRuns.Update(c, second); err != nil {
			t.Fatal(err)
		}
		got, err := s.VerificationRuns.Get(c, "VR-002")
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != domain.VerificationFailed || got.Reason != "2 tests failed" || got.ExitCode != 1 ||
			got.Attempts != 2 || !got.Flaky || got.Passed != 40 || got.Failed != 2 || len(got.Failures) != 1 ||
			got.Failures[0].Name != "TestA" || len(got.Notes) != 1 || !got.LogCut || got.Summary != "FAIL TestA" ||
			got.Backend != "none" || !got.EndedAt.Equal(second.EndedAt) || !got.StartedAt.Equal(second.StartedAt) ||
			got.ChangeSet != "CS-001" || got.Hash != "sha256:0a" || got.Fingerprint != "sha256:fp" {
			t.Fatalf("an updated run: %+v", got)
		}
		if err := s.VerificationRuns.Update(c, sampleVerificationRun("VR-404", "T", "")); !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("updating a run never stored: %v", err)
		}
		if _, err := s.VerificationRuns.Get(c, "VR-404"); !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("a run never stored: %v", err)
		}

		list, err := s.VerificationRuns.ListByTask(c, "T")
		if err != nil || len(list) != 2 || list[0].ID != "VR-002" || list[1].ID != "VR-001" {
			t.Fatalf("a task's runs come in the order they were stored: %v %+v", err, list)
		}
		if list[0].Status != domain.VerificationFailed {
			t.Fatalf("the list holds the run as updated: %+v", list[0])
		}
		if none, err := s.VerificationRuns.ListByTask(c, "NONE"); err != nil || none == nil || len(none) != 0 {
			t.Fatalf("a task with no runs: %v %#v", err, none)
		}
	})
}

// TestConformance_VerificationRunsRollBack: a run stored, and an id given
// out, in a transaction that failed are not kept.
func TestConformance_VerificationRunsRollBack(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		boom := errors.New("boom")
		err := s.WithTx(c, func(tx *ports.Storage) error {
			if _, err := tx.VerificationRuns.NextSequence(c); err != nil {
				return err
			}
			if err := tx.VerificationRuns.Create(c, sampleVerificationRun("VR-001", "T", "")); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("WithTx: %v", err)
		}
		if list, _ := s.VerificationRuns.ListByTask(c, "T"); len(list) != 0 {
			t.Fatalf("a run survived the rollback: %+v", list)
		}
		if n, _ := s.VerificationRuns.NextSequence(c); n != 1 {
			t.Fatalf("the sequence after the rollback is at %d, want 1", n)
		}
	})
}

// beforeVerificationRuns is the schema version before verification runs
// were kept.
const beforeVerificationRuns = 8

// TestSQLiteUpgradesToKeepVerificationRuns: a database made before runs
// were kept upgrades with what it held intact, and keeps runs after.
func TestSQLiteUpgradesToKeepVerificationRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:beforeVerificationRuns] {
		if _, err := raw.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, beforeVerificationRuns)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO sequences(name, n) VALUES ('changeset', 4)`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := db.Storage()
	if n, err := s.ChangeSets.NextSequence(ctx()); err != nil || n != 5 {
		t.Fatalf("what the database held before is kept: %d %v", n, err)
	}
	if n, err := s.VerificationRuns.NextSequence(ctx()); err != nil || n != 1 {
		t.Fatalf("the first run id after the upgrade: %d %v", n, err)
	}
	if err := s.VerificationRuns.Create(ctx(), sampleVerificationRun("VR-001", "T", "CS-001")); err != nil {
		t.Fatal(err)
	}
	if list, err := s.VerificationRuns.ListByTask(ctx(), "T"); err != nil || len(list) != 1 {
		t.Fatalf("a run stored after the upgrade: %v %+v", err, list)
	}
	var version int
	if err := db.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("schema version %d %v, want %d", version, err, len(migrations))
	}
}
