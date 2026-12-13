package verify

import "slices"

// Watches is what a verification command's paths say of a changed file:
// whether a change to rel, slash-separated and relative to the workspace,
// is one the command verifies. It is nil when globs is empty, and the
// command then verifies a change to any file. The globs are those of the
// review rules (matchGlob); one that could name something outside the
// workspace matches nothing.
func Watches(globs []string) func(rel string) bool {
	if len(globs) == 0 {
		return nil
	}
	globs = slices.Clone(globs)
	return func(rel string) bool {
		for _, g := range globs {
			if matchGlob(g, rel) {
				return true
			}
		}
		return false
	}
}
