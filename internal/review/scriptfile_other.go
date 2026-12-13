//go:build !windows

package review

import (
	"io/fs"
	"syscall"
)

// openNoWait opens a pipe without waiting for a writer: one an agent puts
// in a makefile's place would otherwise hang the review of the call.
const openNoWait = syscall.O_NONBLOCK

// fileLike is whether an entry of mode m is read as a file: only a regular
// file is, never a pipe, socket or device.
func fileLike(m fs.FileMode) bool { return m.IsRegular() }
