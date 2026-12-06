//go:build windows

package core

import (
	"os"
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
