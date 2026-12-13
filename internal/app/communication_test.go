package app

import (
	"testing"
	"time"

	"ritam/internal/config"
	"ritam/internal/logging"
)

// TestTheShortIDsSwitchReachesTheOrchestrator: communication.shortIds is
// how the orchestrator shows messages, on by default and off when the
// settings say so.
func TestTheShortIDsSwitchReachesTheOrchestrator(t *testing.T) {
	for _, on := range []bool{true, false} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		cfg.Communication.ShortIDs = on
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication().ShortIDs; got != on {
			t.Errorf("shortIds %v reached the orchestrator as %v", on, got)
		}
		_ = sys.Close()
	}
}

// TestThePassiveSettingsReachTheOrchestrator: communication.passive and
// communication.maxPassiveAge are how the orchestrator decides which
// deliveries wait for a turn, on with ten minutes by default and as the
// settings say otherwise.
func TestThePassiveSettingsReachTheOrchestrator(t *testing.T) {
	for _, tc := range []struct {
		on  bool
		age time.Duration
	}{
		{true, config.Default().Communication.MaxPassiveAge},
		{false, time.Minute},
	} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		cfg.Communication.Passive = tc.on
		cfg.Communication.MaxPassiveAge = tc.age
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication(); got.Passive != tc.on || got.MaxPassiveAge != tc.age {
			t.Errorf("passive %v for %s reached the orchestrator as %+v", tc.on, tc.age, got)
		}
		_ = sys.Close()
	}
	if age := config.Default().Communication.MaxPassiveAge; age != 10*time.Minute {
		t.Errorf("default wait %s", age)
	}
}
