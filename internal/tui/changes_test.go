package tui

import (
	"testing"

	"ritam/internal/domain"
)

// TestACapturedChangeIsShownInTheConversation: what an agent changed in the
// workspace, or what changed between turns, is what the human reviews, so
// it has a line in the conversation as well as the stream; it is no
// failure.
func TestACapturedChangeIsShownInTheConversation(t *testing.T) {
	e := domain.Event{Type: domain.EvtChangeCaptured, Summary: "codex changed 2 files (+3 −1) in CS-001"}
	if !streamShowsEvent(e) || !convShowsEvent(e) || isFailureEvent(e.Type) {
		t.Error("a change set is shown in the stream and the conversation, not as a failure")
	}
}
