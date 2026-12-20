//go:build linux || darwin

package changes

import "golang.org/x/sys/unix"

// freeSpace reports the bytes free to this user on the volume holding dir:
// the blocks not reserved for the system.
func freeSpace(dir string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
