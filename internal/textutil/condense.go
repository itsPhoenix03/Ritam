// Package textutil condenses long text, such as a command's log, into a
// bounded summary a person or an agent can read: the first lines, the lines
// that look like failures with a little context, and the last lines, with
// runs of one line collapsed, terminal escape codes taken out, and the whole
// capped in bytes.
//
// A Condenser reads its text as a stream and keeps a bounded amount of it,
// whatever it is given: a command that prints without end costs no more
// memory than one that prints a page, and a line of a gigabyte is kept as
// its first MaxLine bytes. The text is what a program printed, often one
// that agents can change, so nothing here trusts its size or its bytes.
package textutil

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Signal matches a line worth keeping from the middle of a log: one that
// says something failed.
var Signal = regexp.MustCompile(`(?i)\b(fail(ed|ure)?|error|panic|exception|assert(ion)?|undefined|cannot|not found)\b`)

// Options bound a condensed text.
type Options struct {
	// Head and Tail are how many lines are kept from the start and the end.
	Head, Tail int
	// Signal picks the lines kept from between them, each with Context
	// lines before and after it, MaxSignal lines in all; nil keeps none.
	Signal    *regexp.Regexp
	Context   int
	MaxSignal int
	// MaxLine is how many bytes of one line are kept; 0 is DefaultMaxLine.
	MaxLine int
	// MaxBytes caps the whole result (Cap); 0 leaves it uncapped.
	MaxBytes int
}

// DefaultMaxLine is how many bytes of a line are kept when Options does
// not say.
const DefaultMaxLine = 512

// DefaultOptions keep the first 40 lines, the failure lines with 2 lines
// of context each and 120 in all, and the last 60 lines.
func DefaultOptions() Options {
	return Options{Head: 40, Tail: 60, Signal: Signal, Context: 2, MaxSignal: 120, MaxLine: DefaultMaxLine}
}

// Marks put in a condensed text where something was left out or cut.
const (
	cutMark = "…"
	gapMark = "… (%d lines left out)"
)

// entry is one line of the condensed text, standing for repeat copies of
// it in a row; idx is its place among the entries.
type entry struct {
	idx    int
	text   string
	repeat int
}

// Condenser condenses what is written to it (Write, Line) into a bounded
// text (String). It is not safe for use by several goroutines at once.
type Condenser struct {
	o Options

	// partial is the line being written, up to rawLimit bytes; cut says
	// more of it was dropped.
	partial []byte
	cut     bool

	// cur is the last line read, counted while it repeats.
	cur  entry
	have bool
	n    int // entries finished

	head   []entry
	tail   []entry // a ring of the last Tail entries; next is its oldest
	next   int
	before []entry // the last Context entries, for a signal's context
	signal []entry
	after  int // entries still to keep after the last signal
	left   int // signal lines left out past MaxSignal
}

// NewCondenser makes a condenser with o's bounds.
func NewCondenser(o Options) *Condenser {
	if o.MaxLine <= 0 {
		o.MaxLine = DefaultMaxLine
	}
	return &Condenser{o: o}
}

// Condense condenses text with o's bounds.
func Condense(text string, o Options) string {
	c := NewCondenser(o)
	_, _ = c.Write([]byte(text))
	return c.String()
}

// rawLimit is how many bytes of one line are read before the rest of it is
// dropped: room for escape codes around MaxLine bytes of text.
func (c *Condenser) rawLimit() int { return 4 * c.o.MaxLine }

// Write takes text, split into lines at \n. It never fails.
func (c *Condenser) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			c.buffer(p)
			break
		}
		c.buffer(p[:i])
		c.line(string(c.partial), c.cut)
		c.partial, c.cut = c.partial[:0], false
		p = p[i+1:]
	}
	return n, nil
}

// buffer adds p to the line being written, as far as rawLimit allows.
func (c *Condenser) buffer(p []byte) {
	room := c.rawLimit() - len(c.partial)
	if len(p) > room {
		p, c.cut = p[:max(room, 0)], true
	}
	c.partial = append(c.partial, p...)
}

// Line takes one whole line, without its line end.
func (c *Condenser) Line(s string) {
	cut := len(s) > c.rawLimit()
	if cut {
		s = s[:c.rawLimit()]
	}
	c.line(s, cut)
}

func (c *Condenser) line(s string, cut bool) {
	s = c.clean(s, cut)
	if c.have && c.cur.text == s {
		c.cur.repeat++
		return
	}
	if c.have {
		c.finish(c.cur)
	}
	c.cur, c.have = entry{text: s, repeat: 1}, true
}

// clean is a line as it is shown: what a carriage return would leave on a
// terminal, no escape codes or other control characters, valid UTF-8, and
// at most MaxLine bytes, marked when cut.
func (c *Condenser) clean(s string, cut bool) string {
	s = strings.TrimSuffix(s, "\r")
	if i := strings.LastIndexByte(s, '\r'); i >= 0 {
		s = s[i+1:]
	}
	s = strings.ToValidUTF8(StripANSI(s), string(utf8.RuneError))
	if len(s) > c.o.MaxLine {
		s, cut = s[:runeStart(s, c.o.MaxLine)], true
	}
	if cut {
		s += cutMark
	}
	return s
}

// runeStart is the largest index up to n, within s, where a character
// starts.
func runeStart(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// finish files a line that stopped repeating: in the head, the tail, or
// the signals with their context.
func (c *Condenser) finish(e entry) {
	e.idx = c.n
	c.n++
	if e.idx < c.o.Head {
		c.head = append(c.head, e)
		return
	}
	if c.o.Tail > 0 {
		if len(c.tail) < c.o.Tail {
			c.tail = append(c.tail, e)
		} else {
			c.tail[c.next] = e
			c.next = (c.next + 1) % c.o.Tail
		}
	}
	switch {
	case c.o.Signal != nil && c.o.Signal.MatchString(e.text):
		for _, b := range c.before {
			c.keep(b)
		}
		c.keep(e)
		c.after = c.o.Context
	case c.after > 0:
		c.after--
		c.keep(e)
	}
	if c.o.Context > 0 {
		if len(c.before) == c.o.Context {
			c.before = append(c.before[:0], c.before[1:]...)
		}
		c.before = append(c.before, e)
	}
}

// keep adds e to the signal lines, once, while there is room.
func (c *Condenser) keep(e entry) {
	if n := len(c.signal); n > 0 && c.signal[n-1].idx >= e.idx {
		return
	}
	if len(c.signal) >= c.o.MaxSignal {
		c.left++
		return
	}
	c.signal = append(c.signal, e)
}

// String is the condensed text: the head, the signal lines from between
// head and tail, and the tail, with a line saying how many lines were left
// out wherever some were. It finishes the line being written, so it is
// meant to be called once everything has been written.
func (c *Condenser) String() string {
	if len(c.partial) > 0 || c.cut {
		c.line(string(c.partial), c.cut)
		c.partial, c.cut = c.partial[:0], false
	}
	if c.have {
		c.finish(c.cur)
		c.have = false
	}
	var lines []string
	last := -1
	emit := func(e entry) {
		if e.idx > last+1 {
			lines = append(lines, fmt.Sprintf(gapMark, e.idx-last-1))
		}
		text := e.text
		if e.repeat > 1 {
			text += fmt.Sprintf(" (repeated %d times)", e.repeat)
		}
		lines = append(lines, text)
		last = e.idx
	}
	for _, e := range c.head {
		emit(e)
	}
	tailFrom := max(c.n-len(c.tail), len(c.head))
	for _, e := range c.signal {
		if e.idx < tailFrom {
			emit(e)
		}
	}
	if c.left > 0 {
		lines = append(lines, fmt.Sprintf("… (%d more lines about failures left out)", c.left))
	}
	for i := range c.tail {
		if e := c.tail[(c.next+i)%len(c.tail)]; e.idx >= tailFrom {
			emit(e)
		}
	}
	if c.n > last+1 {
		lines = append(lines, fmt.Sprintf(gapMark, c.n-last-1))
	}
	return Cap(strings.Join(lines, "\n"), c.o.MaxBytes)
}

// StripANSI is s without terminal escape sequences (colours, cursor moves,
// titles, links) and without the other control characters, tabs apart:
// a program's output read as text, not as a terminal would act on it.
func StripANSI(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f }) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		switch ch := s[i]; {
		case ch == 0x1b:
			i = skipEscape(s, i)
		case ch == '\t' || ch >= 0x20 && ch != 0x7f:
			b.WriteByte(ch)
			i++
		default:
			i++
		}
	}
	return b.String()
}

// skipEscape is the index just past the escape sequence that starts at
// s[i], an ESC: a control sequence (ESC [ ... final), a string sequence
// (ESC ] ... ended by BEL or ESC \, and its DCS, APC, PM and SOS kin), or
// a short one (ESC and its intermediates, then one final character). One
// cut off by the end of s ends there.
func skipEscape(s string, i int) int {
	i++
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[':
		i++
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x3f {
			i++
		}
		if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
			i++
		}
		return i
	case ']', 'P', '_', '^', 'X':
		for i++; i < len(s); i++ {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
		}
		return i
	}
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	if i < len(s) && s[i] >= 0x30 && s[i] <= 0x7e {
		i++
	}
	return i
}

// Cap is s at most maxBytes long: s itself when it fits; otherwise its
// start and its end, cut at line ends where that loses little, with a line
// between them saying how many bytes were left out. The start says what
// the text is about and the end how it finished, so both are kept. A cap
// of 0 or less leaves s whole.
func Cap(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	mark := func(n int) string { return fmt.Sprintf("\n… (%d bytes left out)\n", n) }
	room := maxBytes - len(mark(len(s)))
	if room < 2 {
		return s[:runeStart(s, maxBytes)]
	}
	head := s[:runeStart(s, room/2)]
	if j := strings.LastIndexByte(head, '\n'); j >= len(head)/2 {
		head = head[:j]
	}
	from := len(s) - (room - room/2)
	for from < len(s) && !utf8.RuneStart(s[from]) {
		from++
	}
	tail := s[from:]
	if j := strings.IndexByte(tail, '\n'); j >= 0 && j < len(tail)/2 {
		tail = tail[j+1:]
	}
	return head + mark(len(s)-len(head)-len(tail)) + tail
}
