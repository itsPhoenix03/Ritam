package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ReviewChangesConfig says what the automated checks on a change set look
// for (review.changes): which files run automation and CI, which are
// tests, what added lines weaken a gate, and how large a change may be
// before it is noted. The checks are in internal/review/changecheck.
//
// A project may make the checks stricter, never looser: it may add globs
// and patterns and lower the limits; dropping one the global settings list
// or raising a limit is held back. The global settings may do either.
type ReviewChangesConfig struct {
	// Sensitive are the files that run automation and CI, as globs
	// relative to the workspace in the review rules' syntax: a change to
	// one needs a reviewer.
	Sensitive []string `yaml:"sensitive"`
	// Tests are the test files, as globs like Sensitive's: deleting one,
	// or taking assertions out of one, needs a reviewer.
	Tests []string `yaml:"tests"`
	// Weakening are regular expressions (Go's syntax) an added line is held
	// against besides the built-in ways of weakening a gate.
	Weakening []string `yaml:"weakening"`
	// MaxFiles and MaxLines: a change of more files, or of more lines added
	// and removed, is noted as large.
	MaxFiles int `yaml:"maxFiles"`
	MaxLines int `yaml:"maxLines"`
	// MaxDeletes: deleting more files than this in one change needs a
	// reviewer.
	MaxDeletes int `yaml:"maxDeletes"`
}

// The change-check settings used when nothing sets them.
const (
	DefaultReviewMaxFiles   = 50
	DefaultReviewMaxLines   = 2000
	DefaultReviewMaxDeletes = 20
)

func defaultReviewChanges() ReviewChangesConfig {
	return ReviewChangesConfig{
		Sensitive: []string{".github/**", ".gitlab-ci.yml", "azure-pipelines.yml", "Jenkinsfile", ".circleci/**",
			".husky/**", ".pre-commit-config.yaml", ".git/**", ".vscode/tasks.json", ".devcontainer/**"},
		Tests: []string{"**/*_test.go", "**/test_*.py", "**/*_test.py", "**/tests/**", "**/*.test.*", "**/*.spec.*",
			"**/__tests__/**", "**/*Tests.cs", "**/*Test.java", "**/test/**/*.cpp", "**/*_test.cpp", "**/*_test.rs",
			"**/tests/*.rs"},
		Weakening:  []string{},
		MaxFiles:   DefaultReviewMaxFiles,
		MaxLines:   DefaultReviewMaxLines,
		MaxDeletes: DefaultReviewMaxDeletes,
	}
}

func (c ReviewChangesConfig) validate() []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("config: "+format, a...)) }
	for _, list := range []struct {
		key   string
		globs []string
	}{{"sensitive", c.Sensitive}, {"tests", c.Tests}} {
		// Left empty (a key with no value) the checks would take their
		// defaults while config check showed none; [] says none plainly.
		if list.globs == nil {
			bad("review.changes.%s must be a list of globs; write [] for none", list.key)
		}
		for _, g := range list.globs {
			switch {
			case strings.TrimSpace(g) == "":
				bad("review.changes.%s has an empty pattern", list.key)
			case !insideGlob(g):
				bad("review.changes.%s: %q must be a glob relative to the workspace, inside it", list.key, g)
			}
		}
	}
	for _, p := range c.Weakening {
		if strings.TrimSpace(p) == "" {
			bad("review.changes.weakening has an empty pattern")
		} else if _, err := regexp.Compile(p); err != nil {
			bad("review.changes.weakening: %q is not a regular expression: %v", p, err)
		}
	}
	for _, limit := range []struct {
		key string
		v   int
	}{{"maxFiles", c.MaxFiles}, {"maxLines", c.MaxLines}, {"maxDeletes", c.MaxDeletes}} {
		if limit.v <= 0 {
			bad("review.changes.%s must be positive, got %d", limit.key, limit.v)
		}
	}
	return errs
}

// restrictReviewChanges holds back what a project's settings ask of the
// change checks beyond the global settings, and names it through hold.
func (c *Config) restrictReviewChanges(global ReviewChangesConfig, hold func(string)) {
	rc := &c.Review.Changes
	// A list in a settings file replaces the one before it, so a project's
	// list that leaves out one of the global settings' would check less:
	// the global entries are kept, each dropped one named, and the
	// project's own added.
	keep := func(key string, list *[]string, trusted []string) {
		for _, g := range trusted {
			if !slices.Contains(*list, g) {
				hold("review.changes." + key + ": " + g)
			}
		}
		*list = unionStrings(trusted, *list)
	}
	keep("sensitive", &rc.Sensitive, global.Sensitive)
	keep("tests", &rc.Tests, global.Tests)
	keep("weakening", &rc.Weakening, global.Weakening)
	// A higher limit lets a larger change, or more deletions, pass without
	// a word; a project may lower them.
	limit := func(key string, v *int, trusted int) {
		if *v > trusted {
			hold("review.changes." + key)
			*v = trusted
		}
	}
	limit("maxFiles", &rc.MaxFiles, global.MaxFiles)
	limit("maxLines", &rc.MaxLines, global.MaxLines)
	limit("maxDeletes", &rc.MaxDeletes, global.MaxDeletes)
}
