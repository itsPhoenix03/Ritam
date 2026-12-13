package orchestrator

import (
	"context"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// TestTaskManager_ARoleOrPolicyChangeIsRedoneOnAConflict: the human sets a
// role and a review policy while another writer changes the task between
// the read and the write. Each change is redone on the newer task, so
// neither writer's change is lost, on either store.
func TestTaskManager_ARoleOrPolicyChangeIsRedoneOnAConflict(t *testing.T) {
	taskBackends(t, func(t *testing.T, s *ports.Storage) {
		ctx := context.Background()
		repo := &sneakyTasks{TaskRepository: s.Tasks}
		tm := NewTaskManager(repo, NewEventBus(s.Events, nil), domain.TaskLimits{}, nil)
		task := newChangeTask(t, tm)

		repo.sneaks = 2
		if _, was, err := tm.SetRole(ctx, task.ID, "codex", domain.RoleReviewer); err != nil || was != "" {
			t.Fatalf("set role: was %q, %v", was, err)
		}
		repo.sneaks = 2
		p := domain.ReviewPolicy{Required: 2, Reviewers: []domain.AgentID{"codex"}, Human: true}
		if _, changed, err := tm.SetReviewPolicy(ctx, task.ID, p); err != nil || !changed {
			t.Fatalf("set policy: changed %v, %v", changed, err)
		}
		got, err := tm.Get(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Description != "++++" || got.Roles["codex"] != domain.RoleReviewer ||
			got.Review.Required != 2 || len(got.Review.Reviewers) != 1 || !got.Review.Human ||
			got.Review.Scope != domain.ReviewScopeChanges {
			t.Fatalf("a change was lost: description %q, roles %v, review %+v", got.Description, got.Roles, got.Review)
		}
	})
}

// TestTaskManager_ATaskIsNeverCreatedWithARoleItCannotHave: the task
// manager checks the roles it stores itself, whoever calls it: authority
// is no role a task gives, an unknown one is refused, and only an agent on
// the task has one.
func TestTaskManager_ATaskIsNeverCreatedWithARoleItCannotHave(t *testing.T) {
	s := storage.NewInMemory()
	tm := NewTaskManager(s.Tasks, NewEventBus(s.Events, nil), domain.TaskLimits{}, nil)
	for _, roles := range []map[domain.AgentID]domain.AgentRole{
		{"codex": domain.RoleAuthority},
		{"codex": "BOSS"},
		{"ghost": domain.RoleReviewer},
	} {
		if _, err := tm.Create(context.Background(), ports.CreateTaskInput{Title: "t", Authority: "opus",
			Participants: []domain.AgentID{"opus", "codex"}, Roles: roles}); err == nil {
			t.Errorf("%v was stored", roles)
		}
	}
	if list, _ := s.Tasks.List(context.Background()); len(list) != 0 {
		t.Fatalf("a refused task was created: %d", len(list))
	}
	task, err := tm.Create(context.Background(), ports.CreateTaskInput{Title: "t", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}, Roles: map[domain.AgentID]domain.AgentRole{"codex": "observer"}})
	if err != nil || task.Roles["codex"] != domain.RoleObserver {
		t.Fatalf("roles %v: %v", task, err)
	}
}
