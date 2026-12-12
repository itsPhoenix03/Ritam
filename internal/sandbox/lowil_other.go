//go:build !windows

package sandbox

import "context"

// lowIL stands in for the Windows low-integrity backend where there is no
// Windows: it is never available, and refuses to prepare or start.
type lowIL struct{}

// LowIL is the windows-lowil backend, which runs only on Windows.
func LowIL() Backend { return lowIL{} }

// osBackends are the backends of this operating system; none is built for
// it yet.
func osBackends() []Backend { return nil }

func (lowIL) Name() string { return BackendLowIL }

func (lowIL) Available(context.Context) (bool, string) { return false, "only for windows" }

// Claims are none: nothing here enforces anything.
func (lowIL) Claims() []Capability { return nil }

func (lowIL) Prepare(context.Context, *Profile) (func(context.Context) error, error) {
	return nil, ErrUnsupported
}

func (lowIL) Start(context.Context, *Profile, []string, Stdio) (Process, error) {
	return nil, ErrUnsupported
}
