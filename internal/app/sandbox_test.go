package app_test

import (
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"ritam/internal/app"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/sandbox"
)

// TestTheSettingsNameEveryBackendTheSandboxHas: a backend the sandbox has
// but the settings refuse could never be chosen, and one the settings
// accept but the sandbox lacks would be named in vain. The two lists are
// kept in two packages, so this holds them together.
func TestTheSettingsNameEveryBackendTheSandboxHas(t *testing.T) {
	for _, name := range append(sandbox.Names(), sandbox.Auto) {
		c := config.Default()
		c.Sandbox.Backend = name
		if err := c.Validate(); err != nil {
			t.Errorf("the settings refuse the sandbox's %s: %v", name, err)
		}
	}
	c := config.Default()
	c.Sandbox.Backend = "windows-docker"
	if c.Validate() == nil {
		t.Error("a backend the sandbox does not have is accepted")
	}
}

// TestTheSandboxManagerFollowsTheSettings: the sandbox section reaches the
// manager, the guarded folders are read from the environment it is given,
// and a backend named in the settings is the only one chosen.
func TestTheSandboxManagerFollowsTheSettings(t *testing.T) {
	dir := t.TempDir()
	home, appHome := filepath.Join(dir, "home"), filepath.Join(dir, "apphome")
	env := map[string]string{"HOME": home, "USERPROFILE": home, brand.HomeEnv(): appHome}
	getenv := func(k string) string { return env[k] }

	cfg := config.Default()
	cfg.Sandbox.Backend = "none"
	cfg.Sandbox.RequireVerified = false
	cfg.Sandbox.RequireNetworkIsolation = true
	sc, err := app.SandboxConfig(cfg, getenv)
	if err != nil {
		t.Fatal(err)
	}
	want := sandbox.Config{Backend: "none", RequireNetworkIsolation: true, Network: sandbox.NetworkOff,
		Guarded: sandbox.Guarded{UserHome: home, AppHome: appHome}}
	if sc != want {
		t.Errorf("config:\n got %+v\nwant %+v", sc, want)
	}

	m, err := app.NewSandboxManager(cfg, getenv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(m.BuilderNeeds(), sandbox.CapNetworkOff) {
		t.Errorf("network isolation is asked for: %v", m.BuilderNeeds())
	}
	b, err := m.Choose(sandbox.PurposeVerification, []sandbox.Capability{sandbox.CapEnvScrub})
	if err != nil || b.Name() != "none" {
		t.Errorf("none is named and fits: %v %v", b, err)
	}
	if _, err := m.Choose(sandbox.PurposeAgentCommand, m.BuilderNeeds()); !errors.Is(err, sandbox.ErrUnavailable) {
		t.Errorf("none confines no writes, so no builder: %v", err)
	}

	cfg.Sandbox.Backend = "windows-appcontainer"
	m, err = app.NewSandboxManager(cfg, getenv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Choose(sandbox.PurposeVerification, nil); !errors.Is(err, sandbox.ErrUnavailable) {
		t.Errorf("a named backend not built in is never replaced by another: %v", err)
	}
}

// TestNoSandboxManagerWithoutAHome: a manager that cannot tell where the
// user's home is cannot keep write roots off it, so there is none.
func TestNoSandboxManagerWithoutAHome(t *testing.T) {
	if _, err := app.NewSandboxManager(config.Default(), func(string) string { return "" }, nil); err == nil {
		t.Errorf("a manager with no home to guard (%s)", runtime.GOOS)
	}
}
