package knowledge

import (
	"slices"
	"strings"
	"testing"
)

// TestTermsLeaveOutStopWordsAndShortWords: a word of fewer than three
// letters or digits, and a word on the stop list, is never a term; what
// is left is lower-cased, once each.
func TestTermsLeaveOutStopWordsAndShortWords(t *testing.T) {
	got := Terms("The Cookie is set by the jar, and it is NOT cleared: we go on. Cookie!")
	want := []string{"cookie", "set", "jar", "cleared"}
	if !slices.Equal(got, want) {
		t.Errorf("Terms = %q, want %q", got, want)
	}
	for _, w := range []string{"the", "and", "not", "which", "because", "please", "thanks"} {
		if !stopWords[w] {
			t.Errorf("%q is not a stop word", w)
		}
	}
	for _, w := range []string{"build", "test", "run", "file", "make", "fix", "error", "cookie"} {
		if stopWords[w] {
			t.Errorf("%q is a stop word, but work on code is often about it", w)
		}
	}
	if n := len(stopWords); n < 120 || n > 200 {
		t.Errorf("the stop list has %d words, want about 150", n)
	}
	if got := Terms("it is to be or not to be, as we do"); len(got) != 0 {
		t.Errorf("only short and stop words, yet terms %q", got)
	}
	if got := Terms("e.g. i.e. a.b 007 x86"); !slices.Equal(got, []string{"007", "x86"}) {
		t.Errorf("an identifier of fewer than three letters and digits is a term, or a short number is not: %q", got)
	}
}

// TestTermsKeepIdentifiersWholeAndSplit: an identifier counts whole, as
// written but lower-cased, and as each of its words, split at its joiners
// and its camelCase humps; the full stop that ends a sentence is not part
// of it.
func TestTermsKeepIdentifiersWholeAndSplit(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"logout.go.", []string{"logout.go", "logout"}},
		{"CookiePath", []string{"cookiepath", "cookie", "path"}},
		{"TASK-007", []string{"task-007", "task", "007"}},
		{"cookie_path", []string{"cookie_path", "cookie", "path"}},
		{"HTTPServer", []string{"httpserver", "http", "server"}},
		{"sha256Sum", []string{"sha256sum", "sha256", "sum"}},
		{"parseJSONBody", []string{"parsejsonbody", "parse", "json", "body"}},
		{"--verbose", []string{"verbose"}},
		{"plain HTTP words", []string{"plain", "http", "words"}},
	} {
		if got := Terms(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("Terms(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}

// TestTermsTakeTheTwelveMostFrequent: of more than twelve terms, the twelve
// said most often are kept, the most frequent first and among equals the
// first said; a word that is also part of an identifier counts both times.
func TestTermsTakeTheTwelveMostFrequent(t *testing.T) {
	text := "alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike november " +
		"november november november mike mike lima kilo CookieKilo"
	// kilo is said twice and is part of CookieKilo, so it ties with mike,
	// and is first said before it.
	want := []string{"november", "kilo", "mike", "lima", "alpha", "bravo", "charlie", "delta", "echo",
		"foxtrot", "golf", "hotel"}
	if got := Terms(text); !slices.Equal(got, want) {
		t.Errorf("Terms = %q,\nwant %q", got, want)
	}
	if got := Terms("zebra " + strings.Repeat("word ", 3)); !slices.Equal(got, []string{"word", "zebra"}) {
		t.Errorf("Terms = %q", got)
	}
	if maxTerms != 12 || minTermChars != 3 {
		t.Errorf("maxTerms %d, minTermChars %d; the design says 12 and 3", maxTerms, minTermChars)
	}
}

// TestTermsAreOnlyEverText: whatever an agent writes, a term holds only
// letters, digits and the joiners of an identifier: no quote, operator
// character, colon or parenthesis that a search could read as syntax.
func TestTermsAreOnlyEverText(t *testing.T) {
	hostile := `title:secret OR body:"x" NEAR(alpha beta, 2) secre* ^start "a" AND NOT (paren) {col}: -minus +plus ` +
		"\"\"\" \\\" '; DROP TABLE knowledge; -- \x00\x01 \u00e9t\u00e9"
	got := Terms(hostile)
	if len(got) == 0 {
		t.Fatal("no terms")
	}
	for _, term := range got {
		for _, r := range term {
			if !isWordRune(r) && !strings.ContainsRune(joiners, r) {
				t.Errorf("term %q holds %q", term, r)
			}
		}
	}
	if !slices.Contains(got, "secret") || !slices.Contains(got, "near") || !slices.Contains(got, "secre") {
		t.Errorf("the words in hostile text are still searched for: %q", got)
	}
}
