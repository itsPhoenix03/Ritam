package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review/facts"
)

// TestTheReviewFollowsScriptsAsConfigured: with review.scripts.follow on,
// the default, the review reads the workspace's package.json and checks
// the script npm run runs, as deep as review.scripts.depth says; with it
// off in the global settings, it reads nothing.
func TestTheReviewFollowsScriptsAsConfigured(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"scripts": {"build": "rm -rf /"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	e := reviewEnv(cfg, config.Workspace{Root: root})
	if e.Scripts.Read == nil || e.Scripts.Depth != config.DefaultScriptDepth {
		t.Fatalf("scripts: %+v", e.Scripts)
	}
	c := facts.Shell(facts.Bash, "npm run build", root, e)
	found := false
	for _, cmd := range c.Commands {
		if cmd.Program == "rm" && cmd.Via == "npm run build" {
			found = true
		}
	}
	if !found || c.ScriptsUnresolved() {
		t.Errorf("the build script is not followed: %+v", c.Scripts)
	}
	cfg.Review.Scripts.Depth = 5
	if e := reviewEnv(cfg, config.Workspace{Root: root}); e.Scripts.Depth != 5 {
		t.Errorf("depth: %+v", e.Scripts)
	}
	cfg.Review.Scripts.Follow = false
	e = reviewEnv(cfg, config.Workspace{Root: root})
	if e.Scripts.Read != nil {
		t.Fatalf("following off: %+v", e.Scripts)
	}
	if c := facts.Shell(facts.Bash, "npm run build", root, e); len(c.Scripts) != 0 || len(c.Commands) != 1 {
		t.Errorf("following off, yet followed: %+v", c.Scripts)
	}
}

// TestTheReviewKnowsTheAccessLevel: the review's settings carry the
// workspace's level as it is now, and files only when nothing tells it.
func TestTheReviewKnowsTheAccessLevel(t *testing.T) {
	c := newReviewControl(config.Default(), true)
	if s := c.settings(); s.Level != domain.AccessFilesOnly {
		t.Errorf("no level: %+v", s)
	}
	level := domain.AccessBuildAndTest
	c.level = func() domain.AccessLevel { return level }
	if s := c.settings(); s.Level != domain.AccessBuildAndTest {
		t.Errorf("level 2: %+v", s)
	}
	level = domain.AccessAnyCommand
	if s := c.settings(); s.Level != domain.AccessAnyCommand {
		t.Errorf("a change is seen at once: %+v", s)
	}
}

// TestTheBuiltReviewSeesTheAccessLevel: the review the app builds is told
// the level the human sets, both ways.
func TestTheBuiltReviewSeesTheAccessLevel(t *testing.T) {
	sys := realAgentsSystem(t, false)
	ctx := context.Background()
	for _, l := range []domain.AccessLevel{domain.AccessAnyCommand, domain.AccessFilesOnly} {
		if _, err := sys.Service.SetAccess(ctx, ports.AccessChange{Level: l}); err != nil {
			t.Fatal(err)
		}
		if s := sys.Service.review.settings(); s.Level != l {
			t.Errorf("level %v: %+v", l, s)
		}
	}
}
