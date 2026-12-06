package codex

import (
	"fmt"
	"testing"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
)

// TestATimeoutAfterTurnCompletedIsNotAFailure: Codex wrote its reply when
// the turn completed, so a CLI killed at the deadline afterwards finished
// the turn; one that never completed, or failed, did not.
func TestATimeoutAfterTurnCompletedIsNotAFailure(t *testing.T) {
	timeout := fmt.Errorf("agent opus: %w after 20m0s", core.ErrTimeout)
	if f := turnFailure(&core.OneShotResult{}, timeout, turnReport{completed: true}); f != nil {
		t.Errorf("a completed turn was reported as %s", f.Kind)
	}
	if f := turnFailure(&core.OneShotResult{}, timeout, turnReport{}); f == nil || f.Kind != domain.FailureTimeout {
		t.Errorf("a turn that never completed must stay a timeout, got %+v", f)
	}
	if f := turnFailure(&core.OneShotResult{}, timeout, turnReport{completed: true, failed: true}); f == nil {
		t.Error("a turn that failed must stay a failure")
	}
}

// TestOnlyATimeoutAfterTurnCompletedIsForgiven: a cancel stays a cancel, and
// a crash a crash, even after the turn completed; only the deadline is
// forgiven, since the turn was done before it.
func TestOnlyATimeoutAfterTurnCompletedIsForgiven(t *testing.T) {
	done := turnReport{completed: true}
	cancelled := fmt.Errorf("agent opus: %w", core.ErrCancelled)
	if f := turnFailure(&core.OneShotResult{}, cancelled, done); f == nil || f.Kind != domain.FailureCancelled {
		t.Errorf("a cancel must stay a cancel, got %+v", f)
	}
	crashed := fmt.Errorf("agent opus: codex exited with code 3: no output")
	if f := turnFailure(&core.OneShotResult{}, crashed, done); f == nil {
		t.Error("a CLI that exited non-zero after the turn completed still failed")
	}
}
