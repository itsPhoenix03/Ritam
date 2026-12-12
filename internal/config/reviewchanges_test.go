package config

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestTheChangeChecksDefaultsAreTheExamples: ritam.example.yaml shows
// review.changes as the defaults are, and the defaults are valid.
func TestTheChangeChecksDefaultsAreTheExamples(t *testing.T) {
	d := Default().Review.Changes
	if d.MaxFiles != 50 || d.MaxLines != 2000 || d.MaxDeletes != 20 || len(d.Sensitive) == 0 || len(d.Tests) == 0 ||
		d.Weakening == nil || len(d.Weakening) != 0 {
		t.Errorf("defaults: %+v", d)
	}
	if errs := d.validate(); len(errs) != 0 {
		t.Errorf("the defaults are refused: %v", errs)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(example.Review.Changes, d) {
		t.Errorf("ritam.example.yaml shows the defaults:\n got %+v\nwant %+v", example.Review.Changes, d)
	}
}

// TestTheChangeChecksSettingsAreChecked: a glob that is empty or reaches
// outside the workspace, a pattern that is no regular expression, a limit
// of zero or less and a list left empty are each refused by name.
func TestTheChangeChecksSettingsAreChecked(t *testing.T) {
	for _, tc := range []struct{ yaml, says string }{
		{"sensitive: ['']", "review.changes.sensitive has an empty pattern"},
		{"sensitive: [/etc/**]", `review.changes.sensitive: "/etc/**" must be a glob relative to the workspace`},
		{"tests: ['../x/**']", `review.changes.tests: "../x/**" must be a glob relative to the workspace`},
		{"sensitive:", "review.changes.sensitive must be a list of globs; write [] for none"},
		{"tests: null", "review.changes.tests must be a list of globs; write [] for none"},
		{"weakening: ['(']", `review.changes.weakening: "(" is not a regular expression`},
		{"weakening: [' ']", "review.changes.weakening has an empty pattern"},
		{"maxFiles: 0", "review.changes.maxFiles must be positive, got 0"},
		{"maxLines: -1", "review.changes.maxLines must be positive, got -1"},
		{"maxDeletes: 0", "review.changes.maxDeletes must be positive, got 0"},
		{"maxFile: 10", "maxFile"},
	} {
		path := filepath.Join(t.TempDir(), "ritam.yaml")
		if err := os.WriteFile(path, []byte("review:\n  changes:\n    "+tc.yaml+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v", tc.yaml, err)
		}
	}
	path := filepath.Join(t.TempDir(), "ritam.yaml")
	if err := os.WriteFile(path, []byte("review:\n  changes: {sensitive: [], tests: [], weakening: ['x\\s*=\\s*0'],"+
		" maxFiles: 1, maxLines: 1, maxDeletes: 1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(path); err != nil || len(c.Review.Changes.Sensitive) != 0 || c.Review.Changes.Sensitive == nil {
		t.Errorf("none, and the least limits, are allowed: %v", err)
	}
}

// TestAProjectCannotCheckAChangeLess: a cloned project's settings may not
// drop a glob or a pattern the global settings list, nor raise a limit.
// Each is put back and named; what the project adds or lowers is kept.
func TestAProjectCannotCheckAChangeLess(t *testing.T) {
	cfg, held := restrictChangesFrom(t,
		"review:\n  changes: {weakening: [NO_VERIFY], maxLines: 1000}\n",
		"review:\n  changes: {sensitive: [.github/**, deploy/**], tests: [], weakening: [SKIP=1],"+
			" maxFiles: 51, maxLines: 1001, maxDeletes: 21}\n")
	rc, d := cfg.Review.Changes, Default().Review.Changes
	for _, g := range d.Sensitive {
		if !slices.Contains(rc.Sensitive, g) {
			t.Errorf("a project may not drop the sensitive glob %s: %v", g, rc.Sensitive)
		}
	}
	if !slices.Contains(rc.Sensitive, "deploy/**") || !slices.Contains(rc.Weakening, "SKIP=1") ||
		!slices.Contains(rc.Weakening, "NO_VERIFY") || !slices.Equal(rc.Tests, d.Tests) {
		t.Errorf("the global entries are kept and the project's added: %+v", rc)
	}
	if rc.MaxFiles != 50 || rc.MaxLines != 1000 || rc.MaxDeletes != 20 {
		t.Errorf("a project may not raise a limit: %+v", rc)
	}
	for _, want := range []string{"review.changes.sensitive: .gitlab-ci.yml", "review.changes.sensitive: .git/**",
		"review.changes.tests: **/*_test.go", "review.changes.weakening: NO_VERIFY", "review.changes.maxFiles",
		"review.changes.maxLines", "review.changes.maxDeletes"} {
		if !slices.Contains(held, want) {
			t.Errorf("the human must be told %s was held back: %q", want, held)
		}
	}
	if slices.Contains(held, "review.changes.sensitive: .github/**") {
		t.Errorf("only what the project dropped is named: %q", held)
	}
	if !strings.Contains(HeldNotice(held, "global.yaml"), "fewer checks on a change") {
		t.Errorf("the notice says what was held back: %s", HeldNotice(held, "global.yaml"))
	}
}

// TestAProjectMayCheckAChangeMore: a project that adds globs and patterns
// and lowers the limits has nothing held back, and config check shows
// where each value came from; the global settings may loosen them.
func TestAProjectMayCheckAChangeMore(t *testing.T) {
	cfg, held := restrictChangesFrom(t,
		"review:\n  changes: {sensitive: [], maxFiles: 500}\n",
		"review:\n  changes: {sensitive: [deploy/**], weakening: [SKIP=1], maxFiles: 10, maxDeletes: 5}\n")
	if len(held) != 0 {
		t.Errorf("nothing to hold back: %q", held)
	}
	rc := cfg.Review.Changes
	if !slices.Equal(rc.Sensitive, []string{"deploy/**"}) || rc.MaxFiles != 10 || rc.MaxDeletes != 5 ||
		rc.MaxLines != DefaultReviewMaxLines {
		t.Errorf("the project's stricter values are kept: %+v", rc)
	}
	settings, err := Explain(cfg, nil, held, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range settings {
		got[s.Key] = s.Value
	}
	for key, want := range map[string]string{"review.changes.maxFiles": "10", "review.changes.maxDeletes": "5",
		"review.changes.maxLines": "2000"} {
		if got[key] != want {
			t.Errorf("config check shows %s as %q, want %q", key, got[key], want)
		}
	}
	for _, key := range []string{"review.changes.sensitive", "review.changes.tests", "review.changes.weakening"} {
		if _, ok := got[key]; !ok {
			t.Errorf("config check lists %s: %v", key, slices.Sorted(maps.Keys(got)))
		}
	}
}
