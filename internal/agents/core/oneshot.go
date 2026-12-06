package core

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ritam/internal/domain"
)

// OneShotResult is the outcome of a single CLI invocation.
type OneShotResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Duration time.Duration
	// DroppedLines counts the stdout lines longer than one stream event may
	// be (maxLine): each was dropped so the reading could go on.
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
	// Executable is resolved on PATH unless it is an absolute path. It is
	// never hard-coded: these CLIs are installed differently per machine, and
	// on Windows they are usually shims (.cmd) rather than real binaries.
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
// It is distinct from a failure. exec.CommandContext kills the child on
// cancel, and on Windows a killed process exits with code 1, which used to be
// reported as the CLI crashing. Callers test for it with errors.Is and treat
// it as "nobody is waiting for this answer any more", not as an agent error.
var ErrCancelled = errors.New("agent CLI invocation cancelled")

// Resolve locates the executable, returning a clear error when the CLI is not
// installed. Callers use it at Start so a missing CLI is reported up front
// rather than on the first message.
func (r *OneShotRunner) Resolve() (string, error) {
	exe := r.Executable
	if exe == "" {
		return "", fmt.Errorf("no executable configured for agent %s", r.AgentID)
	}
	path, err := exec.LookPath(exe)
	if err != nil {
		return "", fmt.Errorf("agent %s: cannot find %q on PATH (set agents.%s.executable in the config): %w",
			r.AgentID, exe, r.AgentID, err)
	}
	return path, nil
}

// Run invokes the CLI once with BaseArgs followed by args, optionally writing
// stdin, and returns once the process exits: RunStreaming without a line
// callback.
//
// Arguments are passed as a slice and never assembled into a shell string, so
// prompt text containing quotes, newlines or shell metacharacters cannot be
// reinterpreted as a command. Agent-controlled text reaches the CLI as data.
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
// The turn ends when the CLI exits. Its output ends only when every process
// holding the pipes has closed them, and one it left running (a dev server,
// a command put in the background) may hold them for good: the readers get
// drainGrace after the exit, then whatever is left is ended and they are
// stopped.
func (r *OneShotRunner) RunStreaming(ctx context.Context, args []string, stdin string, onLine func(string)) (*OneShotResult, error) {
	path, err := r.Resolve()
	if err != nil {
		return nil, err
	}

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	full := append(append([]string(nil), r.BaseArgs...), args...)
	cmd := exec.CommandContext(runCtx, path, full...)
	cmd.Dir = r.WorkingDir
	if len(r.Env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), r.Env)
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}

	// The runner owns both output pipes. Given files, exec copies nothing,
	// so Wait returns when the CLI exits rather than when the last process
	// that inherited the pipes closes them.
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("agent %s: stdout pipe: %w", r.AgentID, err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return nil, fmt.Errorf("agent %s: stderr pipe: %w", r.AgentID, err)
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	tree := killWholeTreeOnCancel(cmd)

	start := time.Now()
	endTurn := r.Guard.Begin(r.AgentID)
	startErr := cmd.Start()
	// The child has its own copies of the write ends; ours would keep the
	// readers from ever reaching the end of the output.
	_ = outW.Close()
	_ = errW.Close()
	if startErr != nil {
		_ = outR.Close()
		_ = errR.Close()
		endTurn()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("agent %s: %w", r.AgentID, ErrCancelled)
		}
		return nil, r.startError(startErr, full)
	}
	t, err := startTree(cmd)
	if err != nil {
		// startTree killed the CLI before it ran: reap it, and say why.
		_ = cmd.Wait()
		_ = outR.Close()
		_ = errR.Close()
		endTurn()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("agent %s: %w", r.AgentID, ErrCancelled)
		}
		return nil, fmt.Errorf("agent %s: %w", r.AgentID, err)
	}
	tree.Store(t)
	stdout := readLines(outR, onLine)
	stderr := readAll(errR)

	runErr := cmd.Wait()
	drained := waitForAll(drainGrace, stdout, stderr)
	t.end() // before the check: nothing left running may write after it
	if !drained {
		waitForAll(killWait, stdout, stderr)
	}
	stdoutText, dropped, readErr := stdout.stop()
	stderrText, _, _ := stderr.stop()
	endTurn()
	res := &OneShotResult{
		Stdout:       stdoutText,
		Stderr:       stderrText,
		Duration:     time.Since(start),
		DroppedLines: dropped,
	}

	if err := r.classify(ctx, runCtx, cmd.ProcessState, runErr, res, full, timeout); err != nil {
		return res, err
	}
	if readErr != nil {
		return res, fmt.Errorf("agent %s: reading output: %w", r.AgentID, readErr)
	}
	return res, nil
}

// killWait bounds how long a cancelled invocation may keep its caller waiting
// after the kill has been sent.
const killWait = 3 * time.Second

// drainGrace is how long the output may go on after the CLI has exited
// before whatever still holds the pipes is ended. Kept short: those
// processes are ended then anyway (see processTree.end).
const drainGrace = 2 * time.Second

// killWholeTreeOnCancel makes a cancelled cmd take its descendants with it.
// It gives the pointer startTree's tree goes in once there is one.
func killWholeTreeOnCancel(cmd *exec.Cmd) *atomic.Pointer[processTree] {
	prepareTree(cmd)
	var tree atomic.Pointer[processTree]
	cmd.Cancel = func() error {
		// Through the tree, never by process id: the CLI may have exited
		// and its id gone to another process by the time this runs. Before
		// the tree exists, or if ending it failed, the CLI by its handle.
		if t := tree.Load(); t != nil && t.kill() == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
	// WaitDelay bounds two waits in Wait: for a CLI the tree kill did not
	// end, which is then killed by its handle, and for the copy of stdin
	// into a CLI that stopped reading it while a process it left holds the
	// pipe.
	cmd.WaitDelay = killWait
	return &tree
}

// maxLine is the longest stdout line kept: one stream event. A longer line
// is dropped and counted, and the reading goes on: a reader that stopped
// left the CLI blocked on a full pipe until the timeout. The newline counts
// towards it, as it did with the scanner this replaced.
const maxLine = 8 << 20

// outputReader reads one of the CLI's outputs on its own goroutine until
// the pipe ends, which is when every process holding it has closed it. The
// runner waits for that only so long (see RunStreaming) and then stops the
// reader: from then on nothing more is kept and onLine is never called
// again, and the goroutine ends whenever the pipe finally closes.
type outputReader struct {
	done chan struct{} // closed when the pipe has ended

	mu      sync.Mutex
	text    strings.Builder
	dropped int
	err     error
	stopped bool
}

// readLines reads stdout line by line, keeping each line and handing it to
// onLine as it arrives. A line longer than the reader's buffer is put back
// together, never split: stream events often are, and half of one cannot be
// parsed. A trailing \r is dropped, as bufio.ScanLines did.
func readLines(r io.ReadCloser, onLine func(string)) *outputReader {
	o := &outputReader{done: make(chan struct{})}
	go func() {
		defer close(o.done)
		defer r.Close()
		br := bufio.NewReaderSize(r, 64<<10)
		var line []byte
		dropping := false
		for {
			chunk, err := br.ReadSlice('\n')
			if !dropping && len(line)+len(chunk) > maxLine {
				dropping, line = true, line[:0]
			}
			if !dropping {
				line = append(line, chunk...)
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue // the same line goes on
			}
			if dropping {
				o.drop()
			} else if len(line) > 0 {
				o.keepLine(strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r"), onLine)
			}
			line, dropping = line[:0], false
			if err != nil {
				o.end(err)
				return
			}
		}
	}()
	return o
}

// readAll reads stderr as it comes.
func readAll(r io.ReadCloser) *outputReader {
	o := &outputReader{done: make(chan struct{})}
	go func() {
		defer close(o.done)
		defer r.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				o.mu.Lock()
				if !o.stopped {
					o.text.Write(buf[:n])
				}
				o.mu.Unlock()
			}
			if err != nil {
				o.end(err)
				return
			}
		}
	}()
	return o
}

// keepLine keeps a line and hands it to onLine, unless the reader was
// stopped. onLine runs under the lock, so none runs once stop has returned
// and the caller reads what it gathered.
func (o *outputReader) keepLine(line string, onLine func(string)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped {
		return
	}
	o.text.WriteString(line)
	o.text.WriteString("\n")
	if onLine != nil {
		onLine(line)
	}
}

func (o *outputReader) drop() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.stopped {
		o.dropped++
	}
}

// end records why the reading ended: nothing for the end of the pipe.
func (o *outputReader) end(err error) {
	if errors.Is(err, io.EOF) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.stopped {
		o.err = err
	}
}

// stop gives what was read, and keeps nothing read after it.
func (o *outputReader) stop() (text string, dropped int, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stopped = true
	return o.text.String(), o.dropped, o.err
}

// waitForAll waits up to d for every reader's pipe to end, and reports
// whether they all did.
func waitForAll(d time.Duration, readers ...*outputReader) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for _, o := range readers {
		select {
		case <-o.done:
		case <-timer.C:
			return false
		}
	}
	return true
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

// classify turns the end of a process into the error the caller should see,
// or nil for a clean exit.
func (r *OneShotRunner) classify(parent, runCtx context.Context, state *os.ProcessState, runErr error, res *OneShotResult, args []string, timeout time.Duration) error {
	// A CLI that exited 0 by itself finished its turn, even if the clock
	// ran out while its output was drained. One killed at the deadline
	// never exits 0 (1 on Windows, SIGKILL elsewhere), so a timeout stays
	// one; and a clean exit wins over a cancel, as it always has.
	if state != nil && state.Success() {
		return nil
	}
	if runCtx.Err() == context.DeadlineExceeded && parent.Err() == nil {
		return fmt.Errorf("agent %s: %w after %s", r.AgentID, ErrTimeout, timeout)
	}
	if runErr == nil {
		return nil
	}
	// Checked before the exit code is interpreted: a process we killed on
	// purpose exits non-zero, and that must not read as a crash.
	if parent.Err() != nil || runCtx.Err() == context.Canceled {
		return fmt.Errorf("agent %s: %w", r.AgentID, ErrCancelled)
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		// A non-zero exit is data, not a transport failure: the CLI may have
		// printed a usable error. Report it, but let the adapter decide what
		// it means.
		res.ExitCode = ee.ExitCode()
		return fmt.Errorf("agent %s: %s exited with code %d: %s",
			r.AgentID, r.Executable, res.ExitCode, failureReason(res))
	}
	return r.startError(runErr, args)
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
