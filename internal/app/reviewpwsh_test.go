package app

import (
	"testing"
	"time"

	"ritam/internal/config"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/review"
	"ritam/internal/review/facts"
)

// TestTheReviewReadsPowerShellAsConfigured: with builtin, the default, no
// PowerShell is started and the review's parser reads PowerShell alone;
// with pwsh, the review's every turn reads it with PowerShell's parser
// too, the one PowerShell on this machine runs, or none when there is none.
func TestTheReviewReadsPowerShellAsConfigured(t *testing.T) {
	cfg := config.Default()
	ps, stop := startPowerShellParser(cfg, logging.NewDiscard())
	stop()
	if ps != nil {
		t.Fatalf("builtin started a parser: %T", ps)
	}
	pol := &review.Policy{Env: func(ports.TurnScope) facts.Env { return reviewEnv(cfg, config.Workspace{}) }}
	withPowerShell(pol, ps)
	if pol.Env(ports.TurnScope{}).PowerShell != nil {
		t.Error("builtin: the review reads PowerShell twice")
	}

	cfg.Review.PowerShell.Parser = config.PowerShellPwsh
	ps, stop = startPowerShellParser(cfg, logging.NewDiscard())
	defer stop()
	switch p := ps.(type) {
	case facts.NoPowerShell:
		if facts.FindPowerShell() != "" {
			t.Error("PowerShell is installed, yet none is used")
		}
	case *facts.PowerShellHelper:
		if _, err := p.Ready(time.Now().Add(60 * time.Second)); err != nil {
			t.Errorf("the helper started with ritam does not get ready: %v", err)
		}
	default:
		t.Fatalf("pwsh: %T", ps)
	}
	withPowerShell(pol, ps)
	if pol.Env(ports.TurnScope{}).PowerShell != ps {
		t.Error("pwsh: the review reads PowerShell once")
	}
}
