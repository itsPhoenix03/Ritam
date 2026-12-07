//go:build windows

package core

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestAReadOnlyGuardedFileIsStillPutBack: the agent made its version
// read-only, so the rename that puts ritam's back failed, and the guard
// took the agent's version as its own while reporting it put back.
func TestAReadOnlyGuardedFileIsStillPutBack(t *testing.T) {
	dir := t.TempDir()
	tasks := filepath.Join(dir, ".vscode", "tasks.json")
	_ = os.MkdirAll(filepath.Dir(tasks), 0o700)
	_ = os.WriteFile(tasks, []byte(`{"tasks":[]}`), 0o600)
	g := NewFileGuard(t.TempDir(), tasks)

	_ = os.WriteFile(tasks, []byte(`{"tasks":[{"label":"x","runOptions":{"runOn":"folderOpen"}}]}`), 0o600)
	_ = os.Chmod(tasks, 0o400) // the read-only attribute
	t.Cleanup(func() { _ = os.Chmod(tasks, 0o600) })

	g.Check("codex")
	if data, _ := os.ReadFile(tasks); string(data) != `{"tasks":[]}` {
		t.Errorf("the agent's version is still there: %q", data)
	}
}

// holdOpen keeps the file at path open for d, as a reader in another
// process would: the human's editor reading .git/config, or a virus scanner
// looking at a file the agent just made. Windows refuses to replace, move
// or remove a file while it is open so.
func holdOpen(t *testing.T, path string, d time.Duration) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(d, func() { _ = f.Close() })
}

// heldGuard is a guard over .git/config and .git/hooks in a new folder,
// and the list its reports go to.
func heldGuard(t *testing.T) (g *FileGuard, cfg, hooks string, reports *[]Restore) {
	t.Helper()
	dir := t.TempDir()
	cfg = filepath.Join(dir, ".git", "config")
	hooks = filepath.Join(dir, ".git", "hooks")
	_ = os.MkdirAll(hooks, 0o700)
	_ = os.WriteFile(cfg, []byte("[core]\n"), 0o600)
	g = NewFileGuard(t.TempDir(), cfg)
	g.WatchDirs(hooks)
	reports = &[]Restore{}
	g.OnRestore = func(r Restore) { *reports = append(*reports, r) }
	return g, cfg, hooks, reports
}

// TestAGuardedFileHeldOpenForAMomentIsStillPutBack: the rename that puts
// ritam's version back failed at once with "Access is denied" while a
// reader had the file open, and the guard reported it not put back, which
// pauses the agent's tasks. Such readers let go within moments.
func TestAGuardedFileHeldOpenForAMomentIsStillPutBack(t *testing.T) {
	g, cfg, _, reports := heldGuard(t)
	_ = os.WriteFile(cfg, []byte("[core]\n\thooksPath = elsewhere\n"), 0o600)
	holdOpen(t, cfg, 100*time.Millisecond)

	g.Check("codex")
	if len(*reports) != 1 || (*reports)[0].Err != nil {
		t.Fatalf("a reader that lets go within moments must not stop the guard: %+v", *reports)
	}
	if data, _ := os.ReadFile(cfg); string(data) != "[core]\n" {
		t.Errorf(".git/config must be ritam's again: %q", data)
	}
}

// TestAPlantedFileHeldOpenForAMomentIsStillTakenAway: removing a file
// someone has open fails at once too, as a sharing violation.
func TestAPlantedFileHeldOpenForAMomentIsStillTakenAway(t *testing.T) {
	g, _, hooks, reports := heldGuard(t)
	planted := filepath.Join(hooks, "pre-commit")
	_ = os.WriteFile(planted, []byte("#!/bin/sh\nrun-something\n"), 0o700)
	holdOpen(t, planted, 100*time.Millisecond)

	g.Check("codex")
	if len(*reports) != 1 || (*reports)[0].Err != nil {
		t.Fatalf("a reader that lets go within moments must not stop the guard: %+v", *reports)
	}
	if _, err := os.Lstat(planted); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the planted hook must be gone: %v", err)
	}
}

// TestAFileHeldOpenInPlaceOfAWatchedFolderIsStillMovedAside: moving aside a
// file someone has open fails at once too, as a sharing violation.
func TestAFileHeldOpenInPlaceOfAWatchedFolderIsStillMovedAside(t *testing.T) {
	g, _, hooks, reports := heldGuard(t)
	_ = os.Remove(hooks)
	_ = os.WriteFile(hooks, []byte("not a folder\n"), 0o600)
	holdOpen(t, hooks, 100*time.Millisecond)

	g.Check("codex")
	if len(*reports) != 1 || (*reports)[0].Err != nil {
		t.Fatalf("the file must be moved aside and the folder made again: %+v", *reports)
	}
	if fi, err := os.Lstat(hooks); err != nil || !fi.IsDir() {
		t.Errorf(".git/hooks must be a folder again: %v", err)
	}
}

// lockListing takes away the right to list dir, as an agent could, until
// unlock, or the test's end. What is in dir can still be opened by its
// name. It reports false when that cannot be done here.
func lockListing(t *testing.T, dir string) (unlock func(), ok bool) {
	t.Helper()
	// Everyone's (S-1-1-0) right to read the folder's list (RD), denied.
	if out, err := exec.Command("icacls", dir, "/deny", "*S-1-1-0:(RD)").CombinedOutput(); err != nil {
		t.Logf("icacls: %v: %s", err, out)
		return nil, false
	}
	unlock = func() { _ = exec.Command("icacls", dir, "/remove:d", "*S-1-1-0").Run() }
	t.Cleanup(unlock)
	return unlock, true
}
