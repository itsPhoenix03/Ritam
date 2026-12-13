package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review/facts"
)

// A task's review policy and the roles its agents play on it: the defaults
// a new task takes from the settings (review.changes), the human's changes
// to a running task, and the review's hold on a turn whose agent became
// read-only while it ran. Nothing asks a reviewer for anything yet; the
// policy is what the review gates will read.

// errAllowSelf refuses a policy that lets the author count as its own
// reviewer where the settings do not: only the global settings turn that
// on (a project's is held back), so neither a task nor the UI may.
var errAllowSelf = errors.New("a change set's author may count as its own reviewer only where your global " +
	"settings set review.changes.allowSelf")

// withReviewDefaults gives a new task the review policy of the settings,
// unless one was asked for. The settings' reviewers are kept in their
// order where they take part in the task; one the team does not have is an
// error, since it can only be a mistake in the settings, and a task
// created as if it were not there would be reviewed by someone else.
func (s *Service) withReviewDefaults(ctx context.Context, in ports.CreateTaskInput) (ports.CreateTaskInput, error) {
	rc := s.reviewDefaults
	if rc == nil {
		return in, nil
	}
	if in.Review != nil {
		if in.Review.AllowSelf && !rc.AllowSelf {
			return in, errAllowSelf
		}
		return in, nil
	}
	team, err := s.Agents(ctx)
	if err != nil {
		return in, err
	}
	participants := append([]domain.AgentID{in.Authority}, in.Participants...)
	p := domain.ReviewPolicy{Required: rc.Required, AllowSelf: rc.AllowSelf, Human: rc.Human,
		Scope: domain.ReviewScopeChanges}
	for _, name := range rc.Reviewers {
		id := domain.AgentID(name)
		if !slices.ContainsFunc(team, func(a domain.Agent) bool { return a.ID == id }) {
			return in, fmt.Errorf("review.changes.reviewers names %s, which the team does not have: recruit it, "+
				"or take it off the list in your settings", name)
		}
		if slices.Contains(participants, id) && !slices.Contains(p.Reviewers, id) {
			p.Reviewers = append(p.Reviewers, id)
		}
	}
	in.Review = &p
	return in, nil
}

// SetReviewPolicy changes how a task's work is reviewed. The human may ask
// for less review than the settings on one task, as for any of its limits;
// only the author counting as its own reviewer stays the global settings'
// to allow.
func (s *Service) SetReviewPolicy(ctx context.Context, id domain.TaskID, p domain.ReviewPolicy) error {
	if p.AllowSelf && (s.reviewDefaults == nil || !s.reviewDefaults.AllowSelf) {
		return errAllowSelf
	}
	return s.orch.SetReviewPolicy(ctx, id, p)
}

// SetRole gives an agent a role on one task.
func (s *Service) SetRole(ctx context.Context, id domain.TaskID, agent domain.AgentID, role domain.AgentRole) error {
	return s.orch.SetRole(ctx, id, agent, role)
}

// roleReadTimeout bounds the read of a task's record behind one tool call.
const roleReadTimeout = 5 * time.Second

// roleCheck holds a turn to what its agent may do on the task now. A turn
// that started able to write keeps the tools its CLI started with, so when
// the agent has since been made a reviewer or an observer on the task (or
// lost its write access), the review refuses every call of the turn that
// could change something: anything but a read or a search. The turn may
// still read, search and reply. The task is read as it stands at each
// call, not from the copy the turn was handed, which may predate the
// change. A task that cannot be read refuses, as any check that cannot
// decide does.
func roleCheck(acc *core.Access, tasks ports.TaskRepository) func(ports.TurnScope, facts.Call) (bool, string) {
	return func(scope ports.TurnScope, _ facts.Call) (bool, string) {
		if !scope.Writes || scope.Task == "" {
			return true, ""
		}
		ctx, cancel := context.WithTimeout(context.Background(), roleReadTimeout)
		defer cancel()
		t, err := tasks.Get(ctx, scope.Task)
		if err != nil {
			return false, fmt.Sprintf("your role on %s could not be read (%v); finish the turn without changing "+
				"anything", scope.Task, err)
		}
		if acc.WritesOn(t, scope.Agent) {
			return true, ""
		}
		if role := acc.RoleOn(t, scope.Agent); role.ReadOnly() {
			return false, fmt.Sprintf("your role on %s is now %s, which changes no files; finish the turn without "+
				"editing files or running commands: read, and reply", scope.Task, role)
		}
		return false, fmt.Sprintf("you may no longer change files on %s; finish the turn without editing files "+
			"or running commands: read, and reply", scope.Task)
	}
}

// reviewDefaultsFrom is the copy of the settings a new task's policy is
// built from.
func reviewDefaultsFrom(cfg *config.Config) *config.ReviewChangesConfig {
	rc := cfg.Review.Changes
	rc.Reviewers = slices.Clone(rc.Reviewers)
	return &rc
}
