//go:build windows

package core

import "io/fs"

// openNoWait adds nothing on Windows: a pipe there is not a file in a
// folder, so opening a path never waits for a writer.
const openNoWait = 0

// fileLike is whether a path with mode m is read as a file. Windows reports
// a file that is a reparse point other than a link (a cloud file's
// placeholder, for one) as irregular, yet it reads as a file; links are told
// apart before this (linkTarget).
func fileLike(m fs.FileMode) bool {
	return m.IsRegular() || m.Type() == fs.ModeIrregular
}
