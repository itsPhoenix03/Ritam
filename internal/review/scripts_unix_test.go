//go:build !windows

package review

import (
	"errors"
	"io/fs"
	"path/filepath"
	"syscall"
	"testing"
)

// TestAPipeNamedAsTheMakefileDoesNotHang: a FIFO an agent puts where the
// makefile goes is refused at once, without waiting for a writer, and
// is no missing file either.
func TestAPipeNamedAsTheMakefileDoesNotHang(t *testing.T) {
	ws := t.TempDir()
	fifo := filepath.Join(ws, "Makefile")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("no FIFO made: %v", err)
	}
	err := waitRead(t, ScriptReader(ws), filepath.ToSlash(fifo))
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a FIFO: %v", err)
	}
}
