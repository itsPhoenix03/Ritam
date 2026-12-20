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

func sampleChangeReview(msg domain.MessageID, task domain.TaskID, cs domain.ChangeSetID, reviewer domain.AgentID) *domain.ChangeReview {
	return &domain.ChangeReview{TaskID: task, ChangeSet: cs, Hash: "sha256:0a", Reviewer: reviewer,
		Verdict: domain.VerdictApprove, MessageID: msg, Request: "msg-request",
		At: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
}

// TestConformance_ChangeReviewsRoundTripInOrder: a review comes back as it
// was stored, a task's and a change set's come back in the order they were
// stored, and a second review of the same message is refused.
func TestConformance_ChangeReviewsRoundTripInOrder(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		first := sampleChangeReview("msg-1", "T", "CS-002", "sonnet")
		first.Note = "looks fine"
		if err := s.ChangeReviews.Create(c, first); err != nil {
			t.Fatal(err)
		}
		second := sampleChangeReview("msg-2", "T", "CS-001", "codex")
		second.Verdict, second.Request = domain.VerdictChanges, ""
		if err := s.ChangeReviews.Create(c, second); err != nil {
			t.Fatal(err)
		}
		if err := s.ChangeReviews.Create(c, sampleChangeReview("msg-3", "OTHER", "CS-002", "sonnet")); err != nil {
			t.Fatal(err)
		}
		if err := s.ChangeReviews.Create(c, sampleChangeReview("msg-1", "T", "CS-009", "gemini")); !errors.Is(err, ports.ErrAlreadyExists) {
			t.Fatalf("the same message twice: %v", err)
		}
		first.Reviewer = "mutated"

		list, err := s.ChangeReviews.ListByTask(c, "T")
		if err != nil || len(list) != 2 || list[0].MessageID != "msg-1" || list[1].MessageID != "msg-2" {
			t.Fatalf("a task's reviews come in the order they were stored: %v %+v", err, list)
		}
		got := list[0]
		if got.TaskID != "T" || got.ChangeSet != "CS-002" || got.Hash != "sha256:0a" || got.Reviewer != "sonnet" ||
			got.Verdict != domain.VerdictApprove || got.Request != "msg-request" || got.Note != "looks fine" ||
			got.Stale || !got.At.Equal(first.At) {
			t.Fatalf("a stored review is a copy, as it was stored: %+v", got)
		}
		if list[1].Verdict != domain.VerdictChanges || list[1].Request != "" {
			t.Fatalf("the second review: %+v", list[1])
		}
		list[0].Reviewer = "mutated"
		bycs, err := s.ChangeReviews.ListByChangeSet(c, "CS-002")
		if err != nil || len(bycs) != 2 || bycs[0].MessageID != "msg-1" || bycs[1].MessageID != "msg-3" ||
			bycs[0].Reviewer != "sonnet" {
			t.Fatalf("a change set's reviews, of every task, in the order stored: %v %+v", err, bycs)
		}
		for _, none := range []func() ([]*domain.ChangeReview, error){
			func() ([]*domain.ChangeReview, error) { return s.ChangeReviews.ListByTask(c, "NONE") },
			func() ([]*domain.ChangeReview, error) { return s.ChangeReviews.ListByChangeSet(c, "CS-404") },
		} {
			if got, err := none(); err != nil || got == nil || len(got) != 0 {
				t.Fatalf("nothing to list: %v %#v", err, got)
			}
		}
	})
}

// TestConformance_ChangeReviewsMarkStale: marking a change set's reviews
// stale marks those not stale yet, and only that change set's; it returns
// what it marked, and a second time marks nothing.
func TestConformance_ChangeReviewsMarkStale(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		for i, cs := range []domain.ChangeSetID{"CS-001", "CS-002", "CS-001"} {
			if err := s.ChangeReviews.Create(c, sampleChangeReview(domain.MessageID(fmt.Sprintf("msg-%d", i+1)), "T", cs,
				"sonnet")); err != nil {
				t.Fatal(err)
			}
		}
		marked, err := s.ChangeReviews.MarkStale(c, "CS-001")
		if err != nil || len(marked) != 2 || marked[0].MessageID != "msg-1" || marked[1].MessageID != "msg-3" ||
			!marked[0].Stale || !marked[1].Stale {
			t.Fatalf("marked %v %+v", err, marked)
		}
		list, _ := s.ChangeReviews.ListByTask(c, "T")
		if len(list) != 3 || !list[0].Stale || list[1].Stale || !list[2].Stale || list[0].Verdict != domain.VerdictApprove ||
			list[0].Hash != "sha256:0a" {
			t.Fatalf("after marking: %+v", list)
		}
		if again, err := s.ChangeReviews.MarkStale(c, "CS-001"); err != nil || again == nil || len(again) != 0 {
			t.Fatalf("marked again: %v %#v", err, again)
		}
		if err := s.ChangeReviews.Create(c, sampleChangeReview("msg-4", "T", "CS-001", "gemini")); err != nil {
			t.Fatal(err)
		}
		if marked, _ := s.ChangeReviews.MarkStale(c, "CS-001"); len(marked) != 1 || marked[0].MessageID != "msg-4" {
			t.Fatalf("a review stored after is marked on its own: %+v", marked)
		}
	})
}

// TestConformance_ChangeReviewsRollBack: a review stored, and reviews
// marked stale, in a transaction that failed are not kept.
func TestConformance_ChangeReviewsRollBack(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		if err := s.ChangeReviews.Create(c, sampleChangeReview("msg-1", "T", "CS-001", "sonnet")); err != nil {
			t.Fatal(err)
		}
		boom := errors.New("boom")
		err := s.WithTx(c, func(tx *ports.Storage) error {
			if _, err := tx.ChangeReviews.MarkStale(c, "CS-001"); err != nil {
				return err
			}
			if err := tx.ChangeReviews.Create(c, sampleChangeReview("msg-2", "T", "CS-001", "codex")); err != nil {
				return err
			}
			if list, _ := tx.ChangeReviews.ListByTask(c, "T"); len(list) != 2 || !list[0].Stale {
				return fmt.Errorf("the transaction does not see its own writes: %+v", list)
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("WithTx: %v", err)
		}
		list, _ := s.ChangeReviews.ListByTask(c, "T")
		if len(list) != 1 || list[0].Stale || list[0].MessageID != "msg-1" {
			t.Fatalf("after the rollback: %+v", list)
		}
		if err := s.ChangeReviews.Create(c, sampleChangeReview("msg-2", "T", "CS-001", "codex")); err != nil {
			t.Fatalf("the rolled-back message id is free again: %v", err)
		}
	})
}

// beforeChangeReviews is the schema version before reviews were bound to
// change sets.
const beforeChangeReviews = 10

// TestSQLiteUpgradesToKeepChangeReviews: a database made before reviews
// were kept upgrades with what it held intact, and keeps reviews after.
func TestSQLiteUpgradesToKeepChangeReviews(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:beforeChangeReviews] {
		if _, err := raw.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, beforeChangeReviews)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO sequences(name, n) VALUES ('verification', 3)`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := db.Storage()
	if n, err := s.VerificationRuns.NextSequence(ctx()); err != nil || n != 4 {
		t.Fatalf("what the database held before is kept: %d %v", n, err)
	}
	if err := s.ChangeReviews.Create(ctx(), sampleChangeReview("msg-1", "T", "CS-001", "sonnet")); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ChangeReviews.ListByChangeSet(ctx(), "CS-001"); err != nil || len(list) != 1 {
		t.Fatalf("a review stored after the upgrade: %v %+v", err, list)
	}
	var version int
	if err := db.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("schema version %d %v, want %d", version, err, len(migrations))
	}
}
