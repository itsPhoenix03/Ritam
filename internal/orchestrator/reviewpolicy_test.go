package orchestrator_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// roleEvents are the ReviewMode events that record a change of role on
// task id.
func roleEvents(h *harness, id domain.TaskID) []domain.Event {
	var out []domain.Event
	for _, e := range h.eventsFor(domain.EvtReviewMode, id) {
		if e.Details["change"] == "role" {
			out = append(out, e)
		}
	}
	return out
}

// finish marks task id cancelled, as the end of a run leaves it.
func finish(t *testing.T, h *harness, id domain.TaskID) {
	t.Helper()
	cur, err := h.store.Tasks.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	cur.State = domain.TaskCancelled
	if err := h.store.Tasks.Update(context.Background(), cur); err != nil {
		t.Fatal(err)
	}
}

// TestSetRoleEmitsEvent: the human makes an implementer a reviewer on a
// running task. The task keeps the role, a ReviewMode event says who plays
// what before and after and that a running turn may only read and reply,
// and the bus at once refuses the implementation result a reviewer has no
// business sending. Setting the same role again changes and records
// nothing; giving the implementer its role back is recorded too.
func TestSetRoleEmitsEvent(t *testing.T) {
	r := newRoleRig(t)
	ctx := context.Background()
	if err := r.h.orch.SetRole(ctx, r.task.ID, "codex-1", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	got, _ := r.h.store.Tasks.Get(ctx, r.task.ID)
	if got.Roles["codex-1"] != domain.RoleReviewer {
		t.Fatalf("roles = %v", got.Roles)
	}
	events := roleEvents(r.h, r.task.ID)
	if len(events) != 1 {
		t.Fatalf("want one role event, got %+v", events)
	}
	e := events[0]
	if e.AgentID != domain.HumanAgentID || e.Details["agent"] != "codex-1" || e.Details["role"] != "REVIEWER" ||
		e.Details["from"] != "IMPLEMENTER" || e.Details["to"] != "REVIEWER" ||
		!strings.Contains(e.Summary, "codex-1's role on "+string(r.task.ID)+": IMPLEMENTER -> REVIEWER") ||
		!strings.Contains(e.Summary, "may only read and reply") {
		t.Fatalf("event %+v", e)
	}

	if _, err := r.h.orch.HandleOutboundForTest(ctx, r.task.ID, ports.Outbound{AgentID: "codex-1",
		Message: domain.Message{ToAgent: "opus-1", Type: domain.MsgImplementationResult, Content: "Fixed it."}}); err != nil {
		t.Fatal(err)
	}
	v := r.h.eventsFor(domain.EvtAuthorityViolation, r.task.ID)
	if len(v) != 1 || v[0].Details["kind"] != string(orchestrator.ViolationRole) {
		t.Fatalf("a reviewer on the task may not report an implementation: %+v", v)
	}
	if n := len(r.opus.deliveries()); n != 0 {
		t.Fatalf("the refused result was delivered: %d", n)
	}

	if err := r.h.orch.SetRole(ctx, r.task.ID, "codex-1", "reviewer"); err != nil {
		t.Fatal(err)
	}
	if n := len(roleEvents(r.h, r.task.ID)); n != 1 {
		t.Fatalf("the same role again is no change: %d events", n)
	}
	if err := r.h.orch.SetRole(ctx, r.task.ID, "codex-1", domain.RoleImplementer); err != nil {
		t.Fatal(err)
	}
	events = roleEvents(r.h, r.task.ID)
	if len(events) != 2 || events[1].Details["from"] != "REVIEWER" || events[1].Details["to"] != "IMPLEMENTER" ||
		!strings.Contains(events[1].Summary, "from its next turn") {
		t.Fatalf("events %+v", events)
	}
}

// TestSetRoleRefusesWhatItCannotGive: a task's role is never the authority,
// never one the agent was not registered with or narrower, never for an
// agent not on the task and never on a finished task. Nothing is stored
// or recorded.
func TestSetRoleRefusesWhatItCannotGive(t *testing.T) {
	r := newRoleRig(t)
	ctx := context.Background()
	for _, tc := range []struct {
		agent domain.AgentID
		role  domain.AgentRole
		want  string
	}{
		{"codex-1", domain.RoleAuthority, "hand the task's authority over instead"},
		{"sonnet-1", "authority", "hand the task's authority over instead"},
		{"codex-1", "BOSS", "implementer, reviewer or observer"},
		{"codex-1", "", "implementer, reviewer or observer"},
		{"sonnet-1", domain.RoleImplementer, "never widen it"},
		{"watch-1", domain.RoleReviewer, "never widen it"},
		{"watch-1", domain.RoleImplementer, "never widen it"},
		{"ghost", domain.RoleReviewer, "does not take part in the task"},
		{domain.HumanAgentID, domain.RoleObserver, "does not take part in the task"},
	} {
		err := r.h.orch.SetRole(ctx, r.task.ID, tc.agent, tc.role)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s as %q: %v, want %q", tc.agent, tc.role, err, tc.want)
		}
	}
	// An agent registered as an authority may be narrowed on the task: it
	// then changes no files there, as a registered reviewer holding the
	// task's authority does not, while what it may send is still the
	// task's authority's (Authorize decides that from AuthorityAgent).
	if err := r.h.orch.SetRole(ctx, r.task.ID, "opus-1", domain.RoleReviewer); err != nil {
		t.Fatalf("narrowing a registered authority: %v", err)
	}
	got, _ := r.h.store.Tasks.Get(ctx, r.task.ID)
	if len(got.Roles) != 1 || got.Roles["opus-1"] != domain.RoleReviewer {
		t.Fatalf("roles = %v", got.Roles)
	}
	if got := domain.RoleOn(got, "opus-1", domain.RoleAuthority); got != domain.RoleReviewer {
		t.Errorf("RoleOn = %s", got)
	}
	if err := r.h.orch.Authority.Authorize(got, &domain.Message{FromAgent: "opus-1", ToAgent: domain.BroadcastAgentID,
		Type: domain.MsgFinalDecision}); err != nil {
		t.Errorf("the task's authority still decides: %v", err)
	}

	finish(t, r.h, r.task.ID)
	err := r.h.orch.SetRole(ctx, r.task.ID, "codex-1", domain.RoleObserver)
	if err == nil || !strings.Contains(err.Error(), "the task is CANCELLED") {
		t.Fatalf("a finished task: %v", err)
	}
	if n := len(roleEvents(r.h, r.task.ID)); n != 1 {
		t.Fatalf("refusals are not recorded: %d role events", n)
	}
}

// TestATaskIsCreatedWithItsRoles: the roles asked for at creation are
// kept and recorded with the task; the same refusals as SetRole apply,
// and a refused task is never created.
func TestATaskIsCreatedWithItsRoles(t *testing.T) {
	r := newRoleRig(t)
	ctx := context.Background()
	in := func(roles map[domain.AgentID]domain.AgentRole) ports.CreateTaskInput {
		return ports.CreateTaskInput{Title: "t", Authority: "opus-1",
			Participants: []domain.AgentID{"opus-1", "sonnet-1", "watch-1", "codex-1"}, Roles: roles}
	}
	task, err := r.h.orch.CreateTask(ctx, in(map[domain.AgentID]domain.AgentRole{
		"codex-1": "reviewer", "sonnet-1": domain.RoleObserver}))
	if err != nil {
		t.Fatal(err)
	}
	if task.Roles["codex-1"] != domain.RoleReviewer || task.Roles["sonnet-1"] != domain.RoleObserver || len(task.Roles) != 2 {
		t.Fatalf("roles = %v", task.Roles)
	}
	created := r.h.eventsFor(domain.EvtTaskCreated, task.ID)
	if len(created) != 1 || created[0].Details["roles"] != "codex-1=REVIEWER,sonnet-1=OBSERVER" ||
		created[0].Details["review"] != domain.DefaultReviewPolicy().Summary() {
		t.Fatalf("created %+v", created)
	}

	before, _ := r.h.store.Tasks.List(ctx)
	for _, tc := range []struct {
		roles map[domain.AgentID]domain.AgentRole
		want  string
	}{
		{map[domain.AgentID]domain.AgentRole{"codex-1": domain.RoleAuthority}, "hand the task's authority over instead"},
		{map[domain.AgentID]domain.AgentRole{"sonnet-1": domain.RoleImplementer}, "never widen it"},
		{map[domain.AgentID]domain.AgentRole{"ghost": domain.RoleReviewer}, "does not take part in the task"},
		{map[domain.AgentID]domain.AgentRole{"codex-1": "BOSS"}, "implementer, reviewer or observer"},
	} {
		if _, err := r.h.orch.CreateTask(ctx, in(tc.roles)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.roles, err, tc.want)
		}
	}
	if after, _ := r.h.store.Tasks.List(ctx); len(after) != len(before) {
		t.Fatalf("a refused task was created: %d tasks, had %d", len(after), len(before))
	}
}

// TestATaskIsCreatedWithItsReviewPolicy: a task asked for with no policy
// gets the default one; one asked for with a policy keeps it, its scope
// defaulted; a policy naming a reviewer not on the task, or asking for a
// negative number of approvals, is refused.
func TestATaskIsCreatedWithItsReviewPolicy(t *testing.T) {
	r := newRoleRig(t)
	ctx := context.Background()
	got, _ := r.h.store.Tasks.Get(ctx, r.task.ID)
	if !samePolicy(got.Review, domain.DefaultReviewPolicy()) || got.Roles != nil {
		t.Fatalf("a task with no policy asked: %+v, roles %v", got.Review, got.Roles)
	}
	in := ports.CreateTaskInput{Title: "t", Authority: "opus-1", Participants: []domain.AgentID{"opus-1", "sonnet-1", "codex-1"},
		Review: &domain.ReviewPolicy{Required: 2, Reviewers: []domain.AgentID{"sonnet-1"}, Human: true}}
	task, err := r.h.orch.CreateTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	want := domain.ReviewPolicy{Required: 2, Reviewers: []domain.AgentID{"sonnet-1"}, Human: true, Scope: domain.ReviewScopeChanges}
	if !samePolicy(task.Review, want) {
		t.Fatalf("review = %+v", task.Review)
	}
	in.Review.Reviewers[0] = "codex-1"
	if task.Review.Reviewers[0] != "sonnet-1" {
		t.Fatal("the task shares its reviewers with the caller")
	}
	for _, p := range []domain.ReviewPolicy{
		{Required: 1, Reviewers: []domain.AgentID{"watch-1"}},
		{Required: -1},
		{Required: 1, Scope: "everything"},
	} {
		in.Review = &p
		if _, err := r.h.orch.CreateTask(ctx, in); err == nil || !strings.Contains(err.Error(), "review policy") {
			t.Errorf("%+v: %v", p, err)
		}
	}
}

// TestSetReviewPolicyIsRecorded: the human's change of a running task's
// policy is stored and recorded as a ReviewMode event with its facts; the
// same policy again records nothing; a bad policy and a finished task are
// refused.
func TestSetReviewPolicyIsRecorded(t *testing.T) {
	r := newRoleRig(t)
	ctx := context.Background()
	p := domain.ReviewPolicy{Required: 2, Reviewers: []domain.AgentID{"sonnet-1", "codex-1"}, Human: true}
	if err := r.h.orch.SetReviewPolicy(ctx, r.task.ID, p); err != nil {
		t.Fatal(err)
	}
	got, _ := r.h.store.Tasks.Get(ctx, r.task.ID)
	p.Scope = domain.ReviewScopeChanges
	if !samePolicy(got.Review, p) {
		t.Fatalf("review = %+v", got.Review)
	}
	events := r.h.eventsFor(domain.EvtReviewMode, r.task.ID)
	if len(events) != 1 {
		t.Fatalf("events %+v", events)
	}
	d := events[0].Details
	if d["change"] != "policy" || d["required"] != "2" || d["reviewers"] != "sonnet-1,codex-1" ||
		d["human"] != "true" || d["allowSelf"] != "false" || d["scope"] != "changes" ||
		events[0].Summary != string(r.task.ID)+" review policy: required 2, reviewers sonnet-1,codex-1, human yes, scope changes" {
		t.Fatalf("event %+v", events[0])
	}
	if err := r.h.orch.SetReviewPolicy(ctx, r.task.ID, p); err != nil {
		t.Fatal(err)
	}
	if n := len(r.h.eventsFor(domain.EvtReviewMode, r.task.ID)); n != 1 {
		t.Fatalf("the same policy again is no change: %d events", n)
	}
	// Who reviews is a change of its own.
	q := p.Clone()
	q.Reviewers = []domain.AgentID{"codex-1"}
	if err := r.h.orch.SetReviewPolicy(ctx, r.task.ID, q); err != nil {
		t.Fatal(err)
	}
	if events := r.h.eventsFor(domain.EvtReviewMode, r.task.ID); len(events) != 2 || events[1].Details["reviewers"] != "codex-1" {
		t.Fatalf("a change of reviewers alone: %+v", events)
	}
	p = q
	for _, bad := range []domain.ReviewPolicy{
		{Required: -1},
		{Required: 1, Reviewers: []domain.AgentID{"ghost"}},
		{Required: 1, Reviewers: []domain.AgentID{"codex-1", "codex-1"}},
	} {
		if err := r.h.orch.SetReviewPolicy(ctx, r.task.ID, bad); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	finish(t, r.h, r.task.ID)
	err := r.h.orch.SetReviewPolicy(ctx, r.task.ID, domain.ReviewPolicy{Required: 0})
	if err == nil || !strings.Contains(err.Error(), "the task is CANCELLED") {
		t.Fatalf("a finished task: %v", err)
	}
	got, _ = r.h.store.Tasks.Get(ctx, r.task.ID)
	if !samePolicy(got.Review, p) || len(r.h.eventsFor(domain.EvtReviewMode, r.task.ID)) != 2 {
		t.Fatalf("a refused change was kept: %+v", got.Review)
	}
}

// samePolicy reports whether two review policies ask for the same review.
func samePolicy(a, b domain.ReviewPolicy) bool {
	return a.Required == b.Required && slices.Equal(a.Reviewers, b.Reviewers) && a.AllowSelf == b.AllowSelf &&
		a.Human == b.Human && a.Scope == b.Scope
}
