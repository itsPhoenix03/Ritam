package changecheck

import (
	"context"
	"maps"
	"slices"
	"strings"

	"ritam/internal/domain"
)

// CheckMarkers is the id of the check for merge conflict markers.
const CheckMarkers = "CC-MARKERS"

// conflictMarker reports whether a line, without its ending, is one of
// the markers git writes around a conflict: <<<<<<<, ||||||| and >>>>>>>,
// alone or before a space and a label; and whether it is the =======
// between the two sides, which also underlines a heading in Markdown and
// reStructuredText.
func conflictMarker(line string) (marker, separator bool) {
	for _, m := range []string{"<<<<<<<", "|||||||", ">>>>>>>"} {
		if line == m || strings.HasPrefix(line, m+" ") {
			return true, false
		}
	}
	return false, line == "======="
}

// Markers is CC-MARKERS: conflict markers in lines the change added, a
// merge left unresolved, which breaks the build or, worse, does not
// (harmful). Only added lines count, so a file that held one already is
// not the change's doing; and ======= alone, with no other marker added
// in the file, is a heading's underline, not a conflict. A file is one
// finding, on its first marker's line, naming the others.
type Markers struct{}

// ID is CheckMarkers.
func (Markers) ID() string { return CheckMarkers }

// Run checks each added line.
func (Markers) Run(_ context.Context, in Input, hunks []Hunk) []domain.ChangeFinding {
	var out []domain.ChangeFinding
	paths := byPath(hunks)
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		var lines []int
		markers := false
		for _, h := range paths[p] {
			for i, l := range h.Added {
				marker, separator := conflictMarker(trimEOL(l))
				if marker || separator {
					lines = append(lines, h.NewLine+i)
				}
				markers = markers || marker
			}
		}
		if markers {
			out = append(out, domain.ChangeFinding{Severity: domain.SeverityHarmful, Path: p, Line: slices.Min(lines),
				Message: "Adds merge conflict markers" + lineList(lines) + ": a merge was left unresolved."})
		}
	}
	return out
}
