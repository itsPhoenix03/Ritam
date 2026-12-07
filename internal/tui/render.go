package tui

import (
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Layout primitives.
//
// Every pane in this UI is a fixed-size rectangle: exactly H rows of exactly W
// visible columns. That is not fussiness -- a three-column layout is built by
// zipping columns row by row, so one row that renders a single column too wide
// shears the whole screen. lipgloss cannot be trusted to do the fitting for us
// either, because it measures styled strings and silently wraps rather than
// truncating.
//
// The rule this file enforces is the same one the rest of the package already
// followed: measure and truncate *plain* text, apply style afterwards. A
// `line` is a sequence of plain runs each tagged with a style, so a row can be
// multi-coloured and still be fitted to an exact width without ever slicing
// through an ANSI escape.

// cell is one plain-text run plus the style to paint it with.
type cell struct {
	text  string
	style lipgloss.Style
	plain bool
	// w overrides the measured width. It is set only by raw(), for content
	// that already carries ANSI escapes and therefore must not be cut.
	w int
}

// txt is an unstyled run.
func txt(s string) cell { return cell{text: clean(s), plain: true} }

// st is a styled run.
func st(s string, style lipgloss.Style) cell { return cell{text: clean(s), style: style} }

// clean drops what would let text act on the terminal instead of being
// shown: control characters (ESC among them, so no escape sequence -- a
// clipboard write, a screen clear, a hidden link -- gets through), C1
// controls, and the bidirectional overrides that make text read other than
// it is. Tabs become spaces.
//
// Much of what is shown comes from agents, and an agent's text is whatever
// its model, a file it read or a command's output made it: it may try to
// draw a line that looks like ritam's own. Styling is added after, so it is
// not affected.
func clean(s string) string {
	if !strings.ContainsFunc(s, unsafeRune) {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case unsafeRune(r):
			return -1
		}
		return r
	}, s)
}

func unsafeRune(r rune) bool {
	return r < 0x20 || r >= 0x7f && r <= 0x9f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}

// raw wraps an already-styled, already-width-fitted string, declaring the
// visible width it occupies.
//
// It exists for the one case the measure-then-style rule cannot cover:
// embedding a block another renderer has already produced (the per-agent
// columns). Slicing such a string by rune count would cut through an escape
// sequence and corrupt every colour that follows, so raw content is never cut
// -- callers must pass something that already fits.
func raw(s string, visible int) cell {
	return cell{text: s, plain: true, w: visible}
}

// width reports the cell's visible width.
func (c cell) width() int {
	if c.w > 0 {
		return c.w
	}
	return textWidth(c.text)
}

// Display width.
//
// Every measure, cut and pad in this package is in terminal columns, not
// runes: a CJK character or most emoji take two columns, so a row measured in
// runes came out wider than its pane and sheared the three-column layout from
// there down. The measure is the one lipgloss itself uses (charmbracelet/x/ansi,
// grapheme clusters), so what is fitted here and what lipgloss lays out agree.

// textWidth is how many columns s occupies. Escape sequences count nothing.
func textWidth(s string) int { return ansi.StringWidth(s) }

// cutWidth returns the longest prefix of plain text s at most n columns wide.
// A wide character that would straddle the edge is left out whole, so the
// result can be a column short: callers pad.
//
// ansi.Truncate measures and copies all of its input, so it gets only the
// part of s that can matter. Sixteen bytes a column leaves room for
// combining marks and emoji sequences. Without the bound, cutting a long
// token row by row took time quadratic in its length.
func cutWidth(s string, n int) string {
	if n <= 0 {
		return ""
	}
	return ansi.Truncate(prefixBytes(s, rowBytes(n)), n, "")
}

// rowBytes is the most bytes of plain text that can matter for a row n
// columns wide: sixteen a column, and one column more for a cluster that
// straddles the edge.
func rowBytes(n int) int { return 16*n + 16 }

// prefixBytes cuts s to at most max bytes, at a rune boundary when one is
// near. It looks back no more than one rune's length, so a run of invalid
// bytes is cut at max instead of being scanned byte by byte.
func prefixBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for i := max; i > 0 && i > max-utf8.UTFMax; i-- {
		if utf8.RuneStart(s[i]) {
			return s[:i]
		}
	}
	return s[:max]
}

// fits reports whether plain text s is at most width columns wide, reading
// no more of s than one row can hold. Text longer than that is taken not to
// fit, even when it is all zero-width: a wrap then breaks it early, which
// still shows every character.
func fits(s string, width int) bool {
	return len(s) <= rowBytes(width) && textWidth(s) <= width
}

// splitWidth splits plain text s into a head at most n columns wide and the
// rest. The head always holds at least one character, even one wider than n,
// so a caller looping over the pieces always makes progress.
func splitWidth(s string, n int) (head, rest string) {
	head = cutWidth(s, n)
	if head == "" && s != "" {
		_, size := utf8.DecodeRuneInString(s)
		head = s[:size]
	}
	return head, s[len(head):]
}

// padWidth pads plain text s with spaces to n columns, cutting it first when
// it is wider. The result is exactly n columns.
func padWidth(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if textWidth(s) > n {
		s = cutWidth(s, n)
	}
	if w := textWidth(s); w < n {
		s += strings.Repeat(" ", n-w)
	}
	return s
}

// line is one row of mixed-style content, not yet fitted to any width.
type line []cell

// join concatenates runs onto a line.
func (l line) join(more ...cell) line { return append(l, more...) }

// width reports the visible width of the line, in columns.
func (l line) width() int {
	n := 0
	for _, c := range l {
		n += c.width()
	}
	return n
}

// visibleRunes counts the display columns of a string that may already carry
// ANSI escape sequences.
func visibleRunes(s string) int { return textWidth(s) }

// plain returns the line's text with all styling dropped. It is what the
// selected-row path renders (selection is reverse video over the whole row,
// never a recolouring of its parts) and what tests can assert against.
func (l line) plain() string {
	var b strings.Builder
	for _, c := range l {
		b.WriteString(c.text)
	}
	return b.String()
}

// render fits the line to exactly width visible columns -- truncating with an
// ellipsis, or padding with spaces -- and paints each run.
func (l line) render(width int) string {
	if width < 1 {
		return ""
	}
	total := l.width()
	if total <= width {
		return l.paint(width, -1)
	}
	// Reserve the last column for the ellipsis marker.
	return l.paint(width, maxInt(0, width-textWidth(gl().ellipsis)))
}

// paint writes the runs, cutting at `cut` columns (negative = no cut) and
// padding out to width.
func (l line) paint(width, cut int) string {
	var b strings.Builder
	used := 0
	limit := width
	if cut >= 0 {
		limit = cut
	}
	for _, c := range l {
		if used >= limit {
			break
		}
		if c.w > 0 {
			// Pre-rendered content: emit whole or not at all. See raw().
			if used+c.w > limit {
				break
			}
			b.WriteString(c.text)
			used += c.w
			continue
		}
		// Only the one cell that straddles the cut needs cutting; a wide
		// character on the edge is dropped whole and the gap padded below.
		text, n := c.text, textWidth(c.text)
		straddles := used+n > limit
		if straddles {
			text = cutWidth(text, limit-used)
			n = textWidth(text)
		}
		used += n
		if c.plain {
			b.WriteString(text)
		} else {
			b.WriteString(c.style.Render(text))
		}
		if straddles {
			// Nothing after the cut may fill the column a wide character
			// left free: that would show text out of order.
			break
		}
	}
	if cut >= 0 {
		b.WriteString(dimStyle.Render(gl().ellipsis))
		used += textWidth(gl().ellipsis)
	}
	if used < width {
		b.WriteString(strings.Repeat(" ", width-used))
	}
	return b.String()
}

// renderSelected paints the whole row as reverse video. Per the design,
// selection is never signalled by introducing a new colour -- with six agent
// colours already in play a seventh would be unreadable -- so the row's own
// styling is dropped for the duration.
func (l line) renderSelected(width int) string {
	return reverseStyle.Render(fitWidth(fitEllipsis(l.plain(), width), width))
}

// fitEllipsis truncates plain text to width, marking the cut so a clipped
// value is never mistaken for a short one.
func fitEllipsis(s string, width int) string {
	if width < 1 {
		return ""
	}
	if textWidth(s) <= width {
		return s
	}
	e := gl().ellipsis
	if width <= textWidth(e) {
		return cutWidth(s, width)
	}
	return cutWidth(s, width-textWidth(e)) + e
}

// spread lays left-aligned and right-aligned content on one row.
func spread(left, right line, width int) line {
	gap := width - left.width() - right.width()
	if gap < 1 {
		gap = 1
	}
	out := append(line{}, left...)
	out = append(out, txt(strings.Repeat(" ", gap)))
	return append(out, right...)
}

// blank is an empty row, used to pad a pane to its height budget.
func blank() line { return line{} }

// ---------------------------------------------------------------------------
// Boxes
// ---------------------------------------------------------------------------

// boxSpec describes one bordered pane.
type boxSpec struct {
	title string
	// right is the small label in the top-right of the border, e.g. a count
	// or a hotkey hint.
	right string
	// active marks the pane the scroll keys act on; it is drawn in the focus
	// colour so the reader can see where j/k will go.
	active bool
	// accent overrides the border colour (used by the decision gate, which is
	// a pending human action rather than a focus target).
	accent *lipgloss.Color
}

// renderBox draws a bordered pane of exactly `height` rows and `width`
// columns, with body lines fitted into the interior. Body content shorter
// than the interior is padded; longer content is truncated by the caller
// (which owns scrolling) rather than silently dropped here.
//
// The title lives in the top border rather than on its own row: at 24-row
// terminals with three stacked panes, a separate header row per pane costs
// more than it communicates.
func renderBox(spec boxSpec, body []line, width, height int) []string {
	g := gl()
	if width < 4 {
		width = 4
	}
	if height < 2 {
		height = 2
	}

	border := dimStyle
	switch {
	case spec.accent != nil:
		border = lipgloss.NewStyle().Foreground(*spec.accent)
	case spec.active:
		border = lipgloss.NewStyle().Foreground(colorCyan)
	}

	inner := width - 2
	out := make([]string, 0, height)
	out = append(out, borderRow(spec, border, inner, g))

	// The side border is identical on every row, so it is styled once. lipgloss
	// Render is the dearest thing in a frame (about a microsecond and a handful
	// of allocations per call) and a tall pane used to pay it twice per row.
	side := border.Render(g.vert)
	blankRow := strings.Repeat(" ", inner)
	bodyRows := height - 2
	for i := 0; i < bodyRows; i++ {
		content := blankRow
		if i < len(body) {
			content = body[i].render(inner)
		}
		out = append(out, side+content+side)
	}
	out = append(out, border.Render(g.botLeft+strings.Repeat(g.horiz, inner)+g.botRight))
	return out
}

// borderRow draws the top border with the title and the right-hand label
// inlaid: "┌─ AGENTS ──────────── [1] ─┐".
func borderRow(spec boxSpec, border lipgloss.Style, inner int, g glyphSet) string {
	titleStyleFor := labelStyle.Foreground(colorGray)
	if spec.active {
		titleStyleFor = labelStyle.Foreground(colorCyan)
	}
	if spec.accent != nil {
		titleStyleFor = labelStyle.Foreground(*spec.accent)
	}

	l := line{st(g.horiz, border)}
	if spec.title != "" {
		l = l.join(txt(" "), st(strings.ToUpper(spec.title), titleStyleFor), txt(" "))
	}
	right := line{}
	if spec.right != "" {
		right = line{txt(" "), st(spec.right, dimStyle), st(" "+g.horiz, border)}
	}

	used := l.width() + right.width()
	fill := inner - used
	if fill < 0 {
		// Title alone does not fit: drop the right label, then truncate.
		right = line{}
		fill = inner - l.width()
	}
	if fill > 0 {
		l = l.join(st(strings.Repeat(g.horiz, fill), border))
	}
	l = append(l, right...)

	return border.Render(g.topLeft) + l.render(inner) + border.Render(g.topRight)
}

// ---------------------------------------------------------------------------
// Columns
// ---------------------------------------------------------------------------

// column is a vertical stack of already-rendered, fixed-width rows.
type column struct {
	width int
	rows  []string
}

// joinColumns zips columns side by side into `height` rows, separated by a
// single space. Columns shorter than height are padded with blank rows of
// their own width so the separators stay aligned all the way down.
func joinColumns(height int, cols ...column) []string {
	out := make([]string, 0, height)
	for r := 0; r < height; r++ {
		parts := make([]string, 0, len(cols))
		for _, c := range cols {
			if c.width <= 0 {
				continue
			}
			if r < len(c.rows) {
				parts = append(parts, c.rows[r])
			} else {
				parts = append(parts, strings.Repeat(" ", c.width))
			}
		}
		out = append(out, strings.Join(parts, " "))
	}
	return out
}

// windowLines selects the visible slice of a pane's content for a given
// height and scroll offset (0 = pinned to the newest line), padding short
// content so the pane keeps its shape.
func windowLines(all []line, height, scroll int) []line {
	if height < 1 {
		height = 1
	}
	if len(all) <= height {
		out := append([]line{}, all...)
		for len(out) < height {
			out = append(out, blank())
		}
		return out
	}
	maxScroll := len(all) - height
	if scroll > maxScroll {
		scroll = maxScroll
	}
	if scroll < 0 {
		scroll = 0
	}
	end := len(all) - scroll
	// The window's capacity ends with it: a caller that appends to it (a
	// "more" row) must not write over the line after it in all, which may
	// be kept between frames.
	return all[end-height : end : end]
}

// topWindow is windowLines for content read from the top rather than tailed
// like a log: a roster, a round history, an inspector. Its scroll offset
// counts *down from the first line*, the opposite of a log's, because the
// first line is the one that must never scroll away on its own.
func topWindow(all []line, height, scroll int) []line {
	if height < 1 {
		height = 1
	}
	if scroll < 0 {
		scroll = 0
	}
	if max := len(all) - height; scroll > max {
		scroll = max
	}
	if scroll < 0 {
		scroll = 0
	}
	out := append([]line{}, all[scroll:]...)
	if len(out) > height {
		out = out[:height]
	}
	for len(out) < height {
		out = append(out, blank())
	}
	return out
}

// topLines is topWindow pinned to the first line, for content that is never
// scrolled (menus, forms).
func topLines(all []line, height int) []line { return topWindow(all, height, 0) }

// hintRow renders the compact "N more above / below" marker used at the foot
// of a windowed pane.
func hintRow(all []line, height, scroll, hiddenAbove int) (line, bool) {
	if len(all) <= height && hiddenAbove == 0 {
		return nil, false
	}
	below := scroll
	above := len(all) - height - scroll
	if above < 0 {
		above = 0
	}
	above += hiddenAbove
	switch {
	case above > 0 && below > 0:
		return line{st("  ^"+itoa(above)+" more   v"+itoa(below)+" more", dimStyle)}, true
	case above > 0:
		return line{st("  ^"+itoa(above)+" more", dimStyle)}, true
	case below > 0:
		return line{st("  v"+itoa(below)+" more", dimStyle)}, true
	}
	return nil, false
}
