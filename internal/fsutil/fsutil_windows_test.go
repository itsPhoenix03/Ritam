package fsutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestWriteAtomicWaitsForAReaderToLetGo: on Windows the rename over a file
// another process has open fails at once with "Access is denied". The
// reader here stands for another ritam's os.ReadFile, an indexer or a virus
// scanner, all of which let go within moments.
func TestWriteAtomicWaitsForAReaderToLetGo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spend.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = f.Close()
	}()
	if err := WriteAtomic(path, []byte("new")); err != nil {
		t.Fatalf("a reader that lets go within moments must not fail the write: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "new" {
		t.Errorf("the file holds %q", data)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Errorf("no temporary file is left behind: %v", left)
	}
}

// TestWriteAtomicGivesUpOnAReaderThatHoldsOn: the wait for a reader is
// short, and what is returned then is Windows' own refusal.
func TestWriteAtomicGivesUpOnAReaderThatHoldsOn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spend.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	start := time.Now()
	err = WriteAtomic(path, []byte("new"))
	took := time.Since(start)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("the write must fail with Windows' refusal, got %v", err)
	}
	if took < 900*time.Millisecond || took > 3*time.Second {
		t.Errorf("the reader must be waited for about a second, not %s", took)
	}
	if data, _ := os.ReadFile(path); string(data) != "old" {
		t.Errorf("the file holds %q", data)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Errorf("no temporary file is left behind: %v", left)
	}
}

// TestSetAsideWaitsForAReaderToLetGo: moving a file someone has open is
// refused as a sharing violation, which is waited out the same way.
func TestSetAsideWaitsForAReaderToLetGo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(path, []byte("torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, func() { _ = f.Close() })

	kept, err := SetAside(path)
	if err != nil {
		t.Fatalf("a reader that lets go within moments must not stop the move: %v", err)
	}
	if data, _ := os.ReadFile(kept); string(data) != "torn" {
		t.Errorf("the file kept aside holds %q", data)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("nothing is left at the old name: %v", err)
	}
}
