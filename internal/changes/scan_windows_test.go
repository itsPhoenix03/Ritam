package changes

import (
	"context"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// TestScanFailsOnAFileItCannotRead: a file another program holds open
// without sharing cannot be hashed. After waiting a moment for it, the
// snapshot fails rather than leave a gap where a change could hide.
func TestScanFailsOnAFileItCannotRead(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "a", "locked.db": "data"})
	name, err := windows.UTF16PtrFromString(filepath.Join(root, "locked.db"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Scan(context.Background(), root, ScanOptions{})
	_ = windows.CloseHandle(h)
	if err == nil {
		t.Error("a file that cannot be read fails the snapshot")
	}
	if m, err := Scan(context.Background(), root, ScanOptions{}); err != nil || len(m.Entries) != 2 {
		t.Errorf("once it is let go the snapshot succeeds: %v", err)
	}
}
