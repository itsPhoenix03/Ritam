package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// loadChanges loads a settings file whose review.changes is body.
func loadChanges(t *testing.T, body string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ritam.yaml")
	if err := os.WriteFile(path, []byte("review:\n  changes:\n    "+body+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

// TestTheReviewPolicyDefaults: with nothing set a change set needs one
// approval, from reviewers chosen automatically, never its author, the
// human's not needed, and reviewers are asked after 20 seconds without a
// newer change set. config check shows the list as auto.
func TestTheReviewPolicyDefaults(t *testing.T) {
	d := Default().Review.Changes
	if d.Required != 1 || d.Reviewers == nil || len(d.Reviewers) != 0 || d.AllowSelf || d.Human ||
		d.Settle != 20*time.Second {
		t.Errorf("defaults: %+v", d)
	}
	settings, err := Explain(Default(), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range settings {
		got[s.Key] = s.Value
	}
	for key, want := range map[string]string{"review.changes.required": "1", "review.changes.reviewers": "auto",
		"review.changes.allowSelf": "false", "review.changes.human": "false", "review.changes.settle": "20s"} {
		if got[key] != want {
			t.Errorf("config check shows %s as %q, want %q", key, got[key], want)
		}
	}
}

// TestTheReviewPolicySettingsAreChecked: a negative number of approvals, a
// reviewers list that is neither auto nor names, a name that cannot be an
// agent's or one named twice, and a settle out of range are each refused
// by name; auto in any case, an empty list and the edges of the range are
// not.
func TestTheReviewPolicySettingsAreChecked(t *testing.T) {
	for _, tc := range []struct{ yaml, says string }{
		{"required: -1", "review.changes.required must be 0 or more, got -1"},
		{"required: many", "cannot unmarshal"},
		{"reviewers:", "review.changes.reviewers must be auto or a list of agent names"},
		{"reviewers: null", "review.changes.reviewers must be auto or a list of agent names"},
		{"reviewers: sonnet", "review.changes.reviewers must be auto or a list of agent names"},
		{"reviewers: {a: b}", "review.changes.reviewers must be auto or a list of agent names"},
		{"reviewers: [human]", "review.changes.reviewers:"},
		{"reviewers: ['bad name']", "review.changes.reviewers:"},
		{"reviewers: [sonnet, codex, sonnet]", "review.changes.reviewers names sonnet twice"},
		{"settle: -1s", "review.changes.settle must be between 0s and 10m0s, got -1s"},
		{"settle: 11m", "review.changes.settle must be between 0s and 10m0s, got 11m0s"},
		{"allowSelf: maybe", "cannot unmarshal"},
		{"humans: true", "humans"},
	} {
		if _, err := loadChanges(t, tc.yaml); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v", tc.yaml, err)
		}
	}
	for _, tc := range []struct {
		yaml string
		want []string
	}{
		{"reviewers: auto", []string{}},
		{"reviewers: AUTO", []string{}},
		{"reviewers: []", []string{}},
		{"reviewers: [sonnet, codex]", []string{"sonnet", "codex"}},
	} {
		c, err := loadChanges(t, tc.yaml)
		if err != nil {
			t.Errorf("%s: %v", tc.yaml, err)
			continue
		}
		if r := c.Review.Changes.Reviewers; r == nil || !slices.Equal([]string(r), tc.want) {
			t.Errorf("%s: reviewers %#v, want %v", tc.yaml, r, tc.want)
		}
	}
	c, err := loadChanges(t, "{required: 0, settle: 0s, allowSelf: true, human: true}")
	if err != nil {
		t.Fatal(err)
	}
	if rc := c.Review.Changes; rc.Required != 0 || rc.Settle != 0 || !rc.AllowSelf || !rc.Human {
		t.Errorf("the global settings may set any of them: %+v", rc)
	}
	if _, err := loadChanges(t, "settle: 10m"); err != nil {
		t.Errorf("the longest settle: %v", err)
	}
}

// TestProjectCannotLowerRequired: a cloned project's settings may not ask
// for fewer approvals than the global settings, let the author review its
// own change, or drop the human's approval the global settings ask for.
// Each is put back and named; the project's reviewers and settle are its
// own.
func TestProjectCannotLowerRequired(t *testing.T) {
	cfg, held := restrictChangesFrom(t,
		"review:\n  changes: {required: 2, human: true}\n",
		"review:\n  changes: {required: 1, allowSelf: true, human: false, reviewers: [sonnet], settle: 5s}\n")
	rc := cfg.Review.Changes
	if rc.Required != 2 || rc.AllowSelf || !rc.Human {
		t.Errorf("a project may not ask for less review: %+v", rc)
	}
	if !slices.Equal([]string(rc.Reviewers), []string{"sonnet"}) || rc.Settle != 5*time.Second {
		t.Errorf("the project's reviewers and settle are kept: %+v", rc)
	}
	for _, want := range []string{"review.changes.required", "review.changes.allowSelf", "review.changes.human"} {
		if !slices.Contains(held, want) {
			t.Errorf("the human must be told %s was held back: %q", want, held)
		}
	}
	if len(held) != 3 {
		t.Errorf("only what asks for less review is held: %q", held)
	}
	if !strings.Contains(HeldNotice(held, "global.yaml"), "less review of one") {
		t.Errorf("the notice says what was held back: %s", HeldNotice(held, "global.yaml"))
	}

	// Zero from a project that the global settings left at the default is
	// lower too.
	cfg, held = restrictChangesFrom(t, "review:\n  changes: {}\n", "review:\n  changes: {required: 0}\n")
	if cfg.Review.Changes.Required != DefaultReviewRequired || !slices.Contains(held, "review.changes.required") {
		t.Errorf("required %d, held %q", cfg.Review.Changes.Required, held)
	}
}

// TestAProjectMayAskForMoreReview: more approvals and the human's approval
// from a project are kept with nothing held, and the global settings may
// allow the author to review its own change for every project.
func TestAProjectMayAskForMoreReview(t *testing.T) {
	cfg, held := restrictChangesFrom(t,
		"review:\n  changes: {required: 0, allowSelf: true}\n",
		"review:\n  changes: {required: 3, human: true, reviewers: auto}\n")
	if len(held) != 0 {
		t.Errorf("nothing to hold back: %q", held)
	}
	rc := cfg.Review.Changes
	if rc.Required != 3 || !rc.Human || !rc.AllowSelf || len(rc.Reviewers) != 0 {
		t.Errorf("the project's stricter values are kept: %+v", rc)
	}
	cfg, held = restrictChangesFrom(t, "review:\n  changes: {allowSelf: true}\n", "review:\n  changes: {allowSelf: false}\n")
	if len(held) != 0 || cfg.Review.Changes.AllowSelf {
		t.Errorf("a project may refuse the author as a reviewer: %+v, held %q", cfg.Review.Changes, held)
	}
}

// TestTheChangeGateIsOnAndGlobalOnly: the change sets' gates hold a
// decision unless the settings say otherwise; config check shows it; only
// the global settings may turn it off, and a project that tries is held
// back and named. A project may leave it on when the global settings turn
// it off.
func TestTheChangeGateIsOnAndGlobalOnly(t *testing.T) {
	if !Default().Review.Changes.Gate {
		t.Fatal("the gate is off by default")
	}
	settings, err := Explain(Default(), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	shown := false
	for _, s := range settings {
		shown = shown || s.Key == "review.changes.gate" && s.Value == "true"
	}
	if !shown {
		t.Error("config check does not show review.changes.gate: true")
	}
	if c, err := loadChanges(t, "gate: false"); err != nil || c.Review.Changes.Gate {
		t.Errorf("the global settings may turn it off: %v", err)
	}
	if _, err := loadChanges(t, "gate: sometimes"); err == nil || !strings.Contains(err.Error(), "cannot unmarshal") {
		t.Errorf("a gate that is not a yes or a no: %v", err)
	}
	cfg, held := restrictChangesFrom(t, "review:\n  changes: {}\n", "review:\n  changes: {gate: false}\n")
	if !cfg.Review.Changes.Gate || !slices.Equal(held, []string{"review.changes.gate"}) {
		t.Errorf("a project turning the gate off: gate %v, held %q", cfg.Review.Changes.Gate, held)
	}
	cfg, held = restrictChangesFrom(t, "review:\n  changes: {gate: false}\n", "review:\n  changes: {gate: true}\n")
	if !cfg.Review.Changes.Gate || len(held) != 0 {
		t.Errorf("a project keeping the gate on: gate %v, held %q", cfg.Review.Changes.Gate, held)
	}
}
