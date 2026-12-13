package tui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// The palette verbs that change a running task's review policy and the
// roles its agents play on it: :reviewers, :review-policy and :role. Each
// acts on the selected task, or on the task named first ("TASK-7").

// The actions they report as done.
const (
	ActionSetReviewPolicy Action = "set_review_policy"
	ActionSetRole         Action = "set_role"
)

// taskArg takes a task id off the front of args when it starts with one
// ("TASK-7 add codex", "task-007 ..."), and the selected task otherwise.
// It returns the task and the rest of args.
func (m Model) taskArg(args string) (*domain.Task, string, error) {
	first, rest := splitVerb(strings.TrimSpace(args))
	if upper := strings.ToUpper(first); strings.HasPrefix(upper, "TASK-") {
		n, err := strconv.Atoi(strings.TrimPrefix(upper, "TASK-"))
		if err != nil || n <= 0 {
			return nil, "", fmt.Errorf("%s is not a task id", first)
		}
		id := domain.FormatTaskID(n)
		for _, t := range m.tasks {
			if t.ID == id {
				return t, rest, nil
			}
		}
		return nil, "", fmt.Errorf("no such task: %s", id)
	}
	if t := m.currentTask(); t != nil {
		return t, strings.TrimSpace(args), nil
	}
	return nil, "", fmt.Errorf("no task selected")
}

// reviewersCommand runs ":reviewers [task] add|remove <agent>": the agents
// asked to review first, in order. With no agent it shows the policy.
func (m Model) reviewersCommand(args string) (Model, tea.Cmd) {
	const usage = "usage: reviewers [task] add|remove <agent>"
	t, rest, err := m.taskArg(args)
	if err != nil {
		m.setStatus("%v", err)
		return m, nil
	}
	verb, name := splitVerb(rest)
	name = strings.TrimSpace(name)
	if verb == "" {
		m.setStatus("%s review: %s", t.ID, t.Review.Summary())
		return m, nil
	}
	if (verb != "add" && verb != "remove") || name == "" || strings.Contains(name, " ") {
		m.setStatus(usage)
		return m, nil
	}
	agent := domain.AgentID(name)
	p := t.Review.Clone()
	if verb == "add" {
		switch {
		case !t.HasParticipant(agent):
			m.setStatus("%s does not take part in %s", agent, t.ID)
			return m, nil
		case slices.Contains(p.Reviewers, agent):
			m.setStatus("%s already reviews %s", agent, t.ID)
			return m, nil
		}
		p.Reviewers = append(p.Reviewers, agent)
	} else {
		i := slices.Index(p.Reviewers, agent)
		if i < 0 {
			m.setStatus("%s is not among %s's reviewers (%s)", agent, t.ID, domain.ReviewerNames(p.Reviewers))
			return m, nil
		}
		p.Reviewers = slices.Delete(p.Reviewers, i, i+1)
	}
	m.setStatus("%s's reviewers: %s...", t.ID, domain.ReviewerNames(p.Reviewers))
	return m, setReviewPolicyCmd(m.ctx, m.svc, t.ID, p)
}

// reviewPolicyCommand runs ":review-policy [task] required=<n>
// human=<yes|no>", either or both. With neither it shows the policy.
func (m Model) reviewPolicyCommand(args string) (Model, tea.Cmd) {
	const usage = "usage: review-policy [task] required=<n> human=<yes|no>"
	t, rest, err := m.taskArg(args)
	if err != nil {
		m.setStatus("%v", err)
		return m, nil
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		m.setStatus("%s review: %s", t.ID, t.Review.Summary())
		return m, nil
	}
	p := t.Review.Clone()
	for _, f := range fields {
		key, value, ok := strings.Cut(f, "=")
		switch {
		case ok && key == "required":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				m.setStatus("required is a number of approvals, 0 or more: %q", value)
				return m, nil
			}
			p.Required = n
		case ok && key == "human":
			b, known := yesOrNo(value)
			if !known {
				m.setStatus("human is yes or no: %q", value)
				return m, nil
			}
			p.Human = b
		default:
			m.setStatus(usage)
			return m, nil
		}
	}
	m.setStatus("%s review: %s...", t.ID, p.Summary())
	return m, setReviewPolicyCmd(m.ctx, m.svc, t.ID, p)
}

// roleCommand runs ":role [task] <agent> <implementer|reviewer|observer>".
// A task can narrow the role an agent was registered with, never widen it;
// the service says so when asked to.
func (m Model) roleCommand(args string) (Model, tea.Cmd) {
	const usage = "usage: role [task] <agent> <implementer|reviewer|observer>"
	t, rest, err := m.taskArg(args)
	if err != nil {
		m.setStatus("%v", err)
		return m, nil
	}
	f := strings.Fields(rest)
	if len(f) != 2 {
		m.setStatus(usage)
		return m, nil
	}
	agent := domain.AgentID(f[0])
	if !t.HasParticipant(agent) {
		m.setStatus("%s does not take part in %s", agent, t.ID)
		return m, nil
	}
	role, err := domain.TaskRole(f[1])
	if err != nil {
		m.setStatus("%v", err)
		return m, nil
	}
	m.setStatus("making %s %s on %s...", agent, strings.ToLower(string(role)), t.ID)
	return m, setRoleCmd(m.ctx, m.svc, t.ID, agent, role)
}

// yesOrNo reads a yes or a no, in the spellings parseToggle takes, and
// says whether it was either.
func yesOrNo(s string) (value, known bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "on", "true", "yes", "1":
		return true, true
	case "off", "false", "no", "0":
		return false, true
	}
	return false, false
}

func setReviewPolicyCmd(ctx context.Context, svc ports.Service, id domain.TaskID, p domain.ReviewPolicy) tea.Cmd {
	return func() tea.Msg {
		err := svc.SetReviewPolicy(ctx, id, p)
		return actionResultMsg{action: ActionSetReviewPolicy, taskID: id, err: err}
	}
}

func setRoleCmd(ctx context.Context, svc ports.Service, id domain.TaskID, agent domain.AgentID, role domain.AgentRole) tea.Cmd {
	return func() tea.Msg {
		err := svc.SetRole(ctx, id, agent, role)
		return actionResultMsg{action: ActionSetRole, taskID: id, err: err}
	}
}
