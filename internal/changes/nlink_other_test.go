//go:build !windows

package changes

import (
	"os"
	"syscall"
	"testing"
)

// linkCount is the number of names the file at path has: more than one is
// a hard link.
func linkCount(t *testing.T, path string) uint64 {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no link count for %s", path)
	}
	return uint64(st.Nlink)
}
