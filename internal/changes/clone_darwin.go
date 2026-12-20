package changes

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// cloneFile makes name in the lane a copy-on-write clone of src
// (fclonefileat): a file of its own that shares src's blocks until either
// is written, on APFS. It is never a hard link. The clone is made in the
// folder opened through the lane, so it cannot land outside it. On failure
// nothing is left at name.
var cloneFile = func(lane *os.Root, name string, src *os.File) error {
	dir, err := lane.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer dir.Close()
	err = unix.Fclonefileat(int(src.Fd()), int(dir.Fd()), filepath.Base(name), unix.CLONE_NOFOLLOW)
	if err != nil {
		_ = lane.Remove(name)
	}
	return err
}
