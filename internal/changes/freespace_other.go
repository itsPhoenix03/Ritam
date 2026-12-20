//go:build !windows && !linux && !darwin

package changes

import "errors"

// freeSpace cannot tell the free space here, so no lane is made: one that
// filled the disk would stop the workspace's own work too.
func freeSpace(string) (uint64, error) {
	return 0, errors.New("the free disk space cannot be read on this system")
}
