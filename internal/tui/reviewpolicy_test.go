package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
)

// The fake keeps a policy or a role on its own copy of the task, as the
// service stores it, so the screen reloading the tasks shows it.

func (f *fakeService) SetReviewPolicy(_ context.Context, id domain.TaskID, p domain.ReviewPolicy) error {
	f.record("SetReviewPolicy")
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.tasks {
		if t.ID == id {
			t.Review = p.Clone()
			return nil
		}
	}
	return fmt.Errorf("no task %s", id)
}

func (f *fakeService) SetRole(_ context.Context, id domain.TaskID, agent domain.AgentID, role domain.AgentRole) error {
	f.record("SetRole")
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.tasks {
		if t.ID == id {
			if t.Roles == nil {
				t.Roles = map[domain.AgentID]domain.AgentRole{}
			}
			t.Roles[agent] = role
			return nil
		}
	}
	return fmt.Errorf("no task %s", id)
}

// runAction runs a command's work and the reload an action's result asks
// for, as the program would.
func runAction(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			m = runAction(t, m, c)
		}
	case actionResultMsg, tasksLoadedMsg:
		next, more := m.Update(msg)
		m = runAction(t, next.(Model), more)
	}
	return m
}

// policyModel is the fixture with a service that holds the same task.
func policyModel() (*fakeService, Model) {
	svc := newFakeService()
	task := fixtureTask()
	task.Review = domain.DefaultReviewPolicy()
	svc.tasks = []*domain.Task{task}
	m := populatedModel(svc)
	m.tasks = []*domain.Task{task.Clone()}
	return svc, m
}

// TestTheReviewPolicyVerbs: :reviewers adds and removes a reviewer,
// :review-policy sets the approvals and the human's, :role gives an agent a
// role on the task; each acts on the selected task or the one named first,
// keeps what it does not change, and reaches the service.
func TestTheReviewPolicyVerbs(t *testing.T) {
	svc, m := policyModel()

	next, cmd := m.runCommand("reviewers add codex")
	m = runAction(t, next, cmd)
	if got := svc.tasks[0].Review; svc.callCount("SetReviewPolicy") != 1 ||
		!slices.Equal(got.Reviewers, []domain.AgentID{"codex"}) || got.Required != 1 || got.Scope != "changes" {
		t.Fatalf("reviewers add: %d calls, policy %+v", svc.callCount("SetReviewPolicy"), got)
	}
	if !strings.Contains(m.statusLine, "set_review_policy ok for TASK-001") {
		t.Errorf("status %q", m.statusLine)
	}

	next, cmd = m.runCommand("review-policy required=2 human=yes")
	m = runAction(t, next, cmd)
	if got := svc.tasks[0].Review; got.Required != 2 || !got.Human || !slices.Equal(got.Reviewers, []domain.AgentID{"codex"}) {
		t.Fatalf("review-policy keeps the reviewers and sets the rest: %+v", got)
	}

	next, cmd = m.runCommand("review-policy task-1 human=off")
	m = runAction(t, next, cmd)
	if got := svc.tasks[0].Review; got.Human || got.Required != 2 {
		t.Fatalf("the task can be named first, in any case: %+v", got)
	}

	next, cmd = m.runCommand("reviewers TASK-001 remove codex")
	m = runAction(t, next, cmd)
	if got := svc.tasks[0].Review; len(got.Reviewers) != 0 || svc.callCount("SetReviewPolicy") != 4 {
		t.Fatalf("reviewers remove: %+v", got)
	}

	next, cmd = m.runCommand("role codex reviewer")
	m = runAction(t, next, cmd)
	if svc.callCount("SetRole") != 1 || svc.tasks[0].Roles["codex"] != domain.RoleReviewer {
		t.Fatalf("role: %d calls, roles %v", svc.callCount("SetRole"), svc.tasks[0].Roles)
	}
	// The reloaded task shows the role in the roster and the inspector.
	codex, _ := m.agentByID("codex")
	if got := m.roleOn(codex); got != domain.RoleReviewer {
		t.Errorf("the roster reads codex as %s on the task", got)
	}

	next, _ = m.runCommand("reviewers")
	if !strings.Contains(next.statusLine, "TASK-001 review: required 2, reviewers auto, human no, scope changes") {
		t.Errorf(":reviewers alone shows the policy: %q", next.statusLine)
	}
	next, _ = m.runCommand("review-policy")
	if !strings.Contains(next.statusLine, "required 2") {
		t.Errorf(":review-policy alone shows the policy: %q", next.statusLine)
	}
}

// TestTheReviewPolicyVerbsRefuseBadArguments: what the verbs cannot read,
// or what the task cannot take, is said in the status line and reaches no
// service; a refusal from the service is shown.
func TestTheReviewPolicyVerbsRefuseBadArguments(t *testing.T) {
	svc, m := policyModel()
	for _, tc := range []struct{ in, says string }{
		{"reviewers add ghost", "ghost does not take part in TASK-001"},
		{"reviewers remove codex", "codex is not among TASK-001's reviewers (auto)"},
		{"reviewers frob codex", "usage: reviewers [task] add|remove <agent>"},
		{"reviewers add", "usage: reviewers"},
		{"reviewers add a b", "usage: reviewers"},
		{"review-policy required=-1", "required is a number of approvals, 0 or more"},
		{"review-policy required=two", "required is a number of approvals"},
		{"review-policy human=maybe", `human is yes or no: "maybe"`},
		{"review-policy quorum=2", "usage: review-policy"},
		{"review-policy required", "usage: review-policy"},
		{"role codex boss", `a task's role is implementer, reviewer or observer, got "boss"`},
		{"role codex authority", "authority is not a role a task gives"},
		{"role ghost reviewer", "ghost does not take part in TASK-001"},
		{"role codex", "usage: role"},
		{"role TASK-9 codex reviewer", "no such task: TASK-009"},
		{"role TASK-x codex reviewer", "TASK-x is not a task id"},
	} {
		next, cmd := m.runCommand(tc.in)
		if cmd != nil || !strings.Contains(next.statusLine, tc.says) {
			t.Errorf("%q: status %q (a command: %v)", tc.in, next.statusLine, cmd != nil)
		}
	}
	if n := svc.callCount("SetReviewPolicy") + svc.callCount("SetRole"); n != 0 {
		t.Errorf("a bad argument reached the service %d times", n)
	}

	none := populatedModel(svc)
	none.currentTaskID = ""
	if next, cmd := none.runCommand("role codex reviewer"); cmd != nil || !strings.Contains(next.statusLine, "no task selected") {
		t.Errorf("no task: %q", next.statusLine)
	}

	svc.tasks = nil // the service no longer has the task
	next, cmd := m.runCommand("role codex observer")
	m = runAction(t, next, cmd)
	if svc.callCount("SetRole") != 1 || !strings.Contains(m.statusLine, "no task TASK-001") {
		t.Errorf("the service's refusal is shown: %q", m.statusLine)
	}
}

// TestARoleOnTheTaskIsWhatTheScreenShows: the roster, the inspector and
// the focused view read an agent's role on the selected task, narrowed by
// the task's own; an authority holding a read-only role is shown as the
// authority and read-only.
func TestARoleOnTheTaskIsWhatTheScreenShows(t *testing.T) {
	m := populatedModel(newFakeService())
	task := m.currentTask()
	task.Roles = map[domain.AgentID]domain.AgentRole{"codex": domain.RoleObserver, "opus": domain.RoleReviewer}
	codex, _ := m.agentByID("codex")
	opus, _ := m.agentByID("opus")
	if got := m.roleOn(codex); got != domain.RoleObserver {
		t.Errorf("codex on the task: %s", got)
	}
	if got := m.roleOn(opus); got != domain.RoleAuthority {
		t.Errorf("the authority is shown as the authority: %s", got)
	}
	for _, a := range []domain.Agent{codex, opus} {
		lines := plainLines(m.agentInspectorLines(agentIdent{agent: a}, 60))
		if !strings.Contains(lines, "READ-ONLY") || strings.Contains(lines, "MAY IMPLEMENT") {
			t.Errorf("%s is read-only on the task:\n%s", a.ID, lines)
		}
	}
	task.Roles = nil
	if lines := plainLines(m.agentInspectorLines(agentIdent{agent: codex}, 60)); !strings.Contains(lines, "MAY IMPLEMENT") {
		t.Errorf("an implementer may implement:\n%s", lines)
	}
}

// TestAChangeOfPolicyOrRoleRereadsTheTasks: the task record holds both, so
// the ReviewMode event a change emits has the tasks read again; one about
// the review mode does not.
func TestAChangeOfPolicyOrRoleRereadsTheTasks(t *testing.T) {
	m := populatedModel(newFakeService())
	for _, change := range []string{"policy", "role"} {
		_, asked, _ := m.applyEvent(domain.Event{Type: domain.EvtReviewMode, TaskID: "TASK-002",
			Details: map[string]string{"change": change}})
		if asked&readTasks == 0 || asked&readReview == 0 {
			t.Errorf("a %s change: asked %b", change, asked)
		}
	}
	if _, asked, _ := m.applyEvent(domain.Event{Type: domain.EvtReviewMode, TaskID: "TASK-002"}); asked&readTasks != 0 {
		t.Errorf("a review mode change reads no task: asked %b", asked)
	}
}

// TestRecruitingAnObserver: :recruit takes the observer word.
func TestRecruitingAnObserver(t *testing.T) {
	m := populatedModel(teamService())
	in, err := m.parseRecruit("codex gpt-6 watcher observer")
	if err != nil || in.Role != domain.RoleObserver || in.Name != "watcher" {
		t.Errorf("parsed %+v %v", in, err)
	}
}
