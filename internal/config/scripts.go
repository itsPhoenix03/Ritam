package config

import "fmt"

// ReviewScripts says how the review checks the scripts a call runs through
// a script runner: npm run build runs the build script in package.json,
// make the recipes in the makefile, just a recipe in the justfile. With
// Follow on, the review reads that file when the call is made and checks
// each command of the script as it would one on the command line; a script
// it cannot read whole is asked about at access levels 1 and 2 and in
// manual mode, and recorded at level 3.
//
// A project may only follow more: turning Follow off or lowering Depth is
// held back.
type ReviewScripts struct {
	// Follow turns following scripts on.
	Follow bool `yaml:"follow"`
	// Depth is how many levels of scripts are followed: 1 the script the
	// call runs, 2 also a script that one runs (npm run build running npm
	// run compile), and so on, up to MaxScriptDepth.
	Depth int `yaml:"depth"`
}

// The script-following settings used when nothing sets them, and the
// deepest that may be set: each level is parsed one level deeper, within
// the review parser's own limit.
const (
	DefaultScriptDepth = 3
	MaxScriptDepth     = 5
)

func defaultReviewScripts() ReviewScripts {
	return ReviewScripts{Follow: true, Depth: DefaultScriptDepth}
}

func (s ReviewScripts) validate() []error {
	if s.Depth < 1 || s.Depth > MaxScriptDepth {
		return []error{fmt.Errorf("config: review.scripts.depth must be 1 to %d, got %d", MaxScriptDepth, s.Depth)}
	}
	return nil
}

// restrictScripts holds back what a project's settings ask of following
// scripts beyond the global settings, and names it through hold: a script
// left unread is a command left unchecked.
func (c *Config) restrictScripts(global ReviewScripts, hold func(string)) {
	s := &c.Review.Scripts
	if global.Follow && !s.Follow {
		hold("review.scripts.follow")
		s.Follow = true
	}
	if s.Depth < global.Depth {
		hold("review.scripts.depth")
		s.Depth = global.Depth
	}
}
