package claude

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
)

// TestATimeoutAfterACompleteResultIsNotAFailure: a CLI killed at the
// deadline after it printed its final result finished the turn; one that
// printed none timed out, and a cancel stays a cancel.
func TestATimeoutAfterACompleteResultIsNotAFailure(t *testing.T) {
	timeout := fmt.Errorf("agent opus: %w after 20m0s", core.ErrTimeout)
	if f := turnFailure(&core.OneShotResult{Stdout: fakeReply}, timeout); f != nil {
		t.Errorf("a complete result was reported as %s", f.Kind)
	}
	if f := turnFailure(&core.OneShotResult{Stdout: `{"type":"stream_event"}` + "\n"}, timeout); f == nil || f.Kind != domain.FailureTimeout {
		t.Errorf("no result must stay a timeout, got %+v", f)
	}
	cancelled := fmt.Errorf("agent opus: %w", core.ErrCancelled)
	if f := turnFailure(&core.OneShotResult{Stdout: fakeReply}, cancelled); f == nil || f.Kind != domain.FailureCancelled {
		t.Errorf("a cancel must stay a cancel, got %+v", f)
	}
}

// TestATimeoutAfterAnErrorResultIsThatError: the final result the CLI
// printed before the deadline said the turn failed; that is the failure, not
// the timeout.
func TestATimeoutAfterAnErrorResultIsThatError(t *testing.T) {
	timeout := fmt.Errorf("agent opus: %w after 20m0s", core.ErrTimeout)
	overloaded := `{"type":"result","subtype":"success","is_error":true,` +
		`"result":"API Error: 529 {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}"}` + "\n"
	if f := turnFailure(&core.OneShotResult{Stdout: overloaded}, timeout); f == nil || f.Kind != domain.FailureOverloaded {
		t.Errorf("want the result's own failure, got %+v", f)
	}
}

// TestADroppedLineIsNamedOnlyWhenTheResultIsMissing: the note goes on a
// failure whose turn dropped a line and has no final result, and on no other.
func TestADroppedLineIsNamedOnlyWhenTheResultIsMissing(t *testing.T) {
	crash := func() *domain.AgentFailure {
		return domain.NewFailure(domain.FailureCrash, "claude-code adapter: exited with code 1", nil)
	}
	if f := noteDroppedLines(crash(), &core.OneShotResult{DroppedLines: 1}); f.Detail != "claude-code adapter: exited with code 1; "+droppedLineNote {
		t.Errorf("no result and a dropped line: %q", f.Detail)
	}
	if f := noteDroppedLines(crash(), &core.OneShotResult{}); strings.Contains(f.Detail, droppedLineNote) {
		t.Errorf("nothing was dropped: %q", f.Detail)
	}
	if f := noteDroppedLines(crash(), &core.OneShotResult{Stdout: fakeReply, DroppedLines: 1}); strings.Contains(f.Detail, droppedLineNote) {
		t.Errorf("the result is there, so the dropped line did not hold it: %q", f.Detail)
	}
	if f := noteDroppedLines(crash(), nil); strings.Contains(f.Detail, droppedLineNote) {
		t.Errorf("no output at all: %q", f.Detail)
	}
	if f := noteDroppedLines(nil, &core.OneShotResult{DroppedLines: 1}); f != nil {
		t.Errorf("no failure stays none: %+v", f)
	}
	bare := &domain.AgentFailure{Kind: domain.FailureCrash, Err: errors.New("pipe broke")}
	if f := noteDroppedLines(bare, &core.OneShotResult{DroppedLines: 1}); f.Detail != "pipe broke; "+droppedLineNote {
		t.Errorf("a failure with no detail keeps what its error says: %q", f.Detail)
	}
}
