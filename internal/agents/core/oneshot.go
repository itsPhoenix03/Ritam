package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"ritam/internal/domain"
	"ritam/internal/proc"
)

// OneShotResult is the outcome of a single CLI invocation.
type OneShotResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Duration time.Duration
	// DroppedLines counts the stdout lines longer than one stream event may
	// be (8 MB): each was dropped so the reading could go on.
	DroppedLines int
}

// OneShotRunner invokes an agent CLI once per protocol message and waits for
// it to exit.
//
// This is the transport both real adapters use. A fresh process per message is
// deliberate: Claude Code and Codex are built for a human at a terminal, so a
// long-lived session can block forever on an interactive permission prompt
// that nobody is there to answer, and a wedged session is hard to tell apart
// from a slow one. A turn that ends when its process exits gives a hard
// timeout, a clean retry boundary, and a crash that costs one message rather
// than the whole task; whatever the process left running is ended with it.
// The cost is that conversational context must be re-supplied each call,
// which is what the shared knowledge store is for.
type OneShotRunner struct {
	AgentID domain.AgentID
	// Executable is the CLI: a name looked up on PATH, or a path to it. It
	// is never hard-coded, since these CLIs are installed differently per
	// machine. On Windows it may be a batch file, as npm installs them:
	// proc resolves an npm shim to the program it starts, and runs any other
	// batch file through cmd.exe with a command line it builds, refusing an
	// argument cmd.exe would rewrite.
	Executable string
	// BaseArgs precede the per-call arguments on every invocation.
	BaseArgs []string
	// WorkingDir is the directory the CLI runs in. Empty means the
	// orchestrator's own working directory.
	WorkingDir string
	// Env holds extra environment variables merged over the parent
	// environment. Credentials never belong here: each CLI authenticates
	// through its own mechanism.
	Env map[string]string
	// Unset are variables of the parent environment the CLI does not
	// inherit, unless Env sets them: names compared as the OS compares
	// them.
	Unset []string
	// Timeout bounds a single invocation.
	Timeout time.Duration
	// Guard, when set, puts back any of ritam's own files the invocation
	// changed, once the process has exited (see FileGuard).
	Guard *FileGuard
}

// ErrTimeout reports that a CLI invocation exceeded its configured timeout.
var ErrTimeout = errors.New("agent CLI timed out")

// ErrCancelled reports that a CLI invocation was stopped on purpose because
// its context was cancelled (the task ended, or the adapter was stopped).
//
// It is distinct from a failure. A cancelled CLI is killed, and on Windows a
// killed process exits with code 1, which used to be reported as the CLI
// crashing. Callers test for it with errors.Is and treat it as "nobody is
// waiting for this answer any more", not as an agent error.
var ErrCancelled = errors.New("agent CLI invocation cancelled")

// Resolve locates the executable, returning a clear error when the CLI is not
// installed. Callers use it at Start so a missing CLI is reported up front
// rather than on the first message. The path is the file the configuration
// names: for an npm shim, the shim's.
func (r *OneShotRunner) Resolve() (string, error) {
	exe := r.Executable
	if exe == "" {
		return "", fmt.Errorf("no executable configured for agent %s", r.AgentID)
	}
	t, err := proc.ResolveIn(r.WorkingDir, exe)
	if err != nil {
		return "", fmt.Errorf("agent %s: cannot find %q on PATH (set agents.%s.executable in the config): %w",
			r.AgentID, exe, r.AgentID, err)
	}
	if t.Shim != "" {
		return t.Shim, nil
	}
	return t.Path, nil
}

// Run invokes the CLI once with BaseArgs followed by args, optionally writing
// stdin, and returns once the process exits: RunStreaming without a line
// callback.
//
// Arguments go to proc as a slice and are never assembled into a shell
// string. proc hands them to the CLI unchanged: an npm shim is resolved to
// the program it starts, and for any other batch file proc builds cmd.exe's
// command line itself and refuses an argument cmd.exe would rewrite. So
// agent-controlled text reaches the CLI as data, or not at all.
func (r *OneShotRunner) Run(ctx context.Context, args []string, stdin string) (*OneShotResult, error) {
	return r.RunStreaming(ctx, args, stdin, nil)
}

// RunStreaming invokes the CLI and delivers stdout to onLine as each line
// arrives, instead of only after the process exits.
//
// Both CLIs can emit newline-delimited JSON events while they work, which is
// what lets the UI show an agent thinking rather than a frozen pane for the
// minutes a real call takes. The full stdout is still accumulated and returned
// so the caller can extract a final result exactly as it would from Run.
//
// The turn ends when the CLI exits; whatever it left running is ended
// shortly after, before the guard checks the files (see proc.Run).
func (r *OneShotRunner) RunStreaming(ctx context.Context, args []string, stdin string, onLine func(string)) (*OneShotResult, error) {
	if _, err := r.Resolve(); err != nil {
		return nil, err
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	full := append(append([]string(nil), r.BaseArgs...), args...)
	c := proc.Command{Name: r.Executable, Args: full, Dir: r.WorkingDir, OnLine: onLine, Timeout: timeout}
	if len(r.Env) > 0 || len(r.Unset) > 0 {
		c.Env = mergeEnv(withoutEnv(os.Environ(), r.Unset), r.Env)
	}
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}

	endTurn := r.Guard.Begin(r.AgentID)
	pr, err := proc.Run(ctx, c)
	// proc.Run returns only once everything the CLI started has been ended,
	// so nothing it left running can change a file after the check.
	endTurn()
	if pr == nil {
		if errors.Is(err, proc.ErrCancelled) {
			return nil, fmt.Errorf("agent %s: %w", r.AgentID, ErrCancelled)
		}
		return nil, r.startError(err, full)
	}
	res := &OneShotResult{
		Stdout:       pr.Stdout,
		Stderr:       pr.Stderr,
		Duration:     pr.Duration,
		DroppedLines: pr.DroppedLines,
	}
	var exit *proc.ExitError
	switch {
	case err == nil:
		return res, nil
	case errors.Is(err, proc.ErrTimeout):
		return res, fmt.Errorf("agent %s: %w after %s", r.AgentID, ErrTimeout, timeout)
	case errors.Is(err, proc.ErrCancelled):
		return res, fmt.Errorf("agent %s: %w", r.AgentID, ErrCancelled)
	case errors.As(err, &exit):
		// A non-zero exit is data, not a transport failure: the CLI may have
		// printed a usable error. Report it, but let the adapter decide what
		// it means.
		res.ExitCode = exit.Code
		return res, fmt.Errorf("agent %s: %s exited with code %d: %s",
			r.AgentID, r.Executable, res.ExitCode, failureReason(res))
	}
	return res, fmt.Errorf("agent %s: %w", r.AgentID, err)
}

// mergeEnv overlays extra onto base, replacing matching keys.
func mergeEnv(base []string, extra map[string]string) []string {
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, override := extra[k]; override {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

// withoutEnv is base without the variables named in names. Windows
// ignores the case of a variable's name, so there it does too.
func withoutEnv(base, names []string) []string {
	if len(names) == 0 {
		return base
	}
	out := make([]string, 0, len(base))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(names, func(n string) bool {
			return n == k || runtime.GOOS == "windows" && strings.EqualFold(n, k)
		}) {
			out = append(out, kv)
		}
	}
	return out
}

// startError explains a process that could not be started.
//
// Go reports a NUL byte inside an argument as the opaque
// "fork/exec <exe>: invalid argument", which sends people hunting for a bad
// executable. Naming the real cause makes it fixable.
func (r *OneShotRunner) startError(err error, args []string) error {
	for i, a := range args {
		if strings.ContainsRune(a, 0) {
			return fmt.Errorf("agent %s: cannot start %s: argument %d contains a NUL byte, which the OS cannot pass to a process (%w)",
				r.AgentID, r.Executable, i, err)
		}
	}
	if errors.Is(err, proc.ErrUnsafeArg) {
		// A batch file that is not an npm shim runs through cmd.exe, and
		// this argument would not reach the CLI unchanged.
		return fmt.Errorf("agent %s: cannot start %s through cmd.exe: %w; install the CLI with npm, or point agents.%s.executable at the real program",
			r.AgentID, r.Executable, err, r.AgentID)
	}
	if errors.Is(err, exec.ErrDot) {
		return fmt.Errorf("agent %s: cannot start %s: it resolves to the current directory, which Go refuses to run implicitly; use an absolute path in the config (%w)",
			r.AgentID, r.Executable, err)
	}
	return fmt.Errorf("agent %s: running %s: %w", r.AgentID, r.Executable, err)
}

// failureReason picks the most useful explanation of a failed run: the whole
// of stderr on one line, then the last line of stdout (some CLIs, Claude Code
// among them, report errors there), and an explicit "no output" rather than
// leaving the message ending in a bare colon.
//
// Only stderr's first line was kept once, so a harmless warning printed
// before the real cause ("529 overloaded") was all anyone saw.
func failureReason(res *OneShotResult) string {
	if s := strings.TrimSpace(res.Stderr); s != "" {
		return Excerpt(s, 600)
	}
	lines := strings.Split(res.Stdout, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			if len(t) > 300 {
				t = t[:300] + "..."
			}
			return t
		}
	}
	return "no output"
}
