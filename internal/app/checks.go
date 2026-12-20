package app

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync"

	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review/changecheck"
	"ritam/internal/review/facts"
	"ritam/internal/review/rules"
)

// changeChecker runs the automated checks on a stored change set
// (ports.ChangeChecker), with every input the settings give them: the
// review's rules, the files the agents are kept from, the human's own
// protected paths, the review.changes settings and the paths the
// verification relies on (verify.protect). It also searches what the
// change added for the secrets planted for the running tasks.
type changeChecker struct {
	store *ports.Storage
	// open reads a content the snapshots kept, checked against its hash.
	open func(hash string) (io.ReadCloser, error)
	env  facts.Env
	cfg  changecheck.Config
	// protected are the paths the file guard keeps from the agents
	// (config.AgentConfig.Protected), protect review.rules.protect.
	protected, protect []string
	custom             rules.Custom
	// secrets finds the planted secrets; nil when none are planted.
	secrets ports.SecretScanner

	// The rules are built the first time a change set is checked, so that
	// a start that checks nothing does not pay for them. An error building
	// them fails every check: a change set is never checked without them.
	once     sync.Once
	rules    *rules.Set
	rulesErr error
}

// newChangeChecker builds the checker of the workspace's change sets, or
// returns nil when nothing captures them.
func newChangeChecker(cfg *config.Config, ws config.Workspace, capture *changeCapture, secrets ports.SecretScanner) *changeChecker {
	if capture == nil {
		return nil
	}
	c := cfg.Review.Changes
	r := cfg.Review.Rules
	return &changeChecker{
		store: capture.store,
		open:  capture.monitor.Open,
		env:   reviewEnv(cfg, ws),
		cfg: changecheck.Config{
			MaxDiffLines: cfg.Changes.MaxDiffLines,
			Sensitive:    slices.Clone(c.Sensitive),
			Tests:        slices.Clone(c.Tests),
			Weakening:    slices.Clone(c.Weakening),
			MaxFiles:     c.MaxFiles,
			MaxLines:     c.MaxLines,
			MaxDeletes:   c.MaxDeletes,
			// A change to what the verification relies on needs a
			// reviewer, so the checks must know those paths.
			VerifyProtect: slices.Clone(cfg.Verify.Protect),
		},
		protected: agentProtected(cfg, ws),
		protect:   slices.Clone(r.Protect),
		custom:    rules.Custom{Deny: slices.Clone(r.Deny), Ask: slices.Clone(r.Ask), Protect: slices.Clone(r.Protect)},
		secrets:   secrets,
	}
}

// checker is the checker as the orchestrator takes it: a nil interface,
// not a nil checker in one, when there is none.
func (c *changeChecker) checker() ports.ChangeChecker {
	if c == nil {
		return nil
	}
	return c
}

// reviewRules are ritam's rules with the human's own added, as the review
// of tool calls has them.
func (c *changeChecker) reviewRules() (*rules.Set, error) {
	c.once.Do(func() {
		set, err := rules.Builtin()
		if err != nil {
			c.rulesErr = fmt.Errorf("%s's review rules: %w", brand.Name, err)
			return
		}
		if err := set.Extend(c.custom); err != nil {
			c.rulesErr = err
			return
		}
		c.rules = set
	})
	return c.rules, c.rulesErr
}

// Check runs every check on change set id (ports.ChangeChecker). A record
// whose files are not those its hash names is refused: what is checked is
// what was captured.
func (c *changeChecker) Check(ctx context.Context, id domain.ChangeSetID) ([]domain.ChangeFinding, error) {
	set, err := c.reviewRules()
	if err != nil {
		return nil, err
	}
	cs, err := c.store.ChangeSets.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if domain.ChangeSetHash(cs.Files) != cs.Hash {
		return nil, fmt.Errorf("%s's files do not match its hash: its record was changed", cs.ID)
	}
	in := changecheck.Input{CS: cs, Open: c.open, Env: c.env, Rules: set, Config: c.cfg,
		Protected: c.protected, Protect: c.protect}
	if cs.FolderFiles != nil {
		in.FolderFiles = func(dir string) (int, bool) {
			n, ok := cs.FolderFiles[dir]
			return n, ok
		}
	}
	checks := changecheck.Checks()
	if c.secrets != nil {
		checks = append(checks, changecheck.Planted{Find: c.secrets.Contains})
	}
	return changecheck.Run(ctx, in, checks...)
}

// landingProtected reports, by path, the files of a lane's change set that
// no landing may write, and why: those CC-PROTECTED finds, with the change
// set's paths placed in the workspace, where the landing writes them, so
// that the guard's paths in the workspace and review.rules.protect match
// them as they would a change made there.
func (c *changeChecker) landingProtected(ctx context.Context, cs *domain.ChangeSet) (map[string]string, error) {
	set, err := c.reviewRules()
	if err != nil {
		return nil, err
	}
	in := cs.Clone()
	in.Root = c.env.Workspace
	found, err := changecheck.Run(ctx, changecheck.Input{CS: in, Open: c.open, Env: c.env, Rules: set,
		Config: c.cfg, Protected: c.protected, Protect: c.protect}, changecheck.Protected{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, f := range found {
		if f.Path == "" {
			continue
		}
		if was, ok := out[f.Path]; ok {
			out[f.Path] = was + " " + f.Message
		} else {
			out[f.Path] = f.Message
		}
	}
	return out, nil
}
