package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestReviewScriptsDefaults: scripts are followed three levels deep, as
// the example says.
func TestReviewScriptsDefaults(t *testing.T) {
	s := Default().Review.Scripts
	if !s.Follow || s.Depth != 3 {
		t.Errorf("defaults %+v", s)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if example.Review.Scripts != s {
		t.Errorf("ritam.example.yaml shows the defaults: %+v", example.Review.Scripts)
	}
	// A file that sets only one key keeps the default of the other.
	p := filepath.Join(t.TempDir(), "ritam.yaml")
	_ = os.WriteFile(p, []byte("review: {scripts: {depth: 5}}\n"), 0o600)
	cfg, err := LoadLayers(p)
	if err != nil || !cfg.Review.Scripts.Follow || cfg.Review.Scripts.Depth != 5 {
		t.Errorf("one key set: %+v %v", cfg, err)
	}
}

// TestReviewScriptsInvalidValuesAreRefused: each bad value is named with
// its key and the values allowed.
func TestReviewScriptsInvalidValuesAreRefused(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"review: {scripts: {depth: 0}}", "review.scripts.depth must be 1 to 5, got 0"},
		{"review: {scripts: {depth: -1}}", "review.scripts.depth must be 1 to 5, got -1"},
		{"review: {scripts: {depth: 6}}", "review.scripts.depth must be 1 to 5, got 6"},
		{"review: {scripts: {follow: maybe}}", "cannot unmarshal"},
		{"review: {scripts: {folow: true}}", "folow"},
	} {
		p := filepath.Join(t.TempDir(), "ritam.yaml")
		if err := os.WriteFile(p, []byte(tc.yaml+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadLayers(p)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error saying %q", tc.yaml, err, tc.want)
		}
	}
	for d := 1; d <= MaxScriptDepth; d++ {
		c := Default()
		c.Review.Scripts.Depth = d
		if err := c.Validate(); err != nil {
			t.Errorf("depth %d is fine: %v", d, err)
		}
	}
}

// TestAProjectCannotFollowFewerScripts: a cloned project's settings may
// not turn following off or follow fewer levels. Each is put back and
// named.
func TestAProjectCannotFollowFewerScripts(t *testing.T) {
	cfg, held := restrictChangesFrom(t, "review: {scripts: {depth: 4}}\n",
		"review: {scripts: {follow: false, depth: 1}}\n")
	if s := cfg.Review.Scripts; !s.Follow || s.Depth != 4 {
		t.Errorf("the global settings stand: %+v", s)
	}
	for _, want := range []string{"review.scripts.follow", "review.scripts.depth"} {
		if !slices.Contains(held, want) {
			t.Errorf("%s is held back and named: %v", want, held)
		}
	}
}

// TestAProjectMayFollowMoreScripts: a project may follow deeper, and turn
// following on where the global settings turned it off; nothing is held.
func TestAProjectMayFollowMoreScripts(t *testing.T) {
	cfg, held := restrictChangesFrom(t, "review: {scripts: {depth: 2}}\n", "review: {scripts: {depth: 5}}\n")
	if len(held) != 0 || cfg.Review.Scripts.Depth != 5 {
		t.Errorf("deeper is the project's to say: %v %+v", held, cfg.Review.Scripts)
	}
	cfg, held = restrictChangesFrom(t, "review: {scripts: {follow: false}}\n", "review: {scripts: {follow: true}}\n")
	if len(held) != 0 || !cfg.Review.Scripts.Follow {
		t.Errorf("a project may turn following on: %v %+v", held, cfg.Review.Scripts)
	}
	// With following off in the global settings, a project that says
	// nothing leaves it off: the global settings are the user's.
	cfg, held = restrictChangesFrom(t, "review: {scripts: {follow: false}}\n", "review: {mode: manual}\n")
	if len(held) != 0 || cfg.Review.Scripts.Follow {
		t.Errorf("off globally: %v %+v", held, cfg.Review.Scripts)
	}
}

// TestExplainShowsScriptFollowing: config check lists both keys, and says
// where a value came from and that a project's was held back.
func TestExplainShowsScriptFollowing(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	_ = os.MkdirAll(root, 0o700)
	global, project := filepath.Join(dir, "global.yaml"), filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(global, []byte("review: {scripts: {depth: 4}}\n"), 0o600)
	_ = os.WriteFile(project, []byte("review: {scripts: {follow: false}}\n"), 0o600)
	g, err := LoadLayers(global)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadLayers(global, project)
	if err != nil {
		t.Fatal(err)
	}
	held := cfg.RestrictProject(g, root)
	settings, err := Explain(cfg, []Layer{{"global", global}, {"project", project}}, held, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Setting{}
	for _, s := range settings {
		got[s.Key] = s
	}
	for key, want := range map[string]Setting{
		"review.scripts.follow": {Value: "true", Source: "the project's value was held back"},
		"review.scripts.depth":  {Value: "4", Source: "global (" + global + ")"},
	} {
		s, ok := got[key]
		if !ok {
			t.Errorf("%s is not listed", key)
			continue
		}
		if s.Value != want.Value || s.Source != want.Source {
			t.Errorf("%s = %q from %q, want %q from %q", key, s.Value, s.Source, want.Value, want.Source)
		}
	}
}
