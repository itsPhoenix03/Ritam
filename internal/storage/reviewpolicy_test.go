package storage

import (
	"path/filepath"
	"testing"

	"ritam/internal/domain"
)

// TestAnOldTaskReadsBackWithTheDefaultReviewPolicy: a task stored before
// tasks had a review policy and roles of their own reads back with the
// default policy and no role for any agent, so each plays the role it was
// registered with. A policy that was stored, none required included,
// reads back as it was.
func TestAnOldTaskReadsBackWithTheDefaultReviewPolicy(t *testing.T) {
	db, err := OpenSQLite(filepath.Join(t.TempDir(), "ritam.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.db.Exec(`INSERT INTO tasks(id, state, created_at, updated_at, data) VALUES (?, ?, ?, ?, ?)`,
		"TASK-001", "DELIBERATING", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z",
		`{"ID":"TASK-001","Title":"old","State":"DELIBERATING","AuthorityAgent":"opus","Participants":["opus","codex"]}`); err != nil {
		t.Fatal(err)
	}
	s := db.Storage()
	got, err := s.Tasks.Get(ctx(), "TASK-001")
	if err != nil {
		t.Fatal(err)
	}
	want := domain.DefaultReviewPolicy()
	if got.Review.Required != want.Required || got.Review.Scope != want.Scope || got.Review.Reviewers != nil ||
		got.Review.Human || got.Review.AllowSelf || got.Roles != nil || got.Title != "old" {
		t.Fatalf("old task: %+v, roles %v", got.Review, got.Roles)
	}
	if list, _ := s.Tasks.List(ctx()); len(list) != 1 || list[0].Review.Required != want.Required {
		t.Fatalf("List: %+v", list)
	}

	stored := &domain.Task{ID: "TASK-002", Review: domain.ReviewPolicy{Required: 0, Scope: domain.ReviewScopeBoth,
		Reviewers: []domain.AgentID{"codex"}, Human: true},
		Roles: map[domain.AgentID]domain.AgentRole{"codex": domain.RoleReviewer}}
	if err := s.Tasks.Create(ctx(), stored); err != nil {
		t.Fatal(err)
	}
	got, err = s.Tasks.Get(ctx(), "TASK-002")
	if err != nil {
		t.Fatal(err)
	}
	if r := got.Review; r.Required != 0 || r.Scope != domain.ReviewScopeBoth || len(r.Reviewers) != 1 ||
		r.Reviewers[0] != "codex" || !r.Human || got.Roles["codex"] != domain.RoleReviewer {
		t.Fatalf("stored policy: %+v, roles %v", r, got.Roles)
	}
}
