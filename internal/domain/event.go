package domain

import (
	"fmt"
	"time"
)

// EventType names something that happened inside the orchestrator. Every
// meaningful operation emits one so that the TUI, the log and any future
// consumer all observe the same history.
type EventType string

const (
	EvtTaskCreated      EventType = "TaskCreated"
	EvtTaskStateChanged EventType = "TaskStateChanged"
	EvtTaskPaused       EventType = "TaskPaused"
	EvtTaskResumed      EventType = "TaskResumed"
	EvtTaskCancelled    EventType = "TaskCancelled"
	EvtTaskCompleted    EventType = "TaskCompleted"
	EvtTaskFailed       EventType = "TaskFailed"
	// EvtTaskReopened records a human reopening a completed task to follow it
	// up. It is the only way out of a terminal state, and only a human can
	// take it.
	EvtTaskReopened EventType = "TaskReopened"
	// EvtRunQueued records a run that has to wait for a free slot (only so
	// many tasks run at once). Until EvtRunStarted it can be paused or
	// cancelled like a running one; nothing has started. EvtRunUnqueued
	// records a queued run that ended without starting: withdrawn, or its
	// task was paused or finished while it waited.
	EvtRunQueued   EventType = "RunQueued"
	EvtRunStarted  EventType = "RunStarted"
	EvtRunUnqueued EventType = "RunUnqueued"

	EvtAgentRegistered      EventType = "AgentRegistered"
	EvtAgentStarted         EventType = "AgentStarted"
	EvtAgentStopped         EventType = "AgentStopped"
	EvtAgentStateChanged    EventType = "AgentStateChanged"
	EvtAgentFailed          EventType = "AgentFailed"
	EvtAgentMessageSent     EventType = "AgentMessageSent"
	EvtAgentMessageReceived EventType = "AgentMessageReceived"
	EvtAgentDelegatedTask   EventType = "AgentDelegatedTask"
	EvtAgentChallenged      EventType = "AgentChallenged"
	EvtDecisionCreated      EventType = "DecisionCreated"
	EvtDecisionAccepted     EventType = "DecisionAccepted"
	EvtDecisionRejected     EventType = "DecisionRejected"
	EvtDecisionSuperseded   EventType = "DecisionSuperseded"
	EvtAuthorityViolation   EventType = "AuthorityViolation"
	EvtValidationRejected   EventType = "ValidationRejected"
	// EvtDecisionCaveat records a weakness in an accepted decision, such as
	// one taken while a request the authority sent is still unanswered. It is
	// deliberately not EvtValidationRejected: nothing was rejected, and a log
	// that says "rejected" for something that went through misleads whoever
	// reads it.
	EvtDecisionCaveat EventType = "DecisionCaveat"
	// EvtDecisionDeferred records a FINAL_DECISION that was not taken up
	// because another agent was still working, or an IMPLEMENT or
	// REQUEST_CHANGE had not been reported on: taking it would have stopped
	// that work part-way. The authority is told to send it again.
	EvtDecisionDeferred EventType = "DecisionDeferred"
	EvtLimitReached     EventType = "LimitReached"
	// EvtCheckpoint marks another interval of autonomous agent work: the human
	// is told where things stand, and the work carries on.
	EvtCheckpoint EventType = "Checkpoint"
	// EvtAgentUsage records what one agent CLI turn cost: tokens in, out and
	// read from the cache, and dollars where the CLI reports them.
	EvtAgentUsage EventType = "AgentUsage"
	// EvtDeliveryHeld records that an agent's messages are waiting for the
	// answers it asked co-workers for, rather than waking it piecemeal.
	EvtDeliveryHeld EventType = "DeliveryHeld"
	// EvtModelUnavailable records that an agent's CLI could not run its
	// model for this account: no credits, not in the plan, an unknown model,
	// not logged in, or a usage limit. Details: provider, model, kind.
	EvtModelUnavailable EventType = "ModelUnavailable"
	// EvtRequestAbandoned records a request closed as unanswered: the agent
	// owing the reply stayed silent after a reminder.
	EvtRequestAbandoned EventType = "RequestAbandoned"
	EvtHumanOverride    EventType = "HumanOverride"
	// EvtAgentRetried records an agent's failed turn being tried again (a
	// timeout, an overloaded server, a crash, a limit that resets soon).
	// Details: kind, attempt, delay.
	EvtAgentRetried EventType = "AgentRetried"
	// EvtAgentDropped records an agent taken off a task: it receives nothing
	// more on it until the human resumes the task. Details: kind.
	EvtAgentDropped EventType = "AgentDropped"
	// EvtAccessLevel records the workspace's access level on a task: when
	// the task starts, and on every change the human makes. Details: level,
	// from (on a change), commands.
	EvtAccessLevel EventType = "AccessLevel"
	// EvtProtectedFileRestored records that an agent's turn changed a
	// guarded file -- one of ritam's own (its settings, sessions or team) or
	// one that runs code later (a git hook, an editor task) -- and ritam put
	// it back. Details: file, kept (where the agent's version was kept),
	// found (what was there when it was no file: a folder, a link).
	EvtProtectedFileRestored EventType = "ProtectedFileRestored"
	// EvtProtectedFileNotRestored records that an agent's turn changed a
	// guarded file and ritam could not put it back: what is there may be the
	// agent's version, so the agent's tasks are paused, and the guard tries
	// again after the next turn. Details: file, kept, found (what was there
	// when it was no file: a folder, a link), error.
	EvtProtectedFileNotRestored EventType = "ProtectedFileNotRestored"
	// EvtProtectedFileChangedBetweenTurns records that a guarded file
	// changed while no agent turn was running, most likely by the human,
	// and the change was kept. It is posted on the tasks of the agent whose
	// turn found it, which did not make it. Details: file, was and now
	// (what the path held: "a file", "nothing", "a link to <target>"),
	// previous (where ritam's version from before was kept).
	EvtProtectedFileChangedBetweenTurns EventType = "ProtectedFileChangedBetweenTurns"
	// EvtToolCall records a tool call an agent's CLI was about to make, as
	// ritam's hook saw it before the call ran: the tool, what it does (the
	// summary: a command, a file, an address) and what ritam answered.
	// Details: tool, toolUseId, cwd, session, subagent, decision, note,
	// severity, rules, answer, approval, hooksFailed (the human's hooks that
	// failed on the call, each "hook: reason", joined by "; ").
	EvtToolCall EventType = "ToolCall"
	// EvtToolBlocked records a tool call ritam refused: a rule, the human,
	// or nobody answering in time. The same details as EvtToolCall; stopped
	// is set when the call also stopped the turn.
	EvtToolBlocked EventType = "ToolBlocked"
	// EvtToolApproval records a tool call waiting for the human's approval.
	// The call's own ToolCall or ToolBlocked event (approval = the same id)
	// says how it ended. Details: approval, tool, severity, reasons,
	// deadline.
	EvtToolApproval EventType = "ToolApproval"
	// EvtReviewMode records a change of the review mode (auto, manual).
	EvtReviewMode EventType = "ReviewMode"
	// EvtHookMissed records a turn whose CLI reported tool calls that never
	// went through ritam's hook: the hook is not running for that agent, or
	// some calls got past it. Details: seen, reported, missed.
	EvtHookMissed EventType = "HookMissed"
	// EvtHookFailed records one of the human's own hooks failing on an
	// agent's tool call: it crashed, gave no answer in time or exited with
	// neither 0 nor 2. It is published once per hook and task; each call's
	// own event lists the hooks that failed on it (hooksFailed). Unless the
	// hook refuses calls when it fails, the failure was no objection.
	// Details: hook, reason, refused, tool, toolUseId.
	EvtHookFailed EventType = "HookFailed"
	// EvtAgentActivity carries live agent output for display. It is published
	// ephemerally: never stored, never logged, never acted on.
	EvtAgentActivity    EventType = "AgentActivity"
	EvtKnowledgeWritten EventType = "KnowledgeWritten"
	EvtArtifactRecorded EventType = "ArtifactRecorded"
	// EvtRunFailed is emitted by the app when a task's run stops on an error
	// other than a cancel: an agent that cannot start, a store error. The
	// task has not failed: the run paused it (see pauseAfterError), and its
	// queued messages wait for the next run. The summary says what was being
	// done ("resume failed: ...").
	EvtRunFailed EventType = "RunFailed"
	// EvtSandboxUnavailable records that an agent's commands could not be
	// confined as the settings ask: no available backend has a capability
	// the agent needs, so it is not a builder, or a backend could not set
	// up the sandbox for a command, which then did not run. The summary
	// says why. Details: agent, backend, need (the capabilities missing,
	// joined by ", "), ticket (when a command was refused).
	EvtSandboxUnavailable EventType = "SandboxUnavailable"
	// EvtSandboxCommand records how a command an agent ran in ritam's
	// sandbox ended, as its wrapper reported it. The summary says who ran
	// what, the exit code, how long it took and the backend. Details:
	// ticket, toolUseId, exit, killed (why ritam ended it: timeout, cancel,
	// limit:<what>; absent when it ended by itself), durationMs, backend,
	// stdoutBytes, stderrBytes.
	EvtSandboxCommand EventType = "SandboxCommand"

	// EvtChangeCaptured records what a turn of an agent that may write
	// changed in the workspace, stored as a change set; an external one
	// (no agent) records changes found between turns, which no agent's turn
	// made. Details: changeSet, files, added, removed, turn, hash.
	EvtChangeCaptured EventType = "ChangeCaptured"
	// EvtChangeReverted records that the human reverted a change set: its
	// files are back as they were before it, but for those skipped.
	// Details: changeSet, author, restored, removed, skipped, state.
	EvtChangeReverted EventType = "ChangeReverted"
	// EvtChangeConflicted records that a revert stopped at a file someone
	// changed while it ran, or while ritam was stopped part-way through it:
	// the steps not made are left for the human. Details: changeSet,
	// journal, path, error. It also records a lane's change set that did
	// not land: a file conflicts with the workspace, a path is protected,
	// or a file changed while it landed, and nothing of it was landed.
	// Details then: changeSet, author, lane, conflicts (how many), files,
	// reason, and journal when taking back what it had made stopped.
	EvtChangeConflicted EventType = "ChangeConflicted"
	// EvtChangeLanded records that a lane's change set was applied to the
	// workspace, merged with what the workspace gained since the lane was
	// made. Details: changeSet, author, lane, hash, written, merged,
	// removed, already, skipped (how many of each), files.
	EvtChangeLanded EventType = "ChangeLanded"
	// EvtChangeChecked records that the automated checks ran on a change
	// set: how many findings, the worst of them, and the state the set
	// moved to. A critical finding pauses the task; a harmful one holds
	// the change until the human waives it. Details: changeSet, worst,
	// count, state, needsReview.
	EvtChangeChecked EventType = "ChangeChecked"
	// EvtChangeCheckFailed records that the checks could not be run on a
	// change set. It stays captured, and is checked again when the task's
	// run next starts. Details: changeSet, error.
	EvtChangeCheckFailed EventType = "ChangeCheckFailed"

	// EvtLaneCreated records that an agent was given a lane: a private copy
	// of the workspace for one task. Details: lane, path, files, bytes,
	// folders, ms, method (copy, clone, or clone and copy), leftOut (links
	// and special files a lane never holds), and shareRefused with the
	// lanes.share folders copied rather than linked, and why.
	EvtLaneCreated EventType = "LaneCreated"
	// EvtLaneRemoved records that a lane was retired and its folder
	// deleted: by request, or by the clean-up of finished tasks' lanes.
	// Details: lane, path, reason, and leftover with the error when the
	// folder could not be deleted whole (the next clean-up tries again).
	EvtLaneRemoved EventType = "LaneRemoved"

	// EvtHoneytokenTripped records that an agent tried to send one of the
	// secrets ritam planted for the task: in a tool call's input, a
	// message, a command run in the sandbox or a request through the
	// egress proxy. What it tried was refused and the task is paused for
	// the human. The summary and details name the place and the agent,
	// never the value. Details: where, which (the secret's name, such as
	// aws-access-key-id), agent, and tool and toolUseId for a tool call or
	// a command.
	EvtHoneytokenTripped EventType = "HoneytokenTripped"

	// EvtVerificationStarted records that a verification command started
	// on a change set, or on the workspace before a decision. Details:
	// run, name, changeSet, hash, trigger.
	EvtVerificationStarted EventType = "VerificationStarted"
	// EvtVerificationPassed records a verification run that passed, flaky
	// or not. Details: run, name, changeSet, hash, trigger, status,
	// attempts, flaky, passed, failed, skipped, backend, log, notes.
	EvtVerificationPassed EventType = "VerificationPassed"
	// EvtVerificationFailed records a verification run that failed, ended
	// in an error (it could not be run as configured, say) or timed out:
	// each fails the gate. Details as EvtVerificationPassed, and reason.
	EvtVerificationFailed EventType = "VerificationFailed"
	// EvtVerificationCancelled records a verification run ended before it
	// finished: replaced by a newer change from the same author, stopped
	// with the task's run, or found still running when ritam started
	// again. It neither passed nor failed, and counts for nothing. Details
	// as EvtVerificationFailed.
	EvtVerificationCancelled EventType = "VerificationCancelled"
	// EvtReviewGateBlocked records a FINAL_DECISION held back by a gate:
	// verification on the workspace that has not run, is running, or did
	// not pass, or a change set's checks, reviews, verification or the
	// human's approval. Details: gate, status, reason, refs, and the
	// changeSets held back. It also records a change set whose review no
	// agent of the task is left to give, with no decision sent yet: then
	// ask is "human", as the human is the one to review it.
	EvtReviewGateBlocked EventType = "ReviewGateBlocked"
	// EvtChangeReviewRequested records that the orchestrator asked an
	// agent to review a change set. Details: changeSet, hash, reviewer,
	// request (the REVIEW_REQUEST's id).
	EvtChangeReviewRequested EventType = "ChangeReviewRequested"

	// EvtChangeReviewed records a verdict on a change set bound to the
	// change it judged: an agent's REVIEW naming it (change=), or the
	// human's approval (:approve-change). Details: changeSet, hash,
	// reviewer, verdict, messageId, request.
	EvtChangeReviewed EventType = "ChangeReviewed"
	// EvtReviewStale records the reviews of a change set that count for
	// nothing any more: a newer change by the same author changed a file
	// it changed. Details: changeSet, by (the newer change set),
	// reviewers, superseded.
	EvtReviewStale EventType = "ReviewStale"
)

// Event is one entry in a task's chronological log. Events are append-only.
type Event struct {
	ID        EventID
	Type      EventType
	TaskID    TaskID
	AgentID   AgentID
	MessageID MessageID
	Timestamp time.Time
	// Summary is a short human-readable line rendered by the TUI and the log.
	Summary string
	// Details carries structured extras. Never put secrets in here.
	Details map[string]string
}

// String renders the event in event-log form, e.g. "12:01:20 AgentMessageSent
// opus -> codex DELEGATE".
func (e Event) String() string {
	return fmt.Sprintf("%s %-22s %s", e.Timestamp.Format("15:04:05"), e.Type, e.Summary)
}

// EventHandler consumes events. Handlers must not block the orchestrator.
type EventHandler func(Event)
