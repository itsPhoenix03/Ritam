package app

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"ritam/internal/agents/core"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/layout"
	"ritam/internal/ports"
	"ritam/internal/review/facts"
)

// The workspace's access level: what agents may run beyond editing files.
//
// One policy is shared by every adapter and read when each turn starts, so
// a raise applies from each agent's next turn. A narrowing applies at once:
// a turn already running may run no more commands (grantCheck), since its
// CLI keeps the flags it started with. A change is saved to the project's
// settings file (which overrides the global one) and recorded in the events
// of every open task. A global launch stays at level 0.

// accessControl owns the live policy and its settings file.
type accessControl struct {
	mu   sync.Mutex
	live *core.Access
	// file is the project's settings file; "" (as in tests) keeps changes
	// in memory.
	file string
	// locked says why the level cannot change, "" when it can.
	locked string
	// held says what the project's settings asked for but this machine
	// never approved for this folder, "" when nothing was held back.
	held string
	// saveGrant records an approval on this machine; nil in tests.
	saveGrant func(config.AccessConfig) error
	// guard learns of the writes to the settings file and the approvals,
	// so they are not taken for an agent's edit.
	guard *core.FileGuard
	// projectsFile is where saveGrant records approvals.
	projectsFile string
	// publish records an event; openTasks lists the tasks not yet finished.
	publish   func(domain.Event)
	openTasks func(context.Context) []domain.TaskID
}

// newAccessControl builds the policy from the settings, granting only what
// is trusted on this machine (see config.Trusted). A global launch is pinned
// to level 0 whatever the settings say.
func newAccessControl(cfg *config.Config, ws config.Workspace) *accessControl {
	granted, held := cfg.Trusted()
	level := domain.AccessLevel(granted.Level)
	c := &accessControl{file: cfg.Runtime.ProjectConfig, held: held, saveGrant: cfg.Runtime.SaveGrant}
	if cfg.Runtime.HomeDir != "" {
		c.projectsFile = layout.Home{Root: cfg.Runtime.HomeDir}.ProjectsFile()
	}
	if ws.Global {
		level = domain.AccessFilesOnly
		c.held = ""
		c.locked = "a global launch (home folder, drive root) stays at level 0: launch " +
			"inside a project folder to choose more"
	}
	c.live = core.NewAccess(level, granted.Commands)
	// Only the global settings decide this: RestrictProject took any
	// project's say away.
	c.live.SetAllowUnsandboxed(cfg.Access.AllowUnsandboxed && cfg.Runtime.GlobalAccess.AllowUnsandboxed)
	return c
}

// info reports the policy as the settings tab shows it.
func (c *accessControl) info() ports.AccessInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.infoLocked()
}

// infoLocked is info for a caller holding c.mu, which set holds while it
// changes held.
func (c *accessControl) infoLocked() ports.AccessInfo {
	level, cmds := c.live.Get()
	_, blocked := core.SafeCommands(cmds)
	return ports.AccessInfo{Level: level, Commands: cmds, Blocked: blocked, Locked: c.locked,
		HeldBack: c.held, File: c.file, Builders: c.live.Builders(), Missing: missingPrograms(cmds),
		Unsandboxed: c.live.Unsandboxed(), AllowUnsandboxed: c.live.AllowsUnsandboxed()}
}

// set changes the level and the command list.
func (c *accessControl) set(ctx context.Context, in ports.AccessChange) (ports.AccessInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !in.Level.Valid() {
		return c.infoLocked(), fmt.Errorf("access level %d: use 0 to 3", int(in.Level))
	}
	cmds := core.CleanCommands(in.Commands)
	if _, blocked := core.SafeCommands(cmds); len(blocked) > 0 {
		return c.infoLocked(), fmt.Errorf("%s: always blocked, at every level (destructive, or a bare interpreter "+
			"or shell that would run anything: name the tool instead, such as python -m pytest)",
			strings.Join(blocked, ", "))
	}
	from, before := c.live.Get()
	if in.Level != from && c.locked != "" {
		return c.infoLocked(), fmt.Errorf("access cannot change: %s", c.locked)
	}
	if in.Level == from && slices.Equal(cmds, before) {
		return c.infoLocked(), nil
	}
	// The approval is recorded on this machine first: a project file that
	// says more than was approved here is held back at the next start.
	approved := config.AccessConfig{Level: int(in.Level), Commands: cmds}
	if c.saveGrant != nil {
		if err := c.guard.Write(c.projectsFile, func() error { return c.saveGrant(approved) }); err != nil {
			return c.infoLocked(), err
		}
	}
	if c.file != "" {
		if err := c.guard.Write(c.file, func() error { return config.SaveAccess(c.file, approved) }); err != nil {
			return c.infoLocked(), err
		}
	}
	narrowed := c.live.Set(in.Level, cmds)
	c.held = ""

	summary := "access commands: " + listOrNone(cmds)
	if in.Level != from {
		summary = fmt.Sprintf("access level %s -> %s", from, in.Level)
		if w := unsandboxedWarning(in.Level, c.live.Unsandboxed(), c.live.AllowsUnsandboxed()); w != "" {
			summary += "; " + w
		}
	}
	// A running turn's CLI keeps the flags it started with, so the review
	// refuses its commands instead (grantCheck), and the record says so.
	if narrowed {
		summary += "; a running turn may run no more commands, and each agent's next turn starts with this"
	}
	details := map[string]string{"level": fmt.Sprint(int(in.Level)), "from": fmt.Sprint(int(from)),
		"commands": strings.Join(cmds, ", ")}
	if c.publish != nil {
		tasks := c.openTasks(ctx)
		if len(tasks) == 0 {
			c.publish(domain.Event{Type: domain.EvtAccessLevel, Summary: summary, Details: details})
		}
		for _, id := range tasks {
			c.publish(domain.Event{Type: domain.EvtAccessLevel, TaskID: id, Summary: summary, Details: details})
		}
	}
	return c.infoLocked(), nil
}

// recordStart notes in a new task's events the level it starts at and who
// builds on it.
func (c *accessControl) recordStart(t *domain.Task) {
	if c.publish == nil {
		return
	}
	level, cmds := c.live.Get()
	builds := c.whoBuilds(t)
	summary := fmt.Sprintf("access level %s; builder %s: %s", level, domain.BuilderLabel(t.Builder), builds)
	if w := unsandboxedWarning(level, c.live.Unsandboxed(append([]domain.AgentID{t.AuthorityAgent}, t.Participants...)...),
		c.live.AllowsUnsandboxed()); w != "" {
		summary += "; " + w
	}
	c.publish(domain.Event{Type: domain.EvtAccessLevel, TaskID: t.ID,
		Summary: summary,
		Details: map[string]string{"level": fmt.Sprint(int(level)), "commands": strings.Join(cmds, ", "),
			"builder": t.Builder, "builds": builds}})
}

// unsandboxedWarning names the agents that, at the any-command level, run
// whatever they like directly on this machine -- or, when unsandboxed
// agents are not allowed, the agents that run no commands at levels 2 and 3
// for want of a sandbox; "" when neither applies.
func unsandboxedWarning(level domain.AccessLevel, ids []domain.AgentID, allowed bool) string {
	if len(ids) == 0 {
		return ""
	}
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = string(id)
	}
	switch {
	case !allowed && level >= domain.AccessBuildAndTest:
		return strings.Join(names, ", ") + " have no sandbox, so they run no commands and ask an agent that has one, " +
			"or the human (access.allowUnsandboxed in the global settings changes this)"
	case allowed && level == domain.AccessAnyCommand:
		return "WARNING: " + strings.Join(names, ", ") + " may run any command with no sandbox, directly on this machine"
	}
	return ""
}

// whoBuilds says in words who builds on task t.
func (c *accessControl) whoBuilds(t *domain.Task) string {
	builders, everyone := c.live.BuildersFor(t)
	switch {
	case everyone:
		return "every agent builds, each in build/<agent>/"
	case len(builders) == 0:
		return "the human builds and tests; the task stays open until they answer"
	}
	names := make([]string, len(builders))
	for i, b := range builders {
		names[i] = string(b)
	}
	return strings.Join(names, ", ") + " build" + map[bool]string{true: "s", false: ""}[len(builders) == 1]
}

// prepareBuilder checks a new task's builder choice and, where a
// participant could build, has its sandbox checked first.
func (s *Service) prepareBuilder(ctx context.Context, in ports.CreateTaskInput) error {
	if s.access == nil {
		return nil
	}
	level, _ := s.access.live.Get()
	participants := append([]domain.AgentID{in.Authority}, in.Participants...)
	switch in.Builder {
	case domain.BuilderAuto, domain.BuilderManual:
	default:
		named := domain.AgentID(in.Builder)
		if !slices.Contains(participants, named) {
			return fmt.Errorf("builder %s is not a participant of the task", named)
		}
		if level == domain.AccessFilesOnly {
			return fmt.Errorf("at access level 0 no agent may build: choose Manual, or raise the level in :settings")
		}
		participants = []domain.AgentID{named}
	}
	verifies := s.access.verifiesBuilders()
	if verifies && in.Builder != domain.BuilderManual && s.team != nil {
		s.team.verifyCandidates(ctx, participants)
	}
	if verifies && in.Builder != domain.BuilderAuto && in.Builder != domain.BuilderManual &&
		!s.access.live.Sandboxed(domain.AgentID(in.Builder)) {
		if level == domain.AccessSandboxedBuilder {
			return fmt.Errorf("%s has not passed the sandbox check, and at access level 1 only sandboxed agents build: "+
				"choose Auto or Manual, or raise the level in :settings", in.Builder)
		}
		return fmt.Errorf("%s has not passed the sandbox check, and at access level %d only sandboxed agents build "+
			"unless your global settings set access.allowUnsandboxed: choose Auto or Manual", in.Builder, int(level))
	}
	return nil
}

// verifiesBuilders reports whether only agents with a verified sandbox
// build now: at level 1, and at levels 2 and 3 unless the global settings
// let unsandboxed agents run commands. Their sandbox is then checked before
// a task starts or goes on.
func (c *accessControl) verifiesBuilders() bool {
	level, _ := c.live.Get()
	switch level {
	case domain.AccessFilesOnly:
		return false
	case domain.AccessSandboxedBuilder:
		return true
	}
	return !c.live.AllowsUnsandboxed()
}

// missingPrograms lists the commands whose program is not on PATH, so the
// settings tab can say "cmake is not installed" before an agent finds out.
func missingPrograms(cmds []string) []string {
	var out []string
	for _, c := range cmds {
		prog, _, _ := strings.Cut(c, " ")
		if _, err := exec.LookPath(prog); err != nil {
			out = append(out, prog)
		}
	}
	return out
}

func listOrNone(cmds []string) string {
	if len(cmds) == 0 {
		return "none"
	}
	return strings.Join(cmds, ", ")
}

// grantCheck refuses the shell calls of a turn whose grant was narrowed
// after the turn read it: its CLI still runs with the old grant's flags.
// The narrowing may be the human's (a lower level, a command taken off the
// list) or the agent's own standing (a lost sandbox or write access), so
// the reason names neither.
func (c *accessControl) grantCheck(scope ports.TurnScope, _ facts.Call) (bool, string) {
	if c.live.NarrowedSince(scope.Agent, scope.Began) {
		return false, "it was narrowed after this turn began; finish the turn without running commands, " +
			"or ask the human"
	}
	return true, ""
}

// sandboxDeclarer is an adapter that says whether its CLI runs the agent's
// commands in a sandbox. An adapter that says nothing is not sandboxed.
type sandboxDeclarer interface{ RunsInSandbox() bool }

// accessUser is an adapter that follows the workspace's access policy.
type accessUser interface{ UseAccess(*core.Access) }

// runsInSandbox reports what an adapter declares about its sandbox.
func runsInSandbox(ad ports.AgentAdapter) bool {
	sd, ok := ad.(sandboxDeclarer)
	return ok && sd.RunsInSandbox()
}

// Access reports the workspace's access level and command list.
func (s *Service) Access(_ context.Context) (ports.AccessInfo, error) {
	if s.access == nil {
		return ports.AccessInfo{}, ports.ErrNotImplemented
	}
	return s.access.info(), nil
}

// SetAccess changes the workspace's access level and command list.
func (s *Service) SetAccess(ctx context.Context, in ports.AccessChange) (ports.AccessInfo, error) {
	if s.access == nil {
		return ports.AccessInfo{}, ports.ErrNotImplemented
	}
	return s.access.set(ctx, in)
}
