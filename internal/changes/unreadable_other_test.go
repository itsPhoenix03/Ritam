//go:build !windows

package changes

import (
	"os"
	"testing"
)

// holdUnreadable takes away every permission on path, so a snapshot cannot
// read it, until the returned function gives them back. A user the
// permissions do not stop (root) cannot run the test.
func holdUnreadable(t *testing.T, path string) func() {
	t.Helper()
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(path); err == nil {
		_ = f.Close()
		_ = os.Chmod(path, 0o600)
		t.Skip("permissions do not stop this user from reading")
	}
	return func() { _ = os.Chmod(path, 0o600) }
}
