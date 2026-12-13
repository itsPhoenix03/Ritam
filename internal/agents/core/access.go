package core

import (
	"slices"
	"strings"
	"sync"
	"time"

	"ritam/internal/config"
	"ritam/internal/domain"
)

// Access is a workspace's access level and command list, shared by every
// adapter. An adapter reads it when a turn starts and gives it to the CLI,
// as flags and in the brief, so a raise applies from each agent's next turn.
// A narrowing reaches running turns too: Access remembers when it happened
// (NarrowedSince), and the review refuses the shell calls of a turn that
// read its grant before then, since that turn's CLI still has the old
// flags.
//
// It also knows which agents run their CLI in a sandbox: at the sandboxed
// builder level only those may build and test.
type Access struct {
	mu        sync.RWMutex
	level     domain.AccessLevel
	commands  []string
	sandboxed map[domain.AgentID]bool
	// writers are the agents allowed to write, so the ones that would run
	// commands unsandboxed can be named to the human.
	writers map[domain.AgentID]bool
	// roles are the roles the agents were registered with. A reviewer or
	// an observer writes nothing and runs nothing, whatever the level and
	// its write access (readOnlyLocked).
	roles map[domain.AgentID]domain.AgentRole
	// allowUnsandboxed lets agents with no verified sandbox run commands at
	// levels 2 and 3. Off, every level builds the way level 1 does: only
	// sandboxed agents run commands.
	allowUnsandboxed bool
	// narrowed is when the level, the command list or allowUnsandboxed last
	// took something away; narrowedFor is when one agent's own standing
	// (its sandbox, its write access, its place on the team) last did.
	narrowed    time.Time
	narrowedFor map[domain.AgentID]time.Time
}

// SetAllowUnsandboxed says whether agents with no verified sandbox may run
// commands at levels 2 and 3. Turning it off is a narrowing.
func (a *Access) SetAllowUnsandboxed(allow bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.allowUnsandboxed && !allow {
		a.narrowed = time.Now()
	}
	a.allowUnsandboxed = allow
}

// NarrowedSince reports whether agent id's grant was narrowed at or after
// t, so a turn that read its grant at t runs with more than the policy now
// allows. "At" counts too: a change in the same clock tick is not missed,
// and on Windows a tick can be half a millisecond or longer.
func (a *Access) NarrowedSince(id domain.AgentID, t time.Time) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if n := a.narrowedFor[id]; !n.IsZero() && !n.Before(t) {
		return true
	}
	// The level and the command list reach only agents that write: a
	// read-only agent's CLI gets read-only tools at every level.
	return a.writers[id] && !a.narrowed.IsZero() && !a.narrowed.Before(t)
}

// narrowForLocked records that agent id's own standing lost something now.
// The caller holds a.mu for writing.
func (a *Access) narrowForLocked(id domain.AgentID) {
	a.narrowedFor[id] = time.Now()
}

// AllowsUnsandboxed reports whether agents with no verified sandbox may run
// commands at levels 2 and 3.
func (a *Access) AllowsUnsandboxed() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.allowUnsandboxed
}

// NewAccess builds the policy at a level with a command list.
func NewAccess(level domain.AccessLevel, commands []string) *Access {
	a := &Access{sandboxed: map[domain.AgentID]bool{}, writers: map[domain.AgentID]bool{},
		roles: map[domain.AgentID]domain.AgentRole{}, narrowedFor: map[domain.AgentID]time.Time{}}
	a.Set(level, commands)
	return a
}

// SetRole records the role an agent was registered with. A role that is
// read-only where the one before was not is a narrowing for that agent.
func (a *Access) SetRole(id domain.AgentID, role domain.AgentRole) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if domain.RoleOn(nil, id, role).ReadOnly() && !domain.RoleOn(nil, id, a.roles[id]).ReadOnly() {
		a.narrowForLocked(id)
	}
	a.roles[id] = role
}

// RoleOn is the role agent id plays on task t (domain.RoleOn), from the
// role it was registered with.
func (a *Access) RoleOn(t *domain.Task, id domain.AgentID) domain.AgentRole {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return domain.RoleOn(t, id, a.roles[id])
}

// WritesOn reports whether agent id may change files on task t now: it
// was let write, and its role there is not a read-only one. A turn that
// started able to write is held to it through the review, since its CLI
// keeps the tools it started with.
func (a *Access) WritesOn(t *domain.Task, id domain.AgentID) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.writesLocked(t, id)
}

// readOnlyLocked reports whether agent id's role on task t keeps it from
// changing anything (domain.AgentRole.ReadOnly). The caller holds a.mu.
func (a *Access) readOnlyLocked(t *domain.Task, id domain.AgentID) bool {
	return domain.RoleOn(t, id, a.roles[id]).ReadOnly()
}

// writesLocked reports whether agent id may change files on task t: it was
// let write, and its role there is not a read-only one. The caller holds
// a.mu.
func (a *Access) writesLocked(t *domain.Task, id domain.AgentID) bool {
	return a.writers[id] && !a.readOnlyLocked(t, id)
}

// Get returns the level and a copy of the command list.
func (a *Access) Get() (domain.AccessLevel, []string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.level, append([]string(nil), a.commands...)
}

// Set changes the level and the command list. Blank and repeated commands
// are dropped; destructive ones are kept here (so the settings tab can show
// them as blocked) and filtered out of every grant. It reports whether the
// change is a narrowing: a lower level, or a command taken off the list.
func (a *Access) Set(level domain.AccessLevel, commands []string) (narrowed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	cmds := CleanCommands(commands)
	narrowed = level < a.level || slices.ContainsFunc(a.commands, func(c string) bool { return !slices.Contains(cmds, c) })
	if narrowed {
		a.narrowed = time.Now()
	}
	a.level = level
	a.commands = cmds
	return narrowed
}

// SetSandboxed records whether an agent's CLI runs its commands in a
// sandbox. Losing the sandbox is a narrowing for that agent.
func (a *Access) SetSandboxed(id domain.AgentID, sandboxed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sandboxed[id] && !sandboxed {
		a.narrowForLocked(id)
	}
	a.sandboxed[id] = sandboxed
}

// SetWrites records whether an agent may write, and so run what the level
// grants. Losing write access is a narrowing for that agent.
func (a *Access) SetWrites(id domain.AgentID, writes bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.writers[id] && !writes {
		a.narrowForLocked(id)
	}
	a.writers[id] = writes
}

// Forget drops an agent that left the team, which is a narrowing for it: a
// turn of its that is still running may run no more commands.
func (a *Access) Forget(id domain.AgentID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sandboxed, id)
	delete(a.writers, id)
	delete(a.roles, id)
	a.narrowForLocked(id)
}

// Unsandboxed lists, sorted, the agents among ids (every writer when ids is
// empty) that may write but whose sandbox was not verified: when they are
// allowed to run commands at all (AllowsUnsandboxed), they run them directly
// on this machine. A reviewer or an observer runs none, so it is not one.
func (a *Access) Unsandboxed(ids ...domain.AgentID) []domain.AgentID {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var out []domain.AgentID
	for id := range a.writers {
		if a.writesLocked(nil, id) && !a.sandboxed[id] && (len(ids) == 0 || slices.Contains(ids, id)) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Sandboxed reports whether an agent's CLI runs its commands in a sandbox.
func (a *Access) Sandboxed(id domain.AgentID) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.sandboxed[id]
}

// Builders lists the team's sandboxed agents, sorted.
func (a *Access) Builders() []domain.AgentID {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var out []domain.AgentID
	for id, ok := range a.sandboxed {
		if ok {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Grant is what one write-enabled agent may run on one turn.
type Grant struct {
	Level domain.AccessLevel
	// Commands are the command prefixes the agent may run, destructive ones
	// already removed.
	Commands []string
	// AnyCommand lets the agent run anything but the blocked commands.
	AnyCommand bool
	// Builders are the task's agents that build, named to an agent that
	// does not.
	Builders []domain.AgentID
	// Manual says the human runs builds and tests on this task.
	Manual bool
	// BuildDir is where this agent builds, when it may: build/<agent>, so
	// builders never mix their outputs.
	BuildDir string
	// Assigns tells the authority that several agents build and it hands
	// out the build and test work.
	Assigns []domain.AgentID
}

// RunsCommands reports whether the grant allows running anything at all.
func (g Grant) RunsCommands() bool { return g.AnyCommand || len(g.Commands) > 0 }

// TurnWrites reports whether agent id, configured as cfg, may change the
// workspace on a turn of task t: its settings let it write, and its role
// there is not a read-only one. The adapters set each turn's write mode by
// it -- the CLI's permissions, the write rules in its brief, and whether the
// turn's changes are captured -- so a reviewer's CLI gets read-only tools
// whatever write access it was configured with.
func TurnWrites(t *domain.Task, id domain.AgentID, cfg config.AgentConfig) bool {
	return cfg.AllowWrites && !domain.RoleOn(t, id, domain.AgentRole(cfg.Role)).ReadOnly()
}

// GrantFor works out what agent id may run on task t. extra are commands the
// agent's provider or configuration adds to the workspace's list.
//
// A reviewer or an observer is granted nothing whatever the level: files
// only, no command, no build folder. A reviewer that could change what it
// reviews would not be independent, and an observer is there to watch.
//
// A nil Access is the policy of an adapter built outside the app (tests, a
// direct construction): its own command list and nothing more.
func (a *Access) GrantFor(t *domain.Task, id domain.AgentID, extra []string) Grant {
	if a == nil {
		cmds, _ := SafeCommands(CleanCommands(extra))
		return Grant{Level: domain.AccessBuildAndTest, Commands: cmds}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	g := Grant{Level: a.level}
	builders, everyone := a.buildersLocked(t)
	g.Manual = !everyone && len(builders) == 0
	if a.readOnlyLocked(t, id) {
		// Who builds is still named: asked for test output, the agent can
		// say whom to ask. buildersLocked never names a read-only agent.
		g.Level = domain.AccessFilesOnly
		g.Builders = builders
		return g
	}
	if everyone || slices.Contains(builders, id) {
		switch a.level {
		case domain.AccessAnyCommand:
			g.AnyCommand = true
		default:
			g.Commands, _ = SafeCommands(CleanCommands(append(append([]string(nil), a.commands...), extra...)))
		}
		g.BuildDir = "build/" + string(id)
	}
	for _, b := range builders {
		if b != id {
			g.Builders = append(g.Builders, b)
		}
	}
	if t != nil && t.AuthorityAgent == id {
		if everyone {
			// Every agent the level lets build: not a reviewer or an
			// observer, which run nothing.
			builders = slices.DeleteFunc(slices.Clone(t.Participants), func(p domain.AgentID) bool {
				return a.readOnlyLocked(t, p)
			})
		}
		if len(builders) > 1 {
			g.Assigns = builders
		}
	}
	return g
}

// BuildersFor reports who builds on task t: the agents named, everyone the
// level lets run commands, or (neither) the human.
func (a *Access) BuildersFor(t *domain.Task) (builders []domain.AgentID, everyone bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.buildersLocked(t)
}

// buildersLocked works out who builds on task t: the agents named, or
// everyone the level lets run commands.
//
// The task's builder mode narrows the level, never widens it. Manual leaves
// builds to the human. A named participant builds alone, and at the
// sandboxed builder level only if its sandbox was verified. Auto follows
// the level: at level 1 the verified sandboxed participants, at levels 2 and
// 3 every agent; at level 0 nobody. Unless unsandboxed agents are allowed
// (SetAllowUnsandboxed), levels 2 and 3 narrow to the sandboxed ones too:
// an agent with no sandbox never runs a command. A reviewer or an observer
// is never a builder, named or not: it runs no command at any level.
func (a *Access) buildersLocked(t *domain.Task) (builders []domain.AgentID, everyone bool) {
	if a.level == domain.AccessFilesOnly {
		return nil, false
	}
	mode := domain.BuilderAuto
	if t != nil {
		mode = t.Builder
	}
	switch mode {
	case domain.BuilderManual:
		return nil, false
	case domain.BuilderAuto:
		if a.level != domain.AccessSandboxedBuilder && a.allowUnsandboxed {
			return nil, true
		}
		if t == nil {
			return nil, false
		}
		for _, p := range append([]domain.AgentID{t.AuthorityAgent}, t.Participants...) {
			if a.sandboxed[p] && !a.readOnlyLocked(t, p) && !slices.Contains(builders, p) {
				builders = append(builders, p)
			}
		}
		return builders, false
	}
	named := domain.AgentID(mode)
	if a.readOnlyLocked(t, named) {
		return nil, false
	}
	if (a.level == domain.AccessSandboxedBuilder || !a.allowUnsandboxed) && !a.sandboxed[named] {
		return nil, false
	}
	return []domain.AgentID{named}, false
}

// CleanCommands trims the commands and drops blank and repeated ones.
func CleanCommands(cmds []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range cmds {
		c = strings.Join(strings.Fields(c), " ")
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}
