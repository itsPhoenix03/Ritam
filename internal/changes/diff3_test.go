package changes

import (
	"slices"
	"strings"
	"testing"
)

// text3 splits text written with "|" between lines into lines that end in
// "\n", the last one included, so a vector reads on one line.
func text3(s string) []string {
	if s == "" {
		return nil
	}
	return SplitLines([]byte(strings.ReplaceAll(s, "|", "\n") + "\n"))
}

func TestMerge3Vectors(t *testing.T) {
	type conflict struct {
		baseStart, at      int
		base, ours, theirs string
	}
	cases := []struct {
		name               string
		base, ours, theirs []string
		want               []string
		conflicts          []conflict
	}{
		{name: "only theirs changed",
			base: text3("a|b|c"), ours: text3("a|b|c"), theirs: text3("a|B|c"),
			want: text3("a|B|c")},
		{name: "only ours changed",
			base: text3("a|b|c"), ours: text3("a|b|C|d"), theirs: text3("a|b|c"),
			want: text3("a|b|C|d")},
		{name: "both made the same change",
			base: text3("a|b|c"), ours: text3("a|X|c|e"), theirs: text3("a|X|c|e"),
			want: text3("a|X|c|e")},
		{name: "edits on separate lines",
			base:   text3("a|b|c|d|e"),
			ours:   text3("A|b|c|d|e"),
			theirs: text3("a|b|c|d|E|f"),
			want:   text3("A|b|c|d|E|f")},
		{name: "deletion and insertion on separate lines",
			base:   text3("a|b|c|d|e"),
			ours:   text3("a|c|d|e"),
			theirs: text3("a|b|c|d|x|e"),
			want:   text3("a|c|d|x|e")},
		{name: "overlapping edits",
			base: text3("a|b|c|d"), ours: text3("a|B1|C1|d"), theirs: text3("a|b|C2|d"),
			want:      text3("a|d"),
			conflicts: []conflict{{1, 1, "b|c", "B1|C1", "b|C2"}}},
		{name: "an insertion at the same point",
			base: text3("a|b"), ours: text3("a|x|b"), theirs: text3("a|y|b"),
			want:      text3("a|b"),
			conflicts: []conflict{{1, 1, "", "x", "y"}}},
		{name: "a deletion against a modification",
			base: text3("a|b|c"), ours: text3("a|c"), theirs: text3("a|B|c"),
			want:      text3("a|c"),
			conflicts: []conflict{{1, 1, "b", "", "B"}}},
		{name: "empty base, both adding different content",
			base: nil, ours: text3("x|y"), theirs: text3("x|z"),
			want:      nil,
			conflicts: []conflict{{0, 0, "", "x|y", "x|z"}}},
		{name: "empty base, both adding the same content",
			base: nil, ours: text3("x|y"), theirs: text3("x|y"),
			want: text3("x|y")},
		{name: "both appended at the end",
			base: text3("a"), ours: text3("a|x"), theirs: text3("a|y"),
			want:      text3("a"),
			conflicts: []conflict{{1, 1, "", "x", "y"}}},
		{name: "two conflicts and a clean chunk between",
			base:   text3("a|b|c|d|e|f|g"),
			ours:   text3("a|B|c|D|e|F|g"),
			theirs: text3("a|b2|c|d|e|f2|g"),
			want:   text3("a|c|D|e|g"),
			conflicts: []conflict{{1, 1, "b", "B", "b2"},
				{5, 4, "f", "F", "f2"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, conflicts := Merge3(c.base, c.ours, c.theirs)
			if !slices.Equal(got, c.want) {
				t.Errorf("merged %q, want %q", got, c.want)
			}
			if len(conflicts) != len(c.conflicts) {
				t.Fatalf("conflicts %+v, want %+v", conflicts, c.conflicts)
			}
			for n, w := range c.conflicts {
				g := conflicts[n]
				if g.BaseStart != w.baseStart || g.At != w.at || !slices.Equal(g.Base, text3(w.base)) ||
					!slices.Equal(g.Ours, text3(w.ours)) || !slices.Equal(g.Theirs, text3(w.theirs)) {
					t.Errorf("conflict %d is %+v, want %+v", n, g, w)
				}
			}
		})
	}

	// The merge keeps each side's line endings: a file written with CRLF
	// stays so, and a line a side wrote with LF keeps its LF.
	t.Run("CRLF preserved", func(t *testing.T) {
		crlf := func(s string) []string {
			return SplitLines([]byte(strings.ReplaceAll(s, "|", "\r\n") + "\r\n"))
		}
		base := crlf("a|b|c|d|e")
		ours := crlf("A|b|c|d|e")
		theirs := append(crlf("a|b|c|d"), "E\n")
		got, conflicts := Merge3(base, ours, theirs)
		want := append(crlf("A|b|c|d"), "E\n")
		if len(conflicts) != 0 || !slices.Equal(got, want) {
			t.Fatalf("merged %q with %d conflicts, want %q", got, len(conflicts), want)
		}
		// A side that changed only the line endings changed every line,
		// and an edit on the other side is then a conflict, never a file
		// with its endings mixed by the merge.
		_, conflicts = Merge3(base, text3("a|b|c|d|e"), crlf("a|b|C|d|e"))
		if len(conflicts) != 1 {
			t.Fatalf("an ending-only change against an edit gave %d conflicts, want 1", len(conflicts))
		}
	})

	// A last line without its line break is another line than the same
	// line with one: a side that added a line after it changed it.
	t.Run("last line without a line break", func(t *testing.T) {
		base := []string{"a\n", "m\n", "b"}
		ours := []string{"a\n", "m\n", "b\n", "c"}
		theirs := []string{"A\n", "m\n", "b"}
		got, conflicts := Merge3(base, ours, theirs)
		want := []string{"A\n", "m\n", "b\n", "c"}
		if len(conflicts) != 0 || !slices.Equal(got, want) {
			t.Fatalf("merged %q with %d conflicts, want %q", got, len(conflicts), want)
		}
	})
}

func TestConflictWhere(t *testing.T) {
	for _, c := range []struct {
		c    Conflict
		want string
	}{
		{Conflict{BaseStart: 2, Base: text3("x|y|z")}, "lines 3-5"},
		{Conflict{BaseStart: 0, Base: text3("x")}, "line 1"},
		{Conflict{BaseStart: 4}, "after line 4"},
		{Conflict{BaseStart: 0}, "at the start"},
	} {
		if got := c.c.Where(); got != c.want {
			t.Errorf("Where() = %q, want %q", got, c.want)
		}
	}
}
