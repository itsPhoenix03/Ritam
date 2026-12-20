package knowledge

import (
	"sort"
	"strings"
	"unicode"
)

// maxTerms is how many terms the knowledge for a delivery is searched for:
// its most frequent words. A long delivery searched for all its words
// would match nearly every entry on one rare word or another.
const maxTerms = 12

// minTermChars is the fewest letters and digits a term may have: shorter
// words ("is", "to", "go") are in nearly every entry.
const minTermChars = 3

// joiners join the words of an identifier (logout.go, cookie_path,
// TASK-007) into one token.
const joiners = "._-"

// Terms are the words the knowledge relevant to text is searched for: at
// most maxTerms of them, the most frequent first, and among equals the
// first to appear. A word is a run of letters and digits; it counts
// lower-cased, when it has minTermChars or more of them and is not in the
// stop list. An identifier, words joined by '.', '_' or '-' or written in
// camelCase (logout.go, CookiePath, TASK-007), counts whole and as each of
// its words, so an entry that names it exactly and one that names only a
// part of it are both found.
func Terms(text string) []string {
	count := map[string]int{}
	var order []string
	add := func(term string) {
		if termChars(term) < minTermChars || stopWords[term] {
			return
		}
		if count[term] == 0 {
			order = append(order, term)
		}
		count[term]++
	}
	for _, tok := range tokens(text) {
		parts := identifierParts(tok)
		if len(parts) > 1 {
			add(strings.ToLower(tok))
		}
		for _, p := range parts {
			add(strings.ToLower(p))
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return count[order[i]] > count[order[j]] })
	return order[:min(len(order), maxTerms)]
}

// tokens are text's runs of letters, digits and joiners, each without the
// joiners at its ends: the full stop after "logout.go." ends a sentence.
func tokens(text string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(text, func(r rune) bool {
		return !isWordRune(r) && !strings.ContainsRune(joiners, r)
	}) {
		if t := strings.Trim(f, joiners); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// identifierParts are the words of tok: split at its joiners, and each
// piece at its camelCase humps. A plain word is its only part.
func identifierParts(tok string) []string {
	var parts []string
	for _, piece := range strings.FieldsFunc(tok, func(r rune) bool { return strings.ContainsRune(joiners, r) }) {
		parts = append(parts, camelParts(piece)...)
	}
	return parts
}

// camelParts splits s where a new word starts in camelCase: at an upper-
// case letter after a lower-case letter or a digit (cookiePath, sha256Sum),
// and at the last capital of a run of capitals that a lower-case letter
// follows (HTTPServer is HTTP and Server).
func camelParts(s string) []string {
	rs := []rune(s)
	var parts []string
	start := 0
	for i := 1; i < len(rs); i++ {
		prev, cur := rs[i-1], rs[i]
		if !unicode.IsUpper(cur) {
			continue
		}
		acronymEnds := unicode.IsUpper(prev) && i+1 < len(rs) && unicode.IsLower(rs[i+1])
		if unicode.IsLower(prev) || unicode.IsDigit(prev) || acronymEnds {
			parts = append(parts, string(rs[start:i]))
			start = i
		}
	}
	return append(parts, string(rs[start:]))
}

// termChars counts the letters and digits in term, leaving out its
// joiners.
func termChars(term string) int {
	n := 0
	for _, r := range term {
		if isWordRune(r) {
			n++
		}
	}
	return n
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

// stopWords are English words too common to tell one entry from another.
// Words of fewer than minTermChars letters are never terms, so none is
// listed; nor is any word that names work on code (build, test, run, file,
// make, fix, error), which an entry is often about.
var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`
		the and for are but not you all any can had her was one our out has
		have him his how its may now see who did get got let put say she too
		use yes also been both come does done each even from give goes gone
		here into just keep kept know like made many more most much must
		need none only over said same some such sure take than that them
		then there these they this those though very want well were what
		when where which while will with would your about above after again
		already another around because before being below between cannot
		could during else ever every having however itself less might never
		nothing often once other others please quite rather really since
		still their thing things think through thanks thank under until
		whether why within without yet okay don doesn didn isn aren wasn
		weren won wouldn couldn shouldn hasn haven hadn anything everything
		something first last next new used using via per etc`) {
		m[w] = true
	}
	return m
}()
