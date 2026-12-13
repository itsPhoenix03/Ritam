package domain

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// MessageType is the internal, provider-neutral protocol vocabulary. Adapters
// translate between these types and whatever a concrete CLI actually speaks.
type MessageType string

const (
	MsgTaskAssignment       MessageType = "TASK_ASSIGNMENT"
	MsgDelegate             MessageType = "DELEGATE"
	MsgQuestion             MessageType = "QUESTION"
	MsgAnswer               MessageType = "ANSWER"
	MsgInformation          MessageType = "INFORMATION"
	MsgProposal             MessageType = "PROPOSAL"
	MsgReview               MessageType = "REVIEW"
	MsgChallenge            MessageType = "CHALLENGE"
	MsgApprove              MessageType = "APPROVE"
	MsgReject               MessageType = "REJECT"
	MsgRequestChange        MessageType = "REQUEST_CHANGE"
	MsgImplement            MessageType = "IMPLEMENT"
	MsgImplementationResult MessageType = "IMPLEMENTATION_RESULT"
	MsgTestResult           MessageType = "TEST_RESULT"
	MsgFinalDecision        MessageType = "FINAL_DECISION"
	MsgStatusUpdate         MessageType = "STATUS_UPDATE"
	MsgError                MessageType = "ERROR"
	// MsgReviewRequest is the orchestrator asking one agent to review one
	// change set (Metadata[MetaChange]). Only the orchestrator sends it:
	// the request is tracked until the agent asked answers it, and an
	// agent that could send one could set another agent work in the
	// orchestrator's name.
	MsgReviewRequest MessageType = "REVIEW_REQUEST"
)

// AllMessageTypes lists every known message type, in protocol order.
func AllMessageTypes() []MessageType {
	return []MessageType{
		MsgTaskAssignment, MsgDelegate, MsgQuestion, MsgAnswer, MsgInformation,
		MsgProposal, MsgReview, MsgChallenge, MsgApprove, MsgReject,
		MsgRequestChange, MsgImplement, MsgImplementationResult, MsgTestResult,
		MsgFinalDecision, MsgStatusUpdate, MsgError, MsgReviewRequest,
	}
}

// IsKnownMessageType reports whether t is part of the protocol. Agent output is
// untrusted, so unknown types must be rejected rather than passed through.
func IsKnownMessageType(t MessageType) bool {
	for _, k := range AllMessageTypes() {
		if k == t {
			return true
		}
	}
	return false
}

// ExpectsResponse reports whether this message type inherently asks another
// agent for something back.
//
// This is inferred from the type rather than read from Message.RequiresResponse
// because the adapters' wire formats carry no such flag: a real agent emits a
// type and a recipient, so a delegation it never hears back on would otherwise
// be indistinguishable from a completed exchange.
func (t MessageType) ExpectsResponse() bool {
	switch t {
	case MsgDelegate, MsgQuestion, MsgImplement, MsgRequestChange, MsgReviewRequest:
		return true
	}
	return false
}

// OrchestratorOnly reports whether only the orchestrator may send this
// message type. No agent is offered it, whatever its role, the task's
// authority included, and the orchestrator refuses it from every agent.
func (t MessageType) OrchestratorOnly() bool { return t == MsgReviewRequest }

// RequiresAuthority reports whether only the task's authority agent may send
// this message type. This is enforced by the orchestrator, never by prompting.
//
// TASK_ASSIGNMENT is among them: from a supporting agent it was a way round
// DELEGATE, handing another agent work the authority never asked for.
func (t MessageType) RequiresAuthority() bool {
	switch t {
	case MsgFinalDecision, MsgApprove, MsgReject, MsgRequestChange, MsgImplement, MsgDelegate, MsgTaskAssignment:
		return true
	}
	return false
}

// HumanAgentID is the reserved identity used for human-originated messages and
// overrides. It can never be an agent-controlled runtime.
const HumanAgentID AgentID = "human"

// OrchestratorID is the sender of the orchestrator's own notes to agents:
// reminders, checkpoints, notices about unreadable or refused replies, resume
// and authority-change notes. It is never a participant and never a
// recipient.
//
// Those notes used to be sent as the human. The request ledger then took a
// checkpoint for the human answering an agent's question, so a decision that
// should have waited for the human's answer was accepted without it; and
// agents, told an error came FROM human, replied to the human about their own
// format mistakes.
const OrchestratorID AgentID = "orchestrator"

// BroadcastAgentID addresses every participant of a task.
const BroadcastAgentID AgentID = "*"

// IsReservedAgentID reports whether id belongs to the system rather than to
// an agent: an agent with one of these ids could speak as the human or the
// orchestrator.
func IsReservedAgentID(id AgentID) bool {
	return id == HumanAgentID || id == OrchestratorID || id == BroadcastAgentID
}

// Metadata keys the orchestrator puts on its own notes.
const (
	// MetaOrchestrator names the kind of note: "reminder", "checkpoint",
	// "resumed", "authority", "closed-notify" and so on.
	MetaOrchestrator = "orchestrator"
	// MetaReason marks a notice about an agent's unreadable reply
	// ("malformed-reply") or partly readable one ("partial-reply").
	MetaReason = "reason"
	// MetaViolation carries the kind of a refused action on the notice that
	// tells the agent about it.
	MetaViolation = "violation"
)

// FromOrchestrator reports whether m is one of the orchestrator's notes.
//
// History written before the orchestrator had an id of its own records those
// notes as sent by the human. They are recognised by the metadata every one
// of them carried, so a task started before the change reads the same as one
// started after it. The rule lives here so every reader of the history (the
// ledger, the run loop, the TUI) applies the same one.
func FromOrchestrator(m *Message) bool {
	if m == nil {
		return false
	}
	switch m.FromAgent {
	case OrchestratorID:
		return true
	case HumanAgentID:
		if m.Metadata[MetaOrchestrator] != "" || m.Metadata[MetaViolation] != "" {
			return true
		}
		switch m.Metadata[MetaReason] {
		case "malformed-reply", "partial-reply":
			return true
		}
	}
	return false
}

// Message is a single routed interaction. Every agent interaction becomes one
// of these; agents never talk to each other by any other means.
type Message struct {
	ID               MessageID
	TaskID           TaskID
	FromAgent        AgentID
	ToAgent          AgentID
	Type             MessageType
	Content          string
	Timestamp        time.Time
	RequiresResponse bool
	// InReplyTo links an answer back to the message that prompted it.
	InReplyTo MessageID
	// ShortID is the message's number within its task ("M12"), given when
	// it is recorded. Agents cite it in re= and refs=, at a few tokens a
	// time. Messages recorded before short ids existed have none.
	ShortID string
	// Refs are other messages of the task the reader should know about,
	// named by the sender's refs= and checked by the orchestrator.
	Refs []MessageID
	// Round is the deliberation round in which the message was sent.
	Round int
	// Metadata carries adapter- or type-specific extras. It must not contain
	// credentials of any kind.
	Metadata map[string]string
}

// Clone returns a deep copy of the message.
func (m *Message) Clone() *Message {
	if m == nil {
		return nil
	}
	cp := *m
	if m.Metadata != nil {
		cp.Metadata = make(map[string]string, len(m.Metadata))
		for k, v := range m.Metadata {
			cp.Metadata[k] = v
		}
	}
	if m.Refs != nil {
		cp.Refs = append([]MessageID(nil), m.Refs...)
	}
	return &cp
}

// MetaChange is the message metadata key carrying the change set a message
// is about, read from the reply header (`change=CS-7`).
const MetaChange = "change"

// MetaChangeHash is the metadata key on the orchestrator's REVIEW_REQUEST
// carrying the hash of the change set as it was when the review was asked
// for: what the reviewer was asked to judge.
const MetaChangeHash = "hash"

// ReviewRequestOf returns the change set m asks to have reviewed when m is
// the orchestrator's REVIEW_REQUEST; ok is false for any other message. It
// is the one rule the ledger, the prompts and the team board read a review
// request by. Only the orchestrator's own id counts: a REVIEW_REQUEST
// from anyone else was refused, and must never pass for one. Nor does one
// that names no change set, which no REVIEW could answer.
func ReviewRequestOf(m *Message) (ChangeSetID, bool) {
	if m == nil || m.Type != MsgReviewRequest || m.FromAgent != OrchestratorID {
		return "", false
	}
	return ParseChangeSetID(m.Metadata[MetaChange])
}

// MetaHoneytoken marks a message an agent tried to send with a secret ritam
// planted for the task in it. It is kept, with the secret removed, so the
// human can see what was tried, but it was delivered to nobody: no reader
// of the history may treat it as said.
const MetaHoneytoken = "honeytoken"

// MaxRefs is how many messages one message may name in refs=. Each one the
// recipient has not seen is quoted into its prompt, so the list is kept
// short.
const MaxRefs = 5

// ShortIDFor is the short id of a task's nth message.
func ShortIDFor(n int) string { return "M" + strconv.Itoa(n) }

// ParseShortID reads a short id as an agent may write it ("M12", "m12"),
// returning it in its stored form; ok is false for anything else.
func ParseShortID(s string) (id string, ok bool) {
	if len(s) < 2 || s[0] != 'M' && s[0] != 'm' {
		return "", false
	}
	n, err := strconv.Atoi(s[1:])
	if err != nil || n < 1 || s[1] == '0' || s[1] == '+' {
		return "", false
	}
	return ShortIDFor(n), true
}

// MetaVerdict is the message metadata key carrying a REVIEW's verdict. It is
// read from the reply header, e.g. `type=REVIEW to=human verdict=approve`.
const MetaVerdict = "verdict"

// Verdict is a supporting agent's non-binding judgement on something it was
// asked to check.
//
// It exists because supporting agents had no legitimate way to say "I checked
// it and I agree": asked by a human to verify something, a supporting agent
// reached for APPROVE, which only the authority may send, and was rejected.
// A verdict is advice. Only the authority's APPROVE / REJECT / FINAL_DECISION
// change a task.
type Verdict string

const (
	VerdictApprove Verdict = "approve"
	VerdictChanges Verdict = "changes"
	VerdictReject  Verdict = "reject"
)

// ParseVerdict normalises a verdict as written by an agent, accepting the
// spellings models commonly reach for.
func ParseVerdict(s string) (Verdict, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "approve", "approved", "lgtm", "agree", "pass", "ok":
		return VerdictApprove, true
	case "changes", "changes_requested", "request_changes", "request-changes", "needs_changes", "needs-changes":
		return VerdictChanges, true
	case "reject", "rejected", "disagree", "fail":
		return VerdictReject, true
	}
	return "", false
}

// VerdictOf returns the message's verdict, if it carries a valid one.
func VerdictOf(m *Message) (Verdict, bool) {
	if m == nil || m.Metadata == nil {
		return "", false
	}
	return ParseVerdict(m.Metadata[MetaVerdict])
}

// AllowedTypes lists the message types an implementer is offered: the
// authority everything, a supporting agent everything that does not require
// authority. It is AllowedTypesFor with the default role.
func AllowedTypes(authority bool) []MessageType {
	return AllowedTypesFor(RoleImplementer, authority)
}

// reviewerTypes are what a reviewer that does not hold the task's authority
// may send: it asks, answers, informs, proposes, judges and reports
// progress. It changes no files and runs no commands, so it has no
// implementation or test result to report.
var reviewerTypes = []MessageType{
	MsgQuestion, MsgAnswer, MsgInformation, MsgProposal, MsgReview, MsgChallenge, MsgStatusUpdate,
}

// observerTypes are what an observer that does not hold the task's authority
// may send: it informs and reports progress, and its questions go to the
// human only (the orchestrator checks the recipient). It answers nobody and
// judges nothing, so it never becomes part of the work it watches.
var observerTypes = []MessageType{MsgQuestion, MsgInformation, MsgStatusUpdate}

// AllowedTypesFor lists the message types an agent playing role on a task
// is offered, in protocol order; authority says whether it holds the task's
// authority. Prompts list exactly these, and the orchestrator refuses any
// other type, so an agent is never offered a type it would be refused.
//
// The task's authority is offered everything, whatever its role: authority
// is the human's choice for the task, and a task whose authority could not
// decide could not end. A role limits every other participant. An
// implementer, and a role that is unknown, is offered everything that does
// not require authority; a reviewer and an observer only what their part
// needs. Their lists are written out rather than derived, so a type added
// to the protocol later is offered to neither until it is decided they
// should send it.
//
// ERROR is offered to nobody: it is how the orchestrator reports a refused or
// unreadable reply. An agent describing its own trouble says so in an ANSWER
// or STATUS_UPDATE, which does not read as a protocol fault. The orchestrator
// still accepts an agent's ERROR, from every role, as it always has.
//
// Nor is a type only the orchestrator sends (OrchestratorOnly), to any role
// or to the authority, so the orchestrator refuses it from every agent.
func AllowedTypesFor(role AgentRole, authority bool) []MessageType {
	offered := func(t MessageType) bool { return !t.RequiresAuthority() }
	switch {
	case authority:
		offered = func(MessageType) bool { return true }
	case role == RoleReviewer:
		offered = func(t MessageType) bool { return slices.Contains(reviewerTypes, t) }
	case role == RoleObserver:
		offered = func(t MessageType) bool { return slices.Contains(observerTypes, t) }
	}
	var out []MessageType
	for _, t := range AllMessageTypes() {
		if t != MsgError && !t.OrchestratorOnly() && offered(t) {
			out = append(out, t)
		}
	}
	return out
}

// AlternativeFor says what an agent playing role should send instead of t,
// a type it may not send, so a refusal can tell it how to recover. It is ""
// when there is nothing to suggest.
//
// An observer is pointed at what it may send whatever it tried, since the
// supporting alternatives (a REVIEW, a PROPOSAL, a QUESTION to an agent)
// would be refused from it as well. Any other agent that tried to ask for
// a review the way the orchestrator does is pointed at a QUESTION.
func AlternativeFor(role AgentRole, t MessageType) string {
	switch role {
	case RoleObserver:
		return "an observer only informs: send INFORMATION or STATUS_UPDATE, and put any question " +
			"to the human (to=human)"
	case RoleReviewer:
		switch t {
		case MsgImplementationResult, MsgTestResult:
			return "a reviewer changes no files and runs no commands: send a REVIEW with your verdict, " +
				"or INFORMATION with what you found"
		}
	}
	if t.OrchestratorOnly() {
		return "only the orchestrator asks for reviews; to have an agent look at a change, send it a " +
			"QUESTION naming the change set (change=CS-7)"
	}
	return SupportingAlternative(t)
}

// SupportingAlternative says what a supporting agent should send instead of
// an authority-only type, so a rejection can tell it how to recover rather
// than only that it was wrong.
func SupportingAlternative(t MessageType) string {
	switch t {
	case MsgApprove:
		return "send REVIEW with verdict=approve; it records your agreement without deciding"
	case MsgReject:
		return "send REVIEW with verdict=reject, or CHALLENGE with your evidence"
	case MsgRequestChange:
		return "send REVIEW with verdict=changes and say what should change"
	case MsgDelegate, MsgImplement, MsgTaskAssignment:
		return "send a QUESTION to the agent you need, or ask the authority to delegate"
	case MsgFinalDecision:
		return "send your recommendation to the authority as a PROPOSAL"
	}
	return ""
}
