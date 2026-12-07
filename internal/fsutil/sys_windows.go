//go:build windows

package fsutil

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// inUse reports whether err is Windows refusing to rename, replace or
// remove a file because another process has it open: a sharing violation
// for the file being moved or removed, "Access is denied" for the one being
// replaced. The second is also Windows' answer to a real refusal, which
// RetryInUse then returns a second late.
func inUse(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// tryLock takes an exclusive, non-blocking lock on f, the same way the
// database lock does. Windows drops it when the handle closes, including
// when the process dies.
func tryLock(f *os.File) error {
	ol := windows.Overlapped{OffsetHigh: 1}
	return windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
}

// SyncDir does nothing on Windows: a folder cannot be opened for flushing
// there, and NTFS journals the rename itself.
func SyncDir(string) {}
