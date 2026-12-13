package textutil

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// numbered is n lines, "line 0" to "line n-1", with the lines at the
// indexes in special replaced.
func numbered(n int, special map[int]string) string {
	var b strings.Builder
	for i := range n {
		if s, ok := special[i]; ok {
			b.WriteString(s + "\n")
			continue
		}
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

// TestCondenseHeadSignalsTail: the first 40 lines, each failure line from
// between with 2 lines on either side, and the last 60, with the number of
// lines left out between them.
func TestCondenseHeadSignalsTail(t *testing.T) {
	got := Condense(numbered(1000, map[int]string{500: "--- FAIL: TestDivide", 700: "panic: boom"}), DefaultOptions())
	lines := strings.Split(got, "\n")
	want := []string{"line 0", "line 39", "… (458 lines left out)", "line 498", "line 499", "--- FAIL: TestDivide",
		"line 501", "line 502", "… (195 lines left out)", "line 698", "panic: boom", "line 702",
		"… (237 lines left out)", "line 940", "line 999"}
	for _, w := range want {
		if !strings.Contains("\n"+got+"\n", "\n"+w+"\n") {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
	for _, gone := range []string{"line 40", "line 497", "line 503", "line 939"} {
		if strings.Contains("\n"+got+"\n", "\n"+gone+"\n") {
			t.Errorf("%q should be left out:\n%s", gone, got)
		}
	}
	if n := len(lines); n != 40+5+5+60+3 {
		t.Errorf("%d lines, want %d:\n%s", n, 40+5+5+60+3, got)
	}
	if short := Condense("a\nb\nc", DefaultOptions()); short != "a\nb\nc" {
		t.Errorf("a short text is kept whole: %q", short)
	}
	if Condense("", DefaultOptions()) != "" {
		t.Error("nothing condenses to nothing")
	}
}

// TestCondenseLimitsSignals: at most MaxSignal lines are kept for the
// failures, and the rest are counted.
func TestCondenseLimitsSignals(t *testing.T) {
	special := map[int]string{}
	for i := 100; i < 400; i += 2 {
		special[i] = fmt.Sprintf("error %d", i)
	}
	o := DefaultOptions()
	got := Condense(numbered(1000, special), o)
	if n := strings.Count(got, "\nerror "); n == 0 || n > o.MaxSignal {
		t.Errorf("%d failure lines kept, at most %d", n, o.MaxSignal)
	}
	if !strings.Contains(got, "more lines about failures left out") {
		t.Errorf("the lines past the limit are counted:\n%s", got)
	}
	o.Signal = nil
	if got := Condense(numbered(1000, special), o); strings.Contains(got, "error 300") {
		t.Errorf("no signal pattern keeps nothing from the middle:\n%s", got)
	}
}

// TestCondenseCollapsesRepeats: a run of one line is shown once, with how
// many times it came, and counts as one line.
func TestCondenseCollapsesRepeats(t *testing.T) {
	text := "start\n" + strings.Repeat("retrying\n", 5000) + "end\n"
	got := Condense(text, DefaultOptions())
	if got != "start\nretrying (repeated 5000 times)\nend" {
		t.Errorf("collapsed: %q", got)
	}
	o := Options{Tail: 2}
	if got := Condense("a\nb\nb\nb\nc\n", o); got != "… (1 lines left out)\nb (repeated 3 times)\nc" {
		t.Errorf("a repeated line in the tail: %q", got)
	}
}

// TestStripANSI: colours, cursor moves, titles and links go, and so do the
// other control characters; tabs and text stay.
func TestStripANSI(t *testing.T) {
	esc := "\x1b"
	for in, want := range map[string]string{
		esc + "[31mred" + esc + "[0m text":                                "red text",
		esc + "[1;32;40mbold" + esc + "[m":                                "bold",
		esc + "]0;title" + "\x07after":                                    "after",
		esc + "]8;;http://x" + esc + "\\link" + esc + "]8;;" + esc + "\\": "link",
		esc + "(Bplain":        "plain",
		"tab\there\bbell\x07":  "tab\therebell",
		"unended " + esc + "[": "unended ",
		esc:                    "",
		"nothing to strip":     "nothing to strip",
		"del\x7fchar":          "delchar",
	} {
		if got := StripANSI(in); got != want {
			t.Errorf("StripANSI(%q) = %q, want %q", in, got, want)
		}
	}
	got := Condense("\x1b[31mFAIL\x1b[0m: boom\r\nprogress 10%\rprogress 100%\n", DefaultOptions())
	if got != "FAIL: boom\nprogress 100%" {
		t.Errorf("escape codes and carriage returns in a log: %q", got)
	}
}

// TestCondenserBoundsLongLines: a line of megabytes is kept as its first
// MaxLine bytes, marked, whether it comes whole or in pieces, and a line
// cut inside a character stays valid UTF-8.
func TestCondenserBoundsLongLines(t *testing.T) {
	c := NewCondenser(DefaultOptions())
	piece := []byte(strings.Repeat("z", 64<<10))
	for range 64 {
		_, _ = c.Write(piece)
	}
	_, _ = c.Write([]byte("\nnext\n"))
	if len(c.partial) > c.rawLimit() {
		t.Errorf("the line being written is held up to %d bytes, got %d", c.rawLimit(), len(c.partial))
	}
	got := c.String()
	first, _, _ := strings.Cut(got, "\n")
	if first != strings.Repeat("z", DefaultMaxLine)+"…" || !strings.HasSuffix(got, "\nnext") {
		t.Errorf("the long line is cut and marked: %d bytes, %q...", len(first), got[len(got)-10:])
	}

	c = NewCondenser(DefaultOptions())
	c.Line(strings.Repeat("é", 1<<20))
	if got := c.String(); !utf8.ValidString(got) || len(got) > DefaultMaxLine+len("…") {
		t.Errorf("cut at a character's end: valid %v, %d bytes", utf8.ValidString(got), len(got))
	}
	if got := Condense("bad \xff\xfe bytes", DefaultOptions()); !utf8.ValidString(got) {
		t.Errorf("invalid bytes are replaced: %q", got)
	}
}

// TestCap: a text that fits is kept; one that does not keeps its start and
// its end, cut at line ends, within the cap and valid UTF-8.
func TestCap(t *testing.T) {
	if Cap("short", 100) != "short" || Cap("anything", 0) != "anything" {
		t.Error("what fits, or no cap, is kept whole")
	}
	text := numbered(2000, map[int]string{0: "FIRST LINE", 1999: "LAST LINE"})
	got := Cap(text, 1000)
	if len(got) > 1000 || !strings.HasPrefix(got, "FIRST LINE\n") || !strings.HasSuffix(got, "LAST LINE\n") {
		t.Errorf("start and end kept within 1000 bytes: %d bytes\n%s", len(got), got)
	}
	if !strings.Contains(got, "bytes left out)") {
		t.Errorf("the cut is marked:\n%s", got)
	}
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		if line != "FIRST LINE" && line != "LAST LINE" && !strings.HasPrefix(line, "line ") && !strings.HasPrefix(line, "…") {
			t.Errorf("a line was cut in the middle: %q", line)
		}
	}
	wide := strings.Repeat("ü", 3000)
	for _, n := range []int{1, 7, 40, 999} {
		if got := Cap(wide, n); len(got) > n || !utf8.ValidString(got) {
			t.Errorf("Cap(%d): %d bytes, valid %v", n, len(got), utf8.ValidString(got))
		}
	}
}
