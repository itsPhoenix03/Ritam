package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestTheSandboxDefaultsAreTheDesignedOnes: auto, verified, planted
// secrets, no network, and the memory, process and output limits, with
// nothing else switched on.
func TestTheSandboxDefaultsAreTheDesignedOnes(t *testing.T) {
	want := SandboxConfig{
		Backend:         "auto",
		RequireVerified: true,
		Honeytokens:     true,
		Network:         SandboxNetwork{Mode: "off"},
		Limits:          SandboxLimits{MemoryMB: 4096, Processes: 256, OutputMB: 16},
	}
	if got := Default().Sandbox; got != want {
		t.Errorf("defaults:\n got %+v\nwant %+v", got, want)
	}
	c, err := Load(filepath.Join(t.TempDir(), "absent.yaml"))
	if err != nil || c.Sandbox != want {
		t.Errorf("no file keeps the defaults: %+v %v", c.Sandbox, err)
	}
}

// TestTheSandboxSettingsAreChecked: every backend and mode by name is
// accepted, and anything else is refused with its key.
func TestTheSandboxSettingsAreChecked(t *testing.T) {
	for _, b := range []string{"auto", "none", "windows-lowil", "windows-appcontainer", "linux-bwrap", "macos-seatbelt"} {
		c := Default()
		c.Sandbox.Backend = b
		if err := c.Validate(); err != nil {
			t.Errorf("backend %s: %v", b, err)
		}
	}
	for _, m := range []string{"off", "proxy", "on"} {
		c := Default()
		c.Sandbox.Network.Mode = m
		if err := c.Validate(); err != nil {
			t.Errorf("network mode %s: %v", m, err)
		}
	}
	c := Default()
	c.Sandbox.Limits = SandboxLimits{CPUPercent: 100}
	if err := c.Validate(); err != nil {
		t.Errorf("no limits but a whole CPU: %v", err)
	}
	for _, tc := range []struct {
		key string
		set func(*SandboxConfig)
	}{
		{"sandbox.backend", func(s *SandboxConfig) { s.Backend = "docker" }},
		{"sandbox.backend", func(s *SandboxConfig) { s.Backend = "" }},
		{"sandbox.backend", func(s *SandboxConfig) { s.Backend = "None" }},
		{"sandbox.network.mode", func(s *SandboxConfig) { s.Network.Mode = "" }},
		{"sandbox.network.mode", func(s *SandboxConfig) { s.Network.Mode = "open" }},
		{"sandbox.limits.timeout", func(s *SandboxConfig) { s.Limits.Timeout = -time.Second }},
		{"sandbox.limits.memoryMB", func(s *SandboxConfig) { s.Limits.MemoryMB = -1 }},
		{"sandbox.limits.processes", func(s *SandboxConfig) { s.Limits.Processes = -1 }},
		{"sandbox.limits.outputMB", func(s *SandboxConfig) { s.Limits.OutputMB = -1 }},
		{"sandbox.limits.diskMB", func(s *SandboxConfig) { s.Limits.DiskMB = -1 }},
		{"sandbox.limits.cpuPercent", func(s *SandboxConfig) { s.Limits.CPUPercent = -1 }},
		{"sandbox.limits.cpuPercent", func(s *SandboxConfig) { s.Limits.CPUPercent = 101 }},
	} {
		c := Default()
		tc.set(&c.Sandbox)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Errorf("%+v: want an error naming %s, got %v", c.Sandbox, tc.key, err)
		}
	}
}

// TestTheSandboxSectionReadsFromAFile: every key, under the names the
// example file documents.
func TestTheSandboxSectionReadsFromAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.yaml")
	body := `sandbox:
  backend: windows-lowil
  requireVerified: false
  requireNetworkIsolation: true
  honeytokens: false
  network: {mode: proxy}
  env: {realHome: true}
  limits: {timeout: 10m, memoryMB: 1024, processes: 64, cpuPercent: 50, outputMB: 4, diskMB: 2048}
  windows: {labelWorkspace: true}
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := SandboxConfig{
		Backend:                 "windows-lowil",
		RequireNetworkIsolation: true,
		Network:                 SandboxNetwork{Mode: "proxy"},
		Env:                     SandboxEnv{RealHome: true},
		Limits: SandboxLimits{Timeout: 10 * time.Minute, MemoryMB: 1024, Processes: 64,
			CPUPercent: 50, OutputMB: 4, DiskMB: 2048},
		Windows: SandboxWindows{LabelWorkspace: true},
	}
	if c.Sandbox != want {
		t.Errorf("read:\n got %+v\nwant %+v", c.Sandbox, want)
	}

	// The switch is a yes or a no; anything else is refused.
	if err := os.WriteFile(path, []byte("sandbox: {honeytokens: sometimes}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Error("honeytokens: sometimes was accepted")
	}
}

// TestSandboxConfigRestrictProject: everything a cloned project's
// settings could loosen is put back to the global settings and named.
func TestSandboxConfigRestrictProject(t *testing.T) {
	cfg, held := loadRestricted(t,
		"sandbox: {backend: windows-lowil, requireNetworkIsolation: true, network: {mode: proxy},"+
			" limits: {timeout: 10m, cpuPercent: 50, diskMB: 2048}}\n",
		`sandbox:
  backend: none
  requireVerified: false
  requireNetworkIsolation: false
  honeytokens: false
  network: {mode: "on"}
  env: {realHome: true}
  limits: {timeout: 0s, memoryMB: 8192, processes: 0, cpuPercent: 90, outputMB: 32, diskMB: 0}
  windows: {labelWorkspace: true}
`)
	want := SandboxConfig{
		Backend:                 "windows-lowil",
		RequireVerified:         true,
		RequireNetworkIsolation: true,
		Honeytokens:             true,
		Network:                 SandboxNetwork{Mode: "proxy"},
		Limits: SandboxLimits{Timeout: 10 * time.Minute, MemoryMB: 4096, Processes: 256,
			CPUPercent: 50, OutputMB: 16, DiskMB: 2048},
	}
	if cfg.Sandbox != want {
		t.Errorf("held back:\n got %+v\nwant %+v", cfg.Sandbox, want)
	}
	for _, key := range []string{"sandbox.backend", "sandbox.requireVerified", "sandbox.requireNetworkIsolation",
		"sandbox.honeytokens", "sandbox.network.mode", "sandbox.env.realHome", "sandbox.windows.labelWorkspace",
		"sandbox.limits.timeout", "sandbox.limits.memoryMB", "sandbox.limits.processes",
		"sandbox.limits.cpuPercent", "sandbox.limits.outputMB", "sandbox.limits.diskMB"} {
		if !slices.Contains(held, key) {
			t.Errorf("%s is not named: %v", key, held)
		}
	}
}

// TestAProjectMayTightenTheSandbox: a stronger backend, verification,
// isolation, less network and lower limits are the project's to ask for.
func TestAProjectMayTightenTheSandbox(t *testing.T) {
	cfg, held := loadRestricted(t,
		"sandbox: {requireVerified: false, honeytokens: false, network: {mode: \"on\"},"+
			" limits: {memoryMB: 0, processes: 0, outputMB: 0}}\n",
		"sandbox: {backend: windows-appcontainer, requireVerified: true, requireNetworkIsolation: true, honeytokens: true,"+
			" network: {mode: \"off\"}, limits: {timeout: 5m, memoryMB: 512, processes: 32, cpuPercent: 25,"+
			" outputMB: 2, diskMB: 100}}\n")
	if len(held) != 0 {
		t.Errorf("nothing to hold back: %v", held)
	}
	want := SandboxConfig{
		Backend:                 "windows-appcontainer",
		RequireVerified:         true,
		RequireNetworkIsolation: true,
		Honeytokens:             true,
		Network:                 SandboxNetwork{Mode: "off"},
		Limits: SandboxLimits{Timeout: 5 * time.Minute, MemoryMB: 512, Processes: 32,
			CPUPercent: 25, OutputMB: 2, DiskMB: 100},
	}
	if cfg.Sandbox != want {
		t.Errorf("kept:\n got %+v\nwant %+v", cfg.Sandbox, want)
	}
}

// TestAProjectsBackendMustConfineAtLeastAsMuch: a project may name a
// backend only when it is never weaker than what the global one could
// come to. Auto may come to anything from none to the strongest backend,
// so under a named backend a project may not ask for auto, and under auto
// it may name only the strongest.
func TestAProjectsBackendMustConfineAtLeastAsMuch(t *testing.T) {
	for _, tc := range []struct {
		global, project string
		kept            bool
	}{
		{"auto", "auto", true},
		{"auto", "windows-lowil", false},
		{"auto", "linux-bwrap", false},
		{"auto", "windows-appcontainer", true},
		{"auto", "none", false},
		{"none", "auto", true},
		{"none", "windows-lowil", true},
		{"windows-lowil", "windows-lowil", true},
		{"windows-lowil", "windows-appcontainer", true},
		{"windows-lowil", "linux-bwrap", true},
		{"windows-lowil", "auto", false},
		{"windows-lowil", "none", false},
		{"linux-bwrap", "macos-seatbelt", true},
		{"linux-bwrap", "windows-lowil", false},
		{"windows-appcontainer", "linux-bwrap", false},
		{"windows-appcontainer", "auto", false},
	} {
		global, project := Default(), Default()
		global.Sandbox.Backend, project.Sandbox.Backend = tc.global, tc.project
		held := project.RestrictProject(global, t.TempDir())
		gotKept := project.Sandbox.Backend == tc.project && !slices.Contains(held, "sandbox.backend")
		if gotKept != tc.kept {
			t.Errorf("global %s, project %s: kept %v, want %v (now %s, held %v)",
				tc.global, tc.project, gotKept, tc.kept, project.Sandbox.Backend, held)
		}
		if !tc.kept && project.Sandbox.Backend != tc.global {
			t.Errorf("global %s, project %s: put back to %s", tc.global, tc.project, project.Sandbox.Backend)
		}
	}
}

// TestTheGlobalOnlySandboxSwitchesAreHeldEitherWay: the real home and the
// low-integrity workspace are the user's to decide on this machine, so a
// project's file cannot switch them off either. That keeps a project from
// learning anything by asking, and the user's own choice in force.
func TestTheGlobalOnlySandboxSwitchesAreHeldEitherWay(t *testing.T) {
	global, project := Default(), Default()
	global.Sandbox.Env.RealHome, global.Sandbox.Windows.LabelWorkspace = true, true
	held := project.RestrictProject(global, t.TempDir())
	if !project.Sandbox.Env.RealHome || !project.Sandbox.Windows.LabelWorkspace ||
		!slices.Contains(held, "sandbox.env.realHome") || !slices.Contains(held, "sandbox.windows.labelWorkspace") {
		t.Errorf("the user's choice stays: %+v %+v, held %v", project.Sandbox.Env, project.Sandbox.Windows, held)
	}
}

// TestConfigCheckListsTheSandboxSettings: every key shows in the explained
// settings, with a held one marked.
func TestConfigCheckListsTheSandboxSettings(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	global, project := filepath.Join(dir, "global.yaml"), filepath.Join(root, "ritam.yaml")
	if err := os.WriteFile(global, []byte("sandbox: {limits: {processes: 64}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte("sandbox: {network: {mode: \"on\"}, limits: {processes: 32}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := LoadLayers(global)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadLayers(global, project)
	if err != nil {
		t.Fatal(err)
	}
	held := cfg.RestrictProject(g, root)
	settings, err := Explain(cfg, []Layer{{"global", global}, {"project", project}}, held, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Setting{}
	for _, s := range settings {
		got[s.Key] = s
	}
	for _, key := range []string{"sandbox.backend", "sandbox.requireVerified", "sandbox.requireNetworkIsolation",
		"sandbox.honeytokens", "sandbox.network.mode", "sandbox.env.realHome", "sandbox.limits.timeout", "sandbox.limits.memoryMB",
		"sandbox.limits.processes", "sandbox.limits.cpuPercent", "sandbox.limits.outputMB",
		"sandbox.limits.diskMB", "sandbox.windows.labelWorkspace"} {
		if _, ok := got[key]; !ok {
			t.Errorf("%s is not listed", key)
		}
	}
	if s := got["sandbox.network.mode"]; s.Value != "off" || s.Source != "the project's value was held back" {
		t.Errorf("network mode: %+v", s)
	}
	if s := got["sandbox.limits.processes"]; s.Value != "32" || s.Source != "project ("+project+")" {
		t.Errorf("processes: %+v", s)
	}
}
