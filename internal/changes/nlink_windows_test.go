package changes

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// linkCount is the number of names the file at path has: more than one is
// a hard link.
func linkCount(t *testing.T, path string) uint64 {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		t.Fatal(err)
	}
	return uint64(info.NumberOfLinks)
}
