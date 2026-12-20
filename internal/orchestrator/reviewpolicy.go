package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// A task's review policy and the roles its agents play on it. Both are
// stored with the task and changed only through the TaskManager, so a
// change the human makes while the run loop writes the task is never lost.
// Nothing here asks a reviewer for anything: the policy says what the
// review gates will need, and the roles narrow what agents may send and
// change, which the bus, the grants and the prompts read through
// domain.RoleOn.

// newTaskReview is the review policy and the roles a new task starts with:
// the ones asked for, or the default policy and the roles the agents were
// registered with. participants include the authority.
func newTaskReview(participants []domain.AgentID, in ports.CreateTaskInput) (domain.ReviewPolicy, map[domain.AgentID]domain.AgentRole, error) {
	review := domain.DefaultReviewPolicy()
	if in.Review != nil {
		review = in.Review.Clone()
	}
	if review.Scope == "" {
		review.Scope = domain.ReviewScopeChanges
	}
	probe := &domain.Task{Participants: participants}
	if err := review.CheckFor(probe); err != nil {
		return domain.ReviewPolicy{}, nil, err
	}
	var roles map[domain.AgentID]domain.AgentRole
	for agent, role := range in.Roles {
		r, err := domain.TaskRole(string(role))
		if err != nil {
			return domain.ReviewPolicy{}, nil, fmt.Errorf("the role of %s: %w", agent, err)
		}
		if !probe.HasParticipant(agent) {
			return domain.ReviewPolicy{}, nil, fmt.Errorf("the role of %s: it does not take part in the task", agent)
		}
		if roles == nil {
			roles = map[domain.AgentID]domain.AgentRole{}
		}
		roles[agent] = r
	}
	return review, roles, nil
}

// SetReviewPolicy replaces the task's review policy with p and reports
// whether it changed. A finished task is refused: there is nothing left to
// review on it, and its record says how it was reviewed.
func (tm *TaskManager) SetReviewPolicy(ctx context.Context, id domain.TaskID, p domain.ReviewPolicy) (*domain.Task, bool, error) {
	p = p.Clone()
	if p.Scope == "" {
		p.Scope = domain.ReviewScopeChanges
	}
	changed := false
	t, err := tm.change(ctx, id, func(t *domain.Task) error {
		changed = false
		if t.State.IsTerminal() {
			return fmt.Errorf("change the review policy of %s: the task is %s", id, t.State)
		}
		if err := p.CheckFor(t); err != nil {
			return fmt.Errorf("change the review policy of %s: %w", id, err)
		}
		if samePolicy(t.Review, p) {
			return errNoChange
		}
		t.Review = p.Clone()
		changed = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return t, changed, nil
}

// SetRole gives agent the role role on the task, and returns the role the
// task gave it before ("" for none). Authority is no such role, and an
// agent that does not take part in the task has none to set; a finished
// task is refused.
func (tm *TaskManager) SetRole(ctx context.Context, id domain.TaskID, agent domain.AgentID, role domain.AgentRole) (*domain.Task, domain.AgentRole, error) {
	r, err := domain.TaskRole(string(role))
	if err != nil {
		return nil, "", fmt.Errorf("set the role of %s on %s: %w", agent, id, err)
	}
	var was domain.AgentRole
	t, err := tm.change(ctx, id, func(t *domain.Task) error {
		was = ""
		if t.State.IsTerminal() {
			return fmt.Errorf("set the role of %s on %s: the task is %s", agent, id, t.State)
		}
		if !t.HasParticipant(agent) {
			return fmt.Errorf("set the role of %s on %s: it does not take part in the task", agent, id)
		}
		was = t.Roles[agent]
		if was == r {
			return errNoChange
		}
		if t.Roles == nil {
			t.Roles = map[domain.AgentID]domain.AgentRole{}
		}
		t.Roles[agent] = r
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return t, was, nil
}

// samePolicy reports whether two policies ask for the same review.
func samePolicy(a, b domain.ReviewPolicy) bool {
	return a.Required == b.Required && slices.Equal(a.Reviewers, b.Reviewers) && a.AllowSelf == b.AllowSelf &&
		a.Human == b.Human && a.Scope == b.Scope
}

// joinRoles lists the roles a task sets, "codex=REVIEWER,watch=OBSERVER",
// in a stable order.
func joinRoles(roles map[domain.AgentID]domain.AgentRole) string {
	parts := make([]string, 0, len(roles))
	for a, r := range roles {
		parts = append(parts, string(a)+"="+string(r))
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// registeredRole is the role agent was registered with in the team, ""
// when the team does not list it, which domain.RoleOn reads as an
// implementer's.
func (o *Orchestrator) registeredRole(agent domain.AgentID) domain.AgentRole {
	if o.Authority == nil || o.Authority.Team == nil {
		return ""
	}
	for _, a := range o.Authority.Team.Statuses() {
		if a.ID == agent {
			return a.Role
		}
	}
	return ""
}

// checkNarrows refuses a task's role wider than the one its agent was
// registered with. RoleOn would read only the narrower of the two anyway;
// refusing says so to the human instead of storing a role that does
// nothing.
func (o *Orchestrator) checkNarrows(agent domain.AgentID, role domain.AgentRole) error {
	r, err := domain.TaskRole(string(role))
	if err != nil {
		return err
	}
	if registered := domain.RoleOn(nil, agent, o.registeredRole(agent)); r.Widens(registered) {
		return fmt.Errorf("%s is %s on the team, and a task may narrow an agent's role, never widen it",
			agent, registered)
	}
	return nil
}

// SetReviewPolicy changes how task id's work is reviewed, and records the
// change as a ReviewMode event with the facts of the new policy.
func (o *Orchestrator) SetReviewPolicy(ctx context.Context, id domain.TaskID, p domain.ReviewPolicy) error {
	t, changed, err := o.Tasks.SetReviewPolicy(ctx, id, p)
	if err != nil || !changed {
		return err
	}
	r := t.Review
	o.Events.emit(ctx, domain.EvtReviewMode, id, domain.HumanAgentID,
		fmt.Sprintf("%s review policy: %s", id, r.Summary()),
		map[string]string{"change": "policy", "required": strconv.Itoa(r.Required),
			"reviewers": domain.ReviewerNames(r.Reviewers), "allowSelf": strconv.FormatBool(r.AllowSelf),
			"human": strconv.FormatBool(r.Human), "scope": r.Scope})
	o.gatesMoved(ctx, id)
	return nil
}

// SetRole gives agent the role role on task id, never wider than the role
// it was registered with, and records the change as a ReviewMode event:
// the role the task now gives it and the one it plays before and after.
//
// A read-only role applies at once. The agent's next turn is briefed with
// it and given read-only tools; a turn already running keeps the tools its
// CLI started with, so the review refuses its edits and commands from now
// on (app.roleCheck), and the agent may only read and reply.
func (o *Orchestrator) SetRole(ctx context.Context, id domain.TaskID, agent domain.AgentID, role domain.AgentRole) error {
	if err := o.checkNarrows(agent, role); err != nil {
		return fmt.Errorf("set the role of %s on %s: %w", agent, id, err)
	}
	t, was, err := o.Tasks.SetRole(ctx, id, agent, role)
	if err != nil {
		return err
	}
	set := t.Roles[agent]
	if was == set {
		return nil
	}
	registered := o.registeredRole(agent)
	before := t.Clone()
	if was == "" {
		delete(before.Roles, agent)
	} else {
		before.Roles[agent] = was
	}
	from, to := domain.RoleOn(before, agent, registered), domain.RoleOn(t, agent, registered)
	summary := fmt.Sprintf("%s's role on %s: %s -> %s", agent, id, from, to)
	switch {
	case to.ReadOnly() && !from.ReadOnly():
		summary += "; it changes no files from now on, and a turn of its already running may only read and reply"
	case from.ReadOnly() && !to.ReadOnly():
		summary += "; from its next turn it may write as far as its settings let it"
	}
	o.Events.emit(ctx, domain.EvtReviewMode, id, domain.HumanAgentID, summary,
		map[string]string{"change": "role", "agent": string(agent), "role": string(set),
			"from": string(from), "to": string(to)})
	// An observer's review counts for nothing, so a role decides whose
	// reviews pass a gate.
	o.gatesMoved(ctx, id)
	return nil
}
