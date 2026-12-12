//go:build !windows

package sandbox

// platformVerb runs the fake shell's commands that exist only on some
// platforms; there are none here.
func platformVerb(verb, rest string) (int, bool) { return 0, false }
