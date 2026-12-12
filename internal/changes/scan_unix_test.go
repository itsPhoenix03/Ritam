//go:build !windows

package changes

import (
	"context"
	"io/fs"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestScanDoesNotOpenAPipe: a named pipe in the tree is recorded as one,
// with no hash, and the snapshot does not wait for a writer that never
// comes.
func TestScanDoesNotOpenAPipe(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "a"})
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m, err := Scan(ctx, root, ScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if e := m.Entries["pipe"]; e.Mode&fs.ModeNamedPipe == 0 || e.Hash != "" {
		t.Errorf("the pipe is recorded, unread: %+v", e)
	}
}
