package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// TaskState is the state of a task in the orchestration lifecycle.
type TaskState string

const (
	TaskCreated          TaskState = "CREATED"
	TaskPlanning         TaskState = "PLANNING"
	TaskInvestigating    TaskState = "INVESTIGATING"
	TaskImplementing     TaskState = "IMPLEMENTING"
	TaskReviewing        TaskState = "REVIEWING"
	TaskDeliberating     TaskState = "DELIBERATING"
	TaskAwaitingDecision TaskState = "AWAITING_DECISION"
	TaskPaused           TaskState = "PAUSED"
	TaskCompleted        TaskState = "COMPLETED"
	TaskFailed           TaskState = "FAILED"
	TaskCancelled        TaskState = "CANCELLED"
)

// IsTerminal reports whether no further transitions are possible.
func (s TaskState) IsTerminal() bool {
	switch s {
	case TaskCompleted, TaskFailed, TaskCancelled:
		return true
	}
	return false
}

// transitions is the explicit, authoritative transition table. The lifecycle is
// deliberately not a linear pipeline: review can send work back to
// implementation, and deliberation can send work back to investigation, so
// agents may run any number of rounds.
var transitions = map[TaskState][]TaskState{
	TaskCreated: {TaskPlanning, TaskPaused, TaskCancelled, TaskFailed},
	// AWAITING_DECISION is reachable from every working state. The authority
	// decides when it has enough evidence, and real deliberations frequently
	// get there without passing through implementation or review at all — a
	// question answered in one round needs no code change.
	TaskPlanning: {
		TaskInvestigating, TaskImplementing, TaskDeliberating, TaskAwaitingDecision,
		TaskPaused, TaskCancelled, TaskFailed,
	},
	TaskInvestigating: {
		TaskPlanning, TaskImplementing, TaskDeliberating, TaskReviewing, TaskAwaitingDecision,
		TaskPaused, TaskCancelled, TaskFailed,
	},
	TaskImplementing: {
		TaskReviewing, TaskInvestigating, TaskDeliberating, TaskAwaitingDecision,
		TaskPaused, TaskCancelled, TaskFailed,
	},
	TaskReviewing: {
		// REQUEST_CHANGE loops back to IMPLEMENTING.
		TaskImplementing, TaskInvestigating, TaskDeliberating, TaskAwaitingDecision,
		TaskPaused, TaskCancelled, TaskFailed,
	},
	TaskDeliberating: {
		// CHALLENGE loops back to INVESTIGATING.
		TaskInvestigating, TaskImplementing, TaskReviewing, TaskAwaitingDecision,
		TaskPaused, TaskCancelled, TaskFailed,
	},
	TaskAwaitingDecision: {
		TaskCompleted, TaskDeliberating, TaskImplementing, TaskInvestigating,
		TaskPaused, TaskCancelled, TaskFailed,
	},
	// PAUSED can resume anywhere the task legitimately was; the task manager
	// restores the pre-pause state rather than choosing arbitrarily.
	TaskPaused: {
		TaskCreated, TaskPlanning, TaskInvestigating, TaskImplementing,
		TaskReviewing, TaskDeliberating, TaskAwaitingDecision,
		TaskCancelled, TaskFailed,
	},
	TaskCompleted: {},
	TaskFailed:    {},
	TaskCancelled: {},
}

// CanTransition reports whether from -> to is a legal task transition.
func CanTransition(from, to TaskState) bool {
	if from == to {
		return false
	}
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// AllowedTransitions returns the legal successor states of s.
func AllowedTransitions(s TaskState) []TaskState {
	out := make([]TaskState, len(transitions[s]))
	copy(out, transitions[s])
	return out
}

// ErrInvalidTransition is returned when an illegal state change is attempted.
type ErrInvalidTransition struct {
	From, To TaskState
}

func (e ErrInvalidTransition) Error() string {
	return fmt.Sprintf("invalid task transition %s -> %s", e.From, e.To)
}

// TaskLimits keeps agents from running away on their own. Reaching a hard
// limit pauses the task for a human; it never picks a winner.
//
// The limits guard *autonomous* agent work only. A message from the human --
// an instruction, a follow-up, a resume, an approval -- starts a fresh
// allowance, and messages to or from the human never count. A conversation the
// human is driving is not the runaway these exist to stop, and counting it
// meant long human-led work could never finish.
type TaskLimits struct {
	// MaxDeliberationRounds is the checkpoint interval: after this many
	// authority-led agent rounds without human input, the authority posts a
	// progress update and the human is notified. Work continues -- a long
	// task legitimately needs many rounds.
	MaxDeliberationRounds int
	// MaxMessages pauses after this many agent-to-agent messages without
	// human input.
	MaxMessages int
	// MaxDuration pauses after this long without human input.
	MaxDuration time.Duration
	// StallMessages pauses after this many consecutive agent messages that
	// make no progress: no request answered, nothing new produced, or a near
	// repeat of an earlier message. This, not a round count, is what catches
	// agents going in circles.
	StallMessages int
	// MaxTotalMessages is the absolute ceiling over the task's whole life.
	// Nothing resets it; it is the backstop against an unattended bill.
	MaxTotalMessages int
	// MaxCostUSD and MaxTokens are the spending ceilings, from the usage the
	// agent CLIs report. Zero disables each.
	MaxCostUSD float64
	MaxTokens  int64
}

// Task is the orchestrator-owned unit of work. The orchestrator, not any agent
// conversation, is the source of truth for this record.
type Task struct {
	ID          TaskID
	Title       string
	Description string
	// AuthorityAgent holds final decision-making responsibility for this task.
	AuthorityAgent AgentID
	Participants   []AgentID
	// Builder says who runs builds and tests: BuilderAuto (follow the
	// workspace's access level), BuilderManual (the human), or one
	// participant's id.
	Builder string
	State   TaskState
	// PreviousState records where the task was before it was paused.
	PreviousState TaskState
	Limits        TaskLimits
	// Round counts authority-led exchanges between agents over the task's
	// life; MessageCount counts every routed message.
	Round        int
	MessageCount int

	// Counters since the last human input -- the allowance TaskLimits
	// meters. NoteHumanInput resets them.
	AgentRounds   int
	AgentMessages int
	SegmentStart  time.Time
	// StallCount is the run of consecutive agent messages without progress.
	StallCount int
	// LastCheckpoint is the AgentRounds value at the last checkpoint.
	LastCheckpoint int
	// MalformedCount is, per agent, the run of consecutive replies that could
	// not be read. Each one used to be answered with a fresh paid turn,
	// unseen by every limit; a run of them now drops the agent from the task,
	// or pauses it when the agent is the authority. A readable message from
	// the agent clears its count.
	MalformedCount map[AgentID]int
	// Dropped holds, per agent, why it was taken off the task: its turns kept
	// failing, or its account cannot run its model. A dropped agent receives
	// nothing more on the task. Announcing the drop to the authority used to
	// be all it was, and the agent went on receiving deliveries. It is stored
	// with the task so a pause and resume keeps it; the human resuming the
	// task clears it, giving every agent a fresh chance.
	Dropped map[AgentID]string

	// FollowUp marks a completed task reopened to answer a human follow-up.
	// It completes again once the follow-up has been answered.
	FollowUp bool
	// FollowUpWork marks a follow-up in which the authority handed out new
	// work rather than only answering. Such a follow-up is not over when
	// the requests are answered; like the original task it ends with a
	// FINAL_DECISION.
	FollowUpWork bool
	// Closing marks a task whose final decision is accepted but which waits
	// for the agents to answer the human's open questions before it
	// completes. It is stored with the task: kept in memory, it was lost by
	// a pause and resume (or a restart), and the task then never completed
	// and could not be approved.
	Closing bool

	// Review is how the task's work is reviewed: how many approvals a
	// change set needs, by whom, and whether the human must approve too. A
	// new task takes it from the settings (review.changes), and the human
	// may change it while the task runs.
	Review ReviewPolicy `json:"review"`
	// Roles are the roles the human gave agents on this task alone. An
	// agent not listed plays the role it was registered with, and one
	// listed plays the narrower of the two (RoleOn): a task can make an
	// implementer a reviewer or an observer, never a reviewer an
	// implementer. Authority is not among them: Task.AuthorityAgent alone
	// decides it.
	Roles map[AgentID]AgentRole `json:"roles,omitempty"`

	// Usage reported by the agent CLIs, summed over the task's life.
	CostUSD      float64
	InputTokens  int64
	OutputTokens int64
	// AgentUsage breaks the same totals down by agent.
	AgentUsage map[AgentID]AgentUsage
	// FailureReason records why a task entered FAILED (timeout, agent error...).
	FailureReason string
	// PauseReason records why the task is awaiting a human.
	PauseReason string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	CompletedAt *time.Time

	// Version is the stored revision this copy was read at, kept by the
	// storage layer: an update written from an older revision is refused
	// instead of silently undoing the writes made since. It is not part of
	// the stored document.
	Version int64 `json:"-"`
}

// AgentUsage is what one agent's CLI turns on a task consumed, summed.
type AgentUsage struct {
	Turns           int
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
}

// HasParticipant reports whether the agent takes part in this task.
func (t *Task) HasParticipant(id AgentID) bool {
	for _, p := range t.Participants {
		if p == id {
			return true
		}
	}
	return false
}

// Clone returns a deep copy so callers cannot mutate repository-held state.
func (t *Task) Clone() *Task {
	if t == nil {
		return nil
	}
	cp := *t
	cp.Participants = append([]AgentID(nil), t.Participants...)
	if t.AgentUsage != nil {
		cp.AgentUsage = make(map[AgentID]AgentUsage, len(t.AgentUsage))
		for k, v := range t.AgentUsage {
			cp.AgentUsage[k] = v
		}
	}
	if t.MalformedCount != nil {
		cp.MalformedCount = make(map[AgentID]int, len(t.MalformedCount))
		for k, v := range t.MalformedCount {
			cp.MalformedCount[k] = v
		}
	}
	if t.Dropped != nil {
		cp.Dropped = make(map[AgentID]string, len(t.Dropped))
		for k, v := range t.Dropped {
			cp.Dropped[k] = v
		}
	}
	if t.CompletedAt != nil {
		v := *t.CompletedAt
		cp.CompletedAt = &v
	}
	cp.Review = t.Review.Clone()
	if t.Roles != nil {
		cp.Roles = make(map[AgentID]AgentRole, len(t.Roles))
		for k, v := range t.Roles {
			cp.Roles[k] = v
		}
	}
	return &cp
}

// UnmarshalJSON reads a stored task. A task stored before review policies
// existed has no review at all, and reads as DefaultReviewPolicy: left at
// the zero value it would need no approval, which no setting ever chose.
// Its roles are those the agents were registered with, as before.
func (t *Task) UnmarshalJSON(data []byte) error {
	// stored has Task's fields without this method, so decoding into it does
	// not come back here. What the document leaves out keeps the value set
	// before decoding.
	type stored Task
	s := stored{Review: DefaultReviewPolicy()}
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	*t = Task(s)
	return nil
}

// ReviewPolicy says how a task's work is reviewed. Nothing in it lets an
// agent decide: approvals are a gate the authority's decision waits for,
// never a decision of their own.
type ReviewPolicy struct {
	// Required is how many approvals each change set needs; 0 needs none,
	// unless the checks on the change found something suspicious.
	Required int `json:"required"`
	// Reviewers are the agents asked first, in this order; empty, they are
	// chosen from the task's agents.
	Reviewers []AgentID `json:"reviewers,omitempty"`
	// AllowSelf lets the author of a change set count as one of its
	// reviewers. Only the global settings may turn it on.
	AllowSelf bool `json:"allowSelf,omitempty"`
	// Human says the human must approve each change set as well.
	Human bool `json:"human,omitempty"`
	// Scope is what is reviewed: ReviewScopeChanges (the default),
	// ReviewScopeDecision or ReviewScopeBoth.
	Scope string `json:"scope,omitempty"`
}

// What a review policy covers.
const (
	// ReviewScopeChanges reviews each change set.
	ReviewScopeChanges = "changes"
	// ReviewScopeDecision reviews the final decision.
	ReviewScopeDecision = "decision"
	// ReviewScopeBoth reviews both.
	ReviewScopeBoth = "both"
)

// DefaultReviewPolicy is the policy when nothing chose one: one approval
// per change set from an agent that is not its author, chosen from the
// task's agents.
func DefaultReviewPolicy() ReviewPolicy {
	return ReviewPolicy{Required: 1, Scope: ReviewScopeChanges}
}

// Clone returns a copy that shares nothing with p.
func (p ReviewPolicy) Clone() ReviewPolicy {
	p.Reviewers = slices.Clone(p.Reviewers)
	return p
}

// ReviewsChanges reports whether each change set is reviewed. A scope that
// cannot be read reviews both, the most there is.
func (p ReviewPolicy) ReviewsChanges() bool { return p.Scope != ReviewScopeDecision }

// ReviewsDecision reports whether the final decision is reviewed. A scope
// that cannot be read reviews both, the most there is.
func (p ReviewPolicy) ReviewsDecision() bool { return p.Scope != ReviewScopeChanges }

// CheckFor reports what is wrong with p as a policy for task t: a negative
// count, an unknown scope, or a reviewer named twice, reserved, or not
// taking part in t. An empty scope is the default's.
func (p ReviewPolicy) CheckFor(t *Task) error {
	if p.Required < 0 {
		return fmt.Errorf("review policy: required must be 0 or more, got %d", p.Required)
	}
	switch p.Scope {
	case "", ReviewScopeChanges, ReviewScopeDecision, ReviewScopeBoth:
	default:
		return fmt.Errorf("review policy: scope must be %s, %s or %s, got %q",
			ReviewScopeChanges, ReviewScopeDecision, ReviewScopeBoth, p.Scope)
	}
	seen := map[AgentID]bool{}
	for _, r := range p.Reviewers {
		switch {
		case seen[r]:
			return fmt.Errorf("review policy: %s is named twice as a reviewer", r)
		case IsReservedAgentID(r):
			return fmt.Errorf("review policy: %q is not an agent", r)
		case !t.HasParticipant(r):
			return fmt.Errorf("review policy: %s does not take part in the task", r)
		}
		seen[r] = true
	}
	return nil
}

// Summary describes p in one line, in the words of the settings
// (review.changes) and of :review-policy, for the events and the UI.
func (p ReviewPolicy) Summary() string {
	scope := p.Scope
	if scope == "" {
		scope = ReviewScopeChanges
	}
	s := fmt.Sprintf("required %d, reviewers %s, human %s, scope %s", p.Required, ReviewerNames(p.Reviewers),
		yesNo(p.Human), scope)
	if p.AllowSelf {
		s += ", allowSelf yes"
	}
	return s
}

// ReviewerNames lists reviewers as the settings write them: "auto" for
// none named.
func ReviewerNames(ids []AgentID) string {
	if len(ids) == 0 {
		return "auto"
	}
	names := make([]string, len(ids))
	for i, r := range ids {
		names[i] = string(r)
	}
	return strings.Join(names, ",")
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// IsDropped reports whether agent was taken off the task (see Dropped).
func (t *Task) IsDropped(agent AgentID) bool {
	_, ok := t.Dropped[agent]
	return ok
}

// Builder modes besides a participant's id.
const (
	// BuilderAuto follows the access level: at the sandboxed builder level
	// the participants whose sandbox was verified build; with none, or at
	// level 0, the human does.
	BuilderAuto = ""
	// BuilderManual leaves builds and tests to the human, at every level.
	BuilderManual = "manual"
)

// BuilderLabel names a builder mode for the UI and the events.
func BuilderLabel(b string) string {
	switch b {
	case BuilderAuto:
		return "auto"
	case BuilderManual:
		return "manual (you build)"
	}
	return b
}

// PauseReasonLimit describes a loop-protection pause.
const (
	PauseReasonMaxMessages = "limit reached: maxMessages without human input"
	PauseReasonMaxDuration = "limit reached: maxTaskDuration without human input"
	PauseReasonStalled     = "STALLED: agents exchanged messages without making progress"
	PauseReasonMaxTotal    = "limit reached: maxTotalMessages over the task's life"
	PauseReasonBudget      = "limit reached: spending budget"
	PauseReasonDailyBudget = "limit reached: today's spending on this machine"
	PauseReasonHuman       = "paused by human"
	// PauseReasonInterrupted marks a task that was running when ritam last
	// exited. Its agents' in-flight turns were lost; resuming tells them so.
	PauseReasonInterrupted = "INTERRUPTED: ritam exited while this task was running; resume to continue"
	// PauseReasonNeverStarted marks a task that was created but whose run had
	// not begun when ritam last exited: it was queued for a slot, say.
	PauseReasonNeverStarted = "NOT STARTED: ritam exited before this task's run began; resume to start it"
)
