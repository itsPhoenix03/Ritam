package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/sandbox"
	"ritam/internal/verify"
)

// VerifyCommands are the verification commands the orchestrator may run, as
// it sees them: when each runs, on which paths, and whether it binds. A
// project's command held for approval, or changed since, is among them: the
// runner refuses it, with why, so a gate it binds fails rather than passing
// for want of a run.
func (c *verifyControl) VerifyCommands() []ports.VerifyCommand {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]ports.VerifyCommand, 0, len(c.commands)+len(c.held))
	add := func(cmd config.VerifyCommand) {
		out = append(out, ports.VerifyCommand{Name: cmd.Name, When: slices.Clone(cmd.When), Required: cmd.Blocks(),
			Watches: verify.Watches(cmd.Paths)})
	}
	for _, cmd := range c.commands {
		add(cmd)
	}
	for _, h := range c.held {
		if !slices.ContainsFunc(c.commands, func(cmd config.VerifyCommand) bool { return cmd.Name == h.Command.Name }) {
			add(h.Command)
		}
	}
	return out
}

var _ ports.VerifyPlan = (*verifyControl)(nil)

// newVerifier is the runner of the verification commands, nil when
// verify.enabled is off. It takes its commands from ctl alone. A sandbox
// that cannot be set up, or a runner that cannot be built, does not turn
// verification off: every run then ends as an error that says why, which
// fails the gates it binds.
func newVerifier(cfg *config.Config, root string, ctl *verifyControl, writers ports.ChangeMonitor,
	artifacts ports.ArtifactRepository, log *logging.Logger) ports.Verifier {
	if !cfg.Verify.Enabled {
		return nil
	}
	var box verify.Sandbox
	if m, err := NewSandboxManager(cfg, os.Getenv, log); err != nil {
		box = noSandbox{err}
	} else {
		box = m
	}
	r, err := verify.New(verify.Options{
		Root: filepath.Clean(root), Commands: ctl.command,
		Isolation: cfg.Verify.Isolation, Network: cfg.Verify.Network, Protect: cfg.Verify.Protect,
		SummaryBytes: cfg.Verify.SummaryBytes, Sandbox: box,
		RequireNetworkIsolation: cfg.Sandbox.RequireNetworkIsolation, RealHome: cfg.Sandbox.Env.RealHome,
		Limits: sandboxLimits(cfg.Sandbox.Limits), Writers: writers, Artifacts: artifacts, Log: log,
	})
	if err != nil {
		log.Warn("the verification commands cannot run", "error", err)
		return refusingVerifier{err}
	}
	return r
}

// sandboxLimits are the sandbox's limits as the settings give them, in
// megabytes, as the sandbox takes them, in bytes. A negative setting is no
// limit, as zero is.
func sandboxLimits(l config.SandboxLimits) sandbox.Limits {
	mb := func(n int) int64 { return int64(max(n, 0)) << 20 }
	return sandbox.Limits{
		Timeout:      max(l.Timeout, 0),
		MemoryBytes:  uint64(mb(l.MemoryMB)),
		MaxProcesses: uint32(max(l.Processes, 0)),
		CPUPercent:   uint32(max(l.CPUPercent, 0)),
		OutputBytes:  mb(l.OutputMB),
		DiskBytes:    mb(l.DiskMB),
	}
}

// noSandbox is the sandbox when the settings' could not be set up: it
// gives no backend, so a command that needs one is refused with why, and
// runs nothing.
type noSandbox struct{ err error }

func (n noSandbox) Choose(sandbox.Purpose, []sandbox.Capability) (sandbox.Backend, error) {
	return nil, fmt.Errorf("the sandbox could not be set up: %w", n.err)
}

func (n noSandbox) Run(context.Context, *sandbox.Profile, []string, sandbox.Stdio) (sandbox.ExitStatus, error) {
	return sandbox.ExitStatus{}, fmt.Errorf("the sandbox could not be set up: %w", n.err)
}

// refusingVerifier stands in for a runner that could not be built: each
// run ends as an error that says why.
type refusingVerifier struct{ err error }

func (v refusingVerifier) Run(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
	now := time.Now()
	return &domain.VerificationRun{ID: req.ID, TaskID: req.Task, ChangeSet: req.ChangeSet, Hash: req.Hash,
		Name: req.Name, Status: domain.VerificationError, StartedAt: now, EndedAt: now,
		Reason: fmt.Sprintf("the verification commands cannot run: %v", v.err)}, nil
}

func (refusingVerifier) Cancel(domain.VerificationRunID) {}
