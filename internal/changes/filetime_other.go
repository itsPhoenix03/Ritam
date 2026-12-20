//go:build !windows

package changes

import (
	"os"
	"time"
)

// setModTime leaves the time to be set by name, through the lanes' root,
// which costs little here, and with nanoseconds, which the calls that
// take a descriptor do not all keep.
func setModTime(*os.File, time.Time) (bool, error) { return false, nil }
