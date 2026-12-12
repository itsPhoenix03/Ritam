package app

import (
	"ritam/internal/config"
	"ritam/internal/logging"
	"ritam/internal/sandbox"
)

// SandboxConfig is what the sandbox manager needs: the sandbox section of
// cfg, and the user's home and the app home, which no write root may be or
// hold, read from the environment ritam runs in through getenv.
func SandboxConfig(cfg *config.Config, getenv func(string) string) (sandbox.Config, error) {
	guarded, err := sandbox.GuardedFrom(getenv)
	if err != nil {
		return sandbox.Config{}, err
	}
	s := cfg.Sandbox
	return sandbox.Config{
		Backend:                 s.Backend,
		RequireVerified:         s.RequireVerified,
		RequireNetworkIsolation: s.RequireNetworkIsolation,
		Network:                 sandbox.NetworkMode(s.Network.Mode),
		Guarded:                 guarded,
	}, nil
}

// NewSandboxManager is the sandbox manager for cfg over the backends built
// into this ritam. Nothing records a verified capability yet, so none is
// reported as verified: with requireVerified on, no backend serves a
// builder until the sandbox check has run on this machine.
func NewSandboxManager(cfg *config.Config, getenv func(string) string, log *logging.Logger) (*sandbox.Manager, error) {
	sc, err := SandboxConfig(cfg, getenv)
	if err != nil {
		return nil, err
	}
	return sandbox.NewManager(sc, nil, log, sandbox.Builtin()...), nil
}
