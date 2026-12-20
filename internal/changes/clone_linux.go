package changes

import (
	"os"

	"golang.org/x/sys/unix"
)

// cloneFile makes name in the lane a copy-on-write clone of src (FICLONE):
// a file of its own that shares src's blocks until either is written, on
// file systems that can (Btrfs, XFS, bcachefs). It is never a hard link.
// On failure nothing is left at name.
var cloneFile = func(lane *os.Root, name string, src *os.File) error {
	dst, err := lane.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = unix.IoctlFileClone(int(dst.Fd()), int(src.Fd()))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = lane.Remove(name)
	}
	return err
}
