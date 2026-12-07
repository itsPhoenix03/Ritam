//go:build windows

package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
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
