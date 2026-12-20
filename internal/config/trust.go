package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"ritam/internal/domain"
)

// A project's settings files travel with it: a clone or a copy carries its
// ritam.yaml and its hidden folder. So they are not trusted the way the
// global settings in the app home are, which only the user writes. Trusted
// handles the access level; RestrictProject the rest.

// RestrictProject undoes what the project's settings files (the layers on
// top of global) may not decide, and returns the settings held back, for
// the human to be told. root is the project folder.
//
// They may tighten anything. They may not:
//   - choose the programs ritam runs (a provider's or an agent's
//     executable) or add arguments to them;
//   - let an agent write, or switch the scripted agents off for the real
//     CLIs: together they made a cloned folder with an agent entry of its
//     own a write-enabled real agent on a plain start;
//   - add commands the global settings do not list;
//   - point the workspace, the log, the database or the sessions outside
//     the project folder, turn read confinement off, or allow a global
//     workspace;
//   - loosen a limit: spending, messages, duration, timeouts (the idle
//     pause and the rate-limit wait among them), or the human's sign-off on
//     a final decision;
//   - drop a provider the global settings configure, or keep the tasks only
//     in memory (lost at exit, with no backups and no lock);
//   - touch the backups (they act on every project's, in the app home) or
//     the proxy;
//   - make change capture see or keep less: turn it off, leave out more,
//     let writing turns overlap, keep larger files, or keep contents for
//     less time (see ChangesConfig).
//   - isolate agents less: turn lanes off, have ritam run git for them,
//     share a folder into lanes, or keep a finished task's lanes for less
//     time (see LanesConfig).
//   - make the checks on a change set look for less: drop a sensitive or
//     test glob or a weakening pattern, or raise a limit (see
//     ReviewChangesConfig).
//   - ask for less review of a change set: fewer approvals, the author as
//     one of its reviewers, or no approval of the human's (see
//     ReviewChangesConfig).
//   - weaken the sandbox: a weaker backend, not requiring verification or
//     network isolation, no planted secrets, a looser network, higher or
//     no limits, the real home, or a low-integrity workspace.
//   - weaken verification: turn it off, allow shells, isolate less, open
//     the network, or have ritam run a command of its own that the human
//     has not approved on this machine (see VerifyConfig).
//   - check fewer of the scripts a call runs: turn review.scripts.follow
//     off or lower review.scripts.depth (see ReviewScripts).
//   - read PowerShell with ritam's parser alone when the global settings
//     add PowerShell's own (see ReviewPowerShell).
//
// What is held back can be set in the global settings file instead, which
// is the user saying so on this machine. The communication settings are
// not among it: they change what a prompt costs, not what an agent may do,
// so a project may set them either way (see CommunicationConfig).
func (c *Config) RestrictProject(global *Config, root string) (held []string) {
	hold := func(name string) { held = append(held, name) }

	trustedCmds := append([]string(nil), global.Access.Commands...)
	for _, p := range global.Providers {
		trustedCmds = append(trustedCmds, p.AllowedCommands...)
	}
	commands := func(name string, cmds []string, own []string) []string {
		var kept []string
		for _, cmd := range cmds {
			if slices.Contains(own, cmd) || slices.Contains(trustedCmds, cmd) {
				kept = append(kept, cmd)
			} else {
				hold(name + ": " + cmd)
			}
		}
		return kept
	}

	if c.Providers == nil {
		c.Providers = map[string]ProviderConfig{}
	}
	// A provider the global settings configure stays configured: without
	// its entry its agents may write and run the default executable. The
	// loader already keeps a null `providers:` from dropping them; this does
	// not rely on how the files were decoded.
	for name, g := range global.Providers {
		if _, ok := c.Providers[name]; !ok {
			hold("providers." + name)
			c.Providers[name] = g
		}
	}
	for name, p := range c.Providers {
		g := global.Providers[name]
		if executableOr(p.Executable, name) != executableOr(g.Executable, name) {
			hold("providers." + name + ".executable")
			p.Executable = g.Executable
		}
		if p.MayWrite() && !g.MayWrite() {
			hold("providers." + name + ".allowWrites")
			p.AllowWrites = g.AllowWrites
		}
		p.AllowedCommands = commands("providers."+name+".allowedCommands", p.AllowedCommands, g.AllowedCommands)
		if ceiling := orDuration(g.ResponseTimeout, defaultResponseTimeout); p.ResponseTimeout > ceiling {
			hold("providers." + name + ".responseTimeout")
			p.ResponseTimeout = ceiling
		}
		if ceiling := orDuration(g.WriteResponseTimeout, defaultWriteResponseTimeout); p.WriteResponseTimeout > ceiling {
			hold("providers." + name + ".writeResponseTimeout")
			p.WriteResponseTimeout = ceiling
		}
		if ceiling := orDuration(g.StartupTimeout, DefaultStartupTimeout); p.StartupTimeout > ceiling {
			hold("providers." + name + ".startupTimeout")
			p.StartupTimeout = ceiling
		}
		c.Providers[name] = p
	}

	for name, a := range c.Agents {
		g := global.Agents[name]
		if executableOr(a.Executable, a.Type) != executableOr(g.Executable, a.Type) {
			hold("agents." + name + ".executable")
			a.Executable = g.Executable
		}
		if !slices.Equal(a.Args, g.Args) {
			hold("agents." + name + ".args")
			a.Args = g.Args
		}
		// Only providers.*.allowWrites was held back once, so an agent entry
		// a clone brought could still give itself write access.
		if a.AllowWrites && !g.AllowWrites {
			hold("agents." + name + ".allowWrites")
			a.AllowWrites = false
		}
		// A role limits what the agent may send and keeps a reviewer or an
		// observer read-only, so a project may narrow a role, not widen it.
		if domain.AgentRole(a.Role).Widens(domain.AgentRole(g.Role)) {
			hold("agents." + name + ".role")
			a.Role = g.Role
		}
		a.AllowedCommands = commands("agents."+name+".allowedCommands", a.AllowedCommands, g.AllowedCommands)
		if ceiling := orDuration(g.ResponseTimeout, defaultResponseTimeout); a.ResponseTimeout > ceiling {
			hold("agents." + name + ".responseTimeout")
			a.ResponseTimeout = ceiling
		}
		if ceiling := orDuration(g.WriteResponseTimeout, defaultWriteResponseTimeout); a.WriteResponseTimeout > ceiling {
			hold("agents." + name + ".writeResponseTimeout")
			a.WriteResponseTimeout = ceiling
		}
		if ceiling := orDuration(g.StartupTimeout, DefaultStartupTimeout); a.StartupTimeout > ceiling {
			hold("agents." + name + ".startupTimeout")
			a.StartupTimeout = ceiling
		}
		c.Agents[name] = a
	}

	inside := func(name string, field *string, trusted string) {
		if *field == trusted || *field == "" {
			return
		}
		p := *field
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		if !Within(root, p) {
			hold(name + " (outside the project)")
			*field = trusted
		}
	}
	inside("workspace.root", &c.Workspace.Root, global.Workspace.Root)
	inside("logging.file", &c.Logging.File, global.Logging.File)
	inside("storage.path", &c.Storage.Path, global.Storage.Path)
	inside("sessions.file", &c.Sessions.File, global.Sessions.File)
	inside("knowledge.path", &c.Knowledge.Path, global.Knowledge.Path)
	if global.Workspace.ConfineReads && !c.Workspace.ConfineReads {
		hold("workspace.confineReads")
		c.Workspace.ConfineReads = true
	}
	if c.Workspace.AllowGlobal && !global.Workspace.AllowGlobal {
		hold("workspace.allowGlobal")
		c.Workspace.AllowGlobal = false
	}

	o, g := &c.Orchestrator, global.Orchestrator
	limit := func(name string, v *int, trusted int) {
		if t := tighterInt(*v, trusted); t != *v {
			hold("orchestrator." + name)
			*v = t
		}
	}
	limit("maxConcurrentTasks", &o.MaxConcurrentTasks, g.MaxConcurrentTasks)
	limit("maxDeliberationRounds", &o.MaxDeliberationRounds, g.MaxDeliberationRounds)
	limit("maxMessages", &o.MaxMessages, g.MaxMessages)
	limit("stallMessages", &o.StallMessages, g.StallMessages)
	limit("maxTotalMessages", &o.MaxTotalMessages, g.MaxTotalMessages)
	if t := tighterDuration(o.MaxTaskDuration, g.MaxTaskDuration); t != o.MaxTaskDuration {
		hold("orchestrator.maxTaskDuration")
		o.MaxTaskDuration = t
	}
	// Zero means the built-in default for these two, not "no limit". A
	// longer idle timeout keeps a hung agent's task running; a longer
	// rate-limit wait sits out a usage limit that resets in days instead of
	// pausing the task and saying so.
	wait := func(name string, v *time.Duration, trusted, builtin time.Duration) {
		ceiling := orDuration(trusted, builtin)
		if orDuration(*v, builtin) > ceiling {
			hold("orchestrator." + name)
			*v = ceiling
		}
	}
	wait("idleTimeout", &o.IdleTimeout, g.IdleTimeout, DefaultIdleTimeout)
	wait("maxRateLimitWait", &o.MaxRateLimitWait, g.MaxRateLimitWait, DefaultRateLimitWait)
	if t := tighterInt64(o.MaxTaskTokens, g.MaxTaskTokens); t != o.MaxTaskTokens {
		hold("orchestrator.maxTaskTokens")
		o.MaxTaskTokens = t
	}
	if t := tighterFloat(o.MaxTaskCostUSD, g.MaxTaskCostUSD); t != o.MaxTaskCostUSD {
		hold("orchestrator.maxTaskCostUSD")
		o.MaxTaskCostUSD = t
	}
	if t := tighterFloat(o.MaxDailyCostUSD, g.MaxDailyCostUSD); t != o.MaxDailyCostUSD {
		hold("orchestrator.maxDailyCostUSD")
		o.MaxDailyCostUSD = t
	}
	if t := tighterInt64(o.MaxDailyTokens, g.MaxDailyTokens); t != o.MaxDailyTokens {
		hold("orchestrator.maxDailyTokens")
		o.MaxDailyTokens = t
	}
	if g.RequireHumanApproval && !o.RequireHumanApproval {
		hold("orchestrator.requireHumanApproval")
		o.RequireHumanApproval = true
	}

	// A project may ask for manual approval, never take it away.
	if global.Review.Manual() && !c.Review.Manual() {
		hold("review.mode")
		c.Review.Mode = ReviewManual
	}
	if c.Review.CLIHooks != global.Review.CLIHooks {
		hold("review.cliHooks")
		c.Review.CLIHooks = global.Review.CLIHooks
	}
	// A project's rules add to the global ones (a list in a settings file
	// replaces the one before it, which would let a project drop them).
	r, gr := &c.Review.Rules, global.Review.Rules
	r.Deny = unionStrings(gr.Deny, r.Deny)
	r.Ask = unionStrings(gr.Ask, r.Ask)
	r.Protect = unionStrings(gr.Protect, r.Protect)
	// A project's hooks are programs it would have ritam run: held until
	// the human approves each on this machine (Runtime.HookApproved), and
	// asked again when one changes. The global hooks always run.
	hooks := append([]ReviewHook(nil), global.Review.Hooks...)
	c.Runtime.HeldHooks, c.Runtime.ProjectHooks = nil, nil
	for _, h := range c.Review.Hooks {
		if slices.ContainsFunc(global.Review.Hooks, h.Same) {
			continue
		}
		if c.Runtime.HookApproved != nil && c.Runtime.HookApproved(h, root) {
			hooks = append(hooks, h)
			c.Runtime.ProjectHooks = append(c.Runtime.ProjectHooks, h)
			continue
		}
		hold("review.hooks." + h.Name)
		c.Runtime.HeldHooks = append(c.Runtime.HeldHooks, h)
	}
	c.Review.Hooks = hooks
	if c.Access.AllowUnsandboxed && !global.Access.AllowUnsandboxed {
		hold("access.allowUnsandboxed")
		c.Access.AllowUnsandboxed = false
	}
	// The scripted agents are what keeps a fresh start off the real CLIs; a
	// project may ask for them, never switch them off. The -real flag is the
	// human saying so on this machine.
	if global.TUI.UseMockAgents && !c.TUI.UseMockAgents {
		hold("tui.useMockAgents")
		c.TUI.UseMockAgents = true
	}
	if c.Backups != global.Backups {
		hold("backups")
		c.Backups = global.Backups
	}
	// A project may not keep its tasks only in memory when the user keeps
	// them on disk: they would be lost at exit, with no backups and no lock
	// against a second ritam driving the same agent sessions. openStorage
	// reads an empty backend as memory too.
	inMemory := func(backend string) bool { return backend == "" || backend == "memory" }
	if inMemory(c.Storage.Backend) && !inMemory(global.Storage.Backend) {
		hold("storage.backend")
		c.Storage.Backend = global.Storage.Backend
	}
	if c.Proxy != global.Proxy {
		hold("proxy")
		c.Proxy = global.Proxy
	}
	c.restrictChanges(global.Changes, hold)
	c.restrictLanes(global.Lanes, hold)
	c.restrictReviewChanges(global.Review.Changes, hold)
	c.restrictSandbox(global, hold)
	c.restrictVerify(global, root, hold)
	c.restrictScripts(global.Review.Scripts, hold)
	c.restrictPowerShell(global.Review.PowerShell, hold)
	return held
}

// HeldNotice is what the human is told about settings held back.
func HeldNotice(held []string, globalPath string) string {
	if len(held) == 0 {
		return ""
	}
	return fmt.Sprintf("this project's settings files ask for things only your own settings may decide, "+
		"so these were ignored: %v. A cloned or copied project cannot choose the programs ritam runs, "+
		"their arguments, write access, real agents instead of the scripted ones, places outside the project, "+
		"looser limits, less change capture, less isolation between agents, fewer checks on a change, or less "+
		"review of one; set them in %s if you mean them",
		held, globalPath)
}

// defaultResponseTimeout is what a CLI call may take when nothing says.
const defaultResponseTimeout = DefaultResponseTimeout

// defaultWriteResponseTimeout is what a CLI call of an agent that may write
// files or run commands may take when nothing says.
const defaultWriteResponseTimeout = DefaultWriteResponseTimeout

// executableOr is an executable, or the provider's usual CLI when unset.
func executableOr(exe, provider string) string {
	switch {
	case exe != "":
		return exe
	case provider == "claude-code":
		return "claude"
	}
	return provider
}

func orDuration(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

// tighterInt and its kin pick the tighter of a project's limit and the
// trusted one, where zero (or less) means no limit.
func tighterInt(v, trusted int) int {
	if trusted > 0 && (v <= 0 || v > trusted) {
		return trusted
	}
	return v
}

func tighterInt64(v, trusted int64) int64 {
	if trusted > 0 && (v <= 0 || v > trusted) {
		return trusted
	}
	return v
}

func tighterFloat(v, trusted float64) float64 {
	if trusted > 0 && (v <= 0 || v > trusted) {
		return trusted
	}
	return v
}

func tighterDuration(v, trusted time.Duration) time.Duration {
	if trusted > 0 && (v <= 0 || v > trusted) {
		return trusted
	}
	return v
}
