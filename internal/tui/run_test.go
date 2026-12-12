package tui

import (
	"context"
	"io"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
)

// startProgram runs the program on svc without a terminal, with the extra
// options given, and returns once it has subscribed to the bus: the
// handlers it registered, the cancel of its context, and a channel that
// gets what runProgram returns.
func startProgram(t *testing.T, svc *fakeService, extra ...tea.ProgramOption) ([]domain.EventHandler, context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	opts := append([]tea.ProgramOption{tea.WithInput(nil), tea.WithOutput(io.Discard)}, extra...)
	go func() { done <- runProgram(ctx, svc, Options{}, opts...) }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		svc.mu.Lock()
		handlers := slices.Clone(svc.handlers)
		svc.mu.Unlock()
		if len(handlers) > 0 {
			return handlers, cancel, done
		}
	}
	cancel()
	t.Fatal("the program never subscribed")
	return nil, nil, nil
}

// ended waits for runProgram to return.
func ended(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the program ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the program did not end")
	}
}

// TestPublishingDoesNotWaitForTheScreen: the bus calls the TUI's handler
// synchronously, so the handler must return at once however slow the
// screen is.
func TestPublishingDoesNotWaitForTheScreen(t *testing.T) {
	svc := newFakeService()
	slow := tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
		time.Sleep(30 * time.Millisecond) // every message takes 30 ms
		return msg
	})
	handlers, cancel, done := startProgram(t, svc, slow)
	defer cancel()
	start := time.Now()
	for range 10 {
		for _, h := range handlers {
			h(domain.Event{Type: domain.EvtToolCall, TaskID: "TASK-001", AgentID: "opus", Summary: "opus Bash: go test"})
		}
	}
	took := time.Since(start)
	cancel()
	ended(t, done)
	if took > 50*time.Millisecond {
		t.Errorf("10 events took %v to publish: the publisher waited for the screen", took)
	}
}

// TestTheProgramGetsWhatWasPublished: the events published reach the
// program in batches, never one by one from the publisher, and the
// program leaves the bus when it ends.
func TestTheProgramGetsWhatWasPublished(t *testing.T) {
	svc := newFakeService()
	var batched, direct atomic.Int64
	seen := tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
		switch msg := msg.(type) {
		case eventBatchMsg:
			batched.Add(int64(len(msg.events)))
		case domainEventMsg:
			direct.Add(1)
		}
		return msg
	})
	handlers, cancel, done := startProgram(t, svc, seen)
	defer cancel()
	for range 10 {
		for _, h := range handlers {
			h(toolCall("opus"))
		}
	}
	for deadline := time.Now().Add(5 * time.Second); batched.Load() < 10 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	cancel()
	ended(t, done)
	if batched.Load() != 10 || direct.Load() != 0 {
		t.Errorf("the program got %d events in batches and %d one by one, want 10 and 0", batched.Load(), direct.Load())
	}
	if n := svc.callCount("Unsubscribe"); n != 1 {
		t.Errorf("the program left the bus %d times, want 1", n)
	}
}

// TestRunProgramLeavesNothingRunning: when the program ends on its own,
// its context still live, nothing runProgram started keeps running: not
// the sender, and not the watcher of the context.
func TestRunProgramLeavesNothingRunning(t *testing.T) {
	before := runtime.NumGoroutine()
	svc := newFakeService()
	quit := tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
		if _, ok := msg.(eventBatchMsg); ok {
			return tea.QuitMsg{}
		}
		return msg
	})
	handlers, cancel, done := startProgram(t, svc, quit)
	defer cancel()
	handlers[0](toolCall("opus"))
	ended(t, done)
	// The loads the program started when it opened may still be on their
	// way out; they end once they see the program gone.
	after := runtime.NumGoroutine()
	for deadline := time.Now().Add(5 * time.Second); after > before && time.Now().Before(deadline); after = runtime.NumGoroutine() {
		time.Sleep(10 * time.Millisecond)
	}
	if after > before {
		t.Errorf("%d goroutines run after the program ended, %d before it started", after, before)
	}
}
