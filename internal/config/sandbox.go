package config

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// SandboxConfig says how ritam confines the commands agents run and the
// checks it runs for them: which mechanism, what it must have proved on
// this machine, the network, and limits.
type SandboxConfig struct {
	// Backend is auto (the strongest mechanism available here whose
	// capabilities were verified on this machine), none, or one mechanism
	// by name: windows-lowil, windows-appcontainer, linux-bwrap or
	// macos-seatbelt. A named one is never replaced by another: when it is
	// unavailable, agents that need a sandbox are not builders.
	Backend string `yaml:"backend"`
	// RequireVerified: builders need a backend whose capabilities passed
	// the sandbox check on this machine. Only the global settings may turn
	// it off.
	RequireVerified bool `yaml:"requireVerified"`
	// RequireNetworkIsolation makes "no network" a capability builders
	// need while network.mode is off.
	RequireNetworkIsolation bool `yaml:"requireNetworkIsolation"`
	// Honeytokens plants fake credentials in each sandboxed command's
	// private home, fresh for every task, and stops the task when an agent
	// tries to send one anywhere. Turning it off is the switch for a
	// false alarm; a project may turn it on but not off.
	Honeytokens bool           `yaml:"honeytokens"`
	Network     SandboxNetwork `yaml:"network"`
	Env         SandboxEnv     `yaml:"env"`
	Limits      SandboxLimits  `yaml:"limits"`
	Windows     SandboxWindows `yaml:"windows"`
}

// SandboxNetwork is what network sandboxed commands may reach.
type SandboxNetwork struct {
	// Mode is off, proxy (only through ritam's egress proxy) or on. Only
	// the global settings may choose on.
	Mode string `yaml:"mode"`
}

// SandboxEnv is the environment sandboxed commands get.
type SandboxEnv struct {
	// RealHome keeps the user's own HOME and USERPROFILE rather than the
	// sandbox's private home. Only the global settings decide it.
	RealHome bool `yaml:"realHome"`
}

// SandboxLimits bound each sandboxed command. Zero means no limit.
type SandboxLimits struct {
	// Timeout bounds one command; zero leaves only the CLI's own tool
	// timeout.
	Timeout    time.Duration `yaml:"timeout"`
	MemoryMB   int           `yaml:"memoryMB"`
	Processes  int           `yaml:"processes"`
	CPUPercent int           `yaml:"cpuPercent"`
	OutputMB   int           `yaml:"outputMB"`
	DiskMB     int           `yaml:"diskMB"`
}

// SandboxWindows are settings for Windows only.
type SandboxWindows struct {
	// LabelWorkspace allows labelling the whole workspace low integrity,
	// which agents at level 3 need to write it without lanes; any other
	// low-integrity process could then write it too. Only the global
	// settings decide it.
	LabelWorkspace bool `yaml:"labelWorkspace"`
}

// The sandbox backends, strongest first, and auto, which chooses among
// them. The sandbox package names the same ones; a test in package app
// holds the two lists together.
const (
	SandboxAuto         = "auto"
	sandboxAppContainer = "windows-appcontainer"
	sandboxBubblewrap   = "linux-bwrap"
	sandboxSeatbelt     = "macos-seatbelt"
	sandboxLowIL        = "windows-lowil"
	sandboxNone         = "none"
)

var sandboxBackends = []string{SandboxAuto, sandboxAppContainer, sandboxBubblewrap, sandboxSeatbelt, sandboxLowIL, sandboxNone}

// The network modes, loosest first.
var sandboxNetworkModes = []string{"on", "proxy", "off"}

func defaultSandbox() SandboxConfig {
	return SandboxConfig{
		Backend:         SandboxAuto,
		RequireVerified: true,
		Honeytokens:     true,
		Network:         SandboxNetwork{Mode: "off"},
		Limits:          SandboxLimits{MemoryMB: 4096, Processes: 256, OutputMB: 16},
	}
}

func (s SandboxConfig) validate() []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("config: "+format, a...)) }
	if !slices.Contains(sandboxBackends, s.Backend) {
		bad("sandbox.backend must be one of %s, got %q", strings.Join(sandboxBackends, ", "), s.Backend)
	}
	if !slices.Contains(sandboxNetworkModes, s.Network.Mode) {
		bad("sandbox.network.mode must be off, proxy or on, got %q", s.Network.Mode)
	}
	l := s.Limits
	if l.Timeout < 0 {
		bad("sandbox.limits.timeout must not be negative, got %s", l.Timeout)
	}
	for _, f := range []struct {
		key string
		v   int
	}{{"memoryMB", l.MemoryMB}, {"processes", l.Processes}, {"outputMB", l.OutputMB}, {"diskMB", l.DiskMB}} {
		if f.v < 0 {
			bad("sandbox.limits.%s must not be negative, got %d", f.key, f.v)
		}
	}
	if l.CPUPercent < 0 || l.CPUPercent > 100 {
		bad("sandbox.limits.cpuPercent must be 0 (no cap) to 100, got %d", l.CPUPercent)
	}
	return errs
}

// restrictSandbox holds back what a project's settings may not decide about
// the sandbox: a weaker backend, not requiring verification or network
// isolation, no planted secrets, a looser network, higher or no limits,
// and the switches only the global settings decide.
func (c *Config) restrictSandbox(global *Config, hold func(string)) {
	s, g := &c.Sandbox, global.Sandbox
	if !sandboxAtLeast(s.Backend, g.Backend) {
		hold("sandbox.backend")
		s.Backend = g.Backend
	}
	if g.RequireVerified && !s.RequireVerified {
		hold("sandbox.requireVerified")
		s.RequireVerified = true
	}
	if g.RequireNetworkIsolation && !s.RequireNetworkIsolation {
		hold("sandbox.requireNetworkIsolation")
		s.RequireNetworkIsolation = true
	}
	if g.Honeytokens && !s.Honeytokens {
		hold("sandbox.honeytokens")
		s.Honeytokens = true
	}
	if slices.Index(sandboxNetworkModes, s.Network.Mode) < slices.Index(sandboxNetworkModes, g.Network.Mode) {
		hold("sandbox.network.mode")
		s.Network.Mode = g.Network.Mode
	}
	if t := tighterDuration(s.Limits.Timeout, g.Limits.Timeout); t != s.Limits.Timeout {
		hold("sandbox.limits.timeout")
		s.Limits.Timeout = t
	}
	for _, f := range []struct {
		key string
		v   *int
		g   int
	}{
		{"memoryMB", &s.Limits.MemoryMB, g.Limits.MemoryMB},
		{"processes", &s.Limits.Processes, g.Limits.Processes},
		{"cpuPercent", &s.Limits.CPUPercent, g.Limits.CPUPercent},
		{"outputMB", &s.Limits.OutputMB, g.Limits.OutputMB},
		{"diskMB", &s.Limits.DiskMB, g.Limits.DiskMB},
	} {
		if t := tighterInt(*f.v, f.g); t != *f.v {
			hold("sandbox.limits." + f.key)
			*f.v = t
		}
	}
	if s.Env.RealHome != g.Env.RealHome {
		hold("sandbox.env.realHome")
		s.Env.RealHome = g.Env.RealHome
	}
	if s.Windows.LabelWorkspace != g.Windows.LabelWorkspace {
		hold("sandbox.windows.labelWorkspace")
		s.Windows.LabelWorkspace = g.Windows.LabelWorkspace
	}
}

// sandboxStrength is how much a backend confines, as a range: a named
// backend is always itself, while auto may come down to any backend
// available, none included where nothing stronger is.
func sandboxStrength(backend string) (weakest, strongest int) {
	switch backend {
	case sandboxNone:
		return 0, 0
	case sandboxLowIL:
		return 1, 1
	case sandboxBubblewrap, sandboxSeatbelt:
		return 2, 2
	case sandboxAppContainer:
		return 3, 3
	}
	return 0, 3
}

// sandboxAtLeast reports whether a project's backend confines at least as
// much as anything the global one could: the same setting, or one whose
// weakest outcome is no weaker than the global one's strongest.
func sandboxAtLeast(project, global string) bool {
	if project == global {
		return true
	}
	weakest, _ := sandboxStrength(project)
	_, strongest := sandboxStrength(global)
	return weakest >= strongest
}
