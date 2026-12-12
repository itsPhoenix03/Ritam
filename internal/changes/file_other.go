//go:build !windows

package changes

import (
	"io/fs"
	"syscall"
)

// openNoWait opens a pipe without waiting for a writer: one an agent put
// where a file was would otherwise hang the store or the scan.
const openNoWait = syscall.O_NONBLOCK

// fileLike is whether a path with mode m is read as a file: only a regular
// file is, never a pipe, socket or device.
func fileLike(m fs.FileMode) bool {
	return m.IsRegular()
}
