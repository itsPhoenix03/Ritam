//go:build !windows

package proc

import (
	"context"
	"os/exec"
)

// Resolve finds the program name starts: name looked up on PATH, or the
// path it is.
func Resolve(name string) (Target, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return Target{}, err
	}
	return Target{Path: p}, nil
}

// command is the unstarted run of t with args.
func (t Target) command(ctx context.Context, args []string) (*exec.Cmd, error) {
	return exec.CommandContext(ctx, t.Path, append(append([]string(nil), t.Prefix...), args...)...), nil
}
