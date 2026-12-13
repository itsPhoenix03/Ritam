package orchestrator_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// roleTeam lists a team's agents with the roles they were registered with,
// as the agent gateway does.
type roleTeam map[domain.AgentID]domain.AgentRole

func (r roleTeam) Statuses() []domain.Agent {
	out := make([]domain.Agent, 0, len(r))
	for id, role := range r {
		out = append(out, domain.Agent{ID: id, Role: role})
	}
	return out
}

// roleTask has an authority, a reviewer, an observer and an implementer.
func roleTask() *domain.Task {
	return &domain.Task{ID: "TASK-001", AuthorityAgent: "opus", State: domain.TaskDeliberating,
		Participants: []domain.AgentID{"opus", "rev", "obs", "codex"}}
}

func roleAuthority() *orchestrator.AuthorityManager {
	a := orchestrator.NewAuthorityManager()
	a.Team = roleTeam{"opus": domain.RoleAuthority, "rev": domain.RoleReviewer,
		"obs": domain.RoleObserver, "codex": domain.RoleImplementer}
	return a
}

// kindOf is the kind of the violation err is, "" when it is none.
func kindOf(t *testing.T, err error) orchestrator.ViolationKind {
	t.Helper()
	if err == nil {
		return ""
	}
	var v *orchestrator.Violation
	if !errors.As(err, &v) {
		t.Fatalf("not a violation: %v", err)
	}
	return v.Kind
}

// TestReviewerCannotSendImplementationResult: a reviewer changes no files,
// so it has no implementation result to report. Its IMPLEMENTATION_RESULT is
// refused the way an authority violation is: never delivered, reported as
// an AuthorityViolation event of kind ROLE_VIOLATION, and the reviewer is
// told what to send instead. Its REVIEW still goes through.
func TestReviewerCannotSendImplementationResult(t *testing.T) {
	r := newRosterRig(t) // sonnet-1 is the task's reviewer
	ctx := context.Background()
	if _, err := r.h.orch.HandleOutboundForTest(ctx, r.task.ID, ports.Outbound{AgentID: "sonnet-1",
		Message: domain.Message{ToAgent: "opus-1", Type: domain.MsgImplementationResult, Content: "Fixed it."}}); err != nil {
		t.Fatal(err)
	}
	if n := len(r.opus.deliveries()); n != 0 {
		t.Fatalf("a reviewer's IMPLEMENTATION_RESULT must not be delivered, got %d deliveries", n)
	}
	events := r.h.eventsFor(domain.EvtAuthorityViolation, r.task.ID)
	if len(events) != 1 || events[0].Details["kind"] != string(orchestrator.ViolationRole) ||
		events[0].Details["messageType"] != string(domain.MsgImplementationResult) {
		t.Fatalf("want one AuthorityViolation of kind ROLE_VIOLATION, got %+v", events)
	}
	got := r.sonnet.deliveries()
	if len(got) != 1 || !domain.FromOrchestrator(&got[0]) ||
		got[0].Metadata[domain.MetaViolation] != string(orchestrator.ViolationRole) {
		t.Fatalf("the reviewer must be told of the refusal, got %+v", got)
	}
	for _, want := range []string{"REVIEWER", "may not send IMPLEMENTATION_RESULT", "instead", "send a REVIEW"} {
		if !strings.Contains(got[0].Content, want) {
			t.Errorf("the notice must say %q:\n%s", want, got[0].Content)
		}
	}
	history, _ := r.h.store.Messages.ListByTask(ctx, r.task.ID)
	for _, m := range history {
		if m.Type == domain.MsgImplementationResult {
			t.Errorf("the refused message was recorded: %+v", m)
		}
	}

	r.sonnet.finish()
	if _, err := r.h.orch.HandleOutboundForTest(ctx, r.task.ID, ports.Outbound{AgentID: "sonnet-1",
		Message: domain.Message{ToAgent: "opus-1", Type: domain.MsgReview, Content: "Looks right.",
			Metadata: map[string]string{domain.MetaVerdict: "approve"}}}); err != nil {
		t.Fatal(err)
	}
	if got := r.opus.deliveries(); len(got) != 1 || got[0].Type != domain.MsgReview {
		t.Errorf("a reviewer's REVIEW must be delivered, got %+v", got)
	}
}

// TestObserverOnlyInformational: an observer informs and reports progress,
// and asks only the human. Everything else it might send is refused, and
// told what it may send instead -- never a REVIEW, which it may not send
// either. Its ERROR is accepted, as anyone's is.
func TestObserverOnlyInformational(t *testing.T) {
	auth := roleAuthority()
	for _, tc := range []struct {
		typ  domain.MessageType
		to   domain.AgentID
		want orchestrator.ViolationKind
	}{
		{domain.MsgInformation, "codex", ""},
		{domain.MsgInformation, domain.BroadcastAgentID, ""},
		{domain.MsgStatusUpdate, "opus", ""},
		{domain.MsgQuestion, domain.HumanAgentID, ""},
		{domain.MsgError, "opus", ""},
		{domain.MsgQuestion, "codex", orchestrator.ViolationRole},
		{domain.MsgQuestion, "opus", orchestrator.ViolationRole},
		{domain.MsgQuestion, domain.BroadcastAgentID, orchestrator.ViolationRole},
		{domain.MsgAnswer, "opus", orchestrator.ViolationRole},
		{domain.MsgProposal, "opus", orchestrator.ViolationRole},
		{domain.MsgReview, "opus", orchestrator.ViolationRole},
		{domain.MsgChallenge, "opus", orchestrator.ViolationRole},
		{domain.MsgImplementationResult, "opus", orchestrator.ViolationRole},
		{domain.MsgTestResult, "opus", orchestrator.ViolationRole},
		{domain.MsgApprove, "opus", orchestrator.ViolationAuthority},
		{domain.MsgDelegate, "codex", orchestrator.ViolationAuthority},
		{domain.MsgFinalDecision, domain.BroadcastAgentID, orchestrator.ViolationAuthority},
	} {
		err := auth.Authorize(roleTask(), &domain.Message{FromAgent: "obs", ToAgent: tc.to, Type: tc.typ})
		if got := kindOf(t, err); got != tc.want {
			t.Errorf("observer %s to %s: %q, want %q (%v)", tc.typ, tc.to, got, tc.want, err)
			continue
		}
		if err == nil {
			continue
		}
		var v *orchestrator.Violation
		errors.As(err, &v)
		if !strings.Contains(v.Reason, "instead") && !strings.Contains(v.Reason, "to=human") {
			t.Errorf("observer %s to %s: the refusal must say what to send instead: %q", tc.typ, tc.to, v.Reason)
		}
		// The refused type is named first; what follows must point only at
		// types the observer may send.
		if _, alt, ok := strings.Cut(v.Reason, "instead"); ok &&
			(strings.Contains(alt, "REVIEW") || strings.Contains(alt, "PROPOSAL") || strings.Contains(alt, "ANSWER")) {
			t.Errorf("observer %s: pointed at a type it may not send: %q", tc.typ, v.Reason)
		}
	}
}

// TestAnObserversQuestionGoesToTheHumanOnly, through the bus: to another
// agent it is refused, reported and explained; to the human it is recorded.
func TestAnObserversQuestionGoesToTheHumanOnly(t *testing.T) {
	r := newRoleRig(t)
	ctx := context.Background()
	if _, err := r.h.orch.HandleOutboundForTest(ctx, r.task.ID, ports.Outbound{AgentID: "watch-1",
		Message: domain.Message{ToAgent: "codex-1", Type: domain.MsgQuestion, Content: "Why this file?"}}); err != nil {
		t.Fatal(err)
	}
	if n := len(r.codex.deliveries()); n != 0 {
		t.Fatalf("an observer's QUESTION to an agent must not be delivered, got %d", n)
	}
	events := r.h.eventsFor(domain.EvtAuthorityViolation, r.task.ID)
	if len(events) != 1 || events[0].Details["kind"] != string(orchestrator.ViolationRole) {
		t.Fatalf("want one ROLE_VIOLATION, got %+v", events)
	}
	got := r.watch.deliveries()
	if len(got) != 1 || !strings.Contains(got[0].Content, "to the human only") ||
		!strings.Contains(got[0].Content, "to=human") {
		t.Fatalf("the observer must be told to ask the human: %+v", got)
	}

	r.watch.finish()
	if _, err := r.h.orch.HandleOutboundForTest(ctx, r.task.ID, ports.Outbound{AgentID: "watch-1",
		Message: domain.Message{ToAgent: domain.HumanAgentID, Type: domain.MsgQuestion, Content: "Why this file?"}}); err != nil {
		t.Fatal(err)
	}
	history, _ := r.h.store.Messages.ListByTask(ctx, r.task.ID)
	asked := false
	for _, m := range history {
		asked = asked || m.FromAgent == "watch-1" && m.ToAgent == domain.HumanAgentID && m.Type == domain.MsgQuestion
	}
	if !asked {
		t.Error("an observer's QUESTION to the human must be recorded")
	}
	if n := len(r.h.eventsFor(domain.EvtAuthorityViolation, r.task.ID)); n != 1 {
		t.Errorf("the question to the human must not be refused: %d violations", n)
	}
}

// TestAnAuthorityAndAnImplementerSendWhatTheyAlwaysCould: what the task's
// authority and an implementer may send is what it was before roles were
// enforced, which is what an authority manager with no team decides. The
// task's authority sends everything whatever its role.
func TestAnAuthorityAndAnImplementerSendWhatTheyAlwaysCould(t *testing.T) {
	before, now := orchestrator.NewAuthorityManager(), roleAuthority()
	now.Team = roleTeam{"opus": domain.RoleAuthority, "codex": domain.RoleImplementer, "lead": domain.RoleAuthority}
	task := roleTask()
	task.Participants = append(task.Participants, "lead")
	for _, from := range []domain.AgentID{"opus", "codex", "lead"} {
		for _, typ := range domain.AllMessageTypes() {
			m := func() *domain.Message { return &domain.Message{FromAgent: from, ToAgent: "rev", Type: typ} }
			if a, b := kindOf(t, before.Authorize(task, m())), kindOf(t, now.Authorize(task, m())); a != b {
				t.Errorf("%s sending %s: %q now, %q before", from, typ, b, a)
			}
		}
	}

	// A reviewer or an observer that holds the task's authority decides.
	// What only the orchestrator sends it may not send, as no agent may.
	for _, holder := range []domain.AgentID{"rev", "obs"} {
		task := roleTask()
		task.AuthorityAgent = holder
		for _, typ := range domain.AllMessageTypes() {
			err := roleAuthority().Authorize(task, &domain.Message{FromAgent: holder, ToAgent: "codex", Type: typ})
			if typ.OrchestratorOnly() {
				if kind := kindOf(t, err); kind != orchestrator.ViolationRole {
					t.Errorf("%s, the authority, sending %s: %q, want ROLE_VIOLATION", holder, typ, kind)
				}
			} else if err != nil {
				t.Errorf("%s, the authority, sending %s: %v", holder, typ, err)
			}
		}
	}
}

// TestAnUnknownRoleIsAnImplementer: an agent whose role is unknown, unset,
// or not listed at all is treated as an implementer: it may report a
// result, and it still may not decide.
func TestAnUnknownRoleIsAnImplementer(t *testing.T) {
	task := roleTask()
	for name, team := range map[string]orchestrator.TeamLister{
		"unknown role": roleTeam{"codex": "BOSS"},
		"unset role":   roleTeam{"codex": ""},
		"not listed":   roleTeam{"opus": domain.RoleAuthority},
		"no team":      nil,
	} {
		auth := orchestrator.NewAuthorityManager()
		auth.Team = team
		if got := auth.RoleOf(task, "codex"); got != domain.RoleImplementer {
			t.Errorf("%s: RoleOf = %q, want IMPLEMENTER", name, got)
		}
		if err := auth.Authorize(task, &domain.Message{FromAgent: "codex", ToAgent: "opus", Type: domain.MsgImplementationResult}); err != nil {
			t.Errorf("%s: an implementer reports its result: %v", name, err)
		}
		err := auth.Authorize(task, &domain.Message{FromAgent: "codex", ToAgent: "opus", Type: domain.MsgApprove})
		if got := kindOf(t, err); got != orchestrator.ViolationAuthority {
			t.Errorf("%s: an implementer may not approve: %q", name, got)
		}
	}
	// A lower-case role in the team's list is that role, not an unknown one.
	auth := orchestrator.NewAuthorityManager()
	auth.Team = roleTeam{"rev": "reviewer"}
	if got := auth.RoleOf(roleTask(), "rev"); got != domain.RoleReviewer {
		t.Errorf("RoleOf(reviewer) = %q", got)
	}
}

// TestTheRoleCheckFollowsStateAndIdentityAndPrecedesVerdictAndRouting: a
// paused task and a sender that is not a participant are refused for that,
// as before; a role refusal comes before the verdict and the recipient are
// looked at, so a message the role forbids is refused for its role
// whatever else is wrong with it. The human and the orchestrator are not
// limited by any role.
func TestTheRoleCheckFollowsStateAndIdentityAndPrecedesVerdictAndRouting(t *testing.T) {
	auth := roleAuthority()
	paused := roleTask()
	paused.State = domain.TaskPaused
	for _, tc := range []struct {
		name string
		task *domain.Task
		m    domain.Message
		want orchestrator.ViolationKind
	}{
		{"paused", paused, domain.Message{FromAgent: "rev", ToAgent: "opus", Type: domain.MsgImplementationResult},
			orchestrator.ViolationState},
		{"not a participant", roleTask(), domain.Message{FromAgent: "stranger", ToAgent: "opus", Type: domain.MsgTestResult},
			orchestrator.ViolationIdentity},
		{"bad verdict", roleTask(), domain.Message{FromAgent: "obs", ToAgent: "opus", Type: domain.MsgReview,
			Metadata: map[string]string{domain.MetaVerdict: "maybe"}}, orchestrator.ViolationRole},
		{"unknown recipient", roleTask(), domain.Message{FromAgent: "rev", ToAgent: "nobody", Type: domain.MsgTestResult},
			orchestrator.ViolationRole},
		{"observer asks a stranger", roleTask(), domain.Message{FromAgent: "obs", ToAgent: "nobody", Type: domain.MsgQuestion},
			orchestrator.ViolationRole},
		{"reviewer approves", roleTask(), domain.Message{FromAgent: "rev", ToAgent: "opus", Type: domain.MsgApprove},
			orchestrator.ViolationAuthority},
		{"reviewer reviews", roleTask(), domain.Message{FromAgent: "rev", ToAgent: "codex", Type: domain.MsgReview,
			Metadata: map[string]string{domain.MetaVerdict: "lgtm"}}, ""},
		{"reviewer asks an agent", roleTask(), domain.Message{FromAgent: "rev", ToAgent: "codex", Type: domain.MsgQuestion}, ""},
		{"human", roleTask(), domain.Message{FromAgent: domain.HumanAgentID, ToAgent: "obs", Type: domain.MsgImplement}, ""},
		{"orchestrator", roleTask(), domain.Message{FromAgent: domain.OrchestratorID, ToAgent: "rev", Type: domain.MsgError}, ""},
	} {
		m := tc.m
		if got := kindOf(t, auth.Authorize(tc.task, &m)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}

	// The reviewer refused APPROVE is told the reviewer's way to agree.
	err := auth.Authorize(roleTask(), &domain.Message{FromAgent: "rev", ToAgent: "opus", Type: domain.MsgApprove})
	var v *orchestrator.Violation
	if !errors.As(err, &v) || !strings.Contains(v.Reason, "REVIEW with verdict=approve") {
		t.Errorf("the reviewer's alternative: %v", err)
	}
	// The reviewer refused TEST_RESULT is told what to send instead.
	err = auth.Authorize(roleTask(), &domain.Message{FromAgent: "rev", ToAgent: "opus", Type: domain.MsgTestResult})
	if !errors.As(err, &v) || !strings.Contains(v.Reason, "; instead, a reviewer changes no files") {
		t.Errorf("the reviewer's TEST_RESULT alternative: %v", err)
	}
}

// TestAnObserverIsShownAnInformationHeaderWhenItsReplyIsUnreadable: the
// header a malformed-reply notice shows is one the agent may send. An
// observer owing an answer is shown INFORMATION, and a reviewer ANSWER.
func TestAnObserverIsShownAnInformationHeaderWhenItsReplyIsUnreadable(t *testing.T) {
	r := newRoleRig(t)
	ctx := context.Background()
	for _, to := range []domain.AgentID{"watch-1", "sonnet-1"} {
		if _, err := r.h.orch.HandleOutboundForTest(ctx, r.task.ID, ports.Outbound{AgentID: "codex-1",
			Message: domain.Message{ToAgent: to, Type: domain.MsgQuestion, Content: "Seen anything odd?"}}); err != nil {
			t.Fatal(err)
		}
	}
	for agent, want := range map[*promptAgent]string{r.watch: "type=INFORMATION to=codex-1", r.sonnet: "type=ANSWER to=codex-1"} {
		agent.finish()
		if _, err := r.h.orch.HandleOutboundForTest(ctx, r.task.ID, ports.Outbound{AgentID: agent.id,
			Err: malformed(string(agent.id) + " replied without a header")}); err != nil {
			t.Fatal(err)
		}
		got := agent.deliveries()
		if len(got) != 2 || !strings.Contains(got[1].Content, want) {
			t.Errorf("%s must be shown %q: %+v", agent.id, want, got)
		}
	}
}

type roleRig struct {
	h                          *harness
	task                       *domain.Task
	opus, sonnet, watch, codex *promptAgent
}

// newRoleRig is a team of every role: opus-1 the authority, sonnet-1 a
// reviewer, watch-1 an observer and codex-1 an implementer.
func newRoleRig(t *testing.T) *roleRig {
	t.Helper()
	r := &roleRig{opus: newPromptAgent("opus-1"), sonnet: newPromptAgent("sonnet-1"),
		watch: newPromptAgent("watch-1"), codex: newPromptAgent("codex-1")}
	gw := newGateway()
	gw.add(r.opus, domain.RoleAuthority)
	gw.add(r.sonnet, domain.RoleReviewer)
	gw.add(r.watch, domain.RoleObserver)
	gw.add(r.codex, domain.RoleImplementer)
	r.h = newHarness(t, defaultLimits(), time.Minute, gw)
	r.task = createTask(t, r.h, "opus-1", "opus-1", "sonnet-1", "watch-1", "codex-1")
	for _, a := range []*promptAgent{r.opus, r.sonnet, r.watch, r.codex} {
		_ = a.Start(context.Background())
	}
	r.h.orch.OpenInbox(r.task.ID)
	return r
}
