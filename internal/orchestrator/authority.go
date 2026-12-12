package orchestrator

import (
	"fmt"
	"slices"
	"strings"

	"ritam/internal/domain"
)

// ViolationKind classifies a rejected agent action.
type ViolationKind string

const (
	// ViolationAuthority is an agent attempting an action reserved for the
	// task's authority agent, e.g. a supporting agent issuing FINAL_DECISION.
	ViolationAuthority ViolationKind = "AUTHORITY_VIOLATION"
	// ViolationRouting is an attempt to address a non-participant.
	ViolationRouting ViolationKind = "ROUTING_VIOLATION"
	// ViolationProtocol is malformed or unknown agent output.
	ViolationProtocol ViolationKind = "PROTOCOL_VIOLATION"
	// ViolationIdentity is an agent claiming to be a different sender.
	ViolationIdentity ViolationKind = "IDENTITY_VIOLATION"
	// ViolationState is an action that is not legal in the task's current state.
	ViolationState ViolationKind = "STATE_VIOLATION"
	// ViolationRole is a message the sender's role on the task does not let
	// it send: a reviewer's IMPLEMENTATION_RESULT, say, or an observer's
	// QUESTION to an agent. Like an authority violation it is reported as
	// an AuthorityViolation event.
	ViolationRole ViolationKind = "ROLE_VIOLATION"
)

// Violation is a rejected action. Rejections are recorded rather than silently
// dropped, because a misbehaving agent is itself useful signal.
type Violation struct {
	Kind    ViolationKind
	TaskID  domain.TaskID
	AgentID domain.AgentID
	Message domain.MessageType
	Reason  string
}

func (v *Violation) Error() string {
	return fmt.Sprintf("%s: agent %s attempted %s on %s: %s",
		v.Kind, v.AgentID, v.Message, v.TaskID, v.Reason)
}

// AuthorityManager enforces the authority model in code. Prompt instructions
// alone are not trusted: if a supporting agent emits FINAL_DECISION while
// another agent holds authority, the action is rejected here regardless of how
// convincingly the agent asserted its own authority.
type AuthorityManager struct {
	// Rights, when set, reports what each agent may do on a task. With it a
	// request for a change addressed to an agent that cannot write is refused
	// at once, instead of costing that agent a turn to say it cannot.
	Rights RightsReporter
	// Team, when set, lists the team's agents with the roles they were
	// registered with, which RoleOf reads. The orchestrator sets it to its
	// agent gateway. Without it every agent is an implementer, the role
	// that is assumed when none is known.
	Team TeamLister
}

// TeamLister lists the team's agents as they were registered. Every
// AgentGateway is one.
type TeamLister interface {
	Statuses() []domain.Agent
}

// NewAuthorityManager returns an AuthorityManager.
func NewAuthorityManager() *AuthorityManager { return &AuthorityManager{} }

// IsAuthority reports whether agent holds authority over the task.
func (a *AuthorityManager) IsAuthority(t *domain.Task, agent domain.AgentID) bool {
	return t.AuthorityAgent == agent
}

// RoleOf is the role agent plays on task t (domain.RoleOn), from the role
// it was registered with. An agent the team does not list, such as one
// dismissed while the task ran, is an implementer.
func (a *AuthorityManager) RoleOf(t *domain.Task, agent domain.AgentID) domain.AgentRole {
	var registered domain.AgentRole
	if a.Team != nil {
		for _, ag := range a.Team.Statuses() {
			if ag.ID == agent {
				registered = ag.Role
				break
			}
		}
	}
	return domain.RoleOn(t, agent, registered)
}

// Authorize validates a message an agent wants to send. It returns a
// *Violation when the action must be rejected.
//
// The human (domain.HumanAgentID) is always permitted: the human remains
// authoritative over the whole system even when an agent holds task authority.
// So is the orchestrator (domain.OrchestratorID), which writes its own notes
// and is not a participant. No agent can send as either: the transport
// identity of an agent's message always replaces the sender it claims, and
// neither id can be a participant (see TaskManager.Create).
func (a *AuthorityManager) Authorize(t *domain.Task, m *domain.Message) error {
	if !domain.IsKnownMessageType(m.Type) {
		return &Violation{
			Kind: ViolationProtocol, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: "unknown message type",
		}
	}

	if m.FromAgent == domain.HumanAgentID || m.FromAgent == domain.OrchestratorID {
		return a.checkRouting(t, m)
	}

	// A terminal or paused task is closed to agents. Only the human can move
	// it again, which is what keeps a runaway agent from continuing to act on
	// work that has been stopped.
	if t.State.IsTerminal() || t.State == domain.TaskPaused {
		return &Violation{
			Kind: ViolationState, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: fmt.Sprintf("task is %s; only the human can act on it", t.State),
		}
	}

	if !t.HasParticipant(m.FromAgent) {
		return &Violation{
			Kind: ViolationIdentity, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: "sender is not a participant of this task",
		}
	}

	role, authority := a.RoleOf(t, m.FromAgent), a.IsAuthority(t, m.FromAgent)
	if m.Type.RequiresAuthority() && !authority {
		reason := fmt.Sprintf("only the authority agent %q may send %s", t.AuthorityAgent, m.Type)
		// Say what to send instead. A bare refusal left agents guessing, and
		// the commonest case -- a supporting agent asked to verify something
		// and reaching for APPROVE -- has a legitimate equivalent. What that
		// is depends on the sender's role: an observer may not send a REVIEW.
		if alt := domain.AlternativeFor(role, m.Type); alt != "" {
			reason += "; instead, " + alt
		}
		return &Violation{
			Kind: ViolationAuthority, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: reason,
		}
	}

	if err := checkRole(t, m, role, authority); err != nil {
		return err
	}

	if err := checkVerdict(t, m); err != nil {
		return err
	}

	if err := a.checkRouting(t, m); err != nil {
		return err
	}
	return a.checkWriter(t, m)
}

// checkRole refuses a message its sender's role on the task does not let it
// send (domain.AllowedTypesFor): what a reviewer or an observer sends is
// limited to what its part needs. The types a role is offered are the ones
// it may send, so a prompt never offers what is refused here. ERROR is the
// exception: it is offered to nobody, but an agent reporting its own trouble
// with one is accepted whatever its role, as it always was.
//
// An observer's QUESTION goes to the human only. A question to an agent
// sets that agent work, which an observer, there to watch, may not do.
func checkRole(t *domain.Task, m *domain.Message, role domain.AgentRole, authority bool) error {
	if m.Type == domain.MsgError {
		return nil
	}
	refuse := func(reason string) error {
		return &Violation{Kind: ViolationRole, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type, Reason: reason}
	}
	if !slices.Contains(domain.AllowedTypesFor(role, authority), m.Type) {
		reason := fmt.Sprintf("%s's role on this task, %s, may not send %s", m.FromAgent, role, m.Type)
		if alt := domain.AlternativeFor(role, m.Type); alt != "" {
			reason += "; instead, " + alt
		}
		return refuse(reason)
	}
	if role == domain.RoleObserver && !authority && m.Type == domain.MsgQuestion && m.ToAgent != domain.HumanAgentID {
		return refuse("an observer's questions go to the human only; send it to=human, " +
			"or tell the agent what you noticed as INFORMATION")
	}
	return nil
}

// checkWriter refuses an IMPLEMENT addressed to an agent that cannot write
// files, naming the agents that can. Only an agent's request is checked: the
// human remains free to ask anyone anything.
//
// REQUEST_CHANGE is deliberately let through: it is also how the authority
// asks a read-only reviewer to revise its own proposal or review, which
// changes no file. Refusing it would leave that agent's work unrevisable.
func (a *AuthorityManager) checkWriter(t *domain.Task, m *domain.Message) error {
	if a.Rights == nil || m.Type != domain.MsgImplement || !t.HasParticipant(m.ToAgent) {
		return nil
	}
	if r, known := a.Rights.AgentRights(t, m.ToAgent); !known || r.Writes {
		return nil
	}
	var writers []string
	for _, p := range t.Participants {
		if p == m.ToAgent || t.IsDropped(p) {
			continue
		}
		if r, known := a.Rights.AgentRights(t, p); known && r.Writes {
			writers = append(writers, string(p))
		}
	}
	reason := fmt.Sprintf("%s is read-only and cannot change files", m.ToAgent)
	if len(writers) > 0 {
		reason += "; send it to an agent that can write: " + strings.Join(writers, ", ")
	} else {
		reason += "; no agent on this task can write files, so describe the change for the human (to=human)"
	}
	return &Violation{Kind: ViolationRouting, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type, Reason: reason}
}

// checkVerdict validates a REVIEW's verdict and normalises its spelling. A
// verdict on any other type has no meaning and is dropped rather than refused:
// the message itself is still valid.
func checkVerdict(t *domain.Task, m *domain.Message) error {
	raw, ok := m.Metadata[domain.MetaVerdict]
	if !ok {
		return nil
	}
	if m.Type != domain.MsgReview {
		delete(m.Metadata, domain.MetaVerdict)
		return nil
	}
	v, ok := domain.ParseVerdict(raw)
	if !ok {
		return &Violation{
			Kind: ViolationProtocol, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: fmt.Sprintf("unknown verdict %q; use approve, changes or reject", raw),
		}
	}
	m.Metadata[domain.MetaVerdict] = string(v)
	return nil
}

// checkRouting verifies the recipient. Agents may only address participants of
// the same task or the broadcast address; they can never reach an arbitrary
// agent, and never an OS process directly.
func (a *AuthorityManager) checkRouting(t *domain.Task, m *domain.Message) error {
	switch m.ToAgent {
	case domain.BroadcastAgentID, domain.HumanAgentID:
		return nil
	case "":
		return &Violation{
			Kind: ViolationRouting, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: "no recipient",
		}
	case domain.OrchestratorID:
		// Agents see notices FROM orchestrator and will answer them. There is
		// nobody to receive the answer, and the refusal says so, so the agent
		// carries on rather than retrying.
		return &Violation{
			Kind: ViolationRouting, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: "the orchestrator is not a recipient: its notices need no reply; " +
				"act on them and address the human, a participant or * instead",
		}
	}
	if m.ToAgent == m.FromAgent {
		return &Violation{
			Kind: ViolationRouting, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: "agent addressed itself",
		}
	}
	if !t.HasParticipant(m.ToAgent) {
		return &Violation{
			Kind: ViolationRouting, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: fmt.Sprintf("recipient %q is not a participant of this task", m.ToAgent),
		}
	}
	return nil
}

// CanCompleteTask reports whether agent may move the task to COMPLETED. Only
// the task's authority agent, or the human, may do so.
func (a *AuthorityManager) CanCompleteTask(t *domain.Task, agent domain.AgentID) bool {
	return agent == domain.HumanAgentID || a.IsAuthority(t, agent)
}
