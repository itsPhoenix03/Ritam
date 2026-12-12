//go:build !windows

package sandbox

import "os"

// makeLink makes link point at the folder target.
func makeLink(link, target string) error { return os.Symlink(target, link) }
