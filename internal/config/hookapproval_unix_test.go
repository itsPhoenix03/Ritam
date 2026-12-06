//go:build !windows

package config

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// lockOut makes the file at path unreadable until the test ends, or skips
// the test where permissions do not stop this user reading it (root).
func lockOut(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	if f, err := os.Open(path); err == nil {
		_ = f.Close()
		t.Skip("permissions do not stop this user reading a file")
	}
}

// TestAPipeInTheHooksFolderNeverHangsTheCheck: the folder is read before
// every tool call, and a pipe opened for reading waits for a writer, so a
// pipe put there is refused at once rather than read.
func TestAPipeInTheHooksFolderNeverHangsTheCheck(t *testing.T) {
	root, dir, write := hooksFolder(t)
	write("check.py", "pass\n")
	if err := syscall.Mkfifo(filepath.Join(dir, "util.py"), 0o600); err != nil {
		t.Skipf("no pipes here: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := PinHook(checkHook, root)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a pipe in the hooks folder cannot be pinned")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a pipe in the hooks folder hung the check")
	}
}
