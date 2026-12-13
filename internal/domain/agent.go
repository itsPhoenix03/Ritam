package domain

import (
	"fmt"
	"strings"
	"time"
)

// AgentRole is the role an agent is registered with. Authority over a task
// is not a role: it is decided per task (Task.AuthorityAgent), and the task's
// authority may send every type whatever its role. A role limits the other
// participants: a reviewer or an observer may send only what its part needs
// (AllowedTypesFor), and changes no files whatever access the human granted
// (ReadOnly). The orchestrator refuses the rest, so the limits hold however
// an agent is prompted.
type AgentRole string

const (
	// RoleAuthority marks an agent meant to hold authority. Holding it on a
	// task is decided per task, by Task.AuthorityAgent; on a task it does not
	// lead, it works as an implementer.
	RoleAuthority AgentRole = "AUTHORITY"
	// RoleImplementer is the default role: investigates, proposes,
	// implements and reports results, and writes as far as it is granted.
	RoleImplementer AgentRole = "IMPLEMENTER"
	// RoleReviewer reviews, questions, challenges and gives verdicts. It is
	// read-only, since a reviewer that can edit what it reviews is not
	// independent, and it has no implementation or test result to report.
	RoleReviewer AgentRole = "REVIEWER"
	// RoleObserver follows a task and informs. It is read-only, may send
	// only INFORMATION and STATUS_UPDATE, and puts its questions to the
	// human only, so it never sets the other agents work.
	RoleObserver AgentRole = "OBSERVER"
)

// RoleOn is the role agent id plays on task t, given the role it was
// registered with in the team. It is the one place a role is looked up: the
// orchestrator's check of what an agent sends, the agent's grant and rights,
// and its prompt all go through it, so they cannot disagree, and the role
// a task sets is read here for all of them.
//
// A role is read the way the settings write it, in any case. One that is
// unknown or unset is IMPLEMENTER, never more: an implementer sends no
// authority-only type and writes only as far as it was granted.
//
// A role the human set on t (Task.Roles) applies only where it narrows the
// registered one, so a task never lets an agent do more than the settings
// did; write access still comes from them and the access level. A task's
// role that cannot be read, AUTHORITY among them, is OBSERVER, the
// narrowest there is: authority is Task.AuthorityAgent's alone, and a role
// stored by mistake must not widen what an agent sends.
func RoleOn(t *Task, id AgentID, registered AgentRole) AgentRole {
	role := RoleImplementer
	switch r := AgentRole(strings.ToUpper(strings.TrimSpace(string(registered)))); r {
	case RoleAuthority, RoleReviewer, RoleObserver:
		role = r
	}
	if t == nil {
		return role
	}
	set, ok := t.Roles[id]
	if !ok {
		return role
	}
	onTask := RoleObserver
	switch r := AgentRole(strings.ToUpper(strings.TrimSpace(string(set)))); r {
	case RoleImplementer, RoleReviewer:
		onTask = r
	}
	if roleReach(onTask) < roleReach(role) {
		return onTask
	}
	return role
}

// TaskRole reads a role the human gives an agent on one task: IMPLEMENTER,
// REVIEWER or OBSERVER, in any case. Authority is not one: it is handed
// over as the task's authority, never set as a role.
func TaskRole(s string) (AgentRole, error) {
	switch r := AgentRole(strings.ToUpper(strings.TrimSpace(s))); r {
	case RoleImplementer, RoleReviewer, RoleObserver:
		return r, nil
	case RoleAuthority:
		return "", fmt.Errorf("authority is not a role a task gives: hand the task's authority over instead")
	}
	return "", fmt.Errorf("a task's role is implementer, reviewer or observer, got %q", s)
}

// ReadOnly reports whether the role keeps its agent from changing files,
// whatever access the human granted: a reviewer's and an observer's.
func (r AgentRole) ReadOnly() bool { return r == RoleReviewer || r == RoleObserver }

// Widens reports whether role r lets an agent do more than role than: an
// observer does least, then a reviewer, then an implementer, which a role
// does not tell apart from an authority (authority is decided per task).
// A project's settings may narrow an agent's role, never widen it.
func (r AgentRole) Widens(than AgentRole) bool { return roleReach(r) > roleReach(than) }

// roleReach ranks a role, read as RoleOn reads it, by what it lets an
// agent do.
func roleReach(r AgentRole) int {
	switch RoleOn(nil, "", r) {
	case RoleObserver:
		return 0
	case RoleReviewer:
		return 1
	}
	return 2
}

// AgentState is the lifecycle state of an agent's runtime as tracked by the
// agent manager. It is deliberately distinct from task state.
type AgentState string

const (
	AgentStateStopped     AgentState = "STOPPED"
	AgentStateStarting    AgentState = "STARTING"
	AgentStateIdle        AgentState = "IDLE"
	AgentStateWorking     AgentState = "WORKING"
	AgentStateUnavailable AgentState = "AGENT_UNAVAILABLE"
	AgentStateError       AgentState = "AGENT_ERROR"
)

// AgentKind identifies which adapter implementation backs an agent.
type AgentKind string

const (
	AgentKindClaudeCode AgentKind = "claude-code"
	AgentKindCodex      AgentKind = "codex"
	AgentKindMock       AgentKind = "mock"
)

// Agent is the orchestrator's view of a participant. It carries no
// provider-specific detail; that lives behind the adapter.
type Agent struct {
	ID          AgentID
	DisplayName string
	Kind        AgentKind
	Role        AgentRole
	// Model is the model the agent's CLI runs, "" for the CLI's default.
	Model   string
	Enabled bool
	State   AgentState
	// LastError holds the most recent runtime failure message, if any. It must
	// never contain credentials; adapters are responsible for redaction.
	LastError   string
	LastChanged time.Time
}

// CanIssueFinalDecision reports whether the role is the authority's. It is
// not what decides who may send a FINAL_DECISION: the orchestrator checks
// Task.AuthorityAgent, which may be any participant whatever its role.
func (r AgentRole) CanIssueFinalDecision() bool { return r == RoleAuthority }

// CanImplement reports whether the role is one meant to implement. The UI
// uses it for display; whether an agent can change files is its write
// access, which a read-only role takes away (ReadOnly).
func (r AgentRole) CanImplement() bool {
	return r == RoleImplementer || r == RoleAuthority
}

// CanChallenge reports whether the role may disagree. The orchestrator
// enforces it through AllowedTypesFor, which offers CHALLENGE and REVIEW to
// every role but the observer's.
func (r AgentRole) CanChallenge() bool { return r != RoleObserver }
