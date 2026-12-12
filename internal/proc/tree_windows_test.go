//go:build windows

package proc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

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

// TestInJobConfinesTheProgramBeforeItRuns: the job a confinement is given
// is the program's own, and limits set on it hold from the program's first
// instruction: with one active process allowed, the program cannot start
// the child it starts at once.
func TestInJobConfinesTheProgramBeforeItRuns(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "child-ran")
	c := helperCommand(t, "spawner", 30*time.Second, marker)
	c.Confine = &Confinement{InJob: func(job uintptr) error {
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
			BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
				LimitFlags:         windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS,
				ActiveProcessLimit: 1,
			},
		}
		_, err := windows.SetInformationJobObject(windows.Handle(job), windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
		return err
	}}
	res, err := Run(context.Background(), c)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 4 {
		t.Errorf("the helper could not start its child (exit 4): %+v, %v", res, err)
	}
}

// TestAFailedInJobStopsTheRun: a program whose job could not be confined
// never runs, and the error says why.
func TestAFailedInJobStopsTheRun(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "it ran")
	c := helperCommand(t, "touch", 30*time.Second, marker)
	c.Confine = &Confinement{InJob: func(uintptr) error { return windows.ERROR_ACCESS_DENIED }}
	res, err := Run(context.Background(), c)
	if res != nil || err == nil || !strings.Contains(err.Error(), "confine") {
		t.Errorf("want no result and the reason, got %+v, %v", res, err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the program ran although its job could not be confined")
	}
}
