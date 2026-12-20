// Package codex contains the Codex CLI adapter.
//
// It drives the real `codex` CLI in headless mode: one process per agent
// turn, `codex exec --json --sandbox <mode> --skip-git-repo-check --color never
// --output-last-message <file> -` with the prompt on stdin. The agent's final
// message is read from that file rather than scraped from stdout; stdout's
// JSONL events are streamed to the UI as activity and carry the thread id and
// the token usage.
//
// Each (task, agent) keeps one Codex thread: the first turn starts it, later
// turns continue it with `codex exec resume <thread>`, which has no --sandbox
// flag, so the sandbox is forced there with `-c sandbox_mode=...`.
//
// Invoking the CLI is this package's own: the two CLIs have different flags,
// sandbox models and output shapes. Only the reply parser and the prompt
// layout are shared with the Claude Code adapter (internal/agents/core), with
// the header marker (##CODEX) as a parameter.
//
// A write-enabled agent (allowWrites) runs in the workspace-write sandbox
// with temp folders and the network turned off. With hooks on, its tool
// calls first go through ritam's hook, which records them (hooks.go; not yet
// run live). Nothing reviews an edit's content before it lands. Codex
// reports tokens but no cost.
//
// Not implemented: structured replies via `--output-schema` (the reply is
// free text with a header line), and interrupting a turn short of killing it.
//
// Auth is the CLI's own (`codex login`). This package never reads an API key
// and never accepts one from configuration.
package codex

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// defaultExecutable is looked up on PATH; never a hard-coded install path. On
// Windows this typically resolves to a `codex.cmd` shim.
const defaultExecutable = "codex"

// CodexAdapter normalises the Codex CLI into the internal protocol.
type CodexAdapter struct {
	id     domain.AgentID
	cfg    config.AgentConfig
	log    *logging.Logger
	runner *core.OneShotRunner

	out chan ports.Outbound
	// activity carries live output for the UI. Presentation only: it never
	// influences routing or task state.
	activity *core.ActivityEmitter

	mu      sync.Mutex
	state   domain.AgentState
	stopped bool
	task    *domain.Task
	// queue serialises invocations: one CLI process per agent at a time.
	queue *core.InvocationQueue
	// cancelAll kills every in-flight CLI invocation. Stop must actually stop
	// work: a call whose answer nobody will read still bills for its tokens.
	cancelAll context.CancelFunc
	// lifetime parents every invocation so cancelAll reaches all of them.
	lifetime context.Context
	// sessions maps (task, agent) to the Codex thread holding this agent's
	// conversation, so each turn resumes it instead of starting from nothing.
	sessions *core.SessionRegistry
	// access is the workspace's access policy; nil means the agent's own
	// command list (see core.Access.GrantFor).
	access *core.Access
	// hooks is ritam's review of tool calls (see hooks.go); nil for none.
	hooks ports.HookMonitor
	// changes records what each turn changes in the workspace; nil records
	// nothing.
	changes ports.ChangeMonitor
	// lanes gives the agent its lane on a task when lanes are on; nil runs
	// every turn in the workspace.
	lanes ports.LaneProvider
}

// New builds an adapter for id using cfg. When cfg.Executable is empty, the
// "codex" executable is resolved on PATH at Start time.
func New(id domain.AgentID, cfg config.AgentConfig, log *logging.Logger) *CodexAdapter {
	if log == nil {
		log = logging.NewDiscard()
	}
	exe := cfg.Executable
	if exe == "" {
		exe = defaultExecutable
	}
	// A turn that may build and test gets longer than one that only reads
	// (config.AgentConfig.TurnTimeout).
	timeout := cfg.TurnTimeout()
	a := &CodexAdapter{
		id:  id,
		cfg: cfg,
		log: log,
		runner: &core.OneShotRunner{
			AgentID:    id,
			Executable: exe,
			WorkingDir: cfg.WorkingDir,
			Timeout:    timeout,
		},
		out:      make(chan ports.Outbound, 64),
		activity: core.NewActivityEmitter(id, 512),
		state:    domain.AgentStateStopped,
		// An adapter that has never been started must refuse to send. The
		// zero value of a bool is false, so this has to be set explicitly.
		stopped: true,
	}
	// Until UseSessions supplies the shared, persistent registry, threads are
	// tracked in memory: they resume within a run, but not across restarts.
	a.sessions, _ = core.OpenSessionRegistry("")
	// WORKING while anything is running or queued; IDLE only once it drains.
	a.queue = core.NewInvocationQueue(func(busy bool) {
		if busy {
			a.setState(domain.AgentStateWorking)
		} else {
			a.setState(domain.AgentStateIdle)
		}
	})
	return a
}

// UseGuard has ritam's own files checked after every CLI invocation, and
// put back if the agent changed them (see core.FileGuard).
func (a *CodexAdapter) UseGuard(g *core.FileGuard) { a.runner.Guard = g }

// UseChanges has what every turn changes in the workspace recorded as a
// change set (see ports.ChangeMonitor).
func (a *CodexAdapter) UseChanges(c ports.ChangeMonitor) { a.changes = c }

// UseLanes has the agent work in its lane on each task it may write on
// (see ports.LaneProvider).
func (a *CodexAdapter) UseLanes(l ports.LaneProvider) { a.lanes = l }

// UseSessions points the adapter at the shared, persistent session registry.
func (a *CodexAdapter) UseSessions(r *core.SessionRegistry) {
	if r != nil {
		a.sessions = r
	}
}

// RunsInSandbox reports whether the CLI runs the agent's commands in a
// sandbox. Codex does: a write-enabled agent runs in workspace-write, which
// keeps writes inside the workspace, with the network and temp folders off
// (see writeConfinement).
func (a *CodexAdapter) RunsInSandbox() bool { return true }

// UseAccess points the adapter at the workspace's access policy, read on
// every turn. Codex's sandbox is the same at every level; what the level
// changes is what the brief allows the agent to run.
func (a *CodexAdapter) UseAccess(acc *core.Access) { a.access = acc }

// CanaryArgs is how the sandbox check runs this CLI: exactly as a builder
// runs, with its reply written to replyFile.
func (a *CodexAdapter) CanaryArgs(replyFile string) []string { return a.buildArgs(replyFile) }

// writes reports whether a turn on task t may change the workspace
// (core.TurnWrites): never for a reviewer or an observer.
func (a *CodexAdapter) writes(t *domain.Task) bool { return core.TurnWrites(t, a.id, a.cfg) }

// ID returns the agent's identity.
func (a *CodexAdapter) ID() domain.AgentID { return a.id }

// Kind reports this adapter's backing kind.
func (a *CodexAdapter) Kind() domain.AgentKind { return domain.AgentKindCodex }

// Start verifies the CLI is installed. Nothing is spawned until a message
// arrives; each message gets its own process.
func (a *CodexAdapter) Start(_ context.Context) error {
	path, err := a.runner.Resolve()
	if err != nil {
		a.setState(domain.AgentStateUnavailable)
		return fmt.Errorf("codex adapter: %w", err)
	}
	a.mu.Lock()
	a.stopped = false
	a.lifetime, a.cancelAll = context.WithCancel(context.Background())
	a.mu.Unlock()
	a.queue.Reopen()
	a.activity.Reopen()
	a.setState(domain.AgentStateIdle)
	a.log.ForAgent(a.id).Info("codex adapter ready", "executable", path,
		"allowWrites", a.cfg.AllowWrites)
	return nil
}

// Stop marks the adapter stopped and kills any in-flight CLI invocation.
//
// Killing rather than waiting is deliberate: once the task is over the answer
// will never be read, but it keeps billing tokens until it finishes, and
// waiting for it stalls shutdown for as long as responseTimeout allows.
func (a *CodexAdapter) Stop(_ context.Context) error {
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return nil
	}
	a.stopped = true
	cancel := a.cancelAll
	a.mu.Unlock()

	// Drop queued invocations first so none starts once the running one dies.
	a.queue.Close()
	if cancel != nil {
		cancel()
	}
	a.queue.Wait()
	a.activity.Close()
	a.setState(domain.AgentStateStopped)
	return nil
}

// SendTask hands the agent its opening assignment and remembers the task.
func (a *CodexAdapter) SendTask(ctx context.Context, t *domain.Task, m domain.Message) error {
	a.mu.Lock()
	a.task = t.Clone()
	a.mu.Unlock()
	return a.dispatch(ctx, m)
}

// SendMessage delivers a routed protocol message to the agent, refreshing the
// cached task. A supporting agent is never given an opening assignment, so its
// first delivery is typically a DELEGATE — this is where it learns the task.
func (a *CodexAdapter) SendMessage(ctx context.Context, t *domain.Task, m domain.Message) error {
	if t != nil {
		a.mu.Lock()
		a.task = t.Clone()
		a.mu.Unlock()
	}
	return a.dispatch(ctx, m)
}

// dispatch queues the invocation and returns immediately, so the
// orchestrator's run loop keeps its idle timer and cancellation responsive
// during a long call. A message that arrives while the agent is busy waits its
// turn instead of running a second CLI process beside the first.
func (a *CodexAdapter) dispatch(ctx context.Context, m domain.Message) error {
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return fmt.Errorf("codex adapter: agent %s is not running", a.id)
	}
	task := a.task
	lifetime := a.lifetime
	a.mu.Unlock()

	if !a.queue.Enqueue(func() {
		// Parented on the adapter's lifetime so Stop kills it, and bound to
		// the caller's context so a cancelled task does too.
		invokeCtx, cancelInvoke := context.WithCancel(lifetime)
		defer cancelInvoke()
		defer context.AfterFunc(ctx, cancelInvoke)()
		if invokeCtx.Err() != nil {
			return // cancelled while queued: never start the process
		}
		a.invoke(invokeCtx, task, m)
	}) {
		return fmt.Errorf("codex adapter: agent %s is not running", a.id)
	}
	return nil
}

// invoke runs one CLI call and publishes whatever it produced.
func (a *CodexAdapter) invoke(ctx context.Context, t *domain.Task, m domain.Message) {
	if t != nil {
		a.activity.SetTask(t.ID)
	}
	a.activity.Emit(ports.ActivityStatus, core.WorkingOn(m))

	// Where the turn runs comes first: in the agent's lane on the task when
	// lanes are on, and a turn that cannot have its lane does not run.
	place, f := core.PlaceTurn(ctx, a.lanes, t, a.id, a.cfg)
	if f != nil {
		a.fail(f)
		return
	}

	// What the turn changes in the workspace is recorded: the change turn
	// opens before the CLI runs, and a turn that cannot be recorded does not
	// run. It spans the thread-missing rerun below too, so one delivery is
	// one change set.
	scope := core.ChangeScope(t, a.id, domain.AgentKindCodex, m, a.writes(t))
	scope.Lane = place.Lane
	ct, f := core.BeginChanges(ctx, a.changes, scope)
	if f != nil {
		if f.Kind == domain.FailureCancelled {
			a.activity.Emit(ports.ActivityStatus, "cancelled")
			return
		}
		a.fail(f)
		return
	}

	key := core.SessionKeyFor(t, a.id)
	sess, resuming := a.sessions.Get(key)
	resuming = resuming && sess.Kind == domain.AgentKindCodex && sess.ID != ""
	// `exec resume` runs where the thread was made, so a thread recorded
	// outside the workspace, or in another folder than this turn's (the
	// workspace before the agent's lane), is not resumed: a new one starts
	// here instead.
	root := core.WorkspaceRoot(a.cfg)
	outside := resuming && !sess.FitsPlace(root, place)
	switch {
	case outside && sess.ResumableIn(root):
		a.log.ForAgent(a.id).Info("codex thread was made in another folder than this turn's; starting a new one",
			"thread", sess.ID, "workingDir", sess.WorkingDir, "turnDir", place.Dir)
		a.activity.Emit(ports.ActivityStatus, "previous session is in another folder; re-briefing in a new one")
	case outside:
		a.log.ForAgent(a.id).Warn("codex thread was made outside the workspace; starting a new one",
			"thread", sess.ID, "workingDir", sess.WorkingDir)
		a.activity.Emit(ports.ActivityStatus, "previous session is outside the workspace; re-briefing in a new one")
	}
	if outside {
		resuming = false
	}

	res, reply, readErr, runErr, thread, rep, prompt := a.runTurn(ctx, t, m, sess, resuming, place)
	failure := turnFailure(res, runErr, rep)

	if resuming && failure != nil && failure.Kind == domain.FailureSessionMissing {
		// Codex no longer has this thread. Start a new one and re-brief the
		// agent from the orchestrator's own record of the task.
		a.log.ForAgent(a.id).Warn("codex thread not found; starting a new one", "thread", sess.ID)
		a.activity.Emit(ports.ActivityStatus, "previous session lost; re-briefing in a new one")
		resuming = false
		res, reply, readErr, runErr, thread, rep, prompt = a.runTurn(ctx, t, m, sess, false, place)
		failure = turnFailure(res, runErr, rep)
		if thread != "" {
			sess.Replace(thread, core.SessionRebuilt)
		}
	} else if outside && thread != "" {
		sess.Replace(thread, core.SessionRebuilt)
		sess.WorkingDir = place.Dir
	} else if !resuming && !outside && thread != "" {
		sess = core.NewSession(key, domain.AgentKindCodex, thread, place.Dir, a.cfg.Model)
	}

	// The runner has waited for the CLI's processes and the file guard has
	// put back what it guards, so what is left is the turn's change.
	changeSet := core.EndChanges(ctx, ct, a.log, a.id)

	// Spending is reported whatever the turn's outcome: a failed turn still
	// cost what it cost. It is reported last, after the turn's messages: a
	// turn that crosses the budget pauses the task, and the reply already
	// paid for has to reach it first. The session saved below keeps the
	// thread totals the next turn's share is measured from. The report also
	// names the turn's change set, so one is sent for a change set even when
	// no spending was read.
	var usage *ports.Usage
	if res != nil {
		if tot := parseUsage(res.Stdout); tot != nil {
			usage = turnUsage(&sess, *tot)
			usage.Prompt = &prompt
		}
	}
	if usage == nil && changeSet != "" {
		usage = &ports.Usage{}
	}
	if usage != nil {
		usage.ChangeSet = changeSet
		defer a.emit(ports.Outbound{AgentID: a.id, Usage: usage})
	}

	// Record the thread whenever Codex created one, even if the turn then
	// failed: the conversation exists on disk and the next turn should
	// continue it rather than start yet another.
	if sess.ID != "" {
		if failure == nil {
			sess.Turns++
		}
		sess.LastUsed = time.Now()
		sess.Model = a.cfg.Model
		if err := a.sessions.Save(sess); err != nil {
			a.log.ForAgent(a.id).Error("saving agent session", "error", err)
		}
	}

	if failure != nil && failure.Kind == domain.FailureCancelled {
		// The task ended or the adapter stopped; nobody is waiting for this
		// answer, so it is neither a failure nor an outbound error.
		a.activity.Emit(ports.ActivityStatus, "cancelled")
		return
	}
	if failure != nil {
		a.fail(failure)
		return
	}
	if runErr != nil {
		// Killed at the deadline after the turn completed: the turn was
		// over, but the CLI did not exit.
		a.log.ForAgent(a.id).Warn("the CLI did not exit after its turn completed; its reply is kept",
			"error", logging.Redact(runErr.Error()))
	}
	if readErr != nil {
		// The reply file is created before the run, so this is the file
		// system failing, not the agent saying nothing.
		a.fail(domain.NewFailure(domain.FailureCrash,
			fmt.Sprintf("codex adapter: could not read agent %s's reply file: %v", a.id, readErr), readErr))
		return
	}
	if core.NothingToSay(reply) {
		// The CLI finished cleanly and the agent chose to say nothing (an
		// empty reply, or NO_REPLY) -- right when it was told no reply is
		// needed. That is not a failure.
		a.activity.Emit(ports.ActivityStatus, "nothing to reply")
		return
	}

	a.log.ForAgent(a.id).Debug("codex reply",
		"duration", res.Duration.String(), "text", logging.Redact(truncate(reply, 400)))

	msgs, f := readReply(a.id, reply)
	if f != nil {
		a.fail(f)
		return
	}
	for _, msg := range msgs {
		a.emit(ports.Outbound{AgentID: a.id, Message: msg})
	}
}

// readReply turns a reply's text into its messages, or the Malformed failure
// of a reply none of whose blocks can be delivered.
func readReply(agent domain.AgentID, reply string) ([]domain.Message, *domain.AgentFailure) {
	msgs, err := parseOutput(reply)
	if err != nil {
		return nil, domain.FailureOf(err)
	}
	if len(msgs) == 0 {
		return nil, core.NoHeaderFailure("codex adapter", agent, headerMarker, reply)
	}
	return msgs, nil
}

// runTurn sends one message: a new thread with the full brief, or a resumed
// one with the short standing brief. It returns the thread id Codex announced
// (only a new thread announces one).
//
// The prompt goes in on stdin, not as an argument: Codex reads it from stdin
// when the prompt argument is `-`. As an argument it would meet Windows'
// limit on a command line's length, and for a batch file that is not an npm
// shim, proc refuses an argument holding a line break, a quote or a %, which
// cmd.exe would act on.
func (a *CodexAdapter) runTurn(ctx context.Context, t *domain.Task, m domain.Message, sess core.Session, resuming bool, place core.TurnPlace) (res *core.OneShotResult, reply string, readErr, runErr error, thread string, rep turnReport, prompt ports.PromptStats) {
	lastMessage, cleanup, err := newLastMessageFile(a.cfg.ScratchDir, a.id)
	if err != nil {
		return nil, "", nil, fmt.Errorf("codex adapter: %w", err), "", rep, prompt
	}
	defer cleanup()

	runner := *a.runner
	// The turn's start for the review is taken before the grant is read, so
	// a narrowing of the access between the two still reaches this turn. The
	// grant is read once: the brief and the build folder must agree.
	began := time.Now()
	var g core.Grant
	writes := a.writes(t)
	// The write rules go inside the brief, before the reply format, which
	// must be the last thing the model reads.
	rules := ""
	if writes {
		g = a.access.GrantFor(t, a.id, a.cfg.AllowedCommands)
		rules = core.WriteRules(place.Dir, g) + core.LaneRules(place)
	}
	// A turn that resumes nothing while a thread of Codex's is on record
	// replaces it: the thread was lost, or made outside the workspace.
	text, prompt := renderFor(t, m, rules, domain.AgentRole(a.cfg.Role), resuming,
		sess.Kind == domain.AgentKindCodex && sess.ID != "")
	args := a.argsIn(lastMessage, writes, place)
	if place.Lane != "" {
		// A new thread runs in the lane: --cd names it, and the CLI starts
		// there too.
		runner.WorkingDir = place.Dir
	}
	place.Apply(&runner)
	if resuming {
		args = a.resumeArgsFor(sess.ID, lastMessage, writes)
		// `exec resume` has no --cd, so the turn runs where the thread lives.
		if sess.WorkingDir != "" {
			runner.WorkingDir = sess.WorkingDir
		}
	}

	// The turn's credentials for ritam's hook go into the CLI's environment
	// for its hook to inherit. The runner is a copy; its Env map is not, so
	// it is replaced rather than written to.
	var hook ports.HookTurn
	if a.hooks != nil {
		var task domain.TaskID
		if t != nil {
			task = t.ID
		}
		// Writes tells the review the turn's CLI may change files, so a
		// role narrowed while it runs still stops its edits (app.roleCheck).
		hook = a.hooks.BeginTurn(ports.TurnScope{Task: task, Agent: a.id, Kind: domain.AgentKindCodex,
			BuildDir: g.BuildDir, Began: began, Writes: writes, Lane: place.Lane})
		env := maps.Clone(runner.Env)
		if env == nil {
			env = map[string]string{}
		}
		maps.Copy(env, hook.Env())
		runner.Env = env
	}

	var tools toolItems
	res, runErr = runner.RunStreaming(ctx, args, text, func(line string) {
		if id, ok := threadStarted(line); ok {
			thread = id
		}
		rep.observe(line)
		tools.observe(line)
		consumeStreamLine(line, a.activity)
	})
	a.activity.Flush()
	if res != nil && res.DroppedLines > 0 {
		a.log.ForAgent(a.id).Warn("stream lines over 8 MB were dropped", "lines", res.DroppedLines)
	}
	if hook != nil {
		// Only a turn Codex finished is checked against the hook. A CLI
		// killed at the deadline after the turn completed had finished it.
		var reported ports.ToolCalls
		if (runErr == nil || errors.Is(runErr, core.ErrTimeout)) && rep.completed && !rep.failed {
			reported = ports.ToolCalls{Count: tools.count()}
		}
		hook.End(reported)
	}

	out, readErr := os.ReadFile(lastMessage)
	return res, strings.TrimSpace(string(out)), readErr, runErr, thread, rep, prompt
}

// allowedFlags are the only flags configured args may pass to Codex. The
// orchestrator alone decides the sandbox, the approval policy, the working
// root, extra writable folders, the profile and the reply file, so every
// other flag is refused whatever its order: a later flag wins, so placing
// the sandbox flag first is not by itself a defence.
//
// It was a list of refused flags once, and a Codex agent auditing this
// function found a gap in it (--dangerously-bypass-approvals-and-sandbox
// appended after --sandbox read-only); a later review found more (--yolo,
// --add-dir, --profile, and -sdanger-full-access, a short flag with its
// value attached). An allowlist does not depend on knowing them all.
var allowedFlags = []string{"-c", "--config", "--enable", "--disable", "--color", "-m", "--model", "-i", "--image"}

// allowedConfigKeys are the settings a configured -c override may change:
// the model and how it reasons. Others can reach the sandbox, the approval
// policy, the model provider (and so where the API key is sent), the
// programs Codex runs on events, the shell environment or the instructions.
var allowedConfigKeys = []string{"model", "model_reasoning_effort", "model_reasoning_summary", "model_verbosity",
	"hide_agent_reasoning", "show_raw_agent_reasoning", "model_context_window", "model_max_output_tokens",
	"model_auto_compact_token_limit", "project_doc_max_bytes"}

// safeExtraArgs keeps the configured arguments ritam allows (allowedFlags,
// and -c overrides of allowedConfigKeys). Everything the adapter relies on
// for containment is orchestrator-controlled, not config-controlled.
//
// Bare positional arguments are dropped too, whatever they are. Codex reads
// the first positional as the prompt, so a stray token — including the
// now-orphaned value of a flag that was just rejected — would silently replace
// the agent's brief with something from a config file.
func (a *CodexAdapter) safeExtraArgs() []string {
	args := a.cfg.Args
	out := make([]string, 0, len(args))

	// takesValue reports whether the flag at i has a separate value after it.
	takesValue := func(i int, hasInline bool) bool {
		return !hasInline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-")
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			a.log.ForAgent(a.id).Warn(
				"ignoring configured positional argument: Codex would read it as the prompt",
				"argument", arg)
			continue
		}

		// Match `--flag` and `--flag=value` alike. Flags are compared
		// case-sensitively: Codex's `-c` (config override) and `-C` (change
		// directory) differ only in case, and a case-insensitive match once
		// silently dropped every configured `-c key=value`.
		name, inline, hasInline := strings.Cut(arg, "=")
		if !slices.Contains(allowedFlags, name) {
			a.log.ForAgent(a.id).Warn(
				"ignoring configured argument: only the model, its reasoning and features may be configured",
				"argument", name)
			if takesValue(i, hasInline) {
				i++ // drop its value too
			}
			continue
		}

		// A config override can reach the same settings as the refused
		// flags, so the setting it names is checked as well.
		if name == "-c" || name == "--config" {
			val := inline
			if !hasInline {
				if i+1 >= len(args) {
					continue
				}
				i++
				val = args[i]
			}
			if unsafeConfigOverride(val) {
				a.log.ForAgent(a.id).Warn(
					"ignoring configured override: only the model and its reasoning may be configured",
					"override", val)
				continue
			}
			out = append(out, "-c", val)
			continue
		}

		out = append(out, arg)
		if takesValue(i, hasInline) {
			i++
			out = append(out, args[i])
		}
	}
	return out
}

// unsafeConfigOverride reports whether a `-c key=value` override names a
// setting outside allowedConfigKeys.
func unsafeConfigOverride(kv string) bool {
	key, _, _ := strings.Cut(kv, "=")
	return !slices.Contains(allowedConfigKeys, strings.TrimSpace(key))
}

// buildArgs assembles the CLI invocation. The prompt is not included: it is
// written to the process's stdin via the `-` positional argument.
func (a *CodexAdapter) buildArgs(lastMessageFile string) []string {
	return a.argsFor(lastMessageFile, a.writes(nil))
}

// argsFor is buildArgs for a turn that may write or not (writes).
func (a *CodexAdapter) argsFor(lastMessageFile string, writes bool) []string {
	return a.argsIn(lastMessageFile, writes, core.TurnPlace{Dir: a.cfg.WorkingDir})
}

// argsIn is argsFor for a turn placed at place: in a lane, Codex runs
// there (--cd), so its workspace-write sandbox writes only the lane.
func (a *CodexAdapter) argsIn(lastMessageFile string, writes bool, place core.TurnPlace) []string {
	sandbox := "read-only"
	if writes {
		sandbox = "workspace-write"
	}

	// Caller-supplied args go first so that the orchestrator's own flags are
	// appended last and win any conflict, on top of being filtered above.
	args := []string{"exec"}
	args = append(args, a.safeExtraArgs()...)
	if a.cfg.Model != "" {
		args = append(args, "--model", a.cfg.Model)
	}
	args = append(args,
		// JSONL events on stdout, so the UI can show work in flight. The
		// authoritative reply is still read from --output-last-message.
		"--json",
		"--sandbox", sandbox,
		// The orchestrator does not require the target to be a git repository,
		// and refuses to depend on one, so this check must be skipped.
		"--skip-git-repo-check",
		"--color", "never",
		"--output-last-message", lastMessageFile,
	)
	args = append(args, writeConfinement(writes)...)
	args = append(args, isolation...)
	args = append(args, a.hookArgsIn(place.Dir)...)
	dir := a.cfg.WorkingDir
	if place.Lane != "" {
		dir = place.Dir
	}
	if dir != "" {
		args = append(args, "--cd", dir)
	}
	// `-` tells Codex to read the prompt from stdin.
	return append(args, "-")
}

// writeConfinement keeps a write-enabled Codex inside the workspace. Its
// workspace-write sandbox also lets commands write to temp folders and,
// depending on the user's config, reach the network; both are turned off,
// so the workspace is the only place anything is written.
func writeConfinement(allowWrites bool) []string {
	if !allowWrites {
		return nil
	}
	return []string{
		"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true",
		"-c", "sandbox_workspace_write.exclude_slash_tmp=true",
		"-c", "sandbox_workspace_write.network_access=false",
	}
}

// isolation keeps the user's own Codex setup out of the agent's turn: the MCP
// servers in ~/.codex/config.toml would give it tools ritam never granted.
// The override comes after any configured one, so it wins.
var isolation = []string{"-c", "mcp_servers={}"}

// buildResumeArgs assembles `codex exec resume` for an existing thread.
//
// `exec resume` accepts a different flag set from `exec`: there is no
// --sandbox, --cd or --color. The sandbox is therefore forced through a config
// override instead, on every resume, and placed after any configured
// overrides so it wins. This was checked live: with the override, a resumed
// turn asked to write a file could not.
func (a *CodexAdapter) buildResumeArgs(thread, lastMessageFile string) []string {
	return a.resumeArgsFor(thread, lastMessageFile, a.writes(nil))
}

// resumeArgsFor is buildResumeArgs for a turn that may write or not
// (writes).
func (a *CodexAdapter) resumeArgsFor(thread, lastMessageFile string, writes bool) []string {
	sandbox := "read-only"
	if writes {
		sandbox = "workspace-write"
	}
	args := []string{"exec", "resume"}
	args = append(args, a.resumeSafeExtraArgs()...)
	if a.cfg.Model != "" {
		args = append(args, "--model", a.cfg.Model)
	}
	args = append(args,
		"--json",
		"--skip-git-repo-check",
		"-c", fmt.Sprintf("sandbox_mode=%q", sandbox),
	)
	args = append(args, writeConfinement(writes)...)
	args = append(args, isolation...)
	args = append(args, a.hookArgs()...)
	return append(args,
		"--output-last-message", lastMessageFile,
		thread,
		// `-` tells Codex to read the prompt from stdin.
		"-",
	)
}

// resumeSafeExtraArgs is the subset of the configured args that `exec resume`
// accepts: config overrides and feature toggles. Anything else (a --cd, say)
// would make the resume fail outright.
func (a *CodexAdapter) resumeSafeExtraArgs() []string {
	extra := a.safeExtraArgs()
	var out []string
	for i := 0; i < len(extra); i++ {
		arg := extra[i]
		switch arg {
		case "-c", "--config", "--enable", "--disable":
			if i+1 >= len(extra) {
				continue
			}
			// safeExtraArgs has already refused sandbox and approval
			// overrides; the orchestrator's own -c is appended after these.
			out = append(out, arg, extra[i+1])
			i++
		}
	}
	return out
}

// newLastMessageFile creates the file Codex writes its final message into.
// newLastMessageFile creates the file Codex writes its final reply to, in dir
// (the workspace's scratch folder) so that nothing is written outside the
// workspace; "" falls back to the system temp folder, which only tests use.
func newLastMessageFile(dir string, id domain.AgentID) (string, func(), error) {
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", func() {}, fmt.Errorf("creating output folder: %w", err)
		}
	}
	f, err := os.CreateTemp(dir, fmt.Sprintf("ritam-%s-*.txt", id))
	if err != nil {
		return "", func() {}, fmt.Errorf("creating output file: %w", err)
	}
	name := f.Name()
	_ = f.Close()
	return name, func() { _ = os.Remove(filepath.Clean(name)) }, nil
}

// Interrupt is a no-op for one-shot invocations: cancelling the context passed
// to Send kills the child process.
func (a *CodexAdapter) Interrupt(_ context.Context) error { return nil }

// Status returns the adapter's current lifecycle state.
func (a *CodexAdapter) Status() domain.AgentState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

// Outbound yields protocol messages parsed from the CLI's output.
func (a *CodexAdapter) Outbound() <-chan ports.Outbound { return a.out }

// Activity yields the agent's output as it is generated.
func (a *CodexAdapter) Activity() <-chan ports.AgentActivity { return a.activity.Channel() }

func (a *CodexAdapter) setState(s domain.AgentState) {
	a.mu.Lock()
	a.state = s
	a.mu.Unlock()
}

// fail reports a genuine invocation failure.
//
// The adapter logs it itself at ERROR, so a failure that lands after the
// orchestrator's run loop has exited (and nobody reads Outbound any more) still
// reaches the log. The orchestrator logs agent errors too, but only while it is
// listening; this is the copy that cannot be lost.
func (a *CodexAdapter) fail(err error) {
	a.log.ForAgent(a.id).Error("codex invocation failed", "error", logging.Redact(err.Error()))
	a.activity.Emit(ports.ActivityStatus, "failed: "+err.Error())
	a.emit(ports.Outbound{AgentID: a.id, Err: err})
}

// emit publishes an outbound value without blocking. Once the adapter has
// stopped, messages and failures are dropped, but a usage report is not:
// the turn Stop killed still cost what it cost, and the orchestrator reads
// the channel until its agents have stopped to bill it.
func (a *CodexAdapter) emit(o ports.Outbound) {
	a.mu.Lock()
	stopped := a.stopped
	a.mu.Unlock()
	if stopped && !o.IsUsageOnly() {
		return
	}
	select {
	case a.out <- o:
	default:
		a.log.ForAgent(a.id).Warn("outbound buffer full; dropping agent message")
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// AcceptsBatches reports that several waiting messages may be combined into
// one turn: the agent reads them all in one prompt.
func (a *CodexAdapter) AcceptsBatches() bool { return true }

// ReportsUsage reports that a turn's usage follows its messages on
// Outbound, so a turn seen to end first is kept waiting for its report.
func (a *CodexAdapter) ReportsUsage() bool { return true }
