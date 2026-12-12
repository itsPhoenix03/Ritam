package sandbox

import (
	"context"
	"errors"
	"io"
	"time"
)

// Capability is one thing a backend can enforce.
type Capability string

const (
	CapWriteConfine       Capability = "write-confine"
	CapReadConfine        Capability = "read-confine"
	CapNetworkOff         Capability = "network-off"
	CapNetworkProxy       Capability = "network-proxy"
	CapRegistryConfine    Capability = "registry-confine"
	CapPersistenceConfine Capability = "persistence-confine"
	CapProcessTree        Capability = "process-tree"
	CapLimits             Capability = "limits"
	CapUIConfine          Capability = "ui-confine"
	CapEnvScrub           Capability = "env-scrub"
)

var (
	ErrUnsupported = errors.New("sandbox: backend not supported on this platform")
	ErrUnavailable = errors.New("sandbox: no backend provides the required capabilities")
	// ErrNotRun is a command that never started: its profile was refused,
	// no backend could run it, or the backend could not prepare or start
	// it. Every error Manager.Run returns before the command started
	// wraps it, so a caller can tell a sandbox that failed from a command
	// that did.
	ErrNotRun = errors.New("sandbox: the command was not run")
)

// The backends' names, and auto, which lets the Manager choose.
const (
	Auto                = "auto"
	BackendAppContainer = "windows-appcontainer"
	BackendBubblewrap   = "linux-bwrap"
	BackendSeatbelt     = "macos-seatbelt"
	BackendLowIL        = "windows-lowil"
	BackendNone         = "none"
)

// autoOrder is every backend, strongest first: the order auto tries them
// in, and the order status lists them in.
var autoOrder = []string{BackendAppContainer, BackendBubblewrap, BackendSeatbelt, BackendLowIL, BackendNone}

// Names lists every backend's name, strongest first.
func Names() []string { return append([]string(nil), autoOrder...) }

// platformOf is the operating system each OS backend is for; none runs
// anywhere.
var platformOf = map[string]string{
	BackendAppContainer: "windows",
	BackendBubblewrap:   "linux",
	BackendSeatbelt:     "darwin",
	BackendLowIL:        "windows",
}

// Builtin are the backends built into this ritam for this platform: the
// operating system's own (windows-lowil on Windows) and none.
func Builtin() []Backend { return append(osBackends(), None()) }

// Stdio is a sandboxed command's standard streams. A nil writer discards.
type Stdio struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Why a backend killed a tree (ExitStatus.Killed).
const (
	KilledTimeout = "timeout"
	KilledCancel  = "cancel"
)

// ExitStatus is how a sandboxed command ended.
type ExitStatus struct {
	Code int
	// Killed is "" when the command ended by itself; otherwise why it was
	// ended: "timeout", "limit:memory", "limit:processes", "limit:output",
	// "limit:disk" or "cancel".
	Killed   string
	Duration time.Duration
}

// Process is a command a backend started.
type Process interface {
	Wait() (ExitStatus, error)
	Kill(reason string) error
	Pid() int
}

// Backend is one operating-system mechanism that enforces a profile.
type Backend interface {
	Name() string
	// Available reports whether this backend can run here, and why not.
	Available(ctx context.Context) (ok bool, why string)
	// Claims lists what the backend enforces when Prepare and Start
	// succeed.
	Claims() []Capability
	// Prepare does per-profile setup that outlives one command (labels,
	// access entries, a container profile) and is idempotent. The cleanup
	// it returns undoes exactly what it did.
	Prepare(ctx context.Context, p *Profile) (cleanup func(context.Context) error, err error)
	// Start runs argv confined by p. The tree is killed when ctx ends.
	Start(ctx context.Context, p *Profile, argv []string, stdio Stdio) (Process, error)
}
