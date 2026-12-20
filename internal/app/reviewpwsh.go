package app

import (
	"ritam/internal/config"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/review"
	"ritam/internal/review/facts"
)

// startPowerShellParser starts PowerShell's own parser for the review when
// review.powershell.parser is pwsh, and returns it with what ends it; nil
// with builtin. It is started here, with ritam, because PowerShell takes
// about a second to start, which no tool call should wait for. It runs
// through internal/proc, in a job object that ends it with ritam. With no
// PowerShell installed, PowerShell is read by ritam's parser alone, which
// start-up and ritam config check say.
func startPowerShellParser(cfg *config.Config, log *logging.Logger) (facts.PowerShellParser, func()) {
	if !cfg.Review.PowerShell.UsesPwsh() {
		return nil, func() {}
	}
	exe := facts.FindPowerShell()
	if exe == "" {
		return facts.NoPowerShell{}, func() {}
	}
	h := facts.NewPowerShellHelper(exe)
	if err := h.Start(); err != nil {
		log.Warn("PowerShell's parser for the review did not start; it is tried again at a later call",
			"powershell", exe, "error", err)
	}
	return h, h.Close
}

// withPowerShell has the policy read PowerShell a second time with ps, if
// there is one.
func withPowerShell(pol *review.Policy, ps facts.PowerShellParser) {
	if ps == nil {
		return
	}
	env := pol.Env
	pol.Env = func(s ports.TurnScope) facts.Env {
		e := env(s)
		e.PowerShell = ps
		return e
	}
}
