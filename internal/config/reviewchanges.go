package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"ritam/internal/domain"
)

// ReviewChangesConfig says how a change set is reviewed (review.changes):
// the review policy a new task starts with, and what the automated checks
// look for: which files run automation and CI, which are tests, what added
// lines weaken a gate, and how large a change may be before it is noted.
// The checks are in internal/review/changecheck.
//
// A project may make the checks stricter, never looser: it may add globs
// and patterns and lower the limits; dropping one the global settings list
// or raising a limit is held back. The global settings may do either.
type ReviewChangesConfig struct {
	// The review policy each new task starts with (domain.ReviewPolicy),
	// which the human may change on a running task. A project may ask for
	// more review, never less: lowering required, letting the author count
	// or taking the human's approval away is held back.

	// Required is how many approvals each change set needs; 0 needs none,
	// unless the checks find something suspicious.
	Required int `yaml:"required"`
	// Reviewers are the agents asked first, in this order; auto chooses
	// them from each task's agents. A task keeps those that take part in
	// it, and naming one the team does not have is an error when a task is
	// created.
	Reviewers ReviewerList `yaml:"reviewers"`
	// AllowSelf lets a change set's author count as one of its reviewers.
	AllowSelf bool `yaml:"allowSelf"`
	// Human has the human approve every change set too.
	Human bool `yaml:"human"`
	// Settle is how long to wait for a newer change set by the same author
	// before asking for reviews of the older one.
	Settle time.Duration `yaml:"settle"`
	// Gate binds each REVIEW that names a change set to the change it
	// judged, and holds a FINAL_DECISION until every change set has passed
	// its gates: its checks, its reviews as the policy asks, its
	// verification, and the human's approval when asked for. Off, a REVIEW
	// is advice only and only the verification of the workspace holds a
	// decision back. Only the global settings may turn it off.
	Gate bool `yaml:"gate"`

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

// The review policy's settings used when nothing sets them.
const (
	DefaultReviewRequired = 1
	DefaultReviewSettle   = 20 * time.Second
	// MaxReviewSettle bounds the wait: a change set waits this long at
	// most before its reviewers are asked.
	MaxReviewSettle = 10 * time.Minute
)

// ReviewerList is review.changes.reviewers: auto, which leaves the choice
// to each task and decodes as an empty list (as [] does), or agent names
// in the order they are asked. Left with no value it is nil, which
// validation refuses rather than read as either.
type ReviewerList []string

// UnmarshalYAML reads auto or a list of names.
func (r *ReviewerList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && strings.EqualFold(n.Value, "auto") {
		*r = ReviewerList{}
		return nil
	}
	var names []string
	if err := n.Decode(&names); err != nil {
		return fmt.Errorf("line %d: review.changes.reviewers must be auto or a list of agent names", n.Line)
	}
	if names == nil {
		names = []string{}
	}
	*r = names
	return nil
}

// MarshalYAML writes an empty list as auto, as config check shows it.
func (r ReviewerList) MarshalYAML() (any, error) {
	if len(r) == 0 {
		return "auto", nil
	}
	return []string(r), nil
}

func defaultReviewChanges() ReviewChangesConfig {
	return ReviewChangesConfig{
		Required:  DefaultReviewRequired,
		Reviewers: ReviewerList{},
		Settle:    DefaultReviewSettle,
		Gate:      true,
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
	if c.Required < 0 {
		bad("review.changes.required must be 0 or more, got %d", c.Required)
	}
	if c.Reviewers == nil {
		bad("review.changes.reviewers must be auto or a list of agent names")
	}
	seen := map[string]bool{}
	for _, name := range c.Reviewers {
		switch err := domain.CheckAgentName(name); {
		case err != nil:
			bad("review.changes.reviewers: %v", err)
		case seen[name]:
			bad("review.changes.reviewers names %s twice", name)
		}
		seen[name] = true
	}
	if c.Settle < 0 || c.Settle > MaxReviewSettle {
		bad("review.changes.settle must be between 0s and %s, got %s", MaxReviewSettle, c.Settle)
	}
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

	// The review policy: fewer approvals, the author counting as its own
	// reviewer, or no approval of the human's would let a change through
	// with less review, so only the global settings may ask for them. A
	// project may ask for more of each.
	if rc.Required < global.Required {
		hold("review.changes.required")
		rc.Required = global.Required
	}
	if rc.AllowSelf && !global.AllowSelf {
		hold("review.changes.allowSelf")
		rc.AllowSelf = false
	}
	if global.Human && !rc.Human {
		hold("review.changes.human")
		rc.Human = true
	}
	// Without the gate no review, check or verification of a change set
	// holds a decision back.
	if global.Gate && !rc.Gate {
		hold("review.changes.gate")
		rc.Gate = true
	}
	// Reviewers and settle are a project's to set either way. The list says
	// who is asked first, not how many approvals count or whether the
	// author may be one; the agents it names must be on the project's
	// team, whose recruits are held until approved on this machine; and
	// a project's recruits are its own (team.json), so a project's
	// settings are where they can be named. Settle says when reviewers
	// are asked, not whether.
}
