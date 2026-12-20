//go:build !linux && !darwin && !windows

package changes

import "os"

// cloneFile is nil where no clone is built: every file is copied.
var cloneFile func(lane *os.Root, name string, src *os.File) error
