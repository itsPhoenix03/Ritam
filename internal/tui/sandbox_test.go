package tui

import (
	"testing"

	"ritam/internal/domain"
)

// TestAnUnavailableSandboxIsShownEverywhere: an agent that is not a builder
// because its commands cannot be confined, or a command that did not run
// because its sandbox could not be set up, is something the human must see,
// in red, in the stream and the conversation.
func TestAnUnavailableSandboxIsShownEverywhere(t *testing.T) {
	e := domain.Event{Type: domain.EvtSandboxUnavailable, Summary: "opus is not a builder: no backend confines writes"}
	if !streamShowsEvent(e) || !convShowsEvent(e) || !isFailureEvent(e.Type) {
		t.Error("an unavailable sandbox is shown in the stream and the conversation, as a failure")
	}
}
