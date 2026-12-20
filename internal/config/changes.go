package config

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ritam/internal/brand"
)

// ChangesConfig says how ritam records what agents change in the
// workspace: a snapshot before and after every turn of an agent that may
// write, with the content of the files it changed kept, so that a change
// can be shown and undone.
//
// A project may only make capture see more or keep more. Turning it off,
// leaving more out (.gitignore when the global settings do not respect it,
// globs the global settings do not list), letting writing turns overlap,
// keeping larger files or keeping contents for less time is held back.
type ChangesConfig struct {
	// Enabled turns change capture on. Only the global settings may turn
	// it off.
	Enabled bool `yaml:"enabled"`
	// RespectGitignore leaves out what .gitignore files ignore: an ignored
	// folder is not looked into, and an ignored file is noted by its hash
	// only, with no copy of its content kept.
	RespectGitignore bool `yaml:"respectGitignore"`
	// Exclude are more paths to leave out, as globs relative to the
	// workspace in the review rules' syntax ("dist/**", "**/*.log").
	Exclude []string `yaml:"exclude"`
	// MaxFileBytes is the largest file whose content is kept. A larger
	// file's change is seen, by its hash, but cannot be shown or undone.
	MaxFileBytes int64 `yaml:"maxFileBytes"`
	// MaxDiffLines is the most lines a file may have, old and new together,
	// to be diffed line by line; a longer one is shown as "large file
	// changed" with its line counts. Diffing costs time with the length.
	MaxDiffLines int `yaml:"maxDiffLines"`
	// SerializeWriters lets one turn of an agent that may write run at a
	// time in the workspace, so each change is told apart from the others.
	SerializeWriters bool `yaml:"serializeWriters"`
	// KeepBlobs is how long a kept content that no recorded change needs
	// any more stays before it is removed.
	KeepBlobs time.Duration `yaml:"keepBlobs"`
}

// The change-capture settings used when nothing sets them.
const (
	DefaultMaxFileBytes = 4 << 20
	DefaultMaxDiffLines = 20000
	DefaultKeepBlobs    = 720 * time.Hour
)

func defaultChanges() ChangesConfig {
	return ChangesConfig{Enabled: true, RespectGitignore: true, MaxFileBytes: DefaultMaxFileBytes,
		MaxDiffLines: DefaultMaxDiffLines, SerializeWriters: true, KeepBlobs: DefaultKeepBlobs}
}

func (c ChangesConfig) validate() []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("config: "+format, a...)) }
	if c.MaxFileBytes <= 0 {
		bad("changes.maxFileBytes must be positive, got %d", c.MaxFileBytes)
	}
	if c.MaxDiffLines <= 0 {
		bad("changes.maxDiffLines must be positive, got %d", c.MaxDiffLines)
	}
	if c.KeepBlobs <= 0 {
		bad("changes.keepBlobs must be positive, got %s", c.KeepBlobs)
	}
	for _, p := range c.Exclude {
		switch {
		case strings.TrimSpace(p) == "":
			bad("changes.exclude has an empty pattern")
		case !insideGlob(p):
			bad("changes.exclude: %q must be a glob relative to the workspace, inside it", p)
		}
	}
	return errs
}

// insideGlob reports whether a glob names paths relative to the workspace
// and inside it. Snapshots match globs against relative paths, so an
// absolute one, a placeholder for a place (~, {workspace}) or a .. would
// leave nothing out while seeming to.
func insideGlob(p string) bool {
	s := filepath.ToSlash(p)
	if filepath.IsAbs(p) || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || strings.HasPrefix(s, "{") ||
		len(s) >= 2 && s[1] == ':' {
		return false
	}
	return !slices.Contains(strings.Split(s, "/"), "..")
}

// LanesConfig says whether, and how, each agent that may write works in a
// lane: a private copy of the workspace for one task, under
// .ritam/lanes/<task>/<agent>, whose changes reach the workspace only by
// landing.
//
// A project may only ask for more isolation: turning lanes off, the
// git-worktree mode (ritam never runs git unless the global settings say
// so), a folder to share the global settings do not list, or keeping a
// finished task's lanes for less time is held back.
type LanesConfig struct {
	// Enabled gives each agent that may write a lane of its own. Off, they
	// all work in the workspace, as before lanes.
	Enabled bool `yaml:"enabled"`
	// Mode is how a lane is made: copy (every file copied, cloned where the
	// file system can) or git-worktree (a git worktree; only the global
	// settings may choose it, and it is not built yet).
	Mode string `yaml:"mode"`
	// Share are folders, relative to the workspace, to link into each lane
	// instead of copying (node_modules, say). A link is only made where
	// the agent's sandbox has verified that it confines its writes;
	// nothing verifies that yet, so each is copied, and the refusal
	// logged.
	Share []string `yaml:"share"`
	// Keep is how long the lanes of a task that ended are kept, for the
	// human to look at, before they are removed.
	Keep time.Duration `yaml:"keep"`
}

// The lane settings used when nothing sets them.
const (
	LaneModeCopy        = "copy"
	LaneModeGitWorktree = "git-worktree"
	DefaultLaneKeep     = 72 * time.Hour
)

func defaultLanes() LanesConfig {
	return LanesConfig{Mode: LaneModeCopy, Keep: DefaultLaneKeep}
}

func (l LanesConfig) validate() []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("config: "+format, a...)) }
	if l.Mode != LaneModeCopy && l.Mode != LaneModeGitWorktree {
		bad("lanes.mode must be %s or %s, got %q", LaneModeCopy, LaneModeGitWorktree, l.Mode)
	}
	if l.Keep < 0 {
		bad("lanes.keep must not be negative, got %s", l.Keep)
	}
	for _, f := range l.Share {
		if why := shareFolderProblem(f); why != "" {
			bad("lanes.share: %q %s", f, why)
		}
	}
	return errs
}

// shareFolderProblem says what is wrong with a lanes.share entry, or "".
// An entry names one folder inside the workspace, by its path relative to
// it; ritam's own folder and .git are never put in a lane, linked or not.
func shareFolderProblem(f string) string {
	s := filepath.ToSlash(f)
	switch {
	case strings.TrimSpace(s) == "":
		return "is empty"
	case strings.ContainsAny(s, "*?[{"):
		return "must be a folder's path, not a glob"
	case !insideGlob(s) || path.Clean(s) != s || s == "." || !filepath.IsLocal(filepath.FromSlash(s)):
		return "must be a folder's path relative to the workspace, inside it"
	}
	for _, part := range strings.Split(s, "/") {
		if strings.EqualFold(part, brand.HiddenDir()) || strings.EqualFold(part, ".git") {
			return "is ritam's own folder or a .git folder, which no lane holds"
		}
	}
	return ""
}

// restrictLanes holds back what a project's settings ask of lanes beyond
// the global settings, and names it through hold.
func (c *Config) restrictLanes(global LanesConfig, hold func(string)) {
	l := &c.Lanes
	if global.Enabled && !l.Enabled {
		hold("lanes.enabled")
		l.Enabled = true
	}
	// Ritam runs git only when the global settings say so.
	if l.Mode == LaneModeGitWorktree && global.Mode != LaneModeGitWorktree {
		hold("lanes.mode")
		l.Mode = global.Mode
	}
	// A shared folder is linked into lanes instead of copied, which is less
	// isolation; a project may drop a folder the global settings share, not
	// add one.
	var kept []string
	for _, f := range l.Share {
		if slices.Contains(global.Share, f) {
			kept = append(kept, f)
		} else {
			hold("lanes.share: " + f)
		}
	}
	l.Share = kept
	// A finished task's lanes hold what its agents did; a project may keep
	// them longer, never shorter.
	if l.Keep < global.Keep {
		hold("lanes.keep")
		l.Keep = global.Keep
	}
}

// restrictChanges holds back what a project's settings ask of change
// capture beyond the global settings, and names it through hold.
func (c *Config) restrictChanges(global ChangesConfig, hold func(string)) {
	ch := &c.Changes
	if global.Enabled && !ch.Enabled {
		hold("changes.enabled")
		ch.Enabled = true
	}
	if ch.RespectGitignore && !global.RespectGitignore {
		hold("changes.respectGitignore")
		ch.RespectGitignore = false
	}
	// A list in a settings file replaces the one before it, so a project
	// may drop a global glob (and see more) but not add one of its own.
	var kept []string
	for _, p := range ch.Exclude {
		if slices.Contains(global.Exclude, p) {
			kept = append(kept, p)
		} else {
			hold("changes.exclude: " + p)
		}
	}
	ch.Exclude = kept
	if ch.MaxFileBytes > global.MaxFileBytes {
		hold("changes.maxFileBytes")
		ch.MaxFileBytes = global.MaxFileBytes
	}
	// A longer limit is more time spent diffing whatever a project's files
	// hold; a project may diff less, not more.
	if ch.MaxDiffLines > global.MaxDiffLines {
		hold("changes.maxDiffLines")
		ch.MaxDiffLines = global.MaxDiffLines
	}
	if global.SerializeWriters && !ch.SerializeWriters {
		hold("changes.serializeWriters")
		ch.SerializeWriters = true
	}
	// Kept contents are what a change is undone from; a project may keep
	// them longer, never shorter.
	if ch.KeepBlobs < global.KeepBlobs {
		hold("changes.keepBlobs")
		ch.KeepBlobs = global.KeepBlobs
	}
}
