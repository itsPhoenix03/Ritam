//go:build windows

package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestAFailedJobObjectStopsTheTurn: a CLI that could not be put in its job
// object was resumed anyway and ran outside it, so what it left running
// outlived the turn and the guard's check, and nothing said so. It must
// never run.
func TestAFailedJobObjectStopsTheTurn(t *testing.T) {
	assignToJob = func(windows.Handle, windows.Handle) error { return windows.ERROR_ACCESS_DENIED }
	t.Cleanup(func() { assignToJob = windows.AssignProcessToJobObject })
	r := helperRunner(t, 30*time.Second)
	start := time.Now()
	res, err := r.RunStreaming(context.Background(), []string{"echo", "it ran"}, "", nil)
	if err == nil || !strings.Contains(err.Error(), "job object") {
		t.Errorf("the turn stops, saying why: %v", err)
	}
	if res != nil && res.Stdout != "" {
		t.Errorf("the CLI must never run: %q", res.Stdout)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s: the refused CLI was left suspended until the deadline, not killed", d)
	}
}
