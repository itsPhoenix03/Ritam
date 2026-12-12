package changes

import (
	"path"
	"strings"
)

// The subset of .gitignore that snapshots apply: a .gitignore file in any
// folder; blank lines and # comments; ! to negate; a trailing / for folders
// only; a / at the start or in the middle to anchor a pattern to the file's
// folder; *, ?, [...] and **. A backslash escapes the character after it
// (\#, \!, a trailing "\ "). Not read: .git/info/exclude, the user's global
// excludes file, and git's core.ignoreCase. Patterns match case-sensitively
// everywhere, so on Windows a pattern written in other case than the file
// ignores less, never more.

// ignoreFile is the name of the files the rules are read from.
const ignoreFile = ".gitignore"

// maxIgnoreBytes bounds the .gitignore files read. The rules of a larger
// one are not applied at all: a file an agent wrote could otherwise take
// the memory and the time of every snapshot, and applying none of its
// rules leaves out less, never more.
const maxIgnoreBytes = 256 << 10

// ignoreRule is one pattern line of a .gitignore file.
type ignoreRule struct {
	names    []string // the pattern, split at "/"
	negate   bool     // "!": what matches is not ignored
	dirOnly  bool     // a trailing "/": matches folders only
	anchored bool     // a "/" at the start or in the middle
}

// ignoreRules are the rules of the .gitignore files met so far, by the
// folder that holds each, "." for the root.
type ignoreRules map[string][]ignoreRule

func parseIgnore(data []byte) []ignoreRule {
	var rules []ignoreRule
	for line := range strings.SplitSeq(string(data), "\n") {
		if r, ok := parseIgnoreLine(strings.TrimSuffix(line, "\r")); ok {
			rules = append(rules, r)
		}
	}
	return rules
}

func parseIgnoreLine(line string) (ignoreRule, bool) {
	line = trimUnescapedSpaces(line)
	if line == "" || line[0] == '#' {
		return ignoreRule{}, false
	}
	var r ignoreRule
	if line[0] == '!' {
		r.negate, line = true, line[1:]
	}
	if strings.HasSuffix(line, "/") {
		r.dirOnly, line = true, strings.TrimSuffix(line, "/")
	}
	r.anchored = strings.Contains(line, "/")
	line = strings.TrimPrefix(line, "/")
	if line == "" {
		return ignoreRule{}, false
	}
	r.names = strings.Split(line, "/")
	return r, true
}

// trimUnescapedSpaces drops trailing spaces, but keeps one that a
// backslash escapes.
func trimUnescapedSpaces(s string) string {
	end := len(s)
	for end > 0 && s[end-1] == ' ' && !(end >= 2 && s[end-2] == '\\') {
		end--
	}
	return s[:end]
}

// ignored reports whether the entry at rel (a folder when dir is set) is
// ignored. The .gitignore files are asked from the entry's own folder up to
// the root, and within each the last rule that matches decides, so a rule
// in a deeper file overrides one above it, and a later rule an earlier one.
func (ig ignoreRules) ignored(rel string, dir bool) bool {
	for at := path.Dir(rel); ; at = path.Dir(at) {
		if rules := ig[at]; len(rules) > 0 {
			sub := rel
			if at != "." {
				sub = rel[len(at)+1:]
			}
			for i := len(rules) - 1; i >= 0; i-- {
				if rules[i].match(sub, dir) {
					return !rules[i].negate
				}
			}
		}
		if at == "." {
			return false
		}
	}
}

// match reports whether the rule matches rel, relative to the folder of
// the rule's .gitignore file. A pattern with no "/" other than a trailing
// one matches a name at any depth; an anchored one matches the whole path.
func (r ignoreRule) match(rel string, dir bool) bool {
	if r.dirOnly && !dir {
		return false
	}
	if !r.anchored {
		return matchName(r.names[0], path.Base(rel))
	}
	return matchNames(r.names, strings.Split(rel, "/"))
}

// matchNames matches a pattern's names against a path's. "**" stands for
// any number of names, none included, except at the end, where it stands
// for one or more: "abc/**" is everything inside abc, not abc itself. It
// works from the end of the pattern with a row per pattern name, so a
// pattern with many "**" costs pattern length times path length, not more.
func matchNames(pattern, names []string) bool {
	// next[j] reports whether pattern[i+1:] matches names[j:].
	next := make([]bool, len(names)+1)
	next[len(names)] = true
	for i := len(pattern) - 1; i >= 0; i-- {
		cur := make([]bool, len(names)+1)
		for j := len(names); j >= 0; j-- {
			switch {
			case pattern[i] == "**" && i == len(pattern)-1:
				cur[j] = j < len(names)
			case pattern[i] == "**":
				cur[j] = next[j] || j < len(names) && cur[j+1]
			default:
				cur[j] = j < len(names) && next[j+1] && matchName(pattern[i], names[j])
			}
		}
		next = cur
	}
	return next[0]
}

// matchName matches one name with *, ? and [...], git's "[!...]" written
// as path.Match's "[^...]". A malformed pattern matches nothing.
func matchName(pattern, name string) bool {
	ok, err := path.Match(strings.ReplaceAll(pattern, "[!", "[^"), name)
	return err == nil && ok
}
