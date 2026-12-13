package domain

import (
	"maps"
	"slices"
	"time"
)

// Turn records one agent turn: what it was handed, when, how it ended and
// what it cost. Nothing recorded which messages went into which turn, so the
// history could not show what an agent was actually given. It holds no
// prompt and no diff, only ids and figures: it is the hook later records
// (accounting, change capture) attach to.
type Turn struct {
	ID      TurnID
	TaskID  TaskID
	AgentID AgentID
	// Messages are the stored messages the turn carried; none for a turn
	// that carried only an orchestrator's retry or a usage report that no
	// known turn could take.
	Messages  []MessageID
	StartedAt time.Time
	EndedAt   *time.Time
	Outcome   TurnOutcome
	// FailureKind says why a failed turn failed.
	FailureKind FailureKind
	// The usage billed to the turn, as the agent's adapter reported it; a
	// killed turn has what it reported before it was stopped, if anything.
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	// ChangeSet is what the turn changed in the workspace, "" when it
	// changed nothing or could not (a read-only turn).
	ChangeSet ChangeSetID
	// CacheWriteTokens is the part of InputTokens written to the prompt
	// cache.
	CacheWriteTokens int64

	// What the turn's prompt was made of, as its adapter reported it with
	// its usage: how it was rendered (a ports.Prompt* mode), its bytes on
	// stdin, its bytes as a system prompt, its bytes by section, and the
	// version of the standing instructions it carried. They are recorded so
	// that changes to the prompts and the deliveries are measured, not
	// guessed; all are empty when no prompt was reported.
	PromptMode     string
	PromptBytes    int
	PromptSystem   int
	PromptSections map[string]int
	BriefVersion   string
	// ContextTokens is how full the session's context was at the turn's
	// last model call, and ContextWindow the model's context size, 0 when
	// the CLI did not report it.
	ContextTokens int64
	ContextWindow int64
	// Passive marks a turn started only for messages that asked nothing of
	// the agent: the one the orchestrator starts when the task would
	// otherwise stand still with passive deliveries waiting. Every other
	// turn, a retry of that one included, woke its agent.
	Passive bool
	// ReplyKind is what the turn's reply amounted to, once it has ended.
	ReplyKind ReplyKind
}

// Clone returns a deep copy of the turn.
func (t *Turn) Clone() *Turn {
	if t == nil {
		return nil
	}
	cp := *t
	cp.Messages = slices.Clone(t.Messages)
	if t.EndedAt != nil {
		at := *t.EndedAt
		cp.EndedAt = &at
	}
	cp.PromptSections = maps.Clone(t.PromptSections)
	return &cp
}

// ReplyKind is what an agent turn's reply amounted to. It is what tells a
// turn that moved the work on from one the agent was woken for and had
// nothing to say in, or one whose reply could not be used.
type ReplyKind string

const (
	// ReplyUnknown is a turn still running, or a record that no turn handed
	// over could take (a usage report with no turn to bill).
	ReplyUnknown ReplyKind = ""
	// ReplyMessage is a turn at least one of whose messages was routed.
	ReplyMessage ReplyKind = "message"
	// ReplyNone is a turn that ended without saying anything: NO_REPLY, or
	// an empty reply.
	ReplyNone ReplyKind = "no_reply"
	// ReplyMalformed is a turn whose reply could not be read, or every one
	// of whose messages was refused. The orchestrator counts both against
	// the same limit before it gives up on an agent, so they are one kind.
	ReplyMalformed ReplyKind = "malformed"
	// ReplyFailed is a turn that failed, or was killed, before it replied.
	ReplyFailed ReplyKind = "failed"
)

// TurnOutcome is how an agent turn ended.
type TurnOutcome string

const (
	// TurnRunning has not ended yet.
	TurnRunning TurnOutcome = ""
	// TurnCompleted ended without a failure.
	TurnCompleted TurnOutcome = "completed"
	// TurnFailed ended on a failure of some kind (see FailureKind).
	TurnFailed TurnOutcome = "failed"
	// TurnKilled was ended by the orchestrator before it finished: the run
	// stopped (a pause, a cancel, a completion, ritam exiting) while the
	// agent was still working, or the process died with it.
	TurnKilled TurnOutcome = "killed"
)
