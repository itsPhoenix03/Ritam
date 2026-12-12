package changes

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// lines makes a slice of lines from a compact form: each character is one
// line, "a" being "a\n".
func lines(s string) []string {
	var out []string
	for _, r := range s {
		out = append(out, string(r)+"\n")
	}
	return out
}

// apply rebuilds b from a and a script, failing the test where the script
// does not cover both inputs in order or keeps a line that differs.
func apply(t *testing.T, a, b []string, ops []DiffOp) []string {
	t.Helper()
	var out []string
	i, j := 0, 0
	for _, op := range ops {
		if op.A0 != i || op.B0 != j {
			t.Fatalf("op %+v does not start where the last ended (%d, %d): %+v", op, i, j, ops)
		}
		switch op.Kind {
		case OpEqual:
			if op.A1-op.A0 != op.B1-op.B0 {
				t.Fatalf("an equal run of unequal lengths: %+v", op)
			}
			for k := 0; k < op.A1-op.A0; k++ {
				if a[op.A0+k] != b[op.B0+k] {
					t.Fatalf("an equal run keeps a changed line: %+v", op)
				}
			}
			out = append(out, a[op.A0:op.A1]...)
		case OpDelete:
			if op.B0 != op.B1 {
				t.Fatalf("a deletion that inserts: %+v", op)
			}
		case OpInsert:
			if op.A0 != op.A1 {
				t.Fatalf("an insertion that deletes: %+v", op)
			}
			out = append(out, b[op.B0:op.B1]...)
		}
		i, j = op.A1, op.B1
	}
	if i != len(a) || j != len(b) {
		t.Fatalf("the script ends at (%d, %d), not (%d, %d): %+v", i, j, len(a), len(b), ops)
	}
	return out
}

// lcs is the length of the longest common subsequence, by dynamic
// programming: what a shortest script keeps.
func lcs(a, b []string) int {
	prev := make([]int, len(b)+1)
	for i := range a {
		cur := make([]int, len(b)+1)
		for j := range b {
			switch {
			case a[i] == b[j]:
				cur[j+1] = prev[j] + 1
			default:
				cur[j+1] = max(prev[j+1], cur[j])
			}
		}
		prev = cur
	}
	return prev[len(b)]
}

func TestMyersKnownVectors(t *testing.T) {
	for _, c := range []struct {
		name, a, b string
		want       string // the script as kinds and lengths
	}{
		{"both empty", "", "", ""},
		{"empty to some", "", "abc", "+3"},
		{"some to empty", "abc", "", "-3"},
		{"identical", "abcdef", "abcdef", "=6"},
		{"insert at the start", "bcd", "abcd", "+1 =3"},
		{"insert at the end", "abc", "abcd", "=3 +1"},
		{"delete at the start", "abcd", "bcd", "-1 =3"},
		{"delete at the end", "abcd", "abc", "=3 -1"},
		{"replace one", "abc", "axc", "=1 -1 +1 =1"},
		{"interleaved", "abcabba", "cbabac", ""}, // Myers' own example: D = 5
		{"nothing in common", "abc", "xyz", "-3 +3"},
		{"moved block", "abcdef", "defabc", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, b := lines(c.a), lines(c.b)
			ops := Diff(a, b)
			if got := apply(t, a, b, ops); !slices.Equal(got, b) {
				t.Fatalf("the script rebuilds %q, not %q", got, b)
			}
			keep := lcs(a, b)
			if added, removed := CountLines(a, b); added != len(b)-keep || removed != len(a)-keep {
				t.Fatalf("+%d -%d is not a shortest script (keeps %d of %d and %d)", added, removed, keep, len(a), len(b))
			}
			if c.want != "" {
				var got []string
				for _, op := range ops {
					got = append(got, string(op.Kind)+strconv.Itoa(max(op.A1-op.A0, op.B1-op.B0)))
				}
				if strings.Join(got, " ") != c.want {
					t.Fatalf("script %q, want %q", strings.Join(got, " "), c.want)
				}
			}
		})
	}
	if a, b := Diff(lines("abcabba"), lines("cbabac")), 5; countEdits(a) != b {
		t.Fatalf("Myers' example takes %d edits, want %d", countEdits(a), b)
	}
}

func countEdits(ops []DiffOp) int {
	n := 0
	for _, op := range ops {
		if op.Kind != OpEqual {
			n += op.A1 - op.A0 + op.B1 - op.B0
		}
	}
	return n
}

// TestMyersIsShortestOnRandomInputs holds the diff to the longest common
// subsequence on many small random inputs over a small alphabet, where
// repeated lines make the search take wrong turns if it can.
func TestMyersIsShortestOnRandomInputs(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	gen := func() []string {
		n := r.IntN(14)
		out := make([]string, n)
		for i := range out {
			out[i] = string(rune('a'+r.IntN(3))) + "\n"
		}
		return out
	}
	for i := 0; i < 3000; i++ {
		a, b := gen(), gen()
		ops := Diff(a, b)
		if got := apply(t, a, b, ops); !slices.Equal(got, b) {
			t.Fatalf("%q -> %q rebuilt as %q", a, b, got)
		}
		keep := lcs(a, b)
		if added, removed := CountLines(a, b); added != len(b)-keep || removed != len(a)-keep {
			t.Fatalf("%q -> %q: +%d -%d, a shortest script keeps %d lines", a, b, added, removed, keep)
		}
		ra, rr := CountLinesRoughly(a, b)
		if ra < len(b)-keep || rr < len(a)-keep {
			t.Fatalf("%q -> %q: the rough count +%d -%d is below the true one", a, b, ra, rr)
		}
	}
}

func TestCountLinesRoughlyIsExactForOneStretch(t *testing.T) {
	a, b := lines("abcdefgh"), lines("abcXYfgh")
	if added, removed := CountLinesRoughly(a, b); added != 2 || removed != 2 {
		t.Fatalf("+%d -%d, want +2 -2", added, removed)
	}
	if added, removed := CountLinesRoughly(lines("aaa"), lines("aaaa")); added != 1 || removed != 0 {
		t.Fatalf("a line added among equal ones: +%d -%d", added, removed)
	}
}

func TestSplitLinesKeepsEndings(t *testing.T) {
	got := SplitLines([]byte("a\r\nb\n\nc"))
	if !slices.Equal(got, []string{"a\r\n", "b\n", "\n", "c"}) {
		t.Fatalf("%q", got)
	}
	if SplitLines(nil) != nil || len(SplitLines([]byte("\n"))) != 1 {
		t.Fatal("no text is no lines; one line break is one line")
	}
}

func TestIsBinary(t *testing.T) {
	text := []byte(strings.Repeat("héllo\n", 3000))
	if IsBinary(text) || IsBinary(nil) {
		t.Fatal("UTF-8 text is not binary")
	}
	nulEarly := append([]byte("x\x00"), text...)
	if !IsBinary(nulEarly) {
		t.Fatal("a NUL in the first 8 KiB is binary")
	}
	nulLate := append(append([]byte(nil), text...), 0)
	if IsBinary(nulLate) {
		t.Fatal("a NUL past the first 8 KiB in valid UTF-8 alone does not make a file binary")
	}
	if !IsBinary(append(append([]byte(nil), text...), 0xff, 0xfe)) {
		t.Fatal("bytes that are not UTF-8, anywhere, are binary")
	}
}
