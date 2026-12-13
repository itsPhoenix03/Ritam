//go:build windows

package review

import "io/fs"

// openNoWait adds nothing on Windows: a pipe there is not a file in a
// folder, so opening a path never waits for a writer.
const openNoWait = 0

// fileLike is whether an entry of mode m is read as a file. Windows reports
// a file that is a reparse point other than a link (a cloud file's
// placeholder, for one) as irregular, yet it reads as a file; a link out of
// the workspace is refused before this, by the os.Root.
func fileLike(m fs.FileMode) bool { return m.IsRegular() || m.Type() == fs.ModeIrregular }
