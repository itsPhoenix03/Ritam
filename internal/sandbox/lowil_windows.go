//go:build windows

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"ritam/internal/proc"
)

// lowIL is the Windows low-integrity backend. A command runs with a
// restricted copy of ritam's own token at low integrity, so it can write
// only what is labelled low (the write roots, which Prepare labels), not
// the registry's HKCU, the Startup folder or the scheduled tasks; and in a
// job object that keeps every process it starts, ends them with it, holds
// them to the limits and keeps them off the desktop. It cannot keep the
// command from reading what the user can read, or from the network.
type lowIL struct{}

// LowIL is the windows-lowil backend.
func LowIL() Backend { return lowIL{} }

// osBackends are the backends of this operating system, strongest first.
func osBackends() []Backend { return []Backend{LowIL()} }

func (lowIL) Name() string { return BackendLowIL }

var (
	lowILOnce sync.Once
	lowILWhy  string
)

// Available makes a low-integrity token once, to know this process can.
func (lowIL) Available(context.Context) (bool, string) {
	lowILOnce.Do(func() {
		tok, err := newLowToken()
		if err != nil {
			lowILWhy = "cannot make a low-integrity token: " + err.Error()
			return
		}
		_ = tok.Close()
	})
	return lowILWhy == "", lowILWhy
}

// Claims are what a low-integrity token and the job object enforce. Not
// reads, which low integrity allows wherever the user may read, and not
// the network.
func (lowIL) Claims() []Capability {
	return []Capability{CapWriteConfine, CapRegistryConfine, CapPersistenceConfine, CapProcessTree, CapLimits,
		CapUIConfine, CapEnvScrub}
}

// Prepare makes the private folders and labels the write roots low and
// the paths kept read-only medium, recording each label first.
func (lowIL) Prepare(_ context.Context, p *Profile) (func(context.Context) error, error) {
	return prepareLabels(p)
}

// newLowToken makes the token a sandboxed command runs with: a restricted
// copy of this process's own token, with every privilege but
// SeChangeNotify removed, an administrator's filtered as User Account
// Control does, and the integrity level low. Starting a process with a
// restricted copy of one's own token needs no privilege. The caller closes
// it.
func newLowToken() (windows.Token, error) {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT,
		&tok); err != nil {
		return 0, fmt.Errorf("open this process's token: %w", err)
	}
	defer tok.Close()
	restricted, err := createRestrictedToken(tok, disableMaxPrivilege|luaToken)
	if err != nil {
		return 0, fmt.Errorf("restrict the token: %w", err)
	}
	low, err := windows.StringToSid("S-1-16-4096") // Low Mandatory Level
	if err != nil {
		_ = restricted.Close()
		return 0, err
	}
	tml := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: low, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(restricted, windows.TokenIntegrityLevel,
		(*byte)(unsafe.Pointer(&tml)), tml.Size()); err != nil {
		_ = restricted.Close()
		return 0, fmt.Errorf("lower the token's integrity: %w", err)
	}
	return restricted, nil
}

// Start makes the token and confines the job through these, which a test
// replaces with ones that fail, to show the command then never runs.
var (
	lowToken      = newLowToken
	confineTheJob = confineJob
)

// Start runs argv with the low-integrity token, in its own process group
// and with no window, through ritam's one launcher, which starts it
// suspended and puts it in a job object; the job is confined before the
// command runs. An MSYS2 program is refused: it could not start.
func (lowIL) Start(ctx context.Context, p *Profile, argv []string, stdio Stdio) (Process, error) {
	if len(argv) == 0 {
		return nil, errors.New("no program to run")
	}
	tok, err := lowToken()
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	defer tok.Close()
	env := p.Env
	if env == nil {
		env = []string{}
	}
	var port windows.Handle
	confine := &proc.Confinement{
		BeforeStart: func(cmd *exec.Cmd) error {
			if MSYS2Program(cmd.Path) {
				return fmt.Errorf("%w: %s is an MSYS2 program, whose runtime Windows refuses a low-integrity process",
					ErrMSYS2, cmd.Path)
			}
			// Started any other way, the command could run before its job
			// is confined; the launcher must have asked for it suspended.
			if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&windows.CREATE_SUSPENDED == 0 {
				return errors.New("sandbox: the launcher does not start the command suspended")
			}
			cmd.SysProcAttr.Token = syscall.Token(tok)
			cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP
			cmd.SysProcAttr.HideWindow = true
			return nil
		},
		InJob: func(job uintptr) error {
			var err error
			port, err = confineTheJob(windows.Handle(job), p.Limits)
			return err
		},
	}
	r, err := proc.Start(ctx, proc.Command{Name: argv[0], Args: argv[1:], Dir: p.WorkDir, Env: env,
		Stdin: stdio.Stdin, Stdout: orDiscard(stdio.Stdout), Stderr: orDiscard(stdio.Stderr),
		Timeout: p.Limits.Timeout, Confine: confine})
	if err != nil {
		if port != 0 {
			_ = windows.CloseHandle(port)
		}
		return nil, err
	}
	lp := &lowProcess{launched: &launched{run: r}, port: port, done: make(chan struct{})}
	go lp.watch()
	return lp, nil
}

// lowProcess is a command started at low integrity, watched for the job's
// limits.
type lowProcess struct {
	*launched
	port windows.Handle
	done chan struct{}

	mu    sync.Mutex
	limit string // the first limit reached

	once sync.Once
}

// watch reads the job's messages until Wait stops it. The first limit
// reached ends the whole tree, and is why it ended: past a limit a command
// only fails in ways that say nothing of the limit, such as a program out
// of memory.
func (lp *lowProcess) watch() {
	defer close(lp.done)
	for {
		var msg uint32
		var key uintptr
		var ov *windows.Overlapped
		if err := windows.GetQueuedCompletionStatus(lp.port, &msg, &key, &ov, windows.INFINITE); err != nil {
			return
		}
		if key == stopKey {
			return
		}
		if key != jobKey {
			continue
		}
		if reason := limitOf(msg); reason != "" {
			lp.mu.Lock()
			first := lp.limit == ""
			if first {
				lp.limit = reason
			}
			lp.mu.Unlock()
			if first {
				_ = lp.launched.Kill(reason)
			}
		}
	}
}

// Wait waits for the command, then for the watch to read every message the
// job sent before the command ended, which the port keeps in order. A
// limit reached is why the command ended, even when it ended by itself
// before the watch could end it.
func (lp *lowProcess) Wait() (ExitStatus, error) {
	st, err := lp.launched.Wait()
	lp.once.Do(func() {
		if perr := windows.PostQueuedCompletionStatus(lp.port, 0, stopKey, nil); perr != nil {
			// Closing the port ends the watch's wait instead, losing what it
			// had not read yet.
			_ = windows.CloseHandle(lp.port)
			<-lp.done
			return
		}
		<-lp.done
		_ = windows.CloseHandle(lp.port)
	})
	lp.mu.Lock()
	limit := lp.limit
	lp.mu.Unlock()
	if limit != "" && st.Killed == "" {
		st.Killed = limit
	}
	return st, err
}
