//go:build windows

package proc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestAFailedJobObjectStopsTheRun: a program that could not be put in its
// job object was resumed anyway and ran outside it, so what it left running
// outlived the run and the caller's check, and nothing said so. It must
// never run.
func TestAFailedJobObjectStopsTheRun(t *testing.T) {
	// The refusal comes late, as it may on a loaded machine: started
	// suspended, the program has not run meanwhile.
	assignToJob = func(windows.Handle, windows.Handle) error {
		time.Sleep(500 * time.Millisecond)
		return windows.ERROR_ACCESS_DENIED
	}
	t.Cleanup(func() { assignToJob = windows.AssignProcessToJobObject })
	marker := filepath.Join(t.TempDir(), "it ran")
	start := time.Now()
	res, err := Run(context.Background(), helperCommand(t, "touch", 30*time.Second, marker))
	if err == nil || !strings.Contains(err.Error(), "job object") {
		t.Errorf("the run stops, saying why: %v", err)
	}
	if res != nil {
		t.Errorf("a program that never ran has no result: %+v", res)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s: the refused program was left suspended until the deadline, not killed", d)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the program ran outside its job object")
	}
}
