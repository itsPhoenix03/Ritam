package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestLanesDefaults: lanes are off, made by copying, share nothing and are
// kept 72 hours after their task ends; the example shows the defaults.
func TestLanesDefaults(t *testing.T) {
	l := Default().Lanes
	if l.Enabled || l.Mode != "copy" || len(l.Share) != 0 || l.Keep != 72*time.Hour {
		t.Errorf("defaults %+v", l)
	}
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	e := example.Lanes
	if e.Enabled != l.Enabled || e.Mode != l.Mode || !slices.Equal(e.Share, l.Share) || e.Keep != l.Keep {
		t.Errorf("ritam.example.yaml shows the defaults: %+v", e)
	}
	// A file that does not mention lanes gets the defaults.
	p := filepath.Join(t.TempDir(), "ritam.yaml")
	if err := os.WriteFile(p, []byte("lanes: {enabled: true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadLayers(p)
	if err != nil || !c.Lanes.Enabled || c.Lanes.Mode != "copy" || c.Lanes.Keep != 72*time.Hour {
		t.Errorf("what a file leaves out keeps its default: %v %+v", err, c.Lanes)
	}
}

// TestLanesInvalidValuesAreRefused: each bad value is named with its key,
// and a shared folder must be one folder inside the workspace, never
// ritam's own or .git.
func TestLanesInvalidValuesAreRefused(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"lanes: {mode: clone}", `lanes.mode must be copy or git-worktree, got "clone"`},
		{`lanes: {mode: ""}`, `lanes.mode must be copy or git-worktree, got ""`},
		{"lanes: {mode: Copy}", `lanes.mode must be copy or git-worktree, got "Copy"`},
		{"lanes: {keep: -1h}", "lanes.keep must not be negative, got -1h0m0s"},
		{"lanes: {keep: soon}", "cannot unmarshal"},
		{`lanes: {share: [""]}`, `lanes.share: "" is empty`},
		{`lanes: {share: ["  "]}`, `lanes.share: "  " is empty`},
		{`lanes: {share: ["node_modules/*"]}`, `"node_modules/*" must be a folder's path, not a glob`},
		{`lanes: {share: ["**"]}`, `must be a folder's path, not a glob`},
		{`lanes: {share: ["/abs"]}`, `lanes.share: "/abs" must be a folder's path relative to the workspace`},
		{`lanes: {share: ["C:/x"]}`, `must be a folder's path relative to the workspace`},
		{`lanes: {share: ['C:\x']}`, `must be a folder's path relative to the workspace`},
		{`lanes: {share: ["../x"]}`, `must be a folder's path relative to the workspace`},
		{`lanes: {share: ["a/../../x"]}`, `must be a folder's path relative to the workspace`},
		{`lanes: {share: ["a/../b"]}`, `must be a folder's path relative to the workspace`},
		{`lanes: {share: ["./a"]}`, `must be a folder's path relative to the workspace`},
		{`lanes: {share: ["a/"]}`, `must be a folder's path relative to the workspace`},
		{`lanes: {share: ["."]}`, `must be a folder's path relative to the workspace`},
		{`lanes: {share: ["~/x"]}`, `must be a folder's path relative to the workspace`},
		{`lanes: {share: [".ritam"]}`, `".ritam" is ritam's own folder or a .git folder`},
		{`lanes: {share: [".Ritam/lanes"]}`, `is ritam's own folder or a .git folder`},
		{`lanes: {share: [".git"]}`, `".git" is ritam's own folder or a .git folder`},
		{`lanes: {share: ["vendor/x/.GIT/objects"]}`, `is ritam's own folder or a .git folder`},
		{"lanes: {sharing: []}", "sharing"},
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
	for _, ok := range []LanesConfig{
		{Mode: "copy", Keep: 0},
		{Mode: "git-worktree", Keep: time.Hour, Share: []string{"node_modules", "web/node_modules", ".venv", "x.git"}},
	} {
		c := Default()
		c.Lanes = ok
		if err := c.Validate(); err != nil {
			t.Errorf("%+v is fine: %v", ok, err)
		}
	}
}

// TestAProjectCannotIsolateLess: a cloned project's settings may not turn
// lanes off, have ritam run git, share a folder the global settings do not
// list, or keep a finished task's lanes for less time. Each is put back
// and named.
func TestAProjectCannotIsolateLess(t *testing.T) {
	cfg, held := restrictChangesFrom(t,
		"lanes: {enabled: true, share: [node_modules], keep: 100h}\n",
		"lanes: {enabled: false, mode: git-worktree, share: [node_modules, src, .venv], keep: 99h}\n")
	l := cfg.Lanes
	if !l.Enabled || l.Mode != "copy" || !slices.Equal(l.Share, []string{"node_modules"}) || l.Keep != 100*time.Hour {
		t.Errorf("the global settings stand: %+v", l)
	}
	all := strings.Join(held, "|")
	for _, want := range []string{"lanes.enabled", "lanes.mode", "lanes.share: src", "lanes.share: .venv", "lanes.keep"} {
		if !slices.Contains(held, want) {
			t.Errorf("%s is held back and named: %s", want, all)
		}
	}
	if strings.Contains(all, "node_modules") {
		t.Errorf("a folder the global settings share is not held: %s", all)
	}
	if msg := HeldNotice(held, "global.yaml"); !strings.Contains(msg, "less isolation between agents") {
		t.Errorf("the notice says why: %s", msg)
	}
	// Sharing nothing is the global settings' default; any folder a project
	// adds is held.
	cfg, held = restrictChangesFrom(t, "", "lanes: {share: [node_modules]}\n")
	if len(cfg.Lanes.Share) != 0 || !slices.Contains(held, "lanes.share: node_modules") {
		t.Errorf("a project cannot share a folder of its own: %v %+v", held, cfg.Lanes)
	}
}

// TestAProjectMayIsolateMore: a project may turn lanes on, keep git
// worktrees the global settings chose, drop a shared folder and keep
// lanes for longer; nothing is held back.
func TestAProjectMayIsolateMore(t *testing.T) {
	cfg, held := restrictChangesFrom(t,
		"lanes: {mode: git-worktree, share: [node_modules, .venv], keep: 10h}\n",
		"lanes: {enabled: true, mode: git-worktree, share: [.venv], keep: 1000h}\n")
	if len(held) != 0 {
		t.Errorf("nothing to hold back: %v", held)
	}
	l := cfg.Lanes
	if !l.Enabled || l.Mode != "git-worktree" || !slices.Equal(l.Share, []string{".venv"}) || l.Keep != 1000*time.Hour {
		t.Errorf("isolating more is the project's to say: %+v", l)
	}
	cfg, held = restrictChangesFrom(t, "lanes: {mode: git-worktree}\n", "lanes: {mode: copy}\n")
	if len(held) != 0 || cfg.Lanes.Mode != "copy" {
		t.Errorf("a project may copy where the global settings make worktrees: %v %+v", held, cfg.Lanes)
	}
	cfg, held = restrictChangesFrom(t, "", "lanes: {share: []}\n")
	if len(held) != 0 || len(cfg.Lanes.Share) != 0 || cfg.Lanes.Enabled {
		t.Errorf("an empty list holds nothing back: %v %+v", held, cfg.Lanes)
	}
}

// TestExplainShowsLanes: config check lists every lanes key, and says
// where a value came from and that a project's was held back.
func TestExplainShowsLanes(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	_ = os.MkdirAll(root, 0o700)
	global, project := filepath.Join(dir, "global.yaml"), filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(global, []byte("lanes: {keep: 1h}\n"), 0o600)
	_ = os.WriteFile(project, []byte("lanes: {enabled: true, mode: git-worktree}\n"), 0o600)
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
		"lanes.enabled": {Value: "true", Source: "project (" + project + ")"},
		"lanes.mode":    {Value: "copy", Source: "the project's value was held back"},
		"lanes.share":   {Value: "[]"},
		"lanes.keep":    {Value: "1h0m0s", Source: "global (" + global + ")"},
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
