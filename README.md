# Ritam

*Ṛtam* (ऋतम्) is the Vedic principle of order that keeps everything on its proper course. Here it is the orchestrator that keeps every agent within its role.

A local, terminal-based orchestrator that coordinates several coding-agent CLIs (Claude Code, Codex) on one task, with one agent holding final decision-making authority and the others investigating, implementing and reviewing. The orchestrator, not any agent's own reasoning, owns task state, message routing and the authority model, and enforces them in code.

It runs offline against scripted mock agents by default; `-real` drives the real `claude` and `codex` CLIs, one process per agent turn, each agent resuming its own CLI session for the task.

## Status

| | What |
|---|---|
| **Implemented** | Task state machine, authority enforcement and routed messages; decisions with a superseded-never-deleted history; the event log; the terminal UI and `-headless`. Claude Code and Codex adapters: one CLI process per turn, the prompt on stdin, the agent's session resumed every turn, output streamed live to the UI. SQLite storage (the default) with transactions, versioned task rows, a durable delivery queue and a record of every agent turn, with what its prompt was made of and how full its context was; `ritam stats` and an offline replay benchmark of the prompts and deliveries. Short message ids (`M12`) in every message's frame, which agents cite to say which message they answer (`re=`) or which others the reader should see (`refs=`). Passive deliveries: a message that asks nothing of its recipient waits for its next turn under FYI instead of starting one, and a quiet task hands what waits over, so none is lost and no task stands still on one. A pure acknowledgement ("Thanks, got it.") is recorded and delivered to nobody. A reply of several messages reaches each recipient in one turn: a recipient's turn waits for the rest of a reply still being read, two seconds at most, and an optional settle window lets close-together messages from several agents share one. A recap for an agent that starts or rebuilds its session that says where the task stands, built from the record: its state, the decisions, what the agent owes and waits on, its change sets and their findings and the latest of the conversation, only what the agent was party to, within a byte budget (`communication.recap: v1` keeps the transcript of the last 15 messages). The team board as changes: an agent whose session holds an earlier board is shown only what changed on it, with the full board again after any doubt and every ten deliveries. Project knowledge once per session: an agent whose session was shown a knowledge entry is not shown it again unless it changed, and the knowledge of one delivery keeps within a byte budget, the first entry that does not fit cut and marked. Decisions held for the human that can be answered, approved or rejected, and that survive a pause and a restart. A failure policy by kind: retries with backoff, a supporting agent dropped, the task paused when it is the authority; a task is never failed over one agent. Retry of a `FAILED` task. Queued runs shown and cancellable. Spending limits per task and per day, the day's record shared safely between ritam instances and failing closed. Raising a task's limits. Strict, validated settings and `ritam config check`. Access levels, the protected-file guard, backups and restore. Every tool call a Claude Code agent makes goes through ritam's hook first and is decided by ritam's review: parsed (bash, PowerShell, cmd, file tools), with the scripts it runs through npm, make or just read from the workspace, checked against ritam's rules and the turn's history, then refused, refused with the task paused, put to you, or passed, by the review mode (auto or manual); each turn is checked for calls that got past the hook. Per-turn change capture: what each turn of an agent that may write changes in the workspace is stored as a change set linked to the turn and shown in the conversation, and what changed between turns as one of its own. A change set shown as a patch (`:diff`) and reverted (`:revert`) through a journal that a restart finishes. Roles: a `REVIEWER` and an `OBSERVER` send only the message types their role allows and are read-only whatever they were let write. |
| **Partly implemented** | Per-turn spending cap: Claude Code only; whether the CLI's `--max-budget-usd` counts only the turn on a resumed session is unverified (see [Limits](#long-tasks-limits-and-spending)). Codex spending: tokens are counted and limited, no dollar figure. An independent reviewer: a `REVIEWER` is read-only and limited to its message types, and each task keeps a review policy (approvals needed, its reviewers, the human's approval; defaults in `review.changes`) and roles of its own that narrow an agent's (`:review-policy`, `:reviewers`, `:role`), and the orchestrator can ask an agent to review a change set (`REVIEW_REQUEST`), a request the agent owes until its `REVIEW` names the change set, is reminded of and closed when it stays unanswered. A `REVIEW` that names a change set counts for that exact change, goes stale when the author changes its files again, and a `FINAL_DECISION` waits until every change set has passed its gates: its checks, its reviews, its verification and your approval when the policy asks for it (see [Decisions that wait for you](#decisions-that-wait-for-you)); `:approve-change` and `:waive` let one through. But reviewers are asked only when a decision waits and the policy names them: with `reviewers: auto` nobody is asked, and a review comes from an agent that sends one on its own or from you. Claude Code's command sandbox: macOS, Linux and WSL2 only, none on native Windows. The review: PowerShell is read by ritam's own tokenizer, not PowerShell's parser; scripts are followed through npm, pnpm, yarn, bun, make and just only, and a makefile's or justfile's variables stay unexpanded, so a recipe whose program is one (`$(CC)`) is asked about at every level; no reviewer model; in auto mode a destructive command the rules do not foresee still runs. Codex's tool hook: installed, not yet run live. Disagreement records: stored and resolved, not shown in the UI. Turn records: stored, not shown in the UI. Shared knowledge: substring search only. `-demo` / `tui.demoOnStart`: present, but the task it creates is refused (see [Running](#11-running)). Ritam's own command sandbox (`internal/sandbox`, the `sandbox:` settings, `ritam sandbox status` and `cleanup`): sandbox profiles and their checks, the choice of backend and the `none` backend, which confines nothing; on native Windows the `windows-lowil` backend, which runs a command at low integrity so it writes only its write roots and private folders (labelled low for the task, and put back after it) and not the registry or the Startup folder, and keeps every process it starts in a job with its limits and off the desktop, but leaves reads and the network open and cannot run MSYS2 programs, Git Bash's bash among them, which Windows refuses at low integrity; the tickets the review server issues and `ritam sandbox exec`, which redeems one once and runs its command in its sandbox; a sandboxed command's environment (`sandbox.BuildEnv`), which passes only the names on its lists, never one that looks like a secret or is ritam's own, and moves temp, home and the toolchains' caches and settings into its private folders. Planted secrets (`sandbox.honeytokens`, on by default): a fake AWS key pair and npm token made for each task and kept in memory only; a tool call, a ticket's command or a message that carries one is refused, the message delivered to nobody, and the task paused (`HoneytokenTripped`), and no event, log line or stored message keeps the value. No tool call is rewritten to the sandbox yet, so no agent's commands run in it, get its environment or find the planted files, and no sandbox check verifies a backend yet. Automated checks on a change set (`internal/review/changecheck`): the framework and its catalogue of checks (secrets and ritam's review rules, protected and sensitive files, dependencies, binaries, size, deletions, weakened tests and gates, generated and vendored files, hidden Unicode, conflict markers, ignored files, file modes, new network endpoints), with their `review.changes` settings, run on every captured change set, with a search for the planted secrets in the lines it added: a critical finding rejects the change set and pauses the task, a harmful one is told to its author and the authority, a suspicious one marks it as needing a review (see [Change capture](#change-capture)). A decision waits for each change set's checks, and you may waive a finding (`:waive CS-7 F2 <reason>`). The verification gate: each change set that passed its checks is verified by the `after-change` commands whose `paths` it touches, a `FINAL_DECISION` waits for the `before-decision` commands on the workspace, and every run is stored, announced and told to the agent whose change failed (see [Verification](#verification)); a change set's gate holds the decision (see [Decisions that wait for you](#decisions-that-wait-for-you)) but no landing yet, `before-land` (which needs lanes) is not built, and `:verify` runs nothing on demand. The runner exists (`internal/verify`): it runs one command in the sandbox under the writer lock, logs its output, reads its results (`go test -json`, TAP or JUnit), retries a failure and condenses the output into a summary of at most `verify.summaryBytes`; but nothing calls it yet, and no gate waits for a run. A command with `sandbox: required` (the default) is refused, not run, until the sandbox check has verified a backend on this machine, which nothing does yet. Lanes (`internal/changes`, the `lanes:` settings, off by default): with `lanes.enabled`, each agent that may write on a task works in a lane of its own, a private copy of the workspace under `.ritam/lanes/<task>/<agent>` made at its first writing turn: its CLI runs there, its file tools may write only there, git finds no repository there, and each of its change sets holds all it changed in the lane, superseding the last; the lanes of tasks that ended are cleared away at start and when a task ends (see [Lanes](#lanes)). But a lane's changes do not land in the workspace yet; no sandbox confines an agent's commands to its lane (the review flags a write outside it); a lane's change set is verified in the workspace, which does not hold it; nothing gives an agent a file through its lane's inbox yet; a `lanes.share` folder is always copied; and `lanes.mode: git-worktree` is refused. |
| **Not implemented** | Gates that hold a decision on its change sets (reviews, a change set's checks or verification); only the verification of the workspace before a decision holds one. A task board with dependencies between tasks. A lane's changes landing in the workspace (with lanes on, what an agent changes stays in its lane; with them off, all agents work in one folder); git worktrees as lanes. Long-lived agent sessions with interrupt (a turn can only be killed). Structured-output replies (`--output-schema` or a JSON schema); replies are free text with a header line. Codex dollar pricing. Automatic resume when a rate limit resets. A review step before an agent's file edits land. The local LLM proxy. Full-text or vector knowledge search. |

Related documents:

- [docs/architecture.md](docs/architecture.md): components, layering, storage, concurrency, failure handling, security
- [docs/agent-protocol.md](docs/agent-protocol.md): message types, validation, the reply header, prompts
- [docs/task-lifecycle.md](docs/task-lifecycle.md): the task state machine and what moves a task
- [docs/future-integration.md](docs/future-integration.md): how the CLIs are driven, what was run live, and what remains

## 1. What this is

`ritam` is a single Go binary (`cmd/ritam`) that:

- lets a human create a **task** with a title, a description, an **authority agent** and the **participant agents**;
- runs each participant's CLI turn by turn and drives a routed conversation between them until the authority issues a final decision or the human intervenes;
- records every message, state change, decision, violation and agent turn in the project's database, and every event in an append-only **event log**;
- shows all of this in a terminal UI (Bubble Tea), or prints the event log in `-headless` mode.

It is not a chat UI in front of an LLM. There is no single model call; there is a stateful, multi-agent protocol with an authority model enforced by the orchestrator, whatever an agent's output claims about itself.

## 2. Architecture overview

```
                              HUMAN
                                |
                                v
                              TUI  (internal/tui)
                                |  ports.Service
                                v
                        ORCHESTRATOR  (internal/orchestrator)
                  +-------------+-------------+-----------------+
                  |             |             |                 |
                  v             v             v                 v
               TASKS        MESSAGES      KNOWLEDGE          DECISIONS
          (TaskManager,   (MessageBus,   (internal/         (internal/
           state machine)  inboxes,       knowledge)          decisions)
                           AuthorityMgr)
                  \             |             |                 /
                   \            v             |                /
                    \      AGENT MANAGER <----+---------------+
                     \     (internal/agents/core)
                      \          |
                       +---------+---------+
                       |         |         |
                       v         v         v
                    claude     codex      mock / fake
                    adapter    adapter    (scripted)
```

The TUI never talks to storage or to agents directly: it calls `ports.Service` (implemented by `internal/app.Service`), which delegates to the `Orchestrator`. The orchestrator is the single source of truth for task state, routing and authority; agents supply information and requested actions, never state.

## 3. Agent roles

What the orchestrator enforces is the **task's authority**: one participant, chosen per task (`Task.AuthorityAgent`), who alone may send the authority-only message types. Every other participant is a supporting agent.

- **The authority** decides what is investigated and by whom, and issues the `FINAL_DECISION`. Authority means responsibility, not correctness: the orchestrator only checks *who may make the call*, never *whether it is right*. Supporting agents may disagree right up to the decision; a `CHALLENGE` is recorded as a disagreement, not discarded.
- **Supporting agents** investigate, propose, implement, report, review (`REVIEW verdict=approve|changes|reject`) and challenge. They cannot decide, approve, reject, delegate or assign work.

Agents also carry a role (`AUTHORITY`, `IMPLEMENTER`, `REVIEWER`, `OBSERVER`): `IMPLEMENTER` unless `:recruit` names `authority`, `reviewer` or `observer`, or an `agents:` entry in the settings sets one. The orchestrator enforces `REVIEWER` and `OBSERVER`. A `REVIEWER` may send `QUESTION`, `ANSWER`, `INFORMATION`, `PROPOSAL`, `REVIEW`, `CHALLENGE` and `STATUS_UPDATE`; an `OBSERVER` only `INFORMATION`, `STATUS_UPDATE` and a `QUESTION` to you. Anything else is refused as a `ROLE_VIOLATION`, and the agent is told what it may send instead. Both are read-only whatever they were let write: their CLI gets read-only tools and no commands, and neither ever builds. The task's authority may send everything whatever its role, but a `REVIEWER` or `OBSERVER` holding it stays read-only. An unknown role counts as `IMPLEMENTER`, and a project's settings may narrow an agent's role but never widen it. A task may narrow it too: `:role codex reviewer` makes codex a `REVIEWER` on the selected task alone (`implementer`, `reviewer` or `observer`; never `authority`, never wider than its role on the team, and only for an agent on the task). It takes effect at once: the agent's next turn is briefed and given tools for its new role, and a turn already running may only read and reply from then on, the review refusing its edits and commands. Each change is recorded as a `ReviewMode` event. The authority of a task is whoever is ticked as authority in the new-task form, or set later with `:authority`. Every agent is wired the same way, whatever its provider (`internal/app/team.go`).

## 4. Task lifecycle (summary)

A task moves through an orchestrator-owned state machine (`internal/domain/task.go`): `CREATED -> PLANNING -> INVESTIGATING / IMPLEMENTING / DELIBERATING / REVIEWING -> AWAITING_DECISION -> COMPLETED`, with loops (`REQUEST_CHANGE` back to `IMPLEMENTING`, a further `DELEGATE` back to `INVESTIGATING`), and `PAUSED` and `CANCELLED` reachable from any working state. There is no fixed number of rounds: the authority decides when it has enough evidence. Limits only pause a task for the human; they never pick a winner. `maxDeliberationRounds` is a checkpoint interval, not a limit. Full detail: [docs/task-lifecycle.md](docs/task-lifecycle.md).

`FAILED` is still a state, but nothing in this version moves a task to it: an agent failure drops that agent or pauses the task, and a run that ends on an error pauses it. A task an older version left `FAILED` can be brought back with `R` (or `:retry`).

## 5. Message lifecycle

Every interaction is one `domain.Message` with a `Type` from a fixed vocabulary (`TASK_ASSIGNMENT`, `DELEGATE`, `QUESTION`, `ANSWER`, `INFORMATION`, `PROPOSAL`, `REVIEW`, `CHALLENGE`, `APPROVE`, `REJECT`, `REQUEST_CHANGE`, `IMPLEMENT`, `IMPLEMENTATION_RESULT`, `TEST_RESULT`, `FINAL_DECISION`, `STATUS_UPDATE`, `ERROR`). A message goes: **agent replies -> adapter parses the reply header -> orchestrator validates (identity, state, authority, routing) -> recorded, with a queued delivery for each recipient, in one transaction -> event emitted -> handed to the recipient in its next turn -> task state updated if the type implies a change.** Messages from the orchestrator itself (reminders, checkpoints, notices about refused or unreadable replies) are sent as `orchestrator`, never as the human. Full detail: [docs/agent-protocol.md](docs/agent-protocol.md).

## 6. Authority model

Authority is enforced in code by `internal/orchestrator/authority.go`'s `AuthorityManager`, not by asking agents to behave:

- `MessageType.RequiresAuthority()` marks seven types as authority-only: `FINAL_DECISION`, `APPROVE`, `REJECT`, `REQUEST_CHANGE`, `IMPLEMENT`, `DELEGATE` and `TASK_ASSIGNMENT`.
- `AuthorityManager.Authorize` checks every agent message against the task record before it is recorded or delivered. A supporting agent sending an authority-only type gets an `AUTHORITY_VIOLATION`, and the refusal says what to send instead (a `REVIEW` with a verdict, a `QUESTION`, a `PROPOSAL`).
- An `IMPLEMENT` addressed to a read-only agent is refused, naming the agents that can write.
- The sender's claimed identity is never trusted: a message whose sender differs from the adapter that produced it is refused as an `IDENTITY_VIOLATION`.
- A refused message is **not silently dropped**: it is recorded as an event, the agent is told why, and the task continues. An agent whose replies are refused twice in a row is given up on, as one whose replies cannot be read is (see "give up" below); a reply counts once however many of its messages were refused.
- The human (`human`) can always act, whichever agent holds authority: pause, resume, retry, cancel, approve, reject, instruct, change the authority. The orchestrator's own notes (`orchestrator`) pass the same way; neither name can be an agent's.

`TestAuthorityViolationIsRejected` (`internal/orchestrator/orchestrator_test.go`) drives a rogue agent that attempts an unauthorised `FINAL_DECISION` and a delegation to a non-participant, and asserts both are refused while the task keeps running.

## 7. Shared knowledge

`internal/knowledge` stores durable task context: the task itself on creation, `ANSWER` and `CHALLENGE` content as investigation entries, `TEST_RESULT` and `IMPLEMENTATION_RESULT` content, and every decision as it is recorded. Up to six relevant entries (`Store.ContextFor`, `communication.knowledgeLimit`) are attached to each delivery and shown to the agent as `RELEVANT PROJECT KNOWLEDGE`; with either setting below on they are found as the turn is handed over, for all the messages it carries, leaving out the entries recorded from those messages. An agent whose session was already shown an entry is not shown it again unless it changed: a turn that continues the session shows only the entries it has not been shown, as `KNOWLEDGE (new since your last turn)`, and nothing when there are none; a new or rebuilt session, and an agent whose last turn failed, is shown all of it (`communication.knowledgeDedup: false` shows all of it every turn, as before). The knowledge of one delivery takes at most `communication.knowledgeBytes` (1500): entries are added in the order they rank, and the first that does not fit whole is cut to fit and marked as cut, naming the entry; the next turn offers it again. Knowledge is stored with everything else (SQLite by default); search is a substring scan. The `knowledge:` settings section is still accepted so older files load, but it has no effect.

## 8. Agents communicate only through the orchestrator

Agents never send each other anything directly. Each agent turn is its own CLI process, started by the orchestrator's adapter for that agent with a prompt the orchestrator wrote; the orchestrator is the only component that reads an agent's reply.

```
   OPUS                     ORCHESTRATOR                     CODEX
    |                             |                             |
    |--- DELEGATE (to=codex) ---->|                             |
    |                             |  Authorize() checks:        |
    |                             |   - opus is a participant   |
    |                             |   - codex is a participant  |
    |                             |   - DELEGATE requires       |
    |                             |     authority; opus IS      |
    |                             |     the authority agent     |
    |                             |  Route(): record, queue     |
    |                             |  the delivery, emit event   |
    |                             |  codex free: next turn ---->|
    |                             |                              (a new codex process,
    |                             |                               prompt on stdin,
    |                             |                               its session resumed)
```

What agents do share is the **workspace folder**: every agent of a task runs in the same project folder, and a write-enabled agent's edits are visible to the others. There are no per-agent copies or worktrees; builds go to `build/<agent>/` so outputs do not mix.

## 9. How Claude Code and Codex plug in

`internal/agents/claude` and `internal/agents/codex` drive the real CLIs through `core.OneShotRunner` (`internal/agents/core/oneshot.go`): one process per turn, resolved on `PATH`, arguments always a `[]string` (never a shell string), the prompt written to stdin, and a time limit per turn (`responseTimeout`, 5 minutes, for a read-only agent; `writeResponseTimeout`, 20 minutes, for one that may write). An agent's turns on a task run one at a time; several waiting messages go over in one turn.

**Claude Code:** `claude [configured args] --verbose -p --output-format stream-json --include-partial-messages --setting-sources "" --strict-mcp-config [--settings <file>]`, then the permission flags (read-only: `--allowedTools Read,Grep,Glob --disallowedTools Bash,Edit,Write,MultiEdit,NotebookEdit --permission-mode dontAsk`; write-enabled: `--permission-mode acceptEdits` with allow and deny rules from the access level), `--model`, the session (`--session-id <uuid> -n <name>` on the first turn, `--resume <uuid>` after) and `--max-budget-usd <allowance>` when the task has a cost limit. Reply header: `@@ORCH type=<TYPE> to=<agent-id>`.

**Codex:** `codex exec [configured args] [--model M] --json --sandbox <read-only|workspace-write> --skip-git-repo-check --color never --output-last-message <file> [write confinement] -c mcp_servers={} [--cd DIR] -`, where a write-enabled agent's confinement is `-c` overrides that turn off temp-folder writes and network access; on later turns `codex exec resume ... -c sandbox_mode="<mode>" ... <thread-id> -`. The reply is read from the `--output-last-message` file, never scraped from stdout. Reply header: `##CODEX TYPE=<TYPE> TO=<agent-id>`.

Both adapters share one reply parser (`core.ParseReply`); the two markers differ, the parsing rules do not. A header may also say which message it answers (`re=M12`), which change set it is about (`change=CS-7`) and which messages the reader should know about (`refs=M3,M7`); each is checked against the task, and one that does not hold is dropped with a note to the agent ([docs/agent-protocol.md](docs/agent-protocol.md)). An agent with nothing to add may reply `NO_REPLY`.

**The tool hook.** With real agents, ritam runs a review server on `127.0.0.1` (`internal/review`), and each CLI is told to run `ritam hook pretool` before every tool call. Claude Code gets it in the `--settings` file: matcher `*`, ritam's absolute path with its arguments apart (no shell), and `onFailure: block`, since Claude otherwise runs a call whose hook failed. Codex gets `-c hooks.PreToolUse=[...]` and `--dangerously-bypass-hook-trust`, which is withheld when the workspace defines Codex hooks of its own. Each turn gets a token, passed to that CLI process only (`RITAM_HOOK_URL`, `RITAM_HOOK_TOKEN`). A call that cannot be checked is refused: no token, ritam not answering, an unreadable or over-1-MiB call. Every other call goes through [the review](#the-review-of-tool-calls) and is recorded as a `ToolCall` event (events tab), or `ToolBlocked` when refused; a passed call still meets the CLI's own permission rules. After a finished turn, the tool calls in the CLI's output are compared with those the hook saw, and any that got past it raise a `HookMissed` event: a settings file Claude cannot parse is dropped without a word, hooks and all. Claude's side was checked live on 2.1.330 (`RITAM_LIVE=1 go test -run TestLiveEveryToolCallGoesThroughTheHook ./internal/agents/claude/`); Codex's has a matching live test that needs an account.

**What has been run live.** Earlier versions completed tasks against live Claude Code processes, and a three-agent run with a Claude authority, a Claude implementer and a Codex implementer had Codex replies parsed, routed and accepted. Running them found two defects that are fixed: a multi-line prompt passed as an argument to Windows' `codex.cmd` shim was cut at its first newline (the prompt now goes on stdin), and configured `args` could override the sandbox (only an allowlist of flags now passes). The test suite drives no real CLI: it uses the mock and scripted fake agents and stored samples of CLI output, so the changes listed as implemented above are covered by tests, not by a fresh live run.

## 10. How the proxy will eventually fit

`internal/proxy` defines the seam for a future local LLM proxy (`ports.LLMProxy`). **The proxy is not the orchestrator.** Its job, once built, is provider traffic only: wire-format translation, request logging, token accounting, context optimisation. The orchestrator has no reference to it. Today `Proxy.Start` returns `ports.ErrNotImplemented` when enabled in the settings (it is off by default) and ritam logs a warning and carries on.

## 11. Running

Prerequisites: Go 1.26.4 or later on `PATH` (the version `go.mod` names). No other service, database server or API key is needed; ritam starts with mock agents. For `-real`, install `claude` and/or `codex` and log in with each once (`claude /login`, `codex login`).

ritam works in the folder it is started in, the **project**. It does not need git and never runs git itself. A project may or may not be a git repository; Codex is started with `--skip-git-repo-check` so it runs in either. Where `.git` exists, its settings and hooks are among the files agents may not change (see [Protected files](#safety-what-a-write-enabled-agent-may-do)), and agents are refused the commands that rewrite git history or point git elsewhere. ritam makes no commits, branches or worktrees.

```powershell
# from the repository root
go run ./cmd/ritam                  # terminal UI in the current folder
go run ./cmd/ritam -headless        # no TUI: run one task and print its event log
go run ./cmd/ritam -config path\to\project\ritam.yaml   # that file's folder is the project

# force one mode regardless of the settings:
go run ./cmd/ritam -real                                   # real Claude Code / Codex CLIs
go run ./cmd/ritam -mock                                   # scripted mock agents
go run ./cmd/ritam -real -headless -task "your question"   # one real task, headless
```

- **`-headless`** runs one task with every agent on the team and prints its event log, final state and decisions. With mock agents and fewer than two on the team, it first recruits `demo-lead` (authority) and `demo-helper`, **and keeps them on the project's team** (`.ritam/team.json`). The authority is the first team agent whose role is `AUTHORITY`, else the first agent. With real agents it needs two recruited agents.
- **`-task "..."`** (with `-headless`) is the task to run instead of the built-in one.
- **`-real` / `-mock`** choose the agents for this run, over the settings; they cannot be combined. Whenever real agents are used, `orchestrator.idleTimeout` is raised to at least 10 minutes.
- **`-demo`** (and `tui.demoOnStart: true`) does not work in this version: it asks to create a task whose only participant is `orchestrator.defaultAuthority` (unset by default), and task creation refuses a task with no authority or with only one participant. The error shows in the status line and no task is created. Create the task with `n` instead.

### The screen

```
┌──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┐
│ RITAM │ TASK-001 test                                                                           ● PAUSED  │ 31 msgs │ 139.2k tok │ $4.18 │
│ PAUSED  TIMEOUT: no agent activity   r  resume   i  instruct                                                                             │
└──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┘
┌─ TASKS ──────── 2 ─┐ [conversation] activity events decisions team settings                ┌─ AGENTS ──────────────────────── 1 working ─┐
│❯● 001 test         │ ┌─ CONVERSATION ─────────────────────────────────────────── 7 msgs ─┐ │❯○ [C] opus authority                 STOPPED│
│ ✓ 002 Follow-up: w…│ │  14:20:00 you ↳ opus  TASK_ASSIGNMENT                             │ │ | [O] codex implementer              WORKING│
│                    │ │    Review the planted-bug exercise and rate both reviewers.       │ │   ↳ working on ANSWER from opus         0.0s│
│                    │ │  14:20:20 opus ↳ codex  DELEGATE                                  │ │ ○ [S] scout implementer              STOPPED│
│                    │ │    Review bugtest/inventory.py cold. List every bug with a line n…│ └─────────────────────────────────────────────┘
│                    │ │  14:22:20 codex ↳ opus  ANSWER                                    │ ┌─ DECISION ────────────────────────── D-001 ─┐
│                    │ │    Findings: Off-by-one in average() at line 12: range(len(xs)-1)…│ │ACCEPTED · opus · 14:23                      │
│                    │ │  14:22:30 scout ↳ opus  REVIEW approve                            │ │Both reviewers pass: 7/7 each. Apply codex's │
│                    │ │    I agree with codex on all seven. One gap: no tests for empty i…│ │fixes; keep scout's report as documentation. │
│                    │ │❯ 14:23:49 opus ↳ you  ANSWER                                      │ │                                             │
│                    │ │    Both reviews are accurate. Each found all 7 planted bugs, with…│ └─────────────────────────────────────────────┘
│                    │ │  14:23:49 opus ↳ codex  ANSWER                                    │ ┌─ ANSWER ─────────────────────────── v zoom ─┐
│                    │ │    I've sent the evaluation to the human directly in the ANSWER a…│ │opus ↳ you  ANSWER                           │
│                    │ │  14:24:00 codex ↳ opus  ANSWER                                    │ │14:23:49 · round 4                           │
│                    │ │    Understood. Thanks for the evaluation.                         │ │─────────────────────────────────────────────│
│                    │ │  14:34:06 ── PAUSED · TIMEOUT: no agent activity                  │ │Both reviews are accurate. Each found all 7  │
│                    │ │                                                                   │ │planted bugs, with no false positives and no │
│                    │ │                                                                   │ │wrong line numbers. But this test was too    │
│                    │ │                                                                   │ │easy to tell the reviewers apart.            │
│                    │ │                                                                   │ │                                             │
│                    │ │                                                                   │ │Verdict                                      │
│                    │ │                                                                   │ │───────                                      │
│                    │ │                                                                   │ │                                             │
│                    │ │                                                                   │ │• Accuracy: 7/7, all lines correct           │
└────────────────────┘ └───────────────────────────────────────────────────────────────────┘ └─────────────────────────────────────────────┘
┌──────────────────────────────────────────────────────────────────────────────────────────────────────── : command, i instruct, / filter ─┐
│❯ ready                                                                                                                                   │
└──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┘
 tab view ] pane j/k move enter open v zoom r resume i instruct n new / filter : cmd ? help q quit                     3 agents · 1 working 
```

- **Header.** The task, its state, elapsed time, messages, tokens and cost. With a daily limit set it also shows **today's spending** on this machine, over every task and project (`today $3.20 of $50`, or tokens when only `maxDailyTokens` is set), in the warning colour from 80% of the limit, and `today: spend record unreadable` when the record cannot be read (tasks then pause before their next turn). When something needs you, a second row says what and names the key: tool calls waiting for your approval while their prompt is not open (`A` approve or refuse, with how long the first has before it is refused), a decision waiting for you (`a` approve, `x` reject, `i` amend and instruct), a pause and why (`r` resume), a failed task (`R` retry), an agent that owes you an answer, or that every agent is a scripted mock.
- **Tasks (left).** Every task, persisted across restarts. A task whose run waits for a free slot (`maxConcurrentTasks`) is marked `queued`; pausing or cancelling it withdraws the run.
- **Centre.** `tab` / `shift+tab` (or `>` / `<`, or a click) switch between **conversation** (one entry per message, plus the events that change what you should do), **activity** (each agent's raw live output), **events** (the task's audit log), **decisions** (every decision record, superseded ones included), **team** and **settings**.
- **Right column.** **Agents** (one line each, numbered for `1`-`9`), **Decision** (the latest; yellow while it waits on you) and the **Inspector**, which shows whatever you last selected in full, messages rendered as markdown. `enter` moves focus to it; `v` zooms it to the whole screen; `v` or `esc` returns.

The layout drops columns rather than squeezing them: below 130 columns the task list becomes a centre tab, below 96 the agents and the inspector do too. Identity is **sigil plus colour** (`[C] opus`, `[O] codex`), never colour alone; set `NO_COLOR` or `RITAM_ASCII=1` for a plain-ASCII, monochrome screen. Tokens and cost are what the CLIs report, and read `--` until they report something; Codex reports tokens but not cost.

### Keys

| Key | Does |
|---|---|
| `tab` `shift+tab` `>` `<` | switch the centre view |
| `]` `[` | move keyboard focus between panes: tasks, centre, agents, decision, inspector |
| `j` `k` `↑` `↓` | move the selection in a list; scroll text |
| `PgUp` `PgDn` · `g`/`Home` `G`/`End` | page · jump to the oldest / newest |
| `enter` | open the selection in the inspector; in the inspector, zoom |
| `v` · `esc` | zoom the inspector · back out of zoom or a focused agent |
| `n` | new task (the form: title, description, Recruit, Participants, authority, Builder) |
| `p` · `r` | pause · resume, a moment (0.3 s) after the key, unless you keep typing |
| `c` | cancel the task for good; asks first |
| `R` | retry a `FAILED` task: same agents, their sessions kept; like `p`, it acts a moment after the key |
| `a` | approve the decision waiting on you; asks for an optional note |
| `x` | reject the decision waiting on you; asks for a note, which is required |
| `A` | the tool calls waiting for your approval: `y` allow (once you have seen the whole call), `n` refuse, `j`/`k` scroll, `v` read all, `esc` later; the prompt also opens by itself once you stop typing |
| `i` | instruct an agent; on a completed task, a follow-up; on a held decision, your answer |
| `{` `}` | previous / next task |
| `d` `e` | jump to the decisions / events view |
| `J` `K` | move the agent selection from any pane |
| `1`-`9` · `0` | expand that roster agent's live output over the centre · back |
| `f` `t` `h` | follow the newest entry · show/hide thinking · help bar |
| `:` `/` `?` | command line · filter by agent · help |
| `q` `ctrl+c` | quit; asks first while tasks are running |
| mouse | click a tab, task, agent, message or decision; the wheel scrolls what is under the pointer (hold Shift to select text) |

**Confirmations.** Cancel, and quit with tasks running, ask first: `y` confirms once the question has been on screen for 0.6 s, and `n` or `esc` keeps things as they are. `enter` does not confirm: it ends a line typed in the wrong place as often as it answers. A letter typed right after the key that opened a question (a confirmation, or the note prompt of `a` or `x`) closes it, as the start of a word. `a` and `x` do nothing (and say so) unless a decision is waiting on you.

**Pasted text never runs as keys.** The native Windows console delivers a paste as one key per character. Keys arriving less than 15 ms apart are taken as a paste, and so are keys that queued up while a slow screen was drawn (read less than 15 ms after the frame of the previous key): in a text field `enter` and `tab` type a space instead of submitting, a confirmation is not answered by them, and quit, cancel, approve and reject are ignored, as they are for 150 ms after a text field closes.

**Typing outside a text field runs nothing.** Two letters less than 300 ms apart, outside a text field, are taken as a sentence meant for one: until you pause for 0.8 s, normal mode ignores every key but `esc`, and a confirmation or the approval prompt is not answered by them. `esc` ends such a run at once. A question opened by the first letter of a word closes at the second, and `p`, `r` and `R` wait 0.3 s before they act, so a sentence that starts with one of them does nothing (`esc` cancels them too). Keys you hold down to move around (`j`, `k`, `J`, `K`, `g`, `G`, the arrows, paging, `[` `]`, `{` `}`, `<` `>`, the focus digits, `f`, `t`, `h`, `v`, `d`, `e` and `?`) neither start nor prolong a run. A tool call is answered only once it has been on screen for 0.6 s, counted again whenever another call comes to the front, so a `y` meant for one call never answers the next.

### Commands (`:`)

```
instruct <agent> "..."           send an agent a message (no text: opens the prompt)
pause [reason]                   stop the task's agents mid-turn; r resumes
resume                           continue the task
retry                            bring a FAILED task back (R)
raise <messages N | budget $N>   allow N more messages over the task's life, or $N more spending
cancel [reason]                  end the task for good (asks first)
approve [note]                   accept the decision waiting on you
reject [note]                    refuse it, saying what must change (no note: asks for one)
task new "..."                   create and start a task with every team agent; authority: the
                                 selected task's, else the first agent
filter <agent|all>               show only messages from or to one agent
follow <on|off>                  pin the conversation to its newest entry
thinking <on|off>                show or hide agent reasoning
tab <name>                       switch the centre view
inspect <agent>                  point the inspector at an agent
authority <agent>                hand the task's authority to another participant
reviewers [task] add|remove <agent>
                                 who reviews a task's changes first, in order (alone: show
                                 its review policy); asked when a decision waits for a review
review-policy [task] required=<n> human=<yes|no>
                                 approvals each change set of a task needs, and whether you
                                 approve too
role [task] <agent> <implementer|reviewer|observer>
                                 narrow an agent's role on one task; never wider than its
                                 role on the team
models                           list every model you can recruit (the team tab)
recruit <provider> <model> [name] [role] [writes]
                                 add an agent to the team; read-only unless "writes" is given
dismiss <agent>                  remove a recruited agent, or a held recruit from team.json
team approve <name|all>          bring in recruits team.json holds until approved on this machine
check [provider model]           check a model runs on your account (one short paid call)
review [auto|manual]             who approves the agents' tool calls (see the review of tool calls)
hooks approve <name>             let one of this project's review hooks run, on this machine, or run again once changed
verify approve <name>            approve one of this project's verification commands on this machine
settings                         the workspace's access level and command list
access <0-3>                     set the access level (raising it asks you to type yes)
allow | disallow <command>       add a command to the list · take one off
changes                          list the task's change sets: what each writing turn changed
diff <CS-7>                      show a change set as a patch (also written to .ritam/artifacts)
revert <CS-7> [--force]          put a change set's files back as they were (asks first)
approve-change <CS-7> [note]     approve a change set as it stands: it passes its review gate,
                                 whatever its reviewers said, and your own
waive <CS-7> <F2> <reason>       let one finding of a change set pass its checks gate
export jsonl [path]              write the events this UI has seen to a file
help                             the key and command reference
quit                             leave ritam (asks first while tasks are running)
```

`:raise` raises only: `messages N` sets the task's `maxTotalMessages` ceiling to N above the larger of the current ceiling and what it has used; `budget $N` does the same for its cost limit. It does not resume the task; press `r`. A task with no such limit has nothing to raise.

Text fields (the instruction prompt, the command line, the new-task form) show everything you type, wrapped. `ctrl+a` selects the whole text (typing replaces it, backspace clears it), `ctrl+u` clears the field and `ctrl+w` deletes the last word.

`export jsonl` writes the TUI's own buffer, capped at 500 events, not the durable log; the full history is in `.ritam/ritam.db`.

### Agent sessions and follow-ups

Each agent keeps its own Claude Code / Codex conversation per task and resumes it on every turn (`claude --resume <id>`, `codex exec resume <id>`), so it remembers the deliberation instead of being re-briefed from scratch.

- **Which session is whose.** One session per (task, agent) is recorded in `.ritam/sessions.json`. Claude sessions get an id ritam chooses (`--session-id`); Codex announces its thread id on the first turn. The CLIs' "most recent session" shortcuts are never used. An empty or corrupt `sessions.json` is kept aside as `sessions.json.bad-<time>`, start-up says so, and the agents start new sessions. The file travels with clones, copies and restores, and a resumed session's id is on the CLI's command line, so an entry whose id is not a plain id (one an option parser or a shell could read as anything else), whose kind is unknown, or whose folder is not an absolute path is dropped when the file is read: start-up names it, that agent starts a new session, and the next save leaves it out. ritam never records such an id itself, even one a CLI reports.
- **Same place, same permissions.** Every turn runs where its session was created, and a session made outside the workspace is never resumed. Read-only permissions are passed again on every turn; for Codex, whose `exec resume` has no `--sandbox` flag, with `-c sandbox_mode=...`.
- **Compaction.** Every resumed turn carries a short standing brief (who the agent is, its role, the task statement, who it may address, the rules and the reply format), so a CLI summary that dropped them cannot break its replies.
- **Lost sessions.** If a CLI no longer has a session, a new one is started and the agent is re-briefed with a transcript of the task so far.
- **Follow-ups.** Press `i` on a completed task: it is reopened, the agents resume their sessions, and your message is delivered. A new `FINAL_DECISION` supersedes the old one, which stays on record. A follow-up that only asks something completes again once it is answered; one in which the authority hands out new work (`TASK_ASSIGNMENT` or `IMPLEMENT`) ends with a `FINAL_DECISION`, and the authority is told so. Instructing a paused task asks you to resume it first.

### Where ritam keeps its data

- **The app home**, one per user: `%LOCALAPPDATA%\ritam` on Windows, `~/.ritam` elsewhere, or `$RITAM_HOME`. It holds `ritam.yaml` (the global settings), `logs/` (one log per project), `projects.json` (the known projects and the access levels you approved; each ritam writes only its own changes, on top of the file as it is then, so one that read it earlier never undoes another's, and an unreadable one is kept aside as `projects.json.bad-<time>`, start-up says so, and projects are recorded again as they are opened), `guard-writes.json` (the last day's writes ritams made to the shared files, see [Protected files](#safety-what-a-write-enabled-agent-may-do)), `backups/<project>-<id>/`, `archives/`, `models.json` (what was learned about models on your account), `spend.json` (each day's spending, over every project), `canary/` (sandbox checks), `rejected/` (agents' versions of protected files that were put back) and `workspace/` (where agents work after a launch at a global location).
- **The project's hidden folder**, `<project>/.ritam`: `ritam.db` (the database), `team.json` (the project's team), `sessions.json`, `ritam.yaml` (the project's settings), `project.json` (the project's id, so a moved project keeps its backups) and `tmp/` (the agents' scratch files). Its `.gitignore` keeps all of it out of git except `ritam.yaml` and `hooks/` (the project's review hooks), which are meant to be shared: the database holds every message the agents exchanged, and a committed `project.json` would give every clone the same id. ritam writes that file only when there is none, so a `.gitignore` of your own there (even an empty one) lets you commit the whole folder.

**Former name.** ritam was once called `orch`. At start, an `orch` app home or `.orch` project folder is renamed to the ritam name only if it holds this program's files (a project list; a `project.json` or SQLite database), and each project is checked once, which the project list records. A project with both folders gets a warning naming them, and ritam starts. `ritam rename -from <old>` does the same for any other former name.

### Settings

Settings are read in layers, each overriding the one before: the defaults, the app home's `ritam.yaml`, then the project's (`ritam.yaml` in the project folder, then `.ritam/ritam.yaml`). A single setting overrides just that setting; a list (`access.commands`, `allowedCommands`, `args`) is replaced whole; a provider entry is merged field by field; an `agents:` entry replaces the whole agent. `ritam.example.yaml` documents every key.

- **Read strictly.** A key ritam does not know stops it starting, naming the file, the line and the nearest valid key (`maxDailyCostUsd` -> "did you mean maxDailyCostUSD?"). Values are validated together and every problem is reported: negative limits, timeouts or costs, `backups.keep` below 1, a `backups.interval` under 1 minute other than 0 (0 turns periodic snapshots off), `deleteAfterDays` below 1 with `whenProjectDeleted: delete`, an unknown log level or format, an agent name that is not up to 64 letters, digits, `.`, `_` and `-` (starting with a letter or digit) or is `human` or `orchestrator`, and a `model` that a shell or a CLI's option parser could misread (a quote, space, `&`, `%`, `|`, `<`, `>`, `^`, or a leading `-`). The same model check applies to recruits, to `team.json` and to `:check`, so a cloned project cannot put a command on a CLI's command line. Change capture's `changes.maxFileBytes`, `changes.maxDiffLines` and `changes.keepBlobs` must be positive, and each `changes.exclude` glob must name paths inside the workspace, relative to it. So must each `review.changes.sensitive` and `review.changes.tests` glob; each list must be a list (`[]` for none), each `review.changes.weakening` pattern a regular expression, and `review.changes.maxFiles`, `maxLines` and `maxDeletes` positive; `review.changes.required` must be 0 or more, `reviewers` `auto` or a list of agent names, each once, and `settle` from 0s to 10m. A verification command (`verify.commands`) needs a unique name of lowercase letters, digits and hyphens, a non-empty `run` whose program is not a shell (`sh`, `bash`, `zsh`, `dash`, `cmd`, `powershell`, `pwsh` and the like, by name, with or without its folder or `.exe`) unless `verify.allowShell` is set, `-json` in `run` for `parse: go-test-json`, a `timeout` from 10s to 2h, known `when` and `parse` values, and a `workdir`, `writes` and `paths` inside the root; `verify.summaryBytes` must be 1024 to 65536. `review.scripts.depth` must be 1 to 5. `lanes.enabled` needs `changes.enabled`, `lanes.mode` must be `copy` or `git-worktree`, `lanes.keep` must not be negative, and each `lanes.share` entry must name one folder inside the workspace by its clean path relative to it: not a glob, and not `.ritam`, `.git` or anything inside them.
- **`ritam config check`** lists the settings files in the order they are read, every setting in force, where each non-default value came from (the global file, a project file, a path set at start, the real-agent idle floor), and what was held back from the project's files.
- **A project's files cannot decide what runs on your machine.** They travel with a clone or copy, so they may tighten anything but may not: choose the programs ritam runs (an `executable`) or add `args`; give an agent or a provider write access the global settings do not give; switch `tui.useMockAgents` off (only `-real` or your global settings can); add commands your global settings do not list; point the workspace, log, database or sessions outside the project, turn `confineReads` off or allow a global workspace; loosen a limit (spending, messages, duration, response and start-up timeouts, the idle timeout and the rate-limit wait, `requireHumanApproval`); keep nothing (`storage.backend: memory`) when your settings keep tasks on disk; drop a provider your global settings configure (an empty `providers:`); set `access.allowUnsandboxed`; change `backups` or the `proxy`; or make change capture see or keep less (turn `changes.enabled` off, respect `.gitignore` when your settings do not, add `changes.exclude` globs, turn `changes.serializeWriters` off, raise `changes.maxFileBytes` or `changes.maxDiffLines`, or shorten `changes.keepBlobs`); or make the checks on a change look for less (drop a `review.changes.sensitive`, `tests` or `weakening` entry your settings list, or raise `review.changes.maxFiles`, `maxLines` or `maxDeletes`); or ask for less review of a change (a lower `review.changes.required`, `allowSelf` on, or `human` off when your settings turn it on); or weaken verification (turn `verify.enabled` off, set `verify.allowShell` either way, isolate less, open `verify.network` or raise `verify.summaryBytes`); or check fewer of the scripts a call runs (turn `review.scripts.follow` off or lower `review.scripts.depth`); or isolate agents less (turn `lanes.enabled` off when your settings turn it on, choose `lanes.mode: git-worktree`, which would have ritam run git, add a `lanes.share` folder your settings do not list, or shorten `lanes.keep`). Each is put back to the global value and named in a notice at start. A project's verification commands are programs it would have ritam run: each is held until you approve it on this machine for that project (`:verify approve <name>`; start-up, the settings tab and `ritam config check` list them with why). The approval pins the command line (name, `run`, `workdir`, `env`, `writes` and `sandbox`, with the project's folder) in the app home's approvals file; the code it runs is the project's, which runs in the sandbox. A command that changes is held again ("verify command unit changed since you approved it"), and approvals that cannot be read approve none. A project's command must use `sandbox: required`: one with `preferred` or `off`, one running a shell your global settings do not allow, or one named like a command of yours is held and cannot be approved. Your global commands are trusted as they are, and a project cannot drop them.

Commonly changed settings (`orchestrator:` section unless noted; defaults in brackets): `maxConcurrentTasks` [1], `maxDeliberationRounds` [10, checkpoint interval], `maxMessages` [200], `maxTaskDuration` [30m], `stallMessages` [8], `maxTotalMessages` [1000], `maxTaskCostUSD` [10], `maxTaskTokens` [5000000], `maxDailyCostUSD` [50], `maxDailyTokens` [25000000], `requireHumanApproval` [false], `idleTimeout` [60s; at least 10m with real agents], `maxRateLimitWait` [2m]; `providers.<claude-code|codex>.responseTimeout` [5m], `.writeResponseTimeout` [20m], `.allowWrites` [unset, meaning yes], `.allowedCommands`; `storage.backend` [sqlite]; `access.level` [0]; `review.mode` [auto], `review.askTimeout` [5m], `review.rules`, `review.hooks`, `review.cliHooks` [off], `review.scripts.follow` [true], `review.scripts.depth` [3]; `review.changes.sensitive` [CI and automation files], `.tests` [test files by name], `.weakening` [none], `.maxFiles` [50], `.maxLines` [2000], `.maxDeletes` [20] (the checks run on every change set; a project's settings may only add entries and lower the limits); `review.changes.required` [1], `.reviewers` [auto], `.allowSelf` [false], `.human` [false], `.settle` [20s] (each new task's review policy: kept, and changed with `:review-policy` and `:reviewers`; the reviewers named are asked when a decision waits for a review; a project's settings may ask for more approvals or the human's, and may name its own reviewers and settle; `allowSelf` is your global settings' alone; a reviewer the team does not have makes a new task fail), `review.changes.gate` [true] (a decision waits for every change set's gates; off, a `REVIEW` is advice and only the verification of the workspace holds a decision; only your global settings may turn it off); `workspace.confineReads` [false]; `tui.useMockAgents` [true]; `backups.*`; `sandbox.backend` [auto], `sandbox.requireVerified` [true], `sandbox.honeytokens` [true], `sandbox.network.mode` [off], `sandbox.limits.*` (a project's settings may only choose a stronger backend, less network and lower limits, and may not turn the planted secrets off); `verify.enabled` [true], `verify.allowShell` [false], `verify.isolation` [auto], `verify.network` [off], `verify.protect`, `verify.summaryBytes` [6144, the most bytes of a run's summary], `verify.commands` (checked and approved; nothing runs them yet); `lanes.enabled` [false], `lanes.mode` [copy], `lanes.share` [none], `lanes.keep` [72h] (with lanes on, each agent that may write works in its own lane on each task; lanes need `changes.enabled`; a project's settings may turn lanes on, drop a shared folder and keep lanes longer, and only your global settings may choose `git-worktree`); `communication.shortIds` [true], `communication.passive` [true], `communication.maxPassiveAge` [10m], `communication.recap` [v2; v1 is the transcript of the last 15 messages], `communication.recapBytes` [2000, the most bytes of a v2 recap, 500 to 100000], `communication.deltaBoard` [true], `communication.boardFullEvery` [10], `communication.dropAcks` [true], `communication.ackMaxBytes` [160, the longest message that can be a pure acknowledgement, 1 to 1000], `communication.batchBoundary` [2s, how long a turn may wait for the rest of a reply; 0 off], `communication.settle` [0s, off; how long no new message must come before an idle agent's turn starts], `communication.maxSettle` [2s, the longest a settle may hold a turn], `communication.knowledgeDedup` [true, a resumed session is shown only knowledge it has not been shown], `communication.knowledgeLimit` [6, the most knowledge entries of a delivery, 1 to 50], `communication.knowledgeBytes` [1500, the most bytes of a delivery's knowledge, 200 to 100000; 0 no bound] (the communication settings change what a task costs in prompts and turns, not what an agent may do, so a project may set them either way).

### Storage and restarts

- **One SQLite file per project**, `.ritam/ritam.db` (pure Go, no server): tasks, messages, events, decisions, disagreements, knowledge, the delivery queue and the record of every agent turn. `storage.backend: memory` keeps nothing.
- **Writes that belong together are one transaction**: a message and its deliveries, a decision and the one it supersedes. Each task row has a version, and an update written from a stale copy is refused and redone on a fresh read, so the run loop and the UI cannot undo each other's changes.
- **Queued messages survive.** A message waiting for a busy agent is a queued delivery in the database. It is marked sent with the turn that carries it, acknowledged when that turn ends well, and queued again when the turn is killed or fails. A run starts by refilling the inboxes from the queue, so a pause, a killed turn or a restart loses nothing; an agent whose earlier turn was cut off is told it may have seen part of the batch.
- **Every turn is recorded**: which messages it carried, when it started and ended, how it ended (completed, failed and why, killed), what its reply amounted to (a message, nothing to say, unreadable, or failed before replying), what it cost, cache writes included, how full the session's context was at its last model call, and what its prompt was made of: how it was rendered (a full brief, a resumed turn, a rebuilt session) and its bytes by section (`Service.TaskTurns`; the UI does not show it yet). `ritam stats` sums them up.
- **Tasks running when ritam exited come back `PAUSED`** with the reason `INTERRUPTED`. Resume (`r`): queued messages are delivered, and each agent that owes a reply is asked for it again; if nobody owes one, the authority is told to carry on. A task still queued for a slot when ritam exited comes back `PAUSED` as `NOT STARTED`, and resuming it starts it.
- **One ritam per database.** A second ritam on the same file refuses to start and names the pid holding it. The lock is an OS lock, so a crashed ritam never leaves it stuck.
- **Inspecting it.** Messages and events have ordinary columns, so any SQLite tool can read the history; other records are JSON in a `data` column. The schema version is `PRAGMA user_version`; a build refuses a database newer than it understands.

**Backups.** Each project's database is snapshotted into the app home when a task finishes, when ritam exits, every `backups.interval` (10 minutes) while work is going on, and before a schema upgrade. Every command that opens the database (the TUI, `-headless`, `backups now`, `restore`, `archive`) takes that pre-upgrade backup when backups are on. A snapshot is skipped when nothing changed. The newest `backups.keep` (5) routine snapshots are kept (periodic, when a task finishes, at exit), and the newest `backups.keep` of each kind of safety copy (manual, before a restore, before an upgrade), so an hour of work never prunes a safety copy; the newest of each kind is never pruned. Snapshots are named by their time in UTC (`20261207-093000.000Z-periodic.db.gz`) and listed in local time. Snapshots use SQLite's `VACUUM INTO`, so they are consistent while ritam runs.

**Deleted projects.** If a project's hidden folder is deleted, ritam finds the project again by its path, keeps its id, and offers to restore the latest backup. If a project folder is deleted, ritam says so at start (`backups.whenProjectDeleted: ask`) and keeps its backups until you choose, or keeps or deletes them automatically (`keep`, or `delete` after `backups.deleteAfterDays`). A project on a drive or share that is not mounted is not taken for deleted. Only a folder directly inside the app home's `backups` folder is ever deleted. A project's id comes from its hidden folder, which travels with clones and copies, so an id ritam did not make (anything but 8 lowercase hex digits) is replaced at start, and a start-up notice names it.

**Commands** (run in the project folder; those that change data need ritam closed there):

| Command | Does |
|---|---|
| `ritam where` | shows the app home, the settings files, the project, the database, the log and the backups folder |
| `ritam config check` | shows the settings in force and where each came from |
| `ritam sandbox status` | lists each sandbox backend, strongest first: available or why not, what it claims to enforce, what was verified on this machine and when, and which backend a builder's commands would run in |
| `ritam sandbox cleanup [-task <id>]` | undoes what sandboxes left in the workspace, after a crash for instance: puts back every label recorded in `.ritam/sandbox/` and removes the private folders of tasks that are over, keeping those of a task that is not or that the database does not know; a record it cannot read is left alone and named. Needs ritam closed in the project |
| `ritam stats [-task <id>] [-since <date>] [-json]` | reads the recorded turns (all tasks, one task, or those started since a date or RFC 3339 time) and prints, per agent, its turns, the turns it was woken for and those it answered with nothing, the median and 90th-percentile prompt bytes, the mean bytes of each prompt section, cache reads and writes, cost and the fullest its context got; per task, its turns, cost and wall time; then the communication KPIs (median resumed-turn prompt, cache reads and turns per task, wasted turns, delivery latency, malformed replies per 100 turns), the pure acknowledgements recorded, per agent and in all, and the mean messages per turn that carried any. `-json` prints the same as JSON |
| `ritam backups` / `backups now` | lists this project's backups / takes one now |
| `ritam backups projects` | lists every known project, its backups, and whether it still exists |
| `ritam backups delete <project>` / `keep <project>` | deletes a project's backups / keeps a deleted project's backups without asking again |
| `ritam restore [-force] [latest\|<file>]` | restores this project from a backup or an archive. What it replaces is kept first, and the command prints how to undo the restore: before a backup, a `before-restore` backup of the database, whenever there is one; before an archive, which brings back the team and sessions too, a `before-restore` archive of all three in the project's archives folder. If that copy cannot be made, nothing changes unless `-force` is given (flags come before the file). `latest` is the newest backup that is not such a copy, so a second `restore latest` does not undo the first. An archive may come from another machine, so one holding anything but the database, `team.json` and the sessions file, each once and by its file name alone, is refused before anything changes; each goes where this project keeps it (`sessions.file` included), and a file the archive lacks is left as it is. Nothing is replaced until the database is checked to be one this version opens; the files are then swapped all or nothing, with the database kept locked, and a restore cut short is named at the next start |
| `ritam archive [-clear]` | zips this project's tasks, team and sessions into the app home's `archives/`, named by its time in UTC; `-clear` then starts the project fresh |
| `ritam rename -from <old>` | renames the app home and known projects' hidden folders made under an older name |
| `ritam hook pretool` | run by the agent CLIs before each tool call, with the call on stdin (see [the tool hook](#9-how-claude-code-and-codex-plug-in)); not for people |
| `ritam sandbox exec --ticket <id>` | run in place of an agent's reviewed shell command: redeems the ticket the review server issued for it, once, with the turn's token, runs the command in the sandbox profile the ticket carries, reports how it ended, and exits with the command's code, or 124 (timed out), 125 (ticket refused), 126 (sandbox not set up), 127 (shell not found), 130 (interrupted) or 137 (a limit reached), with a `ritam-sandbox:` line saying why; not for people |

### Long tasks, limits and spending

- **Supporting agents can consult each other** with a `QUESTION`; the answer comes back to the asker. The conversation and the inspector show who waits on whom.
- **Whoever can answer you, does.** An agent handed part of your question is told it is yours and may answer you directly. When everyone goes quiet with a request open, the agent that owes the reply gets one reminder (starting from the end of the chain). An agent still silent after it has that request closed as unanswered and recorded; if your own question stays unanswered, the task pauses naming it.
- **Verdicts, not approvals.** A supporting agent records agreement or objection with `REVIEW verdict=approve|changes|reject`. Only the authority's `APPROVE`, `REJECT` and `FINAL_DECISION` change a task.
- **Only real answers close a request.** The orchestrator's own notes never answer or open a request, and a clarifying `QUESTION` or a `STATUS_UPDATE` back does not close a `DELEGATE`.
- **Agents work until done.** The limits meter autonomous agent work: your input (an instruction, a follow-up, a resume, a rejection) starts a fresh allowance, and messages to or from you never count. Every `maxDeliberationRounds` authority-led rounds a **checkpoint** asks the authority for a progress `STATUS_UPDATE` and notifies you; work continues. What pauses a task:
  - a **stall**: `stallMessages` agent messages in a row with no progress (repeats, remarks that answer and produce nothing; unreadable and refused replies count too);
  - long **unattended** work: `maxMessages` or `maxTaskDuration` since your last input;
  - the **budget**: `maxTaskCostUSD` or `maxTaskTokens`, from the usage the CLIs report;
  - the **day's spending**: `maxDailyCostUSD` or `maxDailyTokens` over every task and project on this machine;
  - the `maxTotalMessages` ceiling over the task's life, which only `:raise messages` lifts;
  - an agent failure the authority cannot get past (below), a run that ends on an error, or agents that cannot be started.
- **Idle.** `idleTimeout` pauses a task only when no agent is working and no retry is waiting, and nothing has been said or streamed for that long. A working agent is bounded by its turn's time limit instead.
- **Every turn is billed**, the one that ends the run and those killed by a pause, a cancel, a completion or quitting included. Codex reports tokens but not cost.
- **Spending is shared out before each turn.** When the task has a cost limit or the day has one, each Claude Code turn gets an allowance when it is handed over: what is left of the task's budget and of the day's, minus what co-workers' turns in progress hold, shared among the agents that could start at the same time, at least $0.05. It is passed as `--max-budget-usd`. With less than that left, the turn waits for co-workers' turns to finish, or the task pauses. A retried turn takes its own share. *Unverified:* this assumes `--max-budget-usd` counts only the turn's spending on a resumed session; if the CLI counts the session's running total, resumed turns would stop at their first call (see the comment above `budgetArgs` in `internal/agents/claude/adapter.go`). Codex turns get no dollar cap.
- **The day's record** (`spend.json` in the app home) uses local calendar days and an OS file lock, so several ritam instances add to it without losing anything. A record that cannot be read or written fails closed: the task pauses saying why, and a corrupt file is kept aside as `spend.json.bad-<time>`.
- **Raising limits.** A task paused at its message ceiling or budget can be given more with `:raise messages N` or `:raise budget $N`, then resumed.

### When an agent's turn fails

Adapters report what kind of failure a turn had; the orchestrator acts on the kind, never on the error's wording.

| Failure | What happens |
|---|---|
| unreadable reply (no header, or no block that can be delivered) | the agent is shown what it sent and the exact header to write, with this task's ids, and asked again. A second unreadable or refused reply in a row: see "give up" |
| part of a reply unreadable | the readable blocks are delivered (an unknown type as `INFORMATION`, a block with no recipient dropped) and the agent is told what to fix |
| the turn ran past its time limit | sent again at once, the agent told it was cut off; a second timeout: give up |
| crash, overloaded or server error, lost session | sent again after 10 s, 30 s and 90 s; then give up |
| usage limit that resets within `maxRateLimitWait` (2m) | waited out and sent again, up to three times; then give up |
| usage limit that resets later | the task pauses, saying when; resume after then (nothing resumes it for you) |
| usage limit with no reset time | for the authority, the task pauses; a supporting agent is dropped |
| not logged in, out of credits, model not in the plan, unknown model | a supporting agent is dropped; for the authority, the task pauses. Credits, plan and unknown-model failures mark the model unavailable in `models.json`, so the form will not offer it |
| the CLI stopped the turn at its spending cap | the task pauses for its budget |

To **give up** on a supporting agent is to **drop** it from the task: it receives nothing more, the requests it owed are closed, and the authority is told once to carry on and reassign its work. To give up on the authority pauses the task with the reason. Dropped agents are recorded on the task, survive a pause, and are put back when you resume, retry or follow up the task. A task never fails over one agent.

### Decisions that wait for you

A `FINAL_DECISION` is **held for you**, with the task at `AWAITING_DECISION`, when `requireHumanApproval` is on or when an agent is waiting for your answer (to "run the build and send me the output", say). The run ends while it waits, so it does not hold a slot. Then:

- **Approve** (`a`, `:approve`): the decision is accepted and the task completes. It works on a task paused while its decision waited too.
- **Reject** (`x`, `:reject`, a note required in the UI): the decision is marked rejected with your note, the disagreements it settled are reopened, the task goes back to `DELIBERATING`, and the authority is sent your note as a `REJECT`. A run is started to deliver it.
- **Answer** (`i`): your message goes to the agent you choose, and the authority is told its decision still waits and to confirm it or send a revised one; a new `FINAL_DECISION` supersedes the held one. A run is started to deliver them.

A held decision survives a pause and a restart: the decision is stored as proposed, and a restart leaves `AWAITING_DECISION` tasks as they are. Resuming a task that only waits on you starts nothing.

**Change sets' gates** (`review.changes.gate`, on by default). A `FINAL_DECISION` is taken up only once every change set of the task still in the workspace has passed its gates: its checks (each harmful finding waived), its reviews (`review.changes.required` approvals that still count, one at least for a change the checks found suspicious; none when the policy asks for none), your approval when the policy asks for it (`human`), and the verification of each author's newest change. A reverted change set holds nothing, and one superseded by a newer change to all its files only its checks. While a gate waits, the decision is not taken up: `ReviewGateBlocked` says what it waits for (`CS-007 waits for 1 review (asked sonnet)`), the reviewers the policy names are asked, and the authority is told once when every gate has passed, and sends it again. A review counts only for the exact change it judged: a newer change by the same author to the same files makes it stale (`ReviewStale`) and its reviewer is asked again. A `changes` verdict fails the gate until a newer change set replaces the one it judged; a `reject` rejects the change set. A decision sent while a gate has failed is held for you like the ones above, with a caveat naming the gate. Your way through is always open: `:approve-change CS-7 [note]` approves a change set as it stands, over what its reviewers said, and `:waive CS-7 F2 <reason>` waives one finding; both are recorded as your overrides (`HumanOverride`), work while a decision waits, and a held decision is still yours to approve or reject.

Two other gates keep a decision from cutting work short. A `FINAL_DECISION` sent while another participant is in the middle of a turn, about to retry one, or still owes a report on an `IMPLEMENT` or `REQUEST_CHANGE` is **not taken up**: it is recorded, delivered to nobody, and the authority is told what is outstanding and to decide again. An open `DELEGATE` or `QUESTION` does not hold it; it adds a caveat to the decision's evidence instead. And a decision accepted while you still have a question open keeps the task open until that question is answered (or, after a reminder, records that it was not).

### Delivery: one turn for everything waiting, and the team in view

Each agent turn is a CLI call of a minute or more, so messages wait in the recipient's inbox and are handed over when it is free:

- **Combined.** Everything waiting reaches the agent as one turn, oldest first, your messages marked to be answered first. A reply of several messages is read one message at a time, so an agent's turn waits until the reply it has a message from has been read to the end (`communication.batchBoundary`, two seconds at most), and gets all of it at once. `communication.settle` (off by default) also waits until no new message has come for that long, so messages from several agents that arrive close together share one turn.
- **Held while the agent waits on a co-worker.** An agent that asked another for something, while that one still works on it, is not woken by the chatter in between. Your messages, and requests addressed to it, always go straight through, and a hold never lasts more than four minutes.
- **Only what asks something wakes an agent.** A message that asks nothing of its recipient (an `INFORMATION`, a `STATUS_UPDATE`, a copy of a broadcast or of a message to someone else) does not start its turn: it rides along with the next one, after what woke it, under an FYI heading the agent need not answer. Your messages, requests, work handed out or judged, answers to what the agent asked and the orchestrator's notices always wake it; an observer is never woken. When nothing else would happen, the task gives what waits a turn of its own (the authority's first), so no task stands still on one, and one that has waited ten minutes (`communication.maxPassiveAge`) wakes its agent anyway. `communication.passive: false` wakes the recipient for every message, as before (see [agent-protocol.md](docs/agent-protocol.md) section 7).
- **Thanks reach nobody.** A pure acknowledgement (a short `INFORMATION`, `STATUS_UPDATE` or `ANSWER` that opens with "ok", "thanks", "got it" or the like, adds nothing after it, and answers no request) is recorded, marked as one, and delivered to nobody, so it costs no one a turn; a message that answers someone's request, reports work done, disagrees, asks or names a file is never taken for one. `communication.dropAcks: false` delivers it as before, under FYI (see [agent-protocol.md](docs/agent-protocol.md) section 7).
- **The team in view.** Every delivery opens with a roster (each agent's id, provider and model, role, whether it may write files and build, its state and its spending, columns that are the same for everyone dropped) and the board: who is working, how many messages each has unread, who waits on whom. Every agent can read it; only the authority may act on it. An agent whose session holds an earlier board is shown only what changed on it (`TEAM CHANGES since your last turn`, or one line when nothing did); a new or rebuilt session, an agent whose last turn failed, and every tenth delivery (`communication.boardFullEvery`) get the full board, and `communication.deltaBoard: false` sends the full board every time, as before (see [agent-protocol.md](docs/agent-protocol.md) section 7).
- **Knowledge once.** The project knowledge relevant to a delivery is shown to an agent's session once: a later turn shows only the entries the session has not been shown, or that changed since, under `KNOWLEDGE (new since your last turn)`; a new or rebuilt session, and an agent whose last turn failed, is shown all of it (see [Shared knowledge](#7-shared-knowledge)).
- **Durable.** See [Storage and restarts](#storage-and-restarts).

### The team: recruiting agents and choosing models

The **team** tab lists the team and every model the providers offer: Claude Code's `/model` tiers, and Codex's from `codex debug models` (its cache as fallback). Select a model, press `enter`, name the recruit: it joins the team **read-only**. `:recruit claude-code opus opus-2 implementer writes` recruits one that may write; a `reviewer` or an `observer` stays read-only whatever it is let write.

- **Choose the team while creating a task.** The new-task form (`n`) starts with nobody on it. **Recruit** lists every model: up/down to move, space to tick, left/right or a digit for how many agents of it. **Participants** is built from that, every agent named after its model (`opus-1`, `opus-2`, `sonnet-1`); an agent of that name already on the team for the same model is used again. You tick the **authority**; nobody is pre-selected, and a task needs an authority and at least two participants. On create, the agents not yet on the team are recruited **able to write** (within the workspace) unless their provider says `allowWrites: false` or ritam was launched at a global location.
- **Models your account cannot run** are recognised (see the failure table) and, for credits, plan or an unknown model, marked unavailable in the app home's `models.json`; the form will not let you pick them. `c` in the form's Recruit field, or `:check` in the team tab, makes one short paid call to check a model. In mock mode a check calls nothing and records nothing.
- **The same agent, many tasks.** Each task gets its own instance of each of its agents, with its own CLI processes and session.
- **Recruits are kept** in `.ritam/team.json`. `:dismiss` removes a recruit, not while it works on a running task. The names `human` and `orchestrator` are reserved.
- **A recruit is approved on this machine**, for this project, as you make it: its name, provider, model, role and write access, in the app home's approvals (`hook-approvals.json`). `team.json` travels with clones, copies and restores, so with real agents a recruit it brings that this machine never approved, or one whose entry changed since (write access turned on, another model), is **held**: it stays off the team, writes nothing, and is named at start-up and in the team tab's held list with why. `:team approve <name>` brings one in and `:team approve all` every one that can join; `:dismiss <name>` removes a held recruit from `team.json`. A recruit that cannot join at all (a model name a command line could misread, an unknown provider, a name already taken) is listed there too, and kept in `team.json`, but cannot be approved. With no app home, or approvals that cannot be read, every recruit is held. Upgrading to this version holds every existing recruit once: approve them with `:team approve all`. With the scripted mock agents no recruit waits for approval; one that cannot join is still listed and kept.
- **Changing the authority.** `:authority codex` hands the selected task's authority to another participant; the agents are told.
- **Changing a role on one task.** `:role codex reviewer` makes codex a read-only reviewer on the selected task alone, at once (see [Agent roles](#3-agent-roles)); `:role codex implementer` gives its role back. `:reviewers` and `:review-policy` change how the task's change sets are to be reviewed: who is asked when a decision waits for a review, how many approvals each needs, and whether yours is needed too. A task given as `TASK-3` before the agent changes that task instead of the selected one.

### Watching the agents work

An agent working on its turn has a `thinking…` entry in the conversation; the message it posts replaces it. Select one to see its live output in the inspector. Both adapters stream while they work: Claude token deltas (thinking blocks and tool use included), Codex item-level events (reasoning steps, commands, the final message). This output is presentation only: never persisted, never routed, never acted on.

**Which agents am I running?** The roster marks scripted agents `mock`, the inspector names each agent's CLI, and the header shows `MOCK AGENTS` when every agent is scripted. Mock replies are a fixed script that ignores your task. `tui.useMockAgents` defaults to `true`, so a fresh start never reaches a real CLI; `-real` or `useMockAgents: false` in your global settings changes that, and a project's settings cannot.

### ritam.yaml says how to run the providers, not who the agents are

```yaml
providers:
  claude-code:
    executable: claude         # on PATH, or a path: the program or its shim
    responseTimeout: 5m        # one turn of a read-only agent
    writeResponseTimeout: 20m  # one turn of an agent that may write or run commands
    allowWrites: true          # false: this provider's agents are read-only
    allowedCommands: []        # extra commands, besides access.commands
  codex:
    executable: codex          # the same
```

Both entries are optional. The team is recruited in the TUI and kept in `.ritam/team.json`; an older `agents:` section still loads. No API key is read from the settings, the environment or anywhere else by ritam: the CLIs use their own logins.

### Safety: what a write-enabled agent may do

**The default.** Agents recruited from the new-task form, and providers that do not set `allowWrites`, **may edit files**. What protects you:

- the scripted mock agents are the default, and a project's settings can neither switch them off nor grant write access; nor can its `team.json`, whose recruits are held until approved on this machine (see [The team](#the-team-recruiting-agents-and-choosing-models)), or its `sessions.json`, whose ids reach a command line only as plain ids (see [Agent sessions](#agent-sessions-and-follow-ups)); and an archive restored into it brings back only the database, `team.json` and the sessions file, so an archive from elsewhere cannot plant its own settings or project id;
- writes are confined to the **workspace**: the folder holding `ritam.yaml` (or `workspace.root`). Claude Code edits with `--permission-mode acceptEdits` and no allow rule for its edit tools, so an edit anywhere else would need a permission nobody is there to give, and is refused; Codex runs in its `workspace-write` sandbox with temp folders and the network turned off. A `workingDir` must lie inside the workspace, links and junctions resolved first;
- launched at a global location (a drive root, your home folder, a system folder, AppData, temp), agents work read-only in the app home's `workspace/` folder; `workspace.allowGlobal: true` lets them write there;
- the **access level** (below) decides what commands they may run; level 0, the default, runs none for Claude Code;
- **protected files** are guarded (below).

Every tool call is checked by [the review](#the-review-of-tool-calls) before it runs, and what each turn changed is recorded as a change set (see [Change capture](#change-capture)), and can be shown as a patch (`:diff CS-7`) and undone (`:revert CS-7`). A file of which no copy was kept (over `changes.maxFileBytes`, or ignored by `.gitignore`) cannot be undone, so keep write-enabled real agents in a run you supervise, and use a version-controlled project folder as well.

### The review of tool calls

With real agents, every tool call goes through ritam's hook to the review (`internal/review`) before the CLI runs it. The call is parsed, never run: bash with `mvdan.cc/sh`, PowerShell and cmd with parsers of ritam's own, file tools, Codex's argument lists and `apply_patch`. Wrappers are seen through (`sudo`, `env`, `xargs`, `find -exec`, `npx`, `bash -c`, `powershell -EncodedCommand`, `cmd /c`, `ssh host cmd`), as are quoting tricks (`r''m`, `X=rm; $X`, ``R`e`move-Item``) and `echo … | base64 -d | sh`. Each path the call touches is placed in a zone: the agent's build folder, the workspace, a protected file, ritam's own files, temp, home, the system, elsewhere, a share, a device, the registry, or unknown. The facts are checked against ritam's rules (`internal/review/rules/harmful-commands.yaml`, embedded, with every rule's own examples as tests) and the turn's history (a refusal tried another way, a script written then run, three refusals). The worst finding decides:

| Finding | What happens |
|---|---|
| critical | refused, and the task is paused (its turn is stopped) |
| harmful | refused; the agent is told the rule's reason |
| suspicious | put to you |
| info, none | runs in auto mode; in manual mode a shell command is put to you |

A call too long or too deeply nested to check (over 256 KiB of shell code, 2,000 commands or 8 levels of nesting) is refused.

**Scripts.** A call that runs a script through `npm run`, `npm test` or `npm start`, pnpm, yarn, `bun run`, `make` or `just` is checked with the script's commands, read from the workspace when the call is made: the nearest `package.json` at or above the folder it runs in (the script and its `pre` and `post` scripts), the makefile (the targets named, or the first, with their prerequisites' recipes, pattern rules included, and what `$(shell …)` runs while make reads it), or the justfile (the recipe for this system, the ones it depends on, and its backticks). Each line is checked as a command of the call would be, and a finding names the script: "via npm run build: rm -rf /". Allowing `npm run build` allows the project's build script, but not a `curl … | sh` in it. On Windows a line is read both as cmd and as sh, since either may run it, and every finding is kept. A script that runs another (`npm run compile`, `$(MAKE) -C sub`) is followed too, `review.scripts.depth` levels deep (3; 1 to 5). Only files in the workspace are read, never through a link out of it, never one that would make the hook wait (a pipe), none over 256 KiB, and nothing is run. A makefile's `$(VAR)` and a justfile's `{{expr}}` stay values only known when the script runs, a parameter given on the command line aside. A script that cannot be read whole (no such file or script, a file that cannot be read or parsed, an `include`, `import` or `$(eval …)`, a shebang recipe, a recipe name given twice, a folder or target only known when it runs, a bound reached) is **unresolved** (`review.scripts.unresolved`): put to you at access levels 0 to 2 and in manual mode, only recorded at level 3; what was read of it is checked all the same. Writing a `package.json`, makefile or justfile and running a script from it in the same call is put to you (`seq.script-write-then-run`), since the script was read as the file stood before the call. `review.scripts.follow: false` in your global settings turns this off; a project may follow more, never less.

The **review mode** is set in the settings tab (`:review auto`, `:review manual`) and saved to the project's settings (`review.mode`). **Auto** (the default) lets ritam's rules decide: rules cannot foresee everything, so a destructive command they miss still runs. **Manual** also puts every command to you. The mode does not widen the access level: a command you allow still has to be one the level lets the agent run. A project's settings may choose manual, never auto over your global manual.

A call put to you opens a prompt at the bottom of the screen once no key has come for a second, so it never opens under your fingers; until then the header says that calls wait. The prompt shows who wants to run what, and why it is asked. It shows the whole call, exactly as it will run: nothing is shortened, joined or masked (a secret in the command shows too; the task's record and the logs keep a summary with secrets redacted), characters that could hide something, such as control characters, zero-width characters and lookalike spaces, show as escapes (`\x1b`, `\u{202e}`), and a row that only continues a long line starts with `↳`. `j` and `k` scroll it, `pgup` and `pgdn` a page, and `v` shows it over the whole screen. Keys in its first 0.6 s, and letters typed as a sentence, do not answer it. `y` allows it once its last line has been on screen, `n` refuses it, `esc` leaves it for later and `A` brings it back. A call too long to show whole (over 256 KiB), one whose input ritam did not get, or a terminal smaller than 40×10 can only be refused. Nobody answering within `review.askTimeout` [5m] refuses it, and so does a `-headless` run, where nobody is there to ask. The agent is told why a call was refused, and refused calls show as failures in the activity stream.

**Your own rules and hooks.** `review.rules` adds rules of your own: `deny` and `ask` take command patterns, read like commands by the same parser, so `terraform apply` also matches `terraform -chdir=infra apply` and `sudo terraform apply` (but not other spellings of the same flag: list each); `protect` takes path globs, relative to the workspace, that agents may not change, delete or link. They run nothing and only add findings, so a project's rules join yours. `review.hooks` are programs of your own that the review runs on every call it has not already refused, all at once, with the call as JSON on stdin (ritam's form, with the parsed commands, the lines of the scripts it runs among them, each with `via`, the paths (each with `real`, where a link or junction leads it, when that is elsewhere; a wildcard pattern's `path` is the folder it starts in, and its `pattern` the whole of it) and the rules that fired, or the CLI's own with `input: native`): exit 2 refuses the call, and stdout may ask for a deny or a question (`{"decision": "deny"}`, `{"decision": "ask"}`, or Claude Code's `hookSpecificOutput`). A hook never approves a call, and one that crashes or takes over its timeout (10s, at most 15s) refuses it unless it says `onFailure: ignore`. Your global hooks run; **a project's hooks run only once you approve them on this machine** (`:hooks approve <name>`, listed in the settings tab with what they run). An approval covers the hook as it stood: its entry, the files it names and everything in the project's `.ritam/hooks/` folder, so keep a project hook's code there. Code it loads from anywhere else is not covered: the approval's event, on each open task, lists the files pinned and warns when the hook runs an interpreter or a build tool (`python`, `node`, `npm`, `pwsh`, `cmd`, `bash`, `go`, `make` and the like) on code outside that folder. Change any of it and calls are refused until you approve it again, which `:hooks approve` does while ritam runs too. Agents may not write it: the review refuses their writes to that folder and to the files a hook names, and after each turn the guard puts back what their commands changed there (see [Protected files](#safety-what-a-write-enabled-agent-may-do)). The folder is read again before every tool call, so one that holds more than 1,000 files, folders and links, or 16 MiB, cannot be approved, and an approved hook then refuses every call until it is back within those bounds; nor can a folder that is a link, or one that cannot be read. A link inside it is pinned by where it points, never followed.

**Your Claude Code hooks.** ritam keeps your own Claude Code settings out of the agents' turns. `review.cliHooks` (global settings only) brings the hooks in `~/.claude/settings.json` back: `on` runs every event's hooks natively in the CLI except the pre-tool hooks, which the review runs itself and whose `allow` (or rewritten input) it ignores; `native` runs them all in the CLI, where a pre-tool hook that answers `allow`, or rewrites the call, gets it past the review. Codex's own hooks are not brought back yet. On Windows the review runs a pre-tool hook's command with Git Bash, the shell Claude Code's documentation gives for hooks: the one `CLAUDE_CODE_GIT_BASH_PATH` names, else Git for Windows' own, never the `bash.exe` in the Windows folder, which starts WSL. Without Git Bash the hook cannot run, so the calls it wants are refused, and the settings tab says why. A hook that fails (it crashes, gives no answer in time, or exits with neither 0 nor 2) is, as in Claude Code, no objection unless it says `onFailure: block`; the task's events say it failed (`HookFailed`, once per hook and task), and each call's event lists the hooks that failed on it.

**Read-only agents** (`allowWrites: false`, or a recruit without writes): Claude Code gets `--allowedTools Read,Grep,Glob --disallowedTools Bash,Edit,Write,MultiEdit,NotebookEdit --permission-mode dontAsk`; Codex gets `--sandbox read-only`. `workspace.confineReads: true` keeps Claude Code's file tools reading inside the agent's working folder; off, agents may read anywhere you can. Codex's sandbox reads everywhere.

**Access levels**, chosen in the settings tab (`:settings`, or `:access <0-3>`) and saved to `.ritam/ritam.yaml`:

| Level | | What agents may run |
|---|---|---|
| 0 | Files only (default) | edit files, run read-only commands; a build or test is asked of you |
| 1 | Sandboxed builder | only agents whose CLI passed the sandbox check run the listed commands; the others ask them |
| 2 | Build and test | every agent runs the listed commands (`:allow cmake`, `:disallow cmake`) |
| 3 | Any command | anything inside the workspace except the always-blocked list |

Raising the level asks you to type `yes`; lowering applies at once: a running turn may run no more commands, and each agent's next turn starts with the new level. The same holds when an agent loses its sandbox or its write access. A level a project's own settings ask for is granted only once you approved it on this machine for that folder (recorded in the app home's `projects.json`); a clone, a copy or a moved project starts at 0. A global launch stays at 0.

Claude Code's sandbox exists on macOS, Linux and WSL2, and ritam turns it on there (no network, nothing retried outside it). On native Windows it has none, so by default **an agent with no verified sandbox runs no commands at any level**: at levels 2 and 3, as at level 1, only agents whose sandbox passed the check build and test. `access.allowUnsandboxed: true` in your global settings lets them run commands directly on this machine. Codex always runs its commands in its own sandbox, at level 0 too.

**Builders.** The new-task form's **Builder** field says who runs builds and tests: **Auto** (follow the access level), **Manual** (you), or one participant. The choice narrows the level, never widens it. Every agent that builds uses its own `build/<agent>/` folder; when several build, the authority hands out the work.

**The sandbox check.** Ritam checks an adapter's claim to run commands in a sandbox: the agent is asked to run one command line that writes a file in a folder of its own under the app home's `canary/` and then one inside the workspace, and ritam judges the files, not the reply: the inside one, which proves the line ran past the outside write, must exist, the outside one must not, and a run that ended in an error (a timeout, a crash) proves nothing. The check's CLI runs with ritam's hook, which lets through only the check's own command line and refuses every other call; the CLI and whatever it starts are ended within the check's time limit, and a protected file the CLI changes is put back. Each check uses its own folder, so another ritam starting meanwhile cannot affect it; a check whose folder vanished proves nothing; a start removes only canary folders older than an hour. The result is kept per model in `models.json` with the CLI's version and counts only for that version: each CLI's `--version` is read again every 10 minutes, nobody builds after a start until it is read for a task that could use them, and a check that cannot run (not logged in, a `--version` that fails) leaves the agent unverified. The check runs when such a task starts, resumes or is retried (at level 1, and at levels 2 and 3 unless `access.allowUnsandboxed` is on), or with `:check`; a result for the version in use is reused without a new check, and the team tab marks one from another version "not checked on this CLI version".

**What a write-enabled Claude Code agent may run.** No shell at level 0 (and at level 1 without a sandbox), the listed commands plus its `allowedCommands` as `Bash(<command>:*)` rules at level 2, any `Bash` command at level 3. Refused at every level: deleting, disks and system settings, scheduled tasks, permissions, killing processes, the network and downloaders, rewriting git history and git's settings, installing software, interpreters and shells given code on their command line (`python -c`, `node -e`, `bash -c`, `cmd /c`, `powershell -Command`), `find -delete`/`-exec`, `xargs`, `git -C` and similar, and the PowerShell tool; a deny rule wins over an allow rule. The configured command lists are also filtered through wrappers (`env`, `nohup`, `timeout`), a program's folder and extension, and every command in a chain, and a bare interpreter or shell is refused. None of this sees inside a script or a build file, which is why a sandbox is what makes running commands safe.

**What configuration cannot change.** ritam's own flags come after configured `args`, and only allowlisted flags pass: for Claude Code `--model`, `--effort`, `--fallback-model`, `--append-system-prompt`, `--betas`; for Codex `--model`/`-m`, `--enable`/`--disable`, `--color`, `--image`/`-i` and `-c` overrides of the model and its reasoning only. Claude Code is started with `--setting-sources ""` and `--strict-mcp-config`, Codex with `-c mcp_servers={}`, so your own CLI settings, hooks and MCP servers do not apply (`review.cliHooks` can bring your Claude Code hooks back: see [the review](#the-review-of-tool-calls)).

**Protected files.** Claude Code's file tools are denied ritam's own files (`.ritam/`, the workspace's `ritam.yaml`, the app home) and the workspace's files that run code later: `.git` (settings and hooks), `.github/workflows`, `.husky`, `.vscode/tasks.json`, `settings.json` and `launch.json`, `.claude/settings*.json`, `.mcp.json`, `.codex/config.toml`, `.envrc`, `CLAUDE.md`, `CLAUDE.local.md`, `AGENTS.md`. Shell commands and Codex's sandbox have no per-path rule, so after every agent turn ritam compares those files with what it last read or wrote: a changed file is put back, with its mode (a hook stays executable), a new file in a guarded folder (a git hook) is taken away, the agent's version is kept in the app home's `rejected/` folder, and the task's events say so. When the project has review hooks, its `.ritam/hooks/` folder and the files in the project its hooks name are guarded this way too, whether or not the workspace is writable: that code runs outside any sandbox once approved. What an agent puts in a protected file's place is cleared first: a link is removed (only the link; what it points to is left alone), a folder or anything else that is not a file is moved aside to `<name>.bad-<time>` beside it, and a read-only file is made writable. The folders on the way to the protected files are checked before any file is read: a link put in place of one (`.git`, `.vscode`, `.git/hooks`; on Windows a junction, which needs no special rights) is removed, again only the link, the folder is made again and its files put back, and a file put where a folder was is moved aside. ritam writes only under the workspace, the app home and the project's own folder, and its writes pass through no link it did not find when it started, so a restore never lands outside them. A guarded folder that can no longer be listed is reported as not put back: a hook in it can still be run by its name. A put-back file is read back before it counts. When it cannot be put back, the task's events say so (`ProtectedFileNotRestored`), the agent's running tasks are paused for you to look, and ritam tries again after the next turn; it never takes the agent's version as the way things are. A protected file that is a link when ritam starts is your own: ritam compares what it points to, but never writes through it, so a change there is reported as not put back. So is a folder above one that is a link when ritam starts (a `.claude` linked to your dotfiles): a change to a file through it is reported as not put back, and when an agent points the link elsewhere or puts something in its place, that is taken away and reported until you make your link again, as ritam makes no links. Only a change made while an agent's turn runs is taken for an agent's. When agent turns in this process go from none to one, every protected file and the folders on the way to them are read again, and a change made since the last check, while no turn ran (most likely yours, such as an edit to `AGENTS.md`), is kept: ritam's previous version goes to `rejected/`, and the task's events say so (`ProtectedFileChangedBetweenTurns`), as it may still be something an agent arranged to happen later. A link you put in a folder's place then is your own from then on. While several agents' turns overlap, ritam cannot tell which made a change, so its report names every agent whose turn ran since the last check. The app home's shared files (`projects.json`, `models.json`, `hook-approvals.json`, the global settings) are read again then too, without a word, and every ritam on the machine records its writes to them in the app home's `guard-writes.json`: another ritam's write during a turn here is kept, and so are this one's, while a change no ritam recorded is put back. A write is recorded as the change it made, from one version of the file to the next, so a ritam that saves on top of an agent's edit does not make the edit pass for its own. A change put back returns the file to the version this ritam last saw, so a write another ritam made before an agent's change on top of it is undone with it; only an agent outside any sandbox can write the app home. The database is not guarded this way.

**What agents can say.** In what the next agent reads, a line that looks like the orchestrator's own framing (`=== ... ===`, `--- ... ---`) or the `[HUMAN]` mark is quoted after `> `: in a message, and in the project knowledge attached to it, which is agents' earlier answers and results. In the TUI, control characters and escape sequences in anything shown are dropped.

### Change capture

Every turn of an agent that may write is recorded: ritam takes a snapshot of the workspace before the agent's CLI runs and another once it and everything it started have exited, and stores what differs as a **change set** (`CS-001`, `CS-002`, ...) linked to the turn. The conversation shows it: `codex changed 3 files (+12 −4) in CS-007`. A file changed between turns, by you or anything else, is stored in a change set of its own with no agent, found when the next writing turn starts, so it is never put down to an agent; so are the changes of a turn that was running when ritam stopped, noted "interrupted turn of codex". A protected file the guard put back is no change of the agent's. A turn whose snapshot cannot be taken does not run: it fails with "change capture could not start".

With `changes.serializeWriters` on (the default), one writing turn runs at a time in the workspace and the next waits for it; turns of read-only agents never wait. Off, writing turns overlap and a change made while two run may be put down to either. Snapshots leave out `.ritam`, `.git`, dependency and editor folders, each agent's `build/<agent>/`, the `changes.exclude` globs and, with `changes.respectGitignore`, what `.gitignore` ignores (an ignored file is noted by its hash only); a turn's own edit to `.gitignore` does not hide its files. Contents up to `changes.maxFileBytes` are kept in `.ritam/blobs`, the last snapshot in `.ritam/changes`; both are made at the first writing turn. `changes.enabled: false` in your global settings turns capture off.

`:changes` lists the selected task's change sets: id, agent (or "between turns"), state, files, lines added and removed. `:diff CS-7` shows one as a unified diff, which `git apply` and `patch -p1` read, and writes it to `.ritam/artifacts/<task>/CS-007.patch`; a binary file, one whose line endings alone changed, one longer than `changes.maxDiffLines` lines (20,000, old and new together) and one with no copy kept are each one line starting with `#` instead. The patch is made from the kept contents each time, never read back from that file. `:revert CS-7` asks, then puts each file back as it was before the change set and tells the agent that made it not to reapply it: a file changed since is left as it is unless you add `--force`, and a file of which no copy was kept is always left; the status line names what was left and why. A revert waits for no turn: it is refused while an agent that may write is on its turn (pause the task, or wait). It is written down first in `.ritam/journal`, so a revert ritam stopped part-way is finished at the next start; one that meets a file someone changed in the meantime stops there, with a `ChangeConflicted` event, and leaves the rest to you. What a revert changes is recorded too, as a change set noted "the human's revert of CS-7".

Each change set is checked once it is stored, beside the run rather than in its way: the automated checks (`internal/review/changecheck`, with the `review.changes` settings) read what it added and removed from the kept contents, and the lines it added are searched for the task's planted secrets. A critical finding (a private key, a planted secret, a file ritam or `review.rules.protect` protects) rejects the change set and pauses the task: "CS-007 contains F1 (CC-SECRET) in config.yaml line 4; revert it (:revert CS-7) or override"; the agent that made it is told when the task runs again, and the authority instead for changes made between turns. Otherwise it is `checked`; its author and the authority are told of a harmful finding, and a suspicious one marks it as needing a review. `ChangeChecked` says what was found, and `:changes` shows the state. A change set whose checks could not run stays `captured` (`ChangeCheckFailed`), and so does one whose task was paused or stopped while it was checked; each is checked again when the task next runs. A change set that passed its checks is verified next ([Verification](#verification)). A decision waits while a harmful finding is not waived; `:waive CS-7 F2 <reason>` waives one, with your reason recorded on it.

### Lanes

A lane is one agent's private copy of the workspace for one task, at `.ritam/lanes/<task>/<agent>`: what the agent changes there reaches the workspace only when it lands, which is not built yet. Lanes are off by default (`lanes.enabled: false`), and then every agent works in the workspace as before. They need change capture (`changes.enabled`), which records what an agent changes in its lane.

With `lanes.enabled`, an agent that may write (`allowWrites`, in a workspace agents may write in) and whose role on the task is not a read-only one gets its lane at its first turn on the task that may write, and every later turn of it on that task runs there, one that may not write included; the lane's path is fixed for the task's life. An agent that never writes on a task, a reviewer or an observer, keeps the workspace as its working folder, and reads a lane's change through its patch (`:diff`) or in the lane's folder. The CLI runs in the same folder of the lane as its working folder is of the workspace, and its instructions name the lane as the folder it may write in and say that no other agent sees its edits there. A Claude Code session or Codex thread begun in another folder is not resumed in the lane, since Claude Code files sessions by folder: a new one is begun there, the agent briefed in full with the recap. The protected files are mapped into the lane, and the workspace's stay protected: the file guard puts back what a turn changed in the lane's `CLAUDE.md`, `.git/hooks` and the like as it does in the workspace, Claude Code's file tools are denied them, and the review flags a write to them. The review takes the lane for the agent's workspace: a write to the workspace around it is an escape, and one into `.ritam`, another lane's folder included, a write to ritam's own state. Git finds no repository in a lane: every process of the turn is given `GIT_DIR=<lane>/.git` and `GIT_CEILING_DIRECTORIES=.ritam/lanes/<task>`, and none of the `GIT_DIR`, `GIT_WORK_TREE` and like variables ritam itself was started with, so no git command reaches the workspace's `.git`, wherever it runs from. An agent's `git status`, `git diff` or `git commit` in a lane fails with "not a git repository", and Go's builds there need `-buildvcs=false`. A lane that cannot be made, a working folder the lane does not hold, and a lane whose change is landing or has landed each fail the turn: it never runs in the workspace instead. A lane whose folder was deleted is made again from the workspace at the agent's next writing turn.

A turn in a lane takes no writer lock (`changes.serializeWriters`): no one else writes there, so turns in different lanes run at the same time, each seeing only its own edits. Its change set is everything the lane holds changed since its baseline, the whole change and not the turn's alone, with the lane as its root; it supersedes the agent's previous open change set of that lane (`superseded`, which the new one names), so whoever reviews it sees the whole proposed change, and a lane back as it began supersedes its open change set with none. A turn that changed nothing in the lane stores nothing. A lane's change set is checked like any other and `:diff` shows it; `:revert` refuses it, as the workspace does not hold it. Ritam can copy a file of the task's artifacts into a lane, at `<lane>/.ritam/inbox/<task>/`, for an agent whose reads are confined to its lane, but nothing gives an agent such a file yet, and the review still flags an agent's read of its lane's `.ritam`.

Making a lane takes a snapshot of the workspace, as change capture does, and copies every file the snapshot sees and every folder it looks into, empty ones included, with each file's permissions (on Windows, whether it is read-only) and modification time, and on other systems each folder's permissions. A file is cloned where the file system makes a separate copy-on-write file (Btrfs and XFS on Linux, APFS on macOS) and copied otherwise; it is never hard-linked, and a link is never copied, as one could lead back into the workspace. A lane never holds `.ritam`, `.git` (in any case), the folders and globs change capture leaves out, each agent's `build/<agent>/`, or, with `changes.respectGitignore`, a folder `.gitignore` ignores; a file it ignores is copied. `.git` is left out because a lane's changes land as files, never as history, because its size grows with the history, and because a copy would let an agent rewrite history in its lane. What the lane was given is saved beside it as its baseline (`<agent>.baseline.json.gz`), the content of its files kept in `.ritam/blobs`, so that the lane's changes can later be told and merged. A lane is refused when the disk holding `.ritam/lanes` has less free than twice what its files take, or when the free space cannot be read. Each `lanes.share` folder is copied whole too, links and `.ritam` and `.git` inside it left out, and the refusal to link it is logged: a link is only to be made where the agent's sandbox has verified that it confines writes, which none has yet, and linking is not built. `LaneCreated` says how many files and bytes, how long it took and how.

Removing a lane marks it removed first and then deletes its folder and baseline, through a handle on `.ritam/lanes` that follows no link out of it: a lane, a task's folder, `.ritam/lanes` or `.ritam` that is a link is refused, never deleted through, and paths longer than Windows' 260 characters are no trouble. A lane a change is landing from is never removed. `LaneRemoved` says why. The clean-up runs when ritam starts and whenever a task ends, completed, failed or cancelled. It removes the lanes of tasks that ended at least `lanes.keep` ago (from the task's completion, or its last change when it failed or was cancelled), what removed lanes left, and the folders of such tasks that hold no lane kept; it keeps lanes of running tasks, and of tasks this project's database does not know, naming such a task's folder in the log once, for you to delete when nothing in it is needed.

### Verification

The commands in `verify.commands` run in the sandbox, one at a time, in the workspace, holding its writer lock (`changes.serializeWriters`), so no agent writes while one runs; what a command writes there is a change set of ritam's own, checked like any other and never verified, or each run would start the next. Each command runs at the points its `when` names:

- `after-change`: on each change set an agent (or the human, between turns) made, once it passed its checks, if the command has no `paths` or one of them matches a file it touches. A newer change set from the same author cancels that author's run of the same command on the older one, and is verified instead.
- `before-decision`: on the workspace as it stands, whatever the `paths`, when the authority sends `FINAL_DECISION` and no other agent is working. The decision is held back (`DecisionDeferred`, `ReviewGateBlocked`) while the commands that have not run on the workspace run; the authority is told when they end, and sends the decision again. Run again on the same workspace, nothing runs twice.
- `before-land` needs lanes and is not built; a command with no `when` runs only when asked, and `:verify` is not built yet.

Every run is stored (`VR-001`, `VR-002`, ...) with the exact change it verified: the change set's hash, or for the workspace a key the task's change sets make up, so a new change or a revert makes the commands run again. Each start and end is announced: `VerificationStarted`, then `VerificationPassed`, `VerificationFailed` (failed, an error such as a command held for approval or no sandbox, or a timeout) or `VerificationCancelled`. A run cut short by a newer change, a pause, a stop or the task's end is cancelled and counts for nothing; one left running when ritam stopped is stored as cancelled at the next start, and the next run of the task verifies again what was cut short.

**What agents are told.** A run on a change set that did not pass is told to its author, in a note from the orchestrator: "unit failed on CS-007 (VR-012): 2 failures", the condensed output, and the path of the full log under `.ritam/artifacts/<task>/`; a change no agent made is told to the authority. A run that never started (a command held for approval, no sandbox) is the author's to fix no more than the human's settings, and is only announced. What a command printed is cleared of the task's planted secrets before it is stored, announced or told.

**The gate.** The verification gate of a change set passes only when, for every required command whose `when` and `paths` apply to it, the latest run on its current hash passed; a run on an older hash counts for nothing; failed, error and timeout fail it; anything else leaves it pending. A command with `required: false` runs and is reported, and binds nothing. Before a decision the same rule is read on the workspace: when a required `before-decision` command did not pass, the decision, sent again, is held for you (`AWAITING_DECISION`, with a `DecisionCaveat` that names the run) and the task's run ends. Approve it anyway (`a`, or `:approve`), or reject it (`x`, `:reject`) to have the failure put right; to stop a command holding decisions, set `required: false` or take `before-decision` out of its `when` (or turn `verify.enabled` off) and start ritam again. With `sandbox: required` (the default) and no backend verified on this machine, every run ends as an error, "no sandbox available for verification", and so holds each decision for you until the sandbox check has run or the command is changed. A decision taken on a run that passed only on a retry carries a caveat, "unit was flaky (VR-012)", in its events and its evidence.

### Headless run

`go run ./cmd/ritam -headless` with mock agents prints this sequence: task created; `CREATED -> PLANNING`; one `TASK_ASSIGNMENT` to the authority only; `demo-lead -> demo-helper DELEGATE`; `-> INVESTIGATING`; `ANSWER`; `-> DELIBERATING`; `IMPLEMENT`; `-> IMPLEMENTING`; `IMPLEMENTATION_RESULT`; `-> REVIEWING`; `REQUEST_CHANGE`; `-> IMPLEMENTING`; `IMPLEMENTATION_RESULT`; `-> REVIEWING`; `demo-lead -> * FINAL_DECISION`; `-> AWAITING_DECISION`; `D-001` created and accepted; `-> COMPLETED`.

### Running tests

```powershell
go test ./...
```

The tests use mock agents, a scripted fake agent that fails the way the real CLIs do (timeouts, crashes, rate limits, malformed and empty replies, budget stops), stored samples of real-looking CLI output, and both storage backends held to the same conformance tests. None calls a real CLI or the network.

On some Windows machines an Application Control policy intermittently blocks a freshly built test binary; if a package fails to run for that reason, run `go test ./...` again.

**The replay benchmark** (`internal/bench`) runs recorded tasks again through a real orchestrator, with agents that answer each turn with the reply recorded for it and measure the prompt they would have been sent. It is free, offline and deterministic: turns run one at a time, in the order they are handed over. `go test ./internal/bench -run TestReplay -v` prints, for each fixture in `internal/bench/testdata/fixtures` (made-up tasks: one question, implement-review-decide, a three-agent deliberation with broadcasts, a 61-turn session), the turns, the deliveries per turn and the prompt bytes by section. `TestPromptBudget` fails when a fixture's resumed turn grows more than 5% over its budget in `testdata/budgets.json`; after a deliberate change to the prompts, rewrite the budgets with `-update` and commit them with the change. To replay a task of your own, give it a database: `go test ./internal/bench -run TestReplayDB -v -db <path>.db -task TASK-001`. The file is copied first and only the copy is opened.

Line endings are LF in every checkout (`.gitattributes`); run `gofmt -l .` before committing, and it should print nothing.

CI (`.github/workflows/ci.yml`) builds, vets and runs the tests on Windows and Linux for every push to `main` or `dev` and every pull request. On Linux it also runs the tests under the race detector, `gofmt -l`, `go mod tidy -diff` and `govulncheck`. Live tests (`TestLive…`) need `RITAM_LIVE=1`, which CI never sets. The race detector needs cgo, so on Windows it runs only with a C compiler on `PATH` (for example MSYS2's `mingw-w64-ucrt-x86_64-gcc`): `go test -race ./...`.

### Before a release: the key gate by hand

The paste defence and the key gate (typing runs, arming, held keys, the prompt that waits for a quiet keyboard) are tested with fake clocks only. Nothing measures how a real console spaces the keys of a paste or how fast people type, and the times they use (15 ms, 300 ms, 0.8 s, 0.6 s, 1 s) are reasoned, not measured. Before each release, check them on Windows Terminal and on the classic console host (run `conhost.exe`, then ritam inside it), with a task of a few hundred messages:

1. Type a sentence in normal mode, with no prompt open: nothing happens, and the status line says that it looked like typing.
2. Hold `j`: it keeps scrolling.
3. Answer a waiting tool call at a normal pace: `y` allows it. This needs real agents (`-real`); `:review manual` makes every command wait for you.
4. Paste three lines into the instruction prompt (`i`): they stay in the prompt, each line break as a space.

Record the results in the pull request or the release notes.

## Directory structure

```
cmd/ritam/                entry point: flags, data commands, headless runner
internal/domain/          core types: Task, Message, Decision, Agent, Event, Turn, deliveries
internal/ports/           interfaces between the domain, storage, agents, proxy and the TUI
internal/orchestrator/    EventBus, AuthorityManager, TaskManager, MessageBus, inboxes,
                          failure policy, turn budgets, Orchestrator
internal/agents/core/     shared agent plumbing: registry, manager, one-shot runner, sessions,
                          reply parser, prompts, access policy, file guard
internal/agents/claude/   Claude Code adapter (@@ORCH)
internal/agents/codex/    Codex adapter (##CODEX)
internal/agents/mock/     in-process scripted agents (the default, tests, -headless)
internal/agents/fake/     scripted fake agent that fails like the real CLIs (tests)
internal/bench/           turn statistics (ritam stats) and the replay benchmark
internal/knowledge/       shared-knowledge store
internal/decisions/       decision lifecycle (propose, accept, reject, supersede)
internal/storage/         SQLite (sqlite*.go) and in-memory (memory*.go) repositories
internal/changes/         change capture: file contents kept once by hash (blob store),
                          snapshots of the workspace and what changed between two,
                          the per-turn change monitor, a Myers line diff and unified
                          patches, reverts through a journal, and the lane manager
                          (each agent's private copy of the workspace per task)
internal/review/          the review of every tool call: the hook server, the facts of a call
                          (review/facts), the rules that judge it (review/rules), and the
                          tickets that bind a reviewed command to its sandbox
internal/review/changecheck/  automated checks on a change set: the lines it added and
                          removed, and the catalogue of checks run on them, ritam's
                          review rules among them, run on every change set
internal/backup/          database snapshots, restore and archives
internal/layout/          app home, project folders, project registry, former-name migration
internal/fsutil/          file locking and durable writes
internal/proc/            the one launcher for every program ritam starts: arguments passed
                          unchanged, and the whole process tree ended at its time limit or exit
internal/brand/           the app's name and the names derived from it
internal/proxy/           seam for the future local LLM proxy (not implemented)
internal/app/             application service (ports.Service), team, wiring (wire.go)
internal/sandbox/         sandbox profiles, backends and the manager that chooses and runs them
internal/verify/          the verification runner: one command in the sandbox, its log, its
                          results (go test -json, TAP, JUnit), retries and its summary
internal/textutil/        condensing long output: head, failure lines, tail, repeats collapsed
internal/tui/             Bubble Tea terminal UI
internal/config/          settings loading, strict decoding, validation, project restrictions
internal/logging/         structured logging with credential redaction
docs/                     detailed documentation
test/, cpp_ledger/        sample C++ workspaces for trying agents on
ritam.example.yaml        example settings
```

## Constraints

- **Git is optional.** ritam neither needs nor runs git; this repository is kept in git, a project ritam works on need not be.
- **Local-first.** No cloud services are used or assumed, other than the ones the agent CLIs themselves call. Settings are local YAML files; there is no remote config source.
- **No database server.** SQLite, embedded and file-based (pure Go, no cgo).
- **No credentials in configuration.** Claude Code and Codex authenticate through their own CLI logins; neither the settings nor the proxy carry API keys.
- **Windows is the primary target.** Executables are resolved on `PATH`. A `.cmd` shim that npm wrote is resolved to the program it starts, which gets ritam's arguments unchanged; any other `.cmd` or `.bat` runs through cmd.exe with a command line ritam builds, and an argument holding `"`, `%`, `!` or a line break is refused for it. Prompts go on stdin. Every program ritam starts (an agent's turn, a model check, the canary, a review hook) runs in a job object, so whatever it started is ended with it.
