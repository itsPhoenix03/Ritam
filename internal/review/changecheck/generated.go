package changecheck

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"ritam/internal/domain"
)

// CheckGenerated is the id of the check on generated and vendored files.
const CheckGenerated = "CC-GENERATED"

// generatedRe is how a generated file says it is one: Go's "Code generated
// ... DO NOT EDIT." line, in any language's comment, or @generated.
var generatedRe = regexp.MustCompile(`Code generated .*DO NOT EDIT|@generated\b`)

// The header of a file is where a generator says so: its first lines.
const (
	headerLines = 50
	headerBytes = 8 << 10
)

// vendorDirs are the folders that hold code copied from elsewhere.
var vendorDirs = []string{"vendor", "third_party"}

// Generated is CC-GENERATED: an edit to a generated file, which its header
// says it is, or any change in a vendored folder (vendor/, third_party/, at
// any depth). Neither is written by hand: a generated file is made again
// from its source, losing the edit, and vendored code comes from its
// upstream. A reviewer must look (suspicious). A vendored folder is one
// finding however many of its files changed.
type Generated struct{}

// ID is CheckGenerated.
func (Generated) ID() string { return CheckGenerated }

// Run reads the header of each modified text file's old content, and
// groups the paths in vendored folders. A file whose old content cannot be
// read is Run's own finding already (CC-READ); one that is not text, or of
// which no copy was kept, has no header to read.
func (Generated) Run(_ context.Context, in Input, hunks []Hunk) []domain.ChangeFinding {
	var out []domain.ChangeFinding
	paths := byPath(hunks)
	vendored := map[string]int{}
	for _, f := range sortedFiles(in.CS.Files) {
		root := vendorRoot(f.Path)
		if root == "" && f.Op == domain.FileRenamed {
			root = vendorRoot(f.OldPath)
		}
		if root != "" {
			vendored[root]++
		}
		if f.Op != domain.FileModified || !textual(f) {
			continue
		}
		old, err := read(in.Open, f.OldHash, f.OldSize)
		if err != nil || !generatedRe.Match(header(old)) {
			continue
		}
		line := 0
		if hs := paths[f.Path]; len(hs) > 0 {
			line = hs[0].NewLine
		}
		out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: f.Path, Line: line,
			Message: "Edits a generated file: it is made again from its source, which loses the edit, so the " +
				"change belongs in the source or the generator."})
	}
	for _, root := range slices.Sorted(maps.Keys(vendored)) {
		what := "a file"
		if n := vendored[root]; n > 1 {
			what = fmt.Sprintf("%d files", n)
		}
		out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: root + "/",
			Message: "Changes " + what + " of a vendored folder, code copied from elsewhere, which should come " +
				"from its upstream instead."})
	}
	return out
}

// header is the start of a content, where a generator marks it.
func header(data []byte) []byte {
	data = data[:min(len(data), headerBytes)]
	n := 0
	for i, c := range data {
		if c == '\n' {
			if n++; n == headerLines {
				return data[:i]
			}
		}
	}
	return data
}

// vendorRoot is the vendored folder a path lies in, up to and including
// the folder's name, "" when it lies in none. Only folders count: a file
// named vendor is no vendored code.
func vendorRoot(p string) string {
	if p == "" {
		return ""
	}
	parts := strings.Split(p, "/")
	for i, part := range parts[:len(parts)-1] {
		if slices.Contains(vendorDirs, part) {
			return strings.Join(parts[:i+1], "/")
		}
	}
	return ""
}
