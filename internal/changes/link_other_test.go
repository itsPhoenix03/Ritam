//go:build !windows

package changes

import (
	"os"
	"testing"
)

// linkFolder makes link a symbolic link to the folder target.
func linkFolder(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
