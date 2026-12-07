package tui

import (
	"testing"

	"ritam/internal/domain"
)

// TestToolCallsStayInTheEventsTabAndAMissedHookIsShownEverywhere: the
// activity stream already shows each tool as it starts, so the record of a
// tool call is left to the events tab; a turn whose calls missed ritam's
// hook, or a hook of the human's that failed, is something the human must
// see, in red, in the conversation too.
func TestToolCallsStayInTheEventsTabAndAMissedHookIsShownEverywhere(t *testing.T) {
	call := domain.Event{Type: domain.EvtToolCall, Summary: "opus Bash: go test ./..."}
	if streamShowsEvent(call) || convShowsEvent(call) {
		t.Error("a tool call belongs to the events tab only")
	}
	missed := domain.Event{Type: domain.EvtHookMissed, Summary: "opus: 1 of the 2 tool calls ..."}
	if !streamShowsEvent(missed) || !convShowsEvent(missed) || !isFailureEvent(missed.Type) {
		t.Error("a missed hook is shown in the stream and the conversation, as a failure")
	}
	failed := domain.Event{Type: domain.EvtHookFailed, Summary: "your hook claude:1.1 failed (exited with code 127); ..."}
	if !streamShowsEvent(failed) || !convShowsEvent(failed) || !isFailureEvent(failed.Type) {
		t.Error("a hook of the human's that failed is shown where a missed hook is, as a failure")
	}
}
