package app

import (
	"testing"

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
