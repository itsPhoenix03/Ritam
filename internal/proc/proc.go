// Package proc starts programs for ritam: an agent's CLI, a model check, a
// review hook. It is the one launcher, so every program ritam starts gets
// the same treatment: its arguments reach it unchanged or it is not started,
// its time limit ends it and everything it started, and whatever it leaves
// running when it exits is ended too.
//
// It imports only the standard library and golang.org/x/sys, so any package
// may use it.
package proc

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
)

// Command is one program run.
type Command struct {
	// Name is a program looked up on PATH, or a path to one; a relative
	// path with a folder in it is taken from Dir (see ResolveIn).
	Name string
	Args []string
	// Dir is the folder the program runs in; "" is this process's.
	Dir string
	// Env is the program's whole environment; nil inherits this process's.
	Env []string
	// Stdin, when set, is copied to the program's standard input.
	Stdin io.Reader
	// OnLine, when set, gets each line of standard output as it arrives.
	OnLine func(string)
	// Timeout bounds the run; 0 means none.
	Timeout time.Duration
	// MaxOutput is how many bytes of standard output, and of standard
	// error, are kept; 0 keeps all. OnLine still gets every line.
	MaxOutput int
	// Stdout and Stderr, when set, get the program's standard output and
	// standard error as they arrive, unchanged and in the pieces they
	// arrive in, and nothing of that output is kept in the Result: a
	// sandboxed command's output goes straight on to the CLI that asked for
	// it. OnLine and MaxOutput apply only to output that is kept.
	Stdout, Stderr io.Writer
	// Confine, when set, confines the program beyond what every run gets.
	// A sandbox sets it; see Confinement.
	Confine *Confinement
}

// Confinement is what a sandbox adds to how a program is started. Both
// steps come before the program has run any code of its own, and one that
// fails ends it unrun: a program that could not be confined must not run
// unconfined.
type Confinement struct {
	// BeforeStart is given the command once the launcher has set what it
	// needs, to add to it: a restricted token, say. It must keep what is
	// there, above all the suspended start on Windows, which is what lets
	// the program be put in its job object before it runs.
	BeforeStart func(cmd *exec.Cmd) error
	// InJob is given the job object the program was put in, before the
	// program is resumed, so the job's limits can be tightened while
	// nothing in it has run. Only Windows has job objects; elsewhere a run
	// that sets InJob is refused, never started without it.
	InJob func(job uintptr) error
}

// ErrNoJobObjects is a run that asked for a job object's limits
// (Confinement.InJob) where there are none.
var ErrNoJobObjects = errors.New("proc: this platform has no job objects to confine a program in")

// Result is what a run left.
type Result struct {
	// Stdout is the standard output as lines, each ended by \n alone: a \r
	// before it is dropped, and a last line without one gets one.
	Stdout string
	// Stderr is the standard error as written.
	Stderr string
	// ExitCode is the program's exit code: -1 when a signal ended it.
	ExitCode int
	Duration time.Duration
	// Exited says the program ended by itself rather than being killed.
	Exited bool
	// DroppedLines counts the stdout lines longer than one stream event may
	// be (maxLine): each was dropped so the reading could go on.
	DroppedLines int
}

var (
	// ErrTimeout is a program killed at its Timeout.
	ErrTimeout = errors.New("proc: timed out")
	// ErrCancelled is a program stopped because its context was cancelled.
	ErrCancelled = errors.New("proc: cancelled")
	// ErrUnsafeArg is an argument that could not reach the program
	// unchanged through cmd.exe (see UnsafeArgError).
	ErrUnsafeArg = errors.New("proc: argument cannot pass through cmd.exe unchanged")
)

// ExitError is a program that ended by itself with a code other than 0.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exited with code %d", e.Code) }

// UnsafeArgError is an argument that cmd.exe would rewrite or act on, found
// before anything was started.
type UnsafeArgError struct {
	// Index is the argument's place in Command.Args, or -1 for the batch
	// file's own path.
	Index int
	Char  byte
}

func (e *UnsafeArgError) Error() string {
	what := fmt.Sprintf("argument %d", e.Index)
	if e.Index < 0 {
		what = "the batch file's path"
	}
	return fmt.Sprintf("%s holds %q, which cmd.exe would act on", what, e.Char)
}

// Is makes errors.Is(err, ErrUnsafeArg) true.
func (e *UnsafeArgError) Is(target error) bool { return target == ErrUnsafeArg }

// Run starts c's program, waits for it to exit, and returns what it wrote.
//
// The run ends when the program exits. Its output ends only when every
// process holding the pipes has closed them, and one it left running (a dev
// server, a command put in the background) may hold them for good: the
// readers get drainGrace after the exit, then whatever is left is ended and
// they are stopped. Run returns only once everything the program started is
// ended, so a check made after it sees the last of what they changed.
//
// The error is nil for a program that exited 0 by itself, even if the clock
// ran out while its output was being drained. Otherwise it is ErrTimeout,
// ErrCancelled, an *ExitError, or why the output could not be read, with
// the Result; or, with no Result, why the program could not be started: it
// was not found, an argument was unsafe (*UnsafeArgError), it could not be
// put in its job object, or ErrCancelled before it ran.
func Run(ctx context.Context, c Command) (*Result, error) {
	r, err := Start(ctx, c)
	if err != nil {
		return nil, err
	}
	return r.Wait()
}

// Running is a program Start started. Wait must be called, once the
// caller is done with it, to learn how it ended and to release what the
// run holds.
type Running struct {
	cmd    *exec.Cmd
	parent context.Context
	runCtx context.Context
	// kill ends runCtx, which kills the tree; release frees the contexts
	// once the run is over.
	kill, release context.CancelFunc
	timeout       time.Duration
	start         time.Time
	tree          *processTree
	killed        *atomic.Bool
	stdout        *outputReader
	stderr        *outputReader

	once sync.Once
	res  *Result
	err  error
}

// Start starts c's program as Run does and returns at once: Run is Start
// then Wait. The errors before anything ran are Run's.
func Start(ctx context.Context, c Command) (*Running, error) {
	// Checked before anything starts: a program that asked for a job's
	// limits must not run without them.
	if c.Confine != nil && c.Confine.InJob != nil && !hasJobObjects {
		return nil, ErrNoJobObjects
	}
	target, err := ResolveIn(c.Dir, c.Name)
	if err != nil {
		return nil, err
	}
	// Kill cancels killCtx; the timeout, when there is one, sits on top of
	// it, so both reach the program through the same cancel.
	killCtx, kill := context.WithCancel(ctx)
	runCtx, cancel := killCtx, func() {}
	if c.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(killCtx, c.Timeout)
	}
	release := func() { cancel(); kill() }

	cmd, err := target.command(runCtx, c.Args)
	if err != nil {
		release()
		return nil, err
	}
	cmd.Dir, cmd.Env, cmd.Stdin = c.Dir, c.Env, c.Stdin

	// The launcher owns both output pipes. Given files, exec copies nothing,
	// so Wait returns when the program exits rather than when the last
	// process that inherited the pipes closes them.
	outR, outW, err := os.Pipe()
	if err != nil {
		release()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		release()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	tree, killed := killWholeTreeOnCancel(cmd)
	if c.Confine != nil && c.Confine.BeforeStart != nil {
		if err := c.Confine.BeforeStart(cmd); err != nil {
			for _, f := range []*os.File{outR, outW, errR, errW} {
				_ = f.Close()
			}
			release()
			return nil, fmt.Errorf("cannot confine the program: %w", err)
		}
	}
	var inJob func(uintptr) error
	if c.Confine != nil {
		inJob = c.Confine.InJob
	}

	start := time.Now()
	startErr := cmd.Start()
	// The program has its own copies of the write ends; ours would keep the
	// readers from ever reaching the end of the output.
	_ = outW.Close()
	_ = errW.Close()
	if startErr != nil {
		_ = outR.Close()
		_ = errR.Close()
		release()
		if ctx.Err() != nil {
			return nil, ErrCancelled
		}
		return nil, startErr
	}
	pt, err := startTree(cmd, inJob)
	if err != nil {
		// startTree killed the program before it ran: reap it, and say why.
		_ = cmd.Wait()
		_ = outR.Close()
		_ = errR.Close()
		release()
		if ctx.Err() != nil {
			return nil, ErrCancelled
		}
		return nil, err
	}
	tree.Store(pt)
	r := &Running{cmd: cmd, parent: ctx, runCtx: runCtx, kill: kill, release: release, timeout: c.Timeout,
		start: start, tree: pt, killed: killed}
	if c.Stdout != nil {
		r.stdout = passOn(outR, c.Stdout)
	} else {
		r.stdout = readLines(outR, c.OnLine, c.MaxOutput)
	}
	if c.Stderr != nil {
		r.stderr = passOn(errR, c.Stderr)
	} else {
		r.stderr = readAll(errR, c.MaxOutput)
	}
	return r, nil
}

// Pid is the program's process id, for the record only: by the time it is
// read the program may have exited and the id gone to another process.
func (r *Running) Pid() int { return r.cmd.Process.Pid }

// Kill ends the program and everything it started, as a cancel of the
// run's context does: Wait then returns ErrCancelled, unless the program
// had already exited 0 by itself.
func (r *Running) Kill() { r.kill() }

// Wait waits for the program to exit and returns what it wrote, as Run
// does. Every call returns the first call's answer.
func (r *Running) Wait() (*Result, error) {
	r.once.Do(func() { r.res, r.err = r.wait() })
	return r.res, r.err
}

func (r *Running) wait() (*Result, error) {
	defer r.release()
	runErr := r.cmd.Wait()
	drained := waitForAll(drainGrace, r.stdout, r.stderr)
	r.tree.end() // before Wait returns: nothing left running may write after it
	if !drained {
		waitForAll(killWait, r.stdout, r.stderr)
	}
	stdoutText, dropped, readErr := r.stdout.stop()
	stderrText, _, _ := r.stderr.stop()
	res := &Result{
		Stdout:       stdoutText,
		Stderr:       stderrText,
		Duration:     time.Since(r.start),
		DroppedLines: dropped,
	}
	state := r.cmd.ProcessState
	if state != nil {
		res.ExitCode = state.ExitCode()
		// A clean exit counts as one even if the kill came at the same
		// moment; a signal from elsewhere (Unix) is not an exit.
		res.Exited = state.Exited() && (state.Success() || !r.killed.Load())
	}
	if err := classify(r.parent, r.runCtx, state, runErr, r.timeout); err != nil {
		return res, err
	}
	if readErr != nil {
		return res, fmt.Errorf("reading output: %w", readErr)
	}
	return res, nil
}

// killWait bounds how long a killed program may keep its caller waiting
// after the kill has been sent.
const killWait = 3 * time.Second

// drainGrace is how long the output may go on after the program has exited
// before whatever still holds the pipes is ended. Kept short: those
// processes are ended then anyway (see processTree.end).
const drainGrace = 2 * time.Second

// killWholeTreeOnCancel makes a cancelled cmd take its descendants with it.
// It gives the pointer startTree's tree goes in once there is one, and a
// flag set once the program is being killed.
func killWholeTreeOnCancel(cmd *exec.Cmd) (*atomic.Pointer[processTree], *atomic.Bool) {
	prepareTree(cmd)
	var tree atomic.Pointer[processTree]
	var killed atomic.Bool
	cmd.Cancel = func() error {
		killed.Store(true)
		// Through the tree, never by process id: the program may have exited
		// and its id gone to another process by the time this runs. Before
		// the tree exists, or if ending it failed, the program by its handle.
		if t := tree.Load(); t != nil && t.kill() == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
	// WaitDelay bounds two waits in Wait: for a program the tree kill did
	// not end, which is then killed by its handle, and for the copy of stdin
	// into a program that stopped reading it while a process it left holds
	// the pipe.
	cmd.WaitDelay = killWait
	return &tree, &killed
}

// classify turns the end of a run into its error, or nil for a clean exit.
func classify(parent, runCtx context.Context, state *os.ProcessState, runErr error, timeout time.Duration) error {
	// A program that exited 0 by itself finished, even if the clock ran out
	// while its output was drained. One killed at the deadline never exits
	// 0 (1 on Windows, SIGKILL elsewhere), so a timeout stays one; and a
	// clean exit wins over a cancel.
	if state != nil && state.Success() {
		return nil
	}
	if runCtx.Err() == context.DeadlineExceeded && parent.Err() == nil {
		return fmt.Errorf("%w after %s", ErrTimeout, timeout)
	}
	if runErr == nil {
		return nil
	}
	// Checked before the exit code is read: a program killed on purpose
	// exits non-zero, and that must not read as a crash.
	if parent.Err() != nil || runCtx.Err() == context.Canceled {
		return ErrCancelled
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		return &ExitError{Code: ee.ExitCode()}
	}
	return runErr
}

// maxLine is the longest stdout line kept: one stream event. A longer line
// is dropped and counted, and the reading goes on: a reader that stopped
// left the program blocked on a full pipe until the timeout. The newline
// counts towards it, as it did with the scanner this replaced.
const maxLine = 8 << 20

// outputReader reads one of the program's outputs on its own goroutine
// until the pipe ends, which is when every process holding it has closed
// it. Run waits for that only so long and then stops the reader: from then
// on nothing more is kept and onLine is never called again, and the
// goroutine ends whenever the pipe finally closes.
type outputReader struct {
	done chan struct{} // closed when the pipe has ended
	max  int           // bytes kept; 0 keeps all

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
func readLines(r io.ReadCloser, onLine func(string), max int) *outputReader {
	o := &outputReader{done: make(chan struct{}), max: max}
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
func readAll(r io.ReadCloser, max int) *outputReader {
	o := &outputReader{done: make(chan struct{}), max: max}
	go func() {
		defer close(o.done)
		defer r.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				o.mu.Lock()
				if !o.stopped {
					o.keep(string(buf[:n]))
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

// passOn hands one of the program's outputs to w as it arrives, in the
// pieces it arrives in (32 KB at most), and keeps none of it. Each write is
// made under the lock and only until the reader is stopped, so nothing
// reaches w once Wait has returned. A write that fails is not tried again,
// but the pipe is still drained, so the program is never left blocked on a
// full pipe; the failure is the reader's error.
func passOn(r io.ReadCloser, w io.Writer) *outputReader {
	o := &outputReader{done: make(chan struct{})}
	go func() {
		defer close(o.done)
		defer r.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				o.mu.Lock()
				if !o.stopped && o.err == nil {
					if _, werr := w.Write(buf[:n]); werr != nil {
						o.err = fmt.Errorf("passing output on: %w", werr)
					}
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
	o.keep(line)
	o.keep("\n")
	if onLine != nil {
		onLine(line)
	}
}

// keep adds s to the text, as far as max allows. Called with the lock held.
// The text never grows past max, so room is never below 0.
func (o *outputReader) keep(s string) {
	if room := o.max - o.text.Len(); o.max > 0 && len(s) > room {
		s = s[:room]
	}
	o.text.WriteString(s)
}

func (o *outputReader) drop() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.stopped {
		o.dropped++
	}
}

// end records why the reading ended: nothing for the end of the pipe, and
// nothing over an error already recorded.
func (o *outputReader) end(err error) {
	if errors.Is(err, io.EOF) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.stopped && o.err == nil {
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
