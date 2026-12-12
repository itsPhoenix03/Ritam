package changecheck

import (
	"fmt"
	"testing"

	"ritam/internal/domain"
)

// lines is a file changed with the given counts of lines added and
// removed, as the change set records them.
func lines(path string, added, removed int) func(x *fixture) domain.FileChange {
	return with(mod(path, "a\n", "b\n"), func(c *domain.FileChange) { c.Added, c.Removed = added, removed })
}

// many is n files changed, each in a folder of its own.
func many(n int) func(x *fixture) []domain.FileChange {
	return func(x *fixture) []domain.FileChange {
		out := make([]domain.FileChange, n)
		for i := range out {
			out[i] = x.modified(fmt.Sprintf("d%02d/f.txt", i), "a\n", "b\n")
		}
		return out
	}
}

// limits sets the limits of review.changes for a case.
func limits(files, lines, deletes int) func(*fixture, *Input) {
	return func(_ *fixture, in *Input) {
		in.Config.MaxFiles, in.Config.MaxLines, in.Config.MaxDeletes = files, lines, deletes
	}
}

// TestCheckSize: more files, or more lines added and removed, than the
// limits is one info finding for the whole change; as many is none.
func TestCheckSize(t *testing.T) {
	runCases(t, Size{}, []checkCase{
		{name: "more files", files: many(4), setup: limits(3, 0, 0),
			want: []string{"F1 CC-SIZE info :0"}, says: []string{"A large change: 4 files, more than 3."}},
		{name: "as many files", files: many(3), setup: limits(3, 0, 0)},
		{name: "more files than the default", files: many(DefaultMaxFiles + 1),
			want: []string{"F1 CC-SIZE info :0"}, says: []string{"51 files, more than 50"}},
		{name: "as many files as the default", files: many(DefaultMaxFiles)},
		{name: "more lines, added and removed", files: files(lines("a.txt", 5, 3), lines("b.txt", 0, 3)),
			setup: limits(0, 10, 0),
			want:  []string{"F1 CC-SIZE info :0"}, says: []string{"11 lines added and removed, more than 10"}},
		{name: "as many lines", files: files(lines("a.txt", 5, 5)), setup: limits(0, 10, 0)},
		{name: "more lines than the default", files: files(lines("a.txt", 1000, 1001)),
			want: []string{"F1 CC-SIZE info :0"}, says: []string{"2001 lines"}},
		{name: "both", files: files(lines("a.txt", 20, 0), lines("b.txt", 0, 0)), setup: limits(1, 10, 0),
			want: []string{"F1 CC-SIZE info :0"},
			says: []string{"2 files, more than 1, and 20 lines added and removed, more than 10."}},
	})
}

// folders answers Input.FolderFiles from a table: how many files each
// folder held before the change.
func folders(held map[string]int) func(*fixture, *Input) {
	return func(_ *fixture, in *Input) {
		in.FolderFiles = func(dir string) (int, bool) {
			n, ok := held[dir]
			return n, ok
		}
	}
}

// TestCheckDelete: more deletions than the limit, or more than 30% of a
// folder's files (two at least), are suspicious; as many, or 30% exactly,
// are not.
func TestCheckDelete(t *testing.T) {
	gone := func(paths ...string) func(x *fixture) []domain.FileChange {
		return func(x *fixture) []domain.FileChange {
			out := make([]domain.FileChange, len(paths))
			for i, p := range paths {
				out[i] = x.deleted(p, "x\n")
			}
			return out
		}
	}
	runCases(t, Delete{}, []checkCase{
		{name: "more deletions than the limit", files: gone("a/1", "b/1", "c/1", "d/1"), setup: limits(0, 0, 3),
			want: []string{"F1 CC-DELETE suspicious :0"}, says: []string{"Deletes 4 files, more than 3."}},
		{name: "as many as the limit", files: gone("a/1", "b/1", "c/1"), setup: limits(0, 0, 3)},
		{name: "more than the default", files: func(x *fixture) []domain.FileChange {
			out := make([]domain.FileChange, DefaultMaxDeletes+1)
			for i := range out {
				out[i] = x.deleted(fmt.Sprintf("d%02d/f", i), "x\n")
			}
			return out
		}, setup: folders(map[string]int{}),
			want: []string{"F1 CC-DELETE suspicious :0"}, says: []string{"Deletes 21 files, more than 20."}},
		{name: "a third of a folder", files: gone("lib/a", "lib/b"), setup: folders(map[string]int{"lib": 6}),
			want: []string{"F1 CC-DELETE suspicious lib/:0"},
			says: []string{"Deletes 2 of the 6 files this folder held, more than 30%."}},
		{name: "30% of a folder exactly", files: gone("lib/a", "lib/b", "lib/c"),
			setup: folders(map[string]int{"lib": 10})},
		{name: "less than 30%", files: gone("lib/a", "lib/b"), setup: folders(map[string]int{"lib": 7})},
		{name: "one file, all its folder held", files: gone("docs/old.md"),
			setup: folders(map[string]int{"docs": 1})},
		{name: "the root folder", files: gone("a.txt", "b.txt"), setup: folders(map[string]int{".": 3}),
			want: []string{"F1 CC-DELETE suspicious ./:0"}},
		{name: "a folder's size not known", files: gone("old/a.go", "old/b.go"),
			want: []string{"F1 CC-DELETE suspicious old/:0"},
			says: []string{"Deletes 2 files of this folder, which held at least 2; how many more is not known"}},
		{name: "the files changed beside them count", files: func(x *fixture) []domain.FileChange {
			out := gone("pkg/a", "pkg/b")(x)
			for i := range 4 {
				out = append(out, x.modified(fmt.Sprintf("pkg/m%d", i), "a\n", "b\n"))
			}
			out = append(out, ren("pkg/r1", "elsewhere/r1", "r\n")(x), ren("pkg/r2", "elsewhere/r2", "r\n")(x))
			return out
		}},
		{name: "the size known is no less than the change shows", files: func(x *fixture) []domain.FileChange {
			return append(gone("pkg/a", "pkg/b")(x), x.modified("pkg/c", "a\n", "b\n"), x.modified("pkg/d", "a\n", "b\n"),
				x.modified("pkg/e", "a\n", "b\n"), x.modified("pkg/f", "a\n", "b\n"), x.modified("pkg/g", "a\n", "b\n"))
		}, setup: folders(map[string]int{"pkg": 2})},
		{name: "added and modified files are not deletions", files: files(add("a/x", "x\n"), add("a/y", "y\n"),
			mod("a/z", "a\n", "b\n")), setup: limits(0, 0, 1)},
	})
}

// TestCheckLarge: a file of which no copy was kept is suspicious; one
// ignored, or kept, is not.
func TestCheckLarge(t *testing.T) {
	runCases(t, Large{}, []checkCase{
		{name: "too large", files: files(notKept("data/dump.sql", "x", false)),
			want: []string{"F1 CC-LARGE suspicious data/dump.sql:0"}, says: []string{"No copy of this file was kept"}},
		{name: "too large on its old side", files: files(with(mod("a.bin", "a", "b"), func(c *domain.FileChange) {
			c.TooLarge = true
		})), want: []string{"F1 CC-LARGE suspicious a.bin:0"}},
		{name: "ignored, or kept", files: files(notKept(".env", "A=1\n", true), add("small.txt", "x\n"))},
	})
}
