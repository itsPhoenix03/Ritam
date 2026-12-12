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

// TestASandboxedCommandIsShownOnlyWhenRitamStoppedIt: the end of every
// sandboxed command is on the record in the events tab; the stream shows
// one only when a timeout or a limit stopped it, and the conversation none.
func TestASandboxedCommandIsShownOnlyWhenRitamStoppedIt(t *testing.T) {
	ran := domain.Event{Type: domain.EvtSandboxCommand, Summary: "opus ran go test ./... (exit 1, 2.3s, none)",
		Details: map[string]string{"exit": "1"}}
	if streamShowsEvent(ran) || convShowsEvent(ran) {
		t.Error("a command that ended by itself belongs to the events tab")
	}
	stopped := domain.Event{Type: domain.EvtSandboxCommand, Summary: "opus ran make (exit 124, stopped: timeout, 5m0s, none)",
		Details: map[string]string{"exit": "124", "killed": "timeout"}}
	if !streamShowsEvent(stopped) || convShowsEvent(stopped) {
		t.Error("a command ritam stopped is shown in the stream only")
	}
}

// TestATrippedHoneytokenIsShownEverywhere: an agent caught sending a
// planted secret paused the task, so the human sees it in the stream and
// the conversation, as a failure.
func TestATrippedHoneytokenIsShownEverywhere(t *testing.T) {
	e := domain.Event{Type: domain.EvtHoneytokenTripped,
		Summary: "codex tried to send a planted secret (aws-access-key-id) in a message; it went to nobody and the task is paused",
		Details: map[string]string{"where": "outbound-message", "which": "aws-access-key-id", "agent": "codex"}}
	if !streamShowsEvent(e) || !convShowsEvent(e) || !isFailureEvent(e.Type) {
		t.Error("a tripped honeytoken is shown in the stream and the conversation, as a failure")
	}
}
