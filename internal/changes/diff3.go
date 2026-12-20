package changes

import (
	"fmt"
	"slices"
)

// Conflict is one stretch of lines that both sides of a three-way merge
// changed, each in its own way. The lines are as they were split, line
// endings on.
type Conflict struct {
	// BaseStart is the index in base of the first line of the stretch;
	// when Base is empty both sides added lines there, before that line.
	BaseStart int
	// At is the index in the merged lines where the stretch would go:
	// the merge leaves it out, and whoever shows the conflict puts its
	// sides there.
	At                 int
	Base, Ours, Theirs []string
}

// Where says where in base the conflict is, as a person counts lines:
// "lines 3-5" or "line 3" for lines both sides changed, and "after line 4"
// or "at the start" for lines both added at one place.
func (c Conflict) Where() string {
	switch n := len(c.Base); {
	case n == 0 && c.BaseStart == 0:
		return "at the start"
	case n == 0:
		return fmt.Sprintf("after line %d", c.BaseStart)
	case n == 1:
		return fmt.Sprintf("line %d", c.BaseStart+1)
	default:
		return fmt.Sprintf("lines %d-%d", c.BaseStart+1, c.BaseStart+n)
	}
}

// Merge3 merges two versions of a text, ours and theirs, that each began as
// base: diff3, over the line matchings Diff finds between base and each
// side. A line of base matched on both sides, at the place each side has
// reached, is stable; the runs between stable lines are chunks, and each
// chunk takes the side that changed it, either side when both changed it
// alike, or is a conflict when both changed it differently. A conflict is
// never resolved: its lines are left out of merged and described in
// conflicts, and a merge with any is not to be written anywhere as it is.
//
// Lines are compared by their exact bytes, line endings included, so every
// line of the result is one of the inputs' as it was: the merge keeps each
// side's line endings, and a side that changed only a line's ending changed
// that line.
func Merge3(base, ours, theirs []string) (merged []string, conflicts []Conflict) {
	mA := matches(base, ours)
	mB := matches(base, theirs)
	i, j, k := 0, 0, 0
	for i < len(base) || j < len(ours) || k < len(theirs) {
		// A stable line where both sides have got to: keep it and go on.
		if i < len(base) && mA[i] == j && mB[i] == k {
			merged = append(merged, base[i])
			i, j, k = i+1, j+1, k+1
			continue
		}
		// The chunk runs to the next line of base that both sides kept,
		// or to the end of all three.
		next, endA, endB := len(base), len(ours), len(theirs)
		for n := i; n < len(base); n++ {
			if mA[n] >= 0 && mB[n] >= 0 {
				next, endA, endB = n, mA[n], mB[n]
				break
			}
		}
		b, o, t := base[i:next], ours[j:endA], theirs[k:endB]
		switch {
		case slices.Equal(o, b):
			merged = append(merged, t...)
		case slices.Equal(t, b):
			merged = append(merged, o...)
		case slices.Equal(o, t):
			merged = append(merged, o...)
		default:
			conflicts = append(conflicts, Conflict{BaseStart: i, At: len(merged),
				Base: slices.Clone(b), Ours: slices.Clone(o), Theirs: slices.Clone(t)})
		}
		i, j, k = next, endA, endB
	}
	return merged, conflicts
}

// matches is, for each line of a, the line of b Diff keeps it as, or -1
// when the diff removes it. The kept lines are in order on both sides.
func matches(a, b []string) []int {
	m := make([]int, len(a))
	for i := range m {
		m[i] = -1
	}
	for _, op := range Diff(a, b) {
		if op.Kind != OpEqual {
			continue
		}
		for n := 0; n < op.A1-op.A0; n++ {
			m[op.A0+n] = op.B0 + n
		}
	}
	return m
}
