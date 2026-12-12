package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"

	"ritam/internal/fsutil"
	"ritam/internal/proc"
)

// none is the backend that confines nothing the operating system enforces:
// the command runs as ritam does, with the profile's environment and
// nothing of ritam's, through ritam's one launcher, which ends the whole
// tree with the command (a job object on Windows). It is for runs that need
// no confinement; the Manager never chooses it where confinement is needed,
// because it claims none.
type none struct{}

// None is the none backend.
func None() Backend { return none{} }

func (none) Name() string { return BackendNone }

func (none) Available(context.Context) (bool, string) { return true, "" }

// Claims are a scrubbed environment, and on Windows the process tree: the
// job object ends everything the command started, and a process cannot
// leave it. Elsewhere a process can leave its process group, so the tree is
// not claimed there.
func (none) Claims() []Capability {
	if runtime.GOOS == "windows" {
		return []Capability{CapEnvScrub, CapProcessTree}
	}
	return []Capability{CapEnvScrub}
}

// Prepare makes the private temp and home folders.
func (none) Prepare(_ context.Context, p *Profile) (func(context.Context) error, error) {
	return makePrivateFolders(p)
}

// Start runs argv with exactly the profile's environment: an empty one,
// never ritam's, when the profile has none.
func (none) Start(ctx context.Context, p *Profile, argv []string, stdio Stdio) (Process, error) {
	if len(argv) == 0 {
		return nil, errors.New("no program to run")
	}
	env := p.Env
	if env == nil {
		env = []string{}
	}
	r, err := proc.Start(ctx, proc.Command{Name: argv[0], Args: argv[1:], Dir: p.WorkDir, Env: env,
		Stdin: stdio.Stdin, Stdout: orDiscard(stdio.Stdout), Stderr: orDiscard(stdio.Stderr), Timeout: p.Limits.Timeout})
	if err != nil {
		return nil, err
	}
	return &launched{run: r}, nil
}

// orDiscard is w, or a writer that drops everything: output nobody reads
// is never kept in memory.
func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

// launched is a command started through the launcher.
type launched struct {
	run *proc.Running

	mu     sync.Mutex
	reason string
}

func (l *launched) Pid() int { return l.run.Pid() }

// Kill ends the tree; the first reason given is the one Wait reports.
func (l *launched) Kill(reason string) error {
	l.mu.Lock()
	if l.reason == "" {
		l.reason = reason
	}
	l.mu.Unlock()
	l.run.Kill()
	return nil
}

// Wait waits for the command and says how it ended. A command that exited
// by itself, whatever its code, is no error; nor is one ended by its
// timeout, by Kill or by its context, which ExitStatus.Killed tells apart.
func (l *launched) Wait() (ExitStatus, error) {
	res, err := l.run.Wait()
	var st ExitStatus
	if res != nil {
		st.Code, st.Duration = res.ExitCode, res.Duration
	}
	var exit *proc.ExitError
	switch {
	case err == nil, errors.As(err, &exit):
	case errors.Is(err, proc.ErrTimeout):
		st.Killed = KilledTimeout
	case errors.Is(err, proc.ErrCancelled):
		l.mu.Lock()
		st.Killed = l.reason
		l.mu.Unlock()
		if st.Killed == "" {
			st.Killed = KilledCancel
		}
	default:
		return st, err
	}
	return st, nil
}

// makePrivateFolders makes p's temp and home folders, and returns the
// cleanup that removes the ones it made, with what is in them. A folder
// that was already there is kept: it may be the write root itself, or
// another run's. Something there that is not a folder, a link included, is
// refused: a link would take the command's temp files wherever it points.
func makePrivateFolders(p *Profile) (func(context.Context) error, error) {
	made, err := makeFolders([]string{p.TempDir, p.HomeDir})
	if err != nil {
		return nil, err
	}
	return func(context.Context) error { return removeFolders(made) }, nil
}

// makeFolders makes each of dirs that is not there yet, in order, and
// returns the ones it made. One that was already there is kept and not
// returned; something in its place that is not a folder, a link included,
// is refused, and what was made so far is removed again.
func makeFolders(dirs []string) ([]string, error) {
	var made []string
	for _, dir := range dirs {
		info, err := os.Lstat(dir)
		switch {
		case err == nil && info.IsDir():
			continue
		case err == nil:
			_ = removeFolders(made)
			return nil, fmt.Errorf("sandbox: %s is there but is not a folder", dir)
		case !errors.Is(err, os.ErrNotExist):
			_ = removeFolders(made)
			return nil, fmt.Errorf("sandbox: check %s: %w", dir, err)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			_ = removeFolders(made)
			return nil, fmt.Errorf("sandbox: make %s: %w", dir, err)
		}
		made = append(made, dir)
	}
	return made, nil
}

// removeFolders removes the folders makeFolders made, with what is in
// them, the last made first.
func removeFolders(made []string) error {
	var errs []error
	for i := len(made) - 1; i >= 0; i-- {
		dir := made[i]
		if err := fsutil.RetryInUse(func() error { return os.RemoveAll(dir) }); err != nil {
			errs = append(errs, fmt.Errorf("sandbox: remove %s: %w", dir, err))
		}
	}
	return errors.Join(errs...)
}
