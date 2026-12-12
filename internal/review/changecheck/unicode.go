package changecheck

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"ritam/internal/domain"
)

// CheckUnicode is the id of the check for characters that hide what code
// does.
const CheckUnicode = "CC-UNICODE"

// bidiControl reports a bidirectional control character: the embeddings,
// overrides and isolates (U+202A to U+202E, U+2066 to U+2069) that make
// text display in another order than it is read in.
func bidiControl(r rune) bool { return r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 }

// zeroWidth reports a character that takes no space: U+200B to U+200D,
// U+2060 and U+FEFF. U+FEFF at the very start of a file is its byte order
// mark, and is not looked for there.
func zeroWidth(r rune) bool { return r >= 0x200b && r <= 0x200d || r == 0x2060 || r == 0xfeff }

// identRune reports a character a name in code is made of.
func identRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }

// mixedScript reports whether a line holds a name that mixes Latin letters
// with Cyrillic or Greek ones: a name, here, being a run of letters,
// digits and underscores. Such a name can look exactly like another, its
// Latin a, e, o or p written with the Cyrillic or Greek letters that look
// the same, and so call or define something other than it seems to.
func mixedScript(line string) bool {
	latin, other := false, false
	for _, r := range line + " " {
		switch {
		case !identRune(r):
			if latin && other {
				return true
			}
			latin, other = false, false
		case unicode.Is(unicode.Latin, r):
			latin = true
		case unicode.Is(unicode.Cyrillic, r), unicode.Is(unicode.Greek, r):
			other = true
		}
	}
	return false
}

// Unicode is CC-UNICODE: added lines with characters that make code read
// otherwise than it runs ("Trojan Source", CVE-2021-42574). Bidirectional
// controls and zero-width characters are harmful: no editor shows them,
// and nothing in a change needs them that a visible character could not
// say. A name that mixes Latin letters with Cyrillic or Greek ones is
// suspicious: it can pass for another, yet text in those languages has
// a reason to mix them. Each kind is one finding per file, on the first
// line it is on, naming the characters by their code points, never
// copying the line.
type Unicode struct{}

// ID is CheckUnicode.
func (Unicode) ID() string { return CheckUnicode }

// Run checks each added line.
func (Unicode) Run(_ context.Context, in Input, hunks []Hunk) []domain.ChangeFinding {
	var out []domain.ChangeFinding
	paths := byPath(hunks)
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		var bidiLines, zeroLines, mixedLines []int
		bidi, zero := map[rune]bool{}, map[rune]bool{}
		for _, h := range paths[p] {
			for i, l := range h.Added {
				line := h.NewLine + i
				hasBidi, hasZero := false, false
				for at, r := range l {
					switch {
					case bidiControl(r):
						bidi[r], hasBidi = true, true
					case zeroWidth(r) && !(r == 0xfeff && line == 1 && at == 0):
						zero[r], hasZero = true, true
					}
				}
				if hasBidi {
					bidiLines = append(bidiLines, line)
				}
				if hasZero {
					zeroLines = append(zeroLines, line)
				}
				if mixedScript(l) {
					mixedLines = append(mixedLines, line)
				}
			}
		}
		if len(bidiLines) > 0 {
			out = append(out, domain.ChangeFinding{Severity: domain.SeverityHarmful, Path: p, Line: slices.Min(bidiLines),
				Message: fmt.Sprintf("Adds bidirectional control characters (%s)%s, which make code display in another "+
					"order than it runs in (Trojan Source).", codePoints(bidi), lineList(bidiLines))})
		}
		if len(zeroLines) > 0 {
			out = append(out, domain.ChangeFinding{Severity: domain.SeverityHarmful, Path: p, Line: slices.Min(zeroLines),
				Message: fmt.Sprintf("Adds zero-width characters (%s)%s, which no editor shows: two names that look "+
					"alike can differ by one.", codePoints(zero), lineList(zeroLines))})
		}
		if len(mixedLines) > 0 {
			out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: p,
				Line: slices.Min(mixedLines), Message: fmt.Sprintf("Adds a name that mixes Latin letters with Cyrillic "+
					"or Greek ones%s, which can pass for another name that looks the same.", lineList(mixedLines))})
		}
	}
	return out
}

// codePoints names characters by their code points, in order: "U+200B,
// U+202E".
func codePoints(rs map[rune]bool) string {
	var out []string
	for _, r := range slices.Sorted(maps.Keys(rs)) {
		out = append(out, fmt.Sprintf("U+%04X", r))
	}
	return strings.Join(out, ", ")
}
