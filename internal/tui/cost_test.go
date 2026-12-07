package tui

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// TestWrappingALongWordTakesLinearTime: a word four times as long takes
// about four times as long to wrap, not sixteen.
func TestWrappingALongWordTakesLinearTime(t *testing.T) {
	cost := func(n int) time.Duration {
		word := strings.Repeat("QUJD", n/4)
		best := time.Duration(math.MaxInt64)
		for range 5 {
			// The Windows clock can move in steps of 15.6 ms, so each sample
			// wraps for 100 ms and counts the runs.
			runs, start := 0, time.Now()
			for runs == 0 || time.Since(start) < 100*time.Millisecond {
				wrapWords(word, 80)
				wrapKeepingSpaces(word, 80)
				runs++
			}
			best = min(best, time.Since(start)/time.Duration(runs))
		}
		return best
	}
	small, large := cost(25_000), cost(100_000)
	if large > 8*small {
		t.Errorf("wrapping 100 KB took %v, %.1f times the %v of 25 KB", large, float64(large)/float64(small), small)
	}
}

// cluster is one column of text that takes size bytes: an a followed by
// combining marks. size is at least 3.
func cluster(size int) string {
	s := "a"
	for len(s)+3 <= size && (size-len(s))%2 != 0 {
		s += "⃗" // three bytes
	}
	return s + strings.Repeat("́", (size-len(s))/2) // two bytes each
}

// TestCuttingTextIsExactUpToSixteenBytesAColumn: bounding the text that
// cutWidth measures changes nothing for text of up to sixteen bytes a
// column, which covers every script and the usual emoji sequences.
func TestCuttingTextIsExactUpToSixteenBytesAColumn(t *testing.T) {
	texts := []string{
		strings.Repeat("plain ascii words ", 20),
		strings.Repeat("数据库迁移失败了吗", 20),
		strings.Repeat("é", 100),
		strings.Repeat("👩‍👩‍👧 ok ", 30),
		strings.Repeat("🇮🇳", 50),
		strings.Repeat(cluster(16), 40),
		strings.Repeat("ab"+cluster(16)+"数", 30),
	}
	for _, s := range texts {
		for n := 1; n <= 60; n++ {
			if got, want := cutWidth(s, n), ansi.Truncate(s, n, ""); got != want {
				t.Fatalf("cutWidth(%.20q…, %d) = %q, want %q", s, n, got, want)
			}
		}
	}
	for _, size := range []int{3, 4, 15, 16, 17} {
		if c := cluster(size); len(c) != size || textWidth(c) != 1 {
			t.Fatalf("cluster(%d) is %d bytes and %d columns", size, len(c), textWidth(c))
		}
	}
	// Seventeen bytes a column is past the bound only once the row's extra
	// column of slack is used up.
	s := strings.Repeat(cluster(17), 40)
	for n := 1; n <= 16; n++ {
		if got := cutWidth(s, n); got != strings.Repeat(cluster(17), n) {
			t.Fatalf("cutWidth of 17-byte columns at %d = %d bytes, want %d", n, len(got), 17*n)
		}
	}
}

// TestFitsReadsAtMostOneRow: text longer than a row's sixteen bytes a
// column, and one column more, never fits, so measuring a long word costs
// no more than measuring a row.
func TestFitsReadsAtMostOneRow(t *testing.T) {
	cases := []struct {
		s     string
		width int
		want  bool
	}{
		{"abcde", 5, true},
		{"abcdef", 5, false},
		{"", 1, true},
		{"数据", 4, true},
		{"数据", 3, false},
		{cluster(32), 1, true},
		{cluster(33), 1, false},
		{cluster(96), 5, true},
		{cluster(97), 5, false},
	}
	for _, c := range cases {
		if got := fits(c.s, c.width); got != c.want {
			t.Errorf("fits(%d bytes, %d columns wide, in %d) = %v, want %v", len(c.s), textWidth(c.s), c.width, got, c.want)
		}
	}
}

// TestPrefixBytesCutsAtARuneStart: a cut backs off to the start of the rune
// it would split, but never looks back further than one rune, so a run of
// bytes that are not UTF-8 is cut where the bound says.
func TestPrefixBytesCutsAtARuneStart(t *testing.T) {
	cases := []struct {
		s    string
		max  int
		want string
	}{
		{"abc", 3, "abc"},
		{"abc", 5, "abc"},
		{"abcd", 3, "abc"},
		{"abécd", 3, "ab"},
		{"a数b", 3, "a"},
		{"a\U0001F469b", 4, "a"},
		{"a\U0001F469b", 5, "a\U0001F469"},
		{"a\x80\x80\x80", 2, "a\x80"},
		{"abcd" + strings.Repeat("\x80", 20), 7, "abcd\x80\x80\x80"},
		{"abc\xf0" + strings.Repeat("\x80", 20), 6, "abc"},
		{"abc\xf0" + strings.Repeat("\x80", 20), 7, "abc\xf0\x80\x80\x80"},
		{"abc\xf0" + strings.Repeat("\x80", 20), 8, "abc\xf0\x80\x80\x80\x80"},
	}
	for _, c := range cases {
		if got := prefixBytes(c.s, c.max); got != c.want {
			t.Errorf("prefixBytes(%q, %d) = %q, want %q", c.s, c.max, got, c.want)
		}
	}
}

// TestWrappingIsUnchangedForOrdinaryText: both wraps give the rows they
// gave before the bound, for text of fewer than sixteen bytes a column.
// The reference wraps are the old ones, which measured the whole rest of a
// long word for every row.
func TestWrappingIsUnchangedForOrdinaryText(t *testing.T) {
	oldCut := func(s string, n int) string {
		head := ansi.Truncate(s, n, "")
		if head == "" && s != "" {
			_, size := utf8.DecodeRuneInString(s)
			head = s[:size]
		}
		return head
	}
	oldWords := func(s string, width int) []string {
		var out []string
		for _, para := range strings.Split(s, "\n") {
			words := strings.Fields(para)
			if len(words) == 0 {
				out = append(out, "")
				continue
			}
			line := ""
			for _, word := range words {
				for textWidth(word) > width {
					if line != "" {
						out = append(out, line)
						line = ""
					}
					head := oldCut(word, width)
					word = word[len(head):]
					out = append(out, head)
				}
				cand := word
				if line != "" {
					cand = line + " " + word
				}
				if textWidth(cand) > width {
					out = append(out, line)
					line = word
				} else {
					line = cand
				}
			}
			out = append(out, line)
		}
		return out
	}
	oldKeeping := func(s string, width int) []string {
		var rows []string
		for textWidth(s) > width {
			head := oldCut(s, width)
			if i := strings.LastIndexByte(head, ' '); i >= 0 && textWidth(head[:i+1]) > width/2 {
				head = head[:i+1]
			}
			rows = append(rows, head)
			s = s[len(head):]
		}
		return append(rows, s)
	}
	text := "go test ./... && " + strings.Repeat("QUJD", 60) + "  then   数据库迁移失败了吗 " +
		strings.Repeat("e\u0301", 90) + " " + strings.Repeat(cluster(16), 30) + "\n\n" +
		strings.Repeat("👩\u200d👩\u200d👧", 20) + " end"
	for _, width := range []int{1, 2, 3, 7, 20, 80} {
		if got, want := wrapWords(text, width), oldWords(text, width); !slices.Equal(got, want) {
			t.Errorf("wrapWords at %d:\n%q\nwant\n%q", width, got, want)
		}
		if got, want := wrapKeepingSpaces(text, width), oldKeeping(text, width); !slices.Equal(got, want) {
			t.Errorf("wrapKeepingSpaces at %d:\n%q\nwant\n%q", width, got, want)
		}
	}
}

// TestViewCostDoesNotGrowWithHistory: a frame of a long task costs about
// what a frame of a short one does, because only what is on screen is
// worked out again.
func TestViewCostDoesNotGrowWithHistory(t *testing.T) {
	small, large := bytesPerView(realisticModel(250)), bytesPerView(realisticModel(2000))
	if large > 2*small {
		t.Errorf("a frame of 2000 messages allocates %d bytes, %.1f times the %d of 250",
			large, float64(large)/float64(small), small)
	}
}
