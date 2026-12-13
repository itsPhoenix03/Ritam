package verify

import (
	"path"
	"runtime"
	"strings"
)

// matchGlob reports whether rel, a slash-separated path relative to the
// root, matches pattern, a glob relative to the root in the syntax the
// review rules use: "**" any number of folders, "*" anything within one
// name, "?" one character, "[...]" one of a set. Names are compared without
// regard to case where the file system usually ignores it. A pattern that
// could name something outside the root (an absolute path, a ".." name)
// matches nothing.
func matchGlob(pattern, rel string) bool {
	if !relativeGlob(pattern) {
		return false
	}
	if caseless() {
		pattern, rel = strings.ToLower(pattern), strings.ToLower(rel)
	}
	return matchSegments(strings.Split(strings.Trim(pattern, "/"), "/"), strings.Split(strings.Trim(rel, "/"), "/"))
}

func matchSegments(ps, xs []string) bool {
	for len(ps) > 0 {
		if ps[0] == "**" {
			for i := 0; i <= len(xs); i++ {
				if matchSegments(ps[1:], xs[i:]) {
					return true
				}
			}
			return false
		}
		if len(xs) == 0 {
			return false
		}
		if ok, _ := path.Match(ps[0], xs[0]); !ok {
			return false
		}
		ps, xs = ps[1:], xs[1:]
	}
	return len(xs) == 0
}

// relativeGlob reports whether pattern stays inside the root it is
// relative to: not absolute, no drive, no home, no ".." name.
func relativeGlob(pattern string) bool {
	p := strings.ReplaceAll(pattern, `\`, "/")
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || len(p) >= 2 && p[1] == ':' {
		return false
	}
	for _, name := range strings.Split(p, "/") {
		if name == ".." {
			return false
		}
	}
	return true
}

// globFolder is the folder a glob's matches all lie in: its names before
// the first one with a wildcard, slash-separated; "." when the first name
// has one.
func globFolder(pattern string) string {
	names := strings.Split(strings.Trim(strings.ReplaceAll(pattern, `\`, "/"), "/"), "/")
	var fixed []string
	for _, n := range names[:len(names)-1] {
		if strings.ContainsAny(n, "*?[") {
			break
		}
		fixed = append(fixed, n)
	}
	if len(fixed) == 0 {
		return "."
	}
	return strings.Join(fixed, "/")
}

// caseless reports whether file names are compared without regard to case:
// on Windows, and on macOS's default volumes.
func caseless() bool { return runtime.GOOS == "windows" || runtime.GOOS == "darwin" }
