# Agent protocol

See also: [../README.md](../README.md), [architecture.md](architecture.md), [task-lifecycle.md](task-lifecycle.md).

The provider-neutral message protocol agents use to talk to the orchestrator and, through it, to each other. Types are defined in `internal/domain/message.go`; validation is in `internal/orchestrator/authority.go`; routing and recording in `internal/orchestrator/bus.go`; the reply parser in `internal/agents/core/reply.go`; the prompts in `internal/agents/core/prompt.go`.

## 1. The Message

| Field | Meaning |
|---|---|
| `ID` | `MSG-<hex>`, assigned by `MessageBus.Route` if empty. |
| `TaskID` | Set by `Route` to the task being routed, whatever the sender wrote. |
| `FromAgent` | The sender. For an agent's reply, the adapter's own agent id; a reply claiming another sender is refused (`IDENTITY_VIOLATION`). |
| `ToAgent` | A participant id, `*` (every other participant), or `human`. `orchestrator` is never a valid recipient. |
| `Type` | One of the types in section 2. |
| `Content` | Free text. |
| `Timestamp`, `Round` | Set by `Route`; `Round` is the task's round at routing time. |
| `RequiresResponse` | Set by the human's messages and the opening assignment; for agents, whether a message asks for a reply is read from its type (`ExpectsResponse`: `DELEGATE`, `QUESTION`, `IMPLEMENT`, `REQUEST_CHANGE`, and the orchestrator's `REVIEW_REQUEST`). |
| `ShortID` | `M<n>`, the message's number within its task in the order messages are recorded, given by `MessageRepository.Append` in the same transaction as the row (`sequences` row `msg:<taskId>`). Agents cite it in `re=` and `refs=`. Messages recorded before short ids existed have none. |
| `InReplyTo` | Pins a reply to one request: the header's `re=` (or `in_reply_to=`), the mock agents' replies and the orchestrator's own notes set it. An agent's value is checked before the message is recorded (section 6). |
| `Refs` | Up to five other messages of the task the reader should know about: the header's `refs=`, checked like `re=`. |
| `Metadata` | Extras: a `REVIEW`'s `verdict`, the change set a message is about (`change`) and, on a `REVIEW_REQUEST`, its hash (`hash`), a `FINAL_DECISION`'s `decision`/`reasoning`/`evidence`, the orchestrator's note kind, and the per-delivery context added for the recipient (section 7). Never credentials. |

## 2. Types and who may send them

| Type | Meaning (as the prompts state it) | Sendable by |
|---|---|---|
| `TASK_ASSIGNMENT` | hand over a whole part of the task | authority only; the task's opening brief is one, sent as `human` |
| `DELEGATE` | investigate and report back | authority only |
| `IMPLEMENT` | change files | authority only; refused if the recipient is read-only |
| `QUESTION` | you need information | anyone |
| `ANSWER` | reply to a request | anyone |
| `IMPLEMENTATION_RESULT` | what you changed, where | anyone |
| `TEST_RESULT` | command, exit code, output | anyone |
| `STATUS_UPDATE` | progress on longer work | anyone |
| `INFORMATION` | something others should know; asks nothing | anyone |
| `PROPOSAL` | a plan or change for others to weigh | anyone |
| `REVIEW` | a judgement, with `verdict=approve\|changes\|reject` | anyone |
| `CHALLENGE` | you disagree; give the evidence | anyone |
| `REQUEST_CHANGE` | send work back, saying what must change | authority only |
| `APPROVE` | accept a proposal or result | authority only |
| `REJECT` | turn it down, saying why | authority only |
| `FINAL_DECISION` | the outcome; ends the task | authority only |
| `ERROR` | how the orchestrator reports a refused or unreadable reply | offered to no agent |
| `REVIEW_REQUEST` | review one change set, and reply with a `REVIEW` naming it | the orchestrator only; offered to no agent and refused from every agent |

`MessageType.RequiresAuthority()` is true for the seven authority-only types. A supporting agent is offered only the others (`domain.AllowedTypes`), and a refusal tells it what to send instead (`domain.SupportingAlternative`): a `REVIEW` with a verdict instead of `APPROVE`/`REJECT`/`REQUEST_CHANGE`, a `QUESTION` instead of `DELEGATE`/`IMPLEMENT`/`TASK_ASSIGNMENT`, a `PROPOSAL` instead of `FINAL_DECISION`.

An agent's role narrows this further (`domain.AllowedTypesFor`, with the role read through `domain.RoleOn`, which takes an unknown or unset role as `IMPLEMENTER`). The role is the one the agent was registered with, unless the task gives it a narrower one (`Task.Roles`, set with `:role`): a task's role never widens the agent's, and one stored that cannot be read, `AUTHORITY` among them, counts as `OBSERVER`. The agent's prompt, its tools and what it may send all follow the role on the task, and change from its next turn when the human changes it. "Anyone" in the table means any agent whose role allows it:

| Role | May send |
|---|---|
| `AUTHORITY`, `IMPLEMENTER` | every type a supporting agent may send |
| `REVIEWER` | `QUESTION`, `ANSWER`, `INFORMATION`, `PROPOSAL`, `REVIEW`, `CHALLENGE`, `STATUS_UPDATE`; it changes no files and runs no commands |
| `OBSERVER` | `INFORMATION`, `STATUS_UPDATE`, and a `QUESTION` to `human` only; it changes no files and runs no commands |

The task's authority may send every type whatever its role, though a `REVIEWER` or `OBSERVER` holding it is still read-only. Each agent's prompt offers only what its role may send. A refused type is a `ROLE_VIOLATION`, whose notice says what the role may send instead (`domain.AlternativeFor`): a reviewer asked for `IMPLEMENTATION_RESULT` or `TEST_RESULT` is pointed at a `REVIEW` or `INFORMATION`, an observer at `INFORMATION`, `STATUS_UPDATE` or a question to `human`. An agent's `ERROR` is accepted from every role, although no agent is offered it.

A `REVIEW_REQUEST` is the orchestrator's alone (`MessageType.OrchestratorOnly`). `AllowedTypesFor` offers it to no role, the authority's included, so an agent's is a `ROLE_VIOLATION` whatever its role and whether or not it holds the authority; the notice says to send the agent a `QUESTION` naming the change set (`change=CS-7`) instead.

## 3. The three kinds of sender

- **Agents**, through their adapters. Everything they send is validated.
- **The human** (`human`): instructions, follow-ups, the opening assignment, a rejection of a held decision (sent as a `REJECT` to the authority). The human's messages are checked only for routing, never for authority or the task's state.
- **The orchestrator** (`orchestrator`): its own notes to agents, sent as `INFORMATION` (reminders, checkpoints, resume and retry notes, authority changes, requests closed as unanswered, a dropped agent, a deferred decision, what the automated checks found in a change set, a verification run that did not pass, a decision's gates that passed) or `ERROR` (a refused action, an unreadable or partly readable reply), each marked with metadata naming its kind. The prompts show them as notices that need no reply. It also asks one agent to review one change set with a `REVIEW_REQUEST` (section 5), which is not a note: it is framed as a message (`--- INCOMING REVIEW_REQUEST FOR CS-7 FROM orchestrator ---`) and asks for a `REVIEW`. A note never opens or answers a request, and an agent addressing `orchestrator` is refused with a reason. History written before the orchestrator had its own id recorded these notes as `human`; `domain.FromOrchestrator` recognises them by their metadata, and every reader of the history uses that one rule.

Neither `human` nor `orchestrator` (nor `*`) can be an agent's id: recruiting and task creation refuse them.

## 4. Only the authority is briefed

`Orchestrator.assign` sends the opening `TASK_ASSIGNMENT` to the authority and nobody else; supporting agents stay idle until asked. Briefing everyone was tried and broke the authority model in a live run: a supporting agent answered unprompted and moved the task before the authority had planned anything. The brief names the idle participants and includes the team roster with guidance on choosing among them. The task travels with every delivery, so a supporting agent's first `DELEGATE` still tells it the task, its role and who it may address. Tests: `TestOnlyTheAuthorityIsBriefed`, `TestEndToEndMockFlow`.

## 5. Requests and answers

The request ledger (`domain.BuildLedger`) is derived from the history whenever it is needed. A message opens a request when it is addressed to one party and asks for a reply (by type for agents, by `RequiresResponse` for the human); the opening assignment, `ERROR`, `FINAL_DECISION` and broadcasts do not. A message that names the request it answers (`InReplyTo`, an agent's `re=`) closes that request and no other. Otherwise, a later message from the recipient to the asker (or a broadcast) closes it, with two exceptions: a `QUESTION` back does not answer the request it asks about, and a `STATUS_UPDATE` does not finish a `DELEGATE`, `IMPLEMENT` or `REQUEST_CHANGE` (it does answer a `QUESTION`, or the human). A reply to whoever started a chain of requests closes the chain down to the agent replying. The orchestrator's notes neither open nor close requests, except its closing note for a request left unanswered after a reminder.

**Review requests.** `Orchestrator.RequestReview` asks one agent to review one change set with a `REVIEW_REQUEST` from `orchestrator`, which opens a request owed by that agent; one from anyone else opens nothing. Only that agent's `REVIEW` with a verdict closes it, and only one that names the change set (`change=CS-7`) or the request (`re=`): a review of another change set, another agent's, or one without a verdict leaves it open, and no reply closes it by position. The request says which change set, by whom and how large, for which task; its files with the lines added and removed; what the automated checks found, with the human's waivers, or that they have not run; what to check; and whom to send the `REVIEW` to: the change's author when that is another agent still on the task, else the authority, else `human`. It names the patch only when the file is there, as kept for the human, since the review refuses agents' reads of `.ritam/`; it names no verification result yet. File names and the checks' text are written one to a line, Go-quoted when they are not plain printable text, so none can start a line of its own. The reviewer answers with, for example:

```
@@ORCH type=REVIEW to=codex-1 change=CS-7 verdict=approve        (Claude Code)
##CODEX TYPE=REVIEW TO=codex-1 CHANGE=CS-7 VERDICT=approve       (Codex)
```

A reviewer's role guide explains this in its dialect; another agent asked has the request's last line. `RequestReview` refuses (`ErrReviewRefused`), sending nothing, a task finished or not yet started, a change set reverted, superseded or landed, a reviewer that is not an agent on the task, was dropped or is an observer, the change's author unless the task's policy allows it (`allowSelf`), and an agent already asked for that change set that has not answered. The chase reminds the agent once, naming the change set its `REVIEW` must name, and after another wait closes the request as unanswered: the closing note is addressed to the agent, recorded and delivered to nobody, and a `RequestAbandoned` event names the change set (`changeSet`). A resume asks for the review again, and the team board shows it as `owes a review of CS-7`. The orchestrator asks for a review when a decision waits for one (below) and when a newer change makes a review stale; nothing yet asks as each change set is checked. Tests: `TestReviewRequestOpensLedgerRequest`, `TestReviewWithChangeClosesRequest`, `TestAReviewRequestIsRefused`, `TestAHostileFileNameStaysOnItsLine`, `TestChaseRemindsReviewer`.

**Reviews bound to a change set.** With `review.changes.gate` on (the default), a `REVIEW` that names a change set (`change=CS-7`, or `CS-007` as it is stored) is a verdict on that change set as it stands. It is checked after the links (section 6): a change set that does not exist, or is another task's, is refused as a `PROTOCOL_VIOLATION` (`unknown change set CS-9`), and so is a `REVIEW` naming one with no verdict. Otherwise the verdict is stored (`domain.ChangeReview`, table `change_reviews`) in the same transaction as the message, with the change set's hash, or the hash its `REVIEW_REQUEST` asked about when it answers one, and a `ChangeReviewed` event; `reject` also moves the change set to `rejected`. A `REVIEW` whose sender may not review the change set, by the rule `RequestReview` uses (not an agent on the task, dropped, an observer, or its author unless `allowSelf`), or of a change set reverted, superseded or landed, is delivered as advice, its sender told in the partial-reply notice that it counts for no gate, and nothing is stored. A `REVIEW` without `change=` is advice, as before, and counts for nothing.

A stored review counts for its change set's review gate only while its hash is the change set's, the change set is not superseded, and it is not stale; whether its reviewer may review is read again when the gate is, so an agent made an observer since counts no more. When a newer change set by the same author changes a file an open older one changed, every review of the older one is marked stale (`ReviewStale`), and each agent whose review went stale is asked to review the newer one, and the older one again if it stays open. The older one is superseded (and the newer one's `supersedes` names it) only when the newer one changed every file it changed: each change set is what one turn changed, so one with a file the newer change left alone still holds work no other review covers. The human's stale approval is not asked for again; the gate says how to give it. Each reviewer's latest verdict that counts is read: enough approvals (`review.changes.required`, and one for a change the checks found suspicious or worse) pass the gate; one `changes` fails it until a newer change set supersedes the one it judged; one `reject` fails it; fewer approvals wait. The human's `:approve-change` passes it whatever the agents said. Tests: `TestReviewBoundToHash`, `TestReviewFromIneligibleIgnoredForGate`, `TestAReviewOfAnUnknownChangeSetIsRefused`, `TestEachVerdictMovesTheGate`, `TestSupersedeMarksStaleAndRerequests`, `TestAChangeToSomeOfTheFilesLeavesTheOlderOpen`, `TestStoredReviewsCountAfterARestart`.

**A decision waits for its gates.** A `FINAL_DECISION` from the authority is taken up only once every change set of the task that still bears on the workspace has passed its gates: its checks (each harmful finding waived), its review gate when it needs a review, its human gate when the policy asks for the human, and, for each author's newest change set, its after-change verification; with the verification of the workspace before the decision ([verification.md](verification.md)). A reverted or landed change set bears on nothing; a superseded one keeps its checks gate alone. While a gate waits, the decision is deferred, once: one `DecisionDeferred`, one `ReviewGateBlocked` naming the gates and change sets, and one note to the authority saying what it waits for; the reviewers the task's policy names are asked, and a waiting gate's reason says who was asked, or that the human may approve the change with `:approve-change CS-7`. The authority is told when every gate has passed (`gates-passed`), once, and sends its decision again; a gate that fails meanwhile is told to it once (`verification-failed`), with what the human may do. A decision sent while a gate has failed is held for the human, with a `GATES_FAILED` caveat on it, whom `:approve` and `:reject` serve as before. Tests: `TestFinalDecisionDeferredUntilReviewed`, `TestGatesPassedNotifiesAuthority`, `TestAChangesVerdictHoldsTheDecisionUntilANewerChange`, `TestAFailedGateHoldsTheDecisionForTheHuman`, `TestTheHumanApprovesAChangeWhileADecisionIsHeld`, `TestTheHumanWaivesAFindingWhileADecisionIsHeld`, `TestTheGateCanBeTurnedOff`.

The ledger drives reminders, pauses for an unanswered human question, the caveat recorded on a decision taken with requests open (`CAVEAT:` in the decision's evidence, see `TestDecisionWithUnansweredQuestionIsRecorded`), and the hold on a decision while implementation is outstanding ([task-lifecycle.md](task-lifecycle.md)).

## 6. Validation

`AuthorityManager.Authorize` runs on every message before it is recorded. In order:

1. The type must be known, else `PROTOCOL_VIOLATION`.
2. A message from `human` or `orchestrator` goes straight to the routing check.
3. A task that is `PAUSED`, `COMPLETED`, `FAILED` or `CANCELLED` accepts nothing from an agent: `STATE_VIOLATION`.
4. The sender must be a participant: `IDENTITY_VIOLATION`.
5. An authority-only type from anyone but the task's authority: `AUTHORITY_VIOLATION`.
6. A type the sender's role may not send, or an observer's `QUESTION` to anyone but `human`: `ROLE_VIOLATION` (section 2), reported as an `AuthorityViolation` event. An agent's `ERROR` is never refused for its role; its `REVIEW_REQUEST` always is, the authority's included. Tests: `TestReviewerCannotSendImplementationResult`, `TestObserverOnlyInformational`, `TestAgentCannotSendReviewRequest`.
7. A `REVIEW` verdict must read as approve, changes or reject (common spellings are normalised): else `PROTOCOL_VIOLATION`. A verdict on any other type is dropped.
8. Routing: the recipient must be `*`, `human` or another participant of the task; empty, self-addressed, `orchestrator` or a non-participant is a `ROUTING_VIOLATION`.
9. An `IMPLEMENT` to an agent that cannot write files is a `ROUTING_VIOLATION` naming the agents that can. `REQUEST_CHANGE` is let through: it is also how the authority asks a read-only reviewer to revise its own work.

Then `MessageBus.checkLinks` checks an agent's links, which are optional: `re=` must name a message of the task sent to the sender (to it, to everyone by someone else, or a notice), since answering anything else would close another agent's request; `refs=` must name messages the sender sent or was sent, at most five (the rest are not looked at), since each is quoted to a recipient that was not sent it; `change=` must read as a change set id (`CS-7`, or `CS-007` as it is stored; it is kept as `CS-7`). Short ids are turned into the ids they stand for. A link that does not hold is dropped, not refused: the message is delivered and the sender gets the partial-reply notice (section 8) naming it. Tests: `TestReMustNameAMessageTheSenderWasSent`, `TestRefsAreCheckedAndLimited`, `TestChangeIsAChangeSetID`, `TestReInvalidIsProtocolNoteNotRejection`.

Separately, `Orchestrator.handleOutbound` refuses a reply whose claimed sender differs from the adapter that produced it, and one from an agent running under a reserved id.

A refused message is recorded as an event (`AuthorityViolation` or `ValidationRejected`), never stored as a message and never delivered. The sender gets an `ERROR` notice naming the type, the violation and the reason (not when the refused message was itself an `ERROR`, the sender is not a participant, or the task is paused or finished). The task continues, but the notice starts the agent's next turn, so refused replies are capped as unreadable ones are (section 8) and share their count: a reply counts once however many of its messages were refused, and after two in a row a supporting agent is dropped and the authority told; an authority's task is paused, saying what was refused. Not counted: a refusal because the task is paused or finished, and one that starts no turn (of an `ERROR`, or from a sender that is not a participant or was dropped). Counted refusals count toward the stall limit too. Tests: `TestAuthorityViolationIsRejected`, `TestAgentsCannotActOnAStoppedTask`, `TestRejectedActionIsReportedBackToTheAgent`, `TestAnAgentWhoseRepliesAreAllRefusedIsCappedLikeAnUnreadableOne`.

A task must have an authority and at least one other participant, with no participant listed twice (`TaskManager.Create`; `TestAuthorityOnlyTaskIsRejected`, `TestDuplicateParticipantIsRejected`).

## 7. What a delivery carries

A valid message is recorded together with a queued delivery for each recipient that will be handed it, in one transaction. It reaches the recipient in its next turn, combined with whatever else waits for it (see [architecture.md](architecture.md)). The messages of one reply are read one at a time; a recipient with a message of a reply still being read is handed nothing until the sender's turn has ended (its usage report or failure is read, or the run stops), or `communication.batchBoundary` (2 seconds) has passed, so it reads the whole reply in one turn. Only a sender whose adapter reports usage after each turn holds anyone. With `communication.settle` set (off by default), an idle agent's turn also waits until no message that wakes it has come for that long, and never longer than `communication.maxSettle` (2 seconds) after the first, so messages from several agents that come close together share one turn. A turn held either way counts as work in progress: the idle timer, a follow-up's end, the chase and the quiescence rule wait for it (`TestTwoMessagesOneTurn`, `TestBoundaryCapReleases`, `TestABoundaryEndsWithTheReply`, `TestSettleCombinesSenders`, `TestMaxSettleCapsTheSettle`, `TestBoundaryOff`). Each recipient's copy, never the stored message, gets:

- `knowledge`: up to six relevant shared-knowledge entries (`communication.knowledgeLimit`), shown as `RELEVANT PROJECT KNOWLEDGE`, within `communication.knowledgeBytes`; and, while the orchestrator knows which entries the agent's session was shown, only the entries it was not (see below);
- a recap of the task so far, used only when the agent starts or rebuilds a session. With `communication.recap: v2` (the default) it is where the task stands, built from the record (`orchestrator.recapV2`) under the heading `RECAP (you have no earlier memory of this task; this is where it stands)`: a line with the task's state, its authority, when it was created and how many messages the recipient was party to; then, each only when there is something to say, the latest decisions, what the recipient owes (the open requests to it, a `REVIEW_REQUEST` among them, with what answers it) and what it waits on (its open requests to others), its latest messages, its change sets with their worst findings, and the latest of the conversation. A supporting agent is shown only the messages it was party to, the decisions made by a `FINAL_DECISION` it was party to, and the change sets it made or was asked to review; the authority is shown everything. The message being delivered, a message refused for carrying a planted secret and a superseded decision are left out; everything an agent or the human wrote is put on one line in quotes; times are clock times, so the same record gives the same bytes. It never exceeds `communication.recapBytes` (2000 by default): the conversation is cut first, then the recipient's own messages, the change sets and the decisions, and what it waits on and owes only when nothing else is left, each part it may have to act on saying how much it left out. With `v1` it is the last 15 messages the recipient was party to (everything for the authority) under `CONVERSATION SO FAR`, as before (`TestRecapV2Sections`, `TestRecapV2Budget`, `TestRecapV1Unchanged`);
- a thread note when the request is part of a question the human asked, saying it may answer the human directly;
- the team roster and board (who may write and build, who is working, unread counts, who waits on whom), and, while the orchestrator knows which board the agent holds, what changed on it since (see below);
- when the task or the day has a cost limit, the turn's spending allowance (Codex turns get none; the Claude Code adapter passes it as `--max-budget-usd`);
- with short ids on (`communication.shortIds`, the default), a mark that ends each message's frame with its short id (`--- INCOMING QUESTION FROM opus-1 · M12 ---`, `=== 1 of 2 · QUESTION from opus-1 · 15:04:05 · M12 ===`; a message without one shows its full id) and adds the line `Add re=<id> when you answer a specific message; ids are in each message frame.` to the reply format; and, after the message, a line `Referenced M3 (QUESTION from opus-1, 15:02): <first 300 characters>` for each message the sender referred to (`refs=`) that the recipient neither sent nor was sent. Switched off, none of these is added and the prompts read as before (`TestShortIDsOffLeavesThePromptsAsTheyWere`, `TestRefsExcerptOnlyIfUnseen`).

A message to `human` is never delivered to an agent; a message to a dropped agent is recorded and its sender told it was not delivered; a `FINAL_DECISION` that completes the task at once is recorded without waking the recipients.

### Wake and passive deliveries (FYI)

With `communication.passive` on (the default), each delivery is queued as **wake** or **passive** (`domain.DeliveryModeFor`, stored as the delivery's mode). The first rule that matches decides:

1. to an observer: passive (an observer is never woken);
2. from the human: wake;
3. a request to the recipient (`RequiresResponse`, or `DELEGATE`, `QUESTION`, `IMPLEMENT`, `REQUEST_CHANGE`), to it or to everyone: wake;
4. `TASK_ASSIGNMENT`, `DELEGATE`, `IMPLEMENT`, `REQUEST_CHANGE`, `APPROVE`, `REJECT` or `CHALLENGE`, to it or to everyone: wake;
5. a message the request ledger takes as the answer to a request the recipient asked (by `re=`, or by its matching), whatever its type: wake;
6. a `REVIEW` to it with verdict `changes` or `reject`: wake;
7. an orchestrator notice: wake, but for the ones that only inform (`retrying`);
8. anything else: passive. That is an `INFORMATION`, a `STATUS_UPDATE`, a `PROPOSAL`, a copy of a `FINAL_DECISION`, a broadcast note, and every copy of a message addressed to someone else. A pure acknowledgement is decided before these rules (below).

A passive delivery does not start a turn. It waits in the inbox and rides along with the recipient's next turn, after what woke it, under the framing line `=== FYI (no reply needed unless it changes your work) ===` (a passive message handed over alone is headed the same way). Every prompt then carries the rule `Messages under FYI are for your information; reply only if they change what you are doing, otherwise reply NO_REPLY.` An agent answers what woke it as usual, and replies about an FYI message only when it changes its work; a turn of nothing but FYI is answered with `NO_REPLY` unless something in it calls for a reply. The heading is a framing line, so one written in a message's text is quoted (`> === FYI ...`) and cannot hide the rest of a message.

No passive delivery is left behind. When the task is quiet (no turn running, about to be retried or still owing output, and no wake delivery waiting for anyone, held or not), the run loop starts one turn for what is passive: the authority's, if anything waits for it, otherwise the agent's whose passive delivery has waited longest. That turn is recorded with `Passive` set; every other turn, a retry of it included, without. A passive delivery older than `communication.maxPassiveAge` (10 minutes) wakes its agent, an observer's excepted, and the idle timer hands over what is passive before it pauses a task. A turn that fails puts its passive deliveries back in the queue as passive. With `communication.passive` off every delivery wakes, as before, and one stored as passive wakes too (`TestDeliveryModeTable`, `TestPassiveRidesAlongWithWake`, `TestQuiescenceFlushesPassiveToAuthority`, `TestPassiveAgesIntoWake`, `TestIdleTimerFlushesPassiveBeforePause`, `TestObserverNeverWoken`, `TestPassiveSwitchOff`).

### Pure acknowledgements

A pure acknowledgement is recorded like any message, marked `ack=true`, and with `communication.dropAcks` on (the default) delivered to nobody: each of its deliveries is stored already acknowledged, so it starts no turn, waits in no inbox, never rides along under FYI and shows on no board as unread. `domain.IsPureAck` decides, for every recipient alike, and all of these must hold:

- its type is `INFORMATION`, `STATUS_UPDATE` or `ANSWER`, it does not ask for a response, and the request ledger does not take it as the answer to any request (an answer someone is waiting for is always delivered, however it is worded);
- it is an agent's, not the human's or the orchestrator's, and it names no change set (`change=`) and refers to no message (`refs=`);
- its trimmed text is at most `communication.ackMaxBytes` (160) bytes, with no `?`, no backtick and no path (a word with `/` or `\` and a `.`);
- lower-cased and without punctuation, it is or starts with one of `ok`, `okay`, `thanks`, `thank you`, `got it`, `noted`, `acknowledged`, `ack`, `understood`, `will do`, `sounds good`, `great`, `perfect`, `agreed`, `roger`, `on it`, `copy that`, and what follows is at most 60 characters with no digit and none of the words that turn, report, ask or add (`but`, `not`, `still`, `done`, `fixed`, `fails`, `please`, `need`, `also` and the like; `domain.ackStopWords`).

"done" is not a phrase: "Done." and "Ok, done." report finished work and are delivered. With `communication.dropAcks` off an acknowledgement is still marked, and is passive as above (with `communication.passive` off too, it wakes as before). The timeline shows each dropped delivery as received, not delivered; `ritam stats` counts them (`TestIsPureAckPositive`, `TestIsPureAckNegative`, `TestAckRecordedNotDelivered`, `TestDropAcksOffMakesPassive`, `TestAnAckNeverHidesAnAnswer`).

### The team board as changes

With `communication.deltaBoard` on (the default), an agent whose CLI session holds an earlier board is shown only what changed on it since, in place of the full board and the paragraph on how to read it:

```
TEAM CHANGES since your last turn:
id      model        role       state    spent
opus-1  claude opus  authority  working  $0.42
- opus-1: waiting on codex-1 (IMPLEMENT, 2m)
- sonnet-1: no unread messages, waiting on nobody, owes nothing
(unchanged: sonnet-1 idle, codex-1 idle)
```

The roster rows that changed come first, in a table of their own with the column names; it keeps every column a shown row changed in, even one the full board leaves out because everyone now agrees on it. Then each participant's line of unread messages, waiting and owing that changed or opened, given whole, and each that went away, as `no unread messages, waiting on nobody, owes nothing` (`- human: waiting on nobody` for the human's line); a participant no longer on the task is `no longer on the team`. When some row changed, the state of each participant whose row did not comes last. When nothing changed the board is one line, `TEAM: no changes since your last turn.` A request that only grew older is not a change.

The full board is sent when there is any doubt about which board the agent holds: on its first delivery in a run; after a turn that failed, was killed, is retried or has not been seen to complete (its prompt may or may not have reached the agent), the retry itself included; and every `communication.boardFullEvery` deliveries (10), the full one counted, whatever started the turn. Every delivery carries the full board as well, and a prompt that opens a session, new or rebuilt after the CLI lost one, always shows it, so an agent in a new session never reads a board of changes. Nothing reports yet that a CLI compacted a session; `boardFullEvery` bounds how long an agent can build on a board it lost that way. With `communication.deltaBoard` off every delivery shows the full board, word for word as before (`TestBoardFullFirstThenDelta`, `TestBoardFullEveryN`, `TestBoardNoChangesOneLine`, `TestBoardFullAfterSessionChange`, `TestBoardOffIsTodaysBoard`).

### Knowledge once per session

With `communication.knowledgeDedup` on (the default), an agent whose CLI session was shown a knowledge entry is not shown it again in that session unless the entry changed since. A turn that continues the session shows, in place of `RELEVANT PROJECT KNOWLEDGE`, only the entries the session was not shown, or was shown before they changed, under the heading `KNOWLEDGE (new since your last turn):`, and no knowledge at all when there are none. An entry counts as shown only once the turn that carried it is seen to complete. After a turn that failed, was killed, is retried or has not been seen to complete, and on an agent's first delivery in a run, all the knowledge is shown again, and a prompt that opens a session, new or rebuilt, always shows all of it. With either `knowledgeDedup` or `knowledgeBytes` on, the knowledge is found as the turn is handed over, for all the messages it carries, and the entry recorded from one of those messages (an `ANSWER`, a `TEST_RESULT`, ...) is never shown as its knowledge. A delivery carries at most `communication.knowledgeLimit` entries (6), not counting those its session already holds.

The knowledge of one delivery takes at most `communication.knowledgeBytes` (1500): entries are added in the order they rank, and the first that does not fit whole is cut to fit and ends `[cut to fit; the rest of <entry id> is not shown]`; no entry after it is added. A cut entry is offered again in the next turn, and counts as shown only once it came first and so could never fit whole; an entry of which fewer than 40 bytes of its body would fit is passed over for the entries after it. With `knowledgeDedup` off and `knowledgeBytes: 0`, every delivery carries its knowledge as before (`TestKnowledgeNotRepeatedInSession`, `TestKnowledgeRepeatedAfterUpdate`, `TestKnowledgeBudgetTruncates`, `TestKnowledgeNewSessionSeesItAgain`, `TestKnowledgeFailedTurnNotSeen`, `TestKnowledgeOffIsTodays`).

## 8. The reply format

Each prompt ends with the reply format. The agent does its work, then writes one final message that starts with a header line, followed by the body; several messages are several header-and-body blocks:

```
@@ORCH type=ANSWER to=lead            (Claude Code)
##CODEX TYPE=ANSWER TO=lead           (Codex)
```

The example in every prompt is built from the task: a type that agent may send, to an id it may address. Both adapters parse replies with `core.ParseReply`; only the marker differs.

- **Header fields.** Keys are case-insensitive; `key=value`, `key: value` and `key = value` are read, and a value may be quoted. `type` and `to` are required; `verdict`, `re` (the message this one answers; `in_reply_to` is read the same, and `re` wins when both are given), `change` (a change set, `CS-7`) and `refs` (comma-separated, `refs=M3,M7`; quote it to put spaces in) are optional, and `item` is read and ignored. `re` and `refs` take a short id (`M12`) or a full id; reading stops at the first word that is not a field, so prose on the header line is ignored. Trailing punctuation and markdown emphasis are trimmed from a value (a lone `*` stays the broadcast address).
- **Decoration.** A header that is fenced, bulleted or quoted is still a header. Text before the first header is dropped.
- **`NO_REPLY`.** A reply that is empty or exactly `NO_REPLY` (code fences ignored) is the agent saying nothing; no message is produced and it is not a failure. The prompts offer it for when nothing is asked of the agent, and ask agents not to send thanks or acknowledgements; one that is sent anyway is recorded and delivered to nobody (section 7).
- **Partly readable.** An unknown type is delivered as `INFORMATION`; a block with no recipient is dropped; a link that does not hold (section 6) is dropped. The rest of the reply is delivered and the agent is sent an `ERROR` notice saying what to correct.
- **Unreadable.** A reply with text but no header, or none of whose blocks can be delivered, is a `malformed` failure carrying the raw text. It never becomes a message, and it does not fail the task: the agent is shown what it sent and the exact header to write, with this task's real ids, and asked again. After two unreadable replies in a row a supporting agent is dropped from the task and the authority is told; an authority's task is paused, quoting what it sent. A refused reply counts toward the same two (section 6), and a message of the agent's that is routed clears the count. Unreadable replies count toward the stall limit.

For Claude Code the reply is the `result` of the final `stream-json` event; for Codex it is read from the `--output-last-message` file. Only the CLI's final message is delivered, which is why the prompts say text before the last tool call is lost.

## 9. The prompts

`core.RenderBrief` (a new or rebuilt session) and `core.RenderTurn` (every resumed turn) lay a prompt out in the same order: who the agent is and its role on this task (authority, supporting, reviewer or observer), the task (a resumed turn repeats its title and the first lines of the description), who it may address (dropped agents left out), shared knowledge, the recap (new sessions only), what arrived, the rules (how it works with the others, and either the read-only note or its write rules for the access level), and last the reply format with the types this agent's role may send, each with its meaning (a reviewer's or observer's rules carry the read-only note, whatever it was let write). With lanes on (`lanes.enabled`), an agent that may write on the task works in its lane: its write rules name the lane as the project folder it may write in, and add that the folder is its own copy of the project for this task, that no other agent sees its edits there nor it theirs until the change is landed, and that it holds no git repository, so git commands find none and there is no history to commit to (`core.LaneRules`). The other agents' messages still name files by their paths in the project, which are the same in the lane. Golden files under `internal/agents/core/testdata/prompts` and `internal/orchestrator/testdata/prompts` pin the text (`TestGoldenPromptsMatchTheirFiles`).

## 10. Disagreements

Every routed `CHALLENGE` creates a `domain.Disagreement`: the challenger, the challenged agent, the disputed claim (the message the challenge replies to, else the challenged agent's latest message), the counterclaim and any evidence. A `FINAL_DECISION` resolves every open disagreement with the decision's text; a human rejecting that decision reopens them. Records are updated, never deleted. They are stored and readable through `app.Service.TaskDisagreements`, which is not yet on `ports.Service`; the UI does not show them. Tests: `TestChallengeLoopIsPausedAsAStall`, `TestFinalDecisionResolvesOpenDisagreements`.
