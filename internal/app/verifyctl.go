package app

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"ritam/internal/agents/core"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// verifyControl keeps the verification commands that may run and those of
// the project's that do not, and approves one of these on this machine.
// What runs the commands takes them from here, and only from here.
type verifyControl struct {
	mu sync.Mutex
	// commands may run: the global settings' own, then the project's that
	// were approved. project are the fingerprints those were approved at,
	// by name.
	commands []config.VerifyCommand
	project  map[string]string
	held     []config.HeldVerify
	// root is the project's folder the approvals are for; approvals is the
	// app home's approvals file, "" when there is no app home, and then an
	// approval lasts for this run only.
	root, approvals string
	guard           *core.FileGuard
	// publish records an event; openTasks lists the unfinished tasks.
	publish   func(domain.Event)
	openTasks func(context.Context) []domain.TaskID
}

func newVerifyControl(cfg *config.Config, root string) *verifyControl {
	c := &verifyControl{commands: slices.Clone(cfg.Verify.Commands), held: slices.Clone(cfg.Runtime.HeldVerify),
		project: map[string]string{}, root: root}
	if cfg.Runtime.HomeDir != "" {
		c.approvals = filepath.Join(cfg.Runtime.HomeDir, config.HookApprovalsFile)
	}
	for _, cmd := range cfg.Runtime.ProjectVerify {
		c.project[cmd.Name] = config.VerifyFingerprint(cmd, root)
	}
	return c
}

// heldLines describe the held commands for the settings tab.
func (c *verifyControl) heldLines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.held))
	for _, h := range c.held {
		out = append(out, h.Describe())
	}
	return out
}

// command is the verification command called name as it may run, with its
// fingerprint. A held command is refused, and so is a project's whose
// fingerprint is no longer the one the human approved: it is held again,
// as changed, until approved again.
func (c *verifyControl) command(name string) (config.VerifyCommand, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i := slices.IndexFunc(c.held, func(h config.HeldVerify) bool { return h.Command.Name == name }); i >= 0 {
		return config.VerifyCommand{}, "", fmt.Errorf("the verification command %s does not run: %s", name, c.held[i].Why())
	}
	i := slices.IndexFunc(c.commands, func(cmd config.VerifyCommand) bool { return cmd.Name == name })
	if i < 0 {
		return config.VerifyCommand{}, "", fmt.Errorf("no verification command is called %q", name)
	}
	cmd := c.commands[i]
	fp := config.VerifyFingerprint(cmd, c.root)
	if want, ok := c.project[name]; ok && want != fp {
		c.commands = slices.Delete(c.commands, i, i+1)
		delete(c.project, name)
		h := config.HeldVerify{Command: cmd, Changed: true}
		c.held = append(c.held, h)
		return config.VerifyCommand{}, "", fmt.Errorf("the verification command %s does not run: %s", name, h.Why())
	}
	return cmd, fp, nil
}

// approve approves one of the project's held commands on this machine, as
// it stands now, and lets it run from then on. One that cannot be approved
// (HeldVerify.Refused) stays held, and so does one whose approval could not
// be saved.
func (c *verifyControl) approve(ctx context.Context, name string) error {
	c.mu.Lock()
	i := slices.IndexFunc(c.held, func(h config.HeldVerify) bool { return h.Command.Name == name })
	if i < 0 {
		_, approved := c.project[name]
		own := slices.ContainsFunc(c.commands, func(cmd config.VerifyCommand) bool { return cmd.Name == name })
		c.mu.Unlock()
		switch {
		case approved:
			return fmt.Errorf("this project's verification command %s is approved already, as it stands", name)
		case own:
			return fmt.Errorf("the verification command %s is in your global settings, which need no approval", name)
		}
		return fmt.Errorf("no verification command of this project waits for approval as %q", name)
	}
	h := c.held[i]
	if h.Refused != "" {
		c.mu.Unlock()
		return fmt.Errorf("this project's verification command %s cannot be approved: %s", name, h.Refused)
	}
	if c.approvals != "" {
		save := func() error { return config.SaveVerifyApproval(c.approvals, h.Command, c.root) }
		var err error
		if c.guard != nil {
			err = c.guard.Write(c.approvals, save)
		} else {
			err = save()
		}
		if err != nil {
			c.mu.Unlock()
			return fmt.Errorf("this project's verification command %s was not approved: %w", name, err)
		}
	}
	fp := config.VerifyFingerprint(h.Command, c.root)
	c.held = slices.Delete(c.held, i, i+1)
	c.commands = append(c.commands, h.Command)
	c.project[name] = fp
	c.mu.Unlock()

	summary := fmt.Sprintf("approved this project's verification command %s; %s", h.Command.Describe(),
		config.VerifyApprovalNote)
	if c.publish != nil && c.openTasks != nil {
		for _, id := range c.openTasks(ctx) {
			c.publish(domain.Event{Type: domain.EvtReviewMode, TaskID: id, AgentID: domain.HumanAgentID,
				Summary: summary, Details: map[string]string{"verify": name, "fingerprint": fp,
					"run": strings.Join(h.Command.Run, " ")}})
		}
	}
	return nil
}

// ApproveVerify approves one of the project's held verification commands.
func (s *Service) ApproveVerify(ctx context.Context, name string) (ports.ReviewInfo, error) {
	if s.verify == nil || s.review == nil {
		return ports.ReviewInfo{}, ports.ErrNotImplemented
	}
	err := s.verify.approve(ctx, strings.TrimSpace(name))
	return s.review.info(), err
}
