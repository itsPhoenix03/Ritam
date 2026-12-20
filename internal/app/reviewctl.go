package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"ritam/internal/agents/core"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
	"ritam/internal/review"
	"ritam/internal/review/facts"
	"ritam/internal/review/rules"
)

// reviewControl owns the live review settings and the project file they are
// saved to. The policy reads them on every tool call, so a change from the
// settings tab applies to the next call.
type reviewControl struct {
	mu   sync.Mutex
	live config.ReviewConfig
	// file is the project's settings file; "" keeps changes in memory.
	file string
	// held is what the project asked for that the global settings decide.
	held   string
	active bool
	// hooks are the human's hooks that run: the global ones and the
	// project's approved here; held are the project's not approved.
	hooks, heldHooks []config.ReviewHook
	// approved are the fingerprints of the project's hooks as approved, by
	// name; root is the folder their files are taken from; approvals is
	// the app home's approvals file, "" when there is no app home.
	approved map[string]string
	// cli is what review.cliHooks brought back of the human's CLI hooks.
	cli       cliHooks
	root      string
	approvals string
	guard     *core.FileGuard
	// publish records an event; openTasks lists the unfinished tasks.
	publish   func(domain.Event)
	openTasks func(context.Context) []domain.TaskID
	// verify lists the project's held verification commands next to its
	// held hooks; nil lists none.
	verify *verifyControl
	// level is the workspace's access level now, which some rules weigh;
	// nil reads as files only, the strictest.
	level func() domain.AccessLevel
}

func newReviewControl(cfg *config.Config, active bool) *reviewControl {
	c := &reviewControl{live: cfg.Review, file: cfg.Runtime.ProjectConfig, active: active}
	c.hooks, c.heldHooks = slices.Clone(cfg.Review.Hooks), slices.Clone(cfg.Runtime.HeldHooks)
	c.root, c.approved = cfg.Runtime.HookRoot, map[string]string{}
	if cfg.Runtime.HomeDir != "" {
		c.approvals = filepath.Join(cfg.Runtime.HomeDir, config.HookApprovalsFile)
	}
	for _, h := range cfg.Runtime.ProjectHooks {
		c.approved[h.Name] = config.HookFingerprint(h, c.root)
	}
	if c.live.Mode == "" {
		c.live.Mode = config.ReviewAuto
	}
	return c
}

func (c *reviewControl) settings() review.Settings {
	c.mu.Lock()
	s := review.Settings{Manual: c.live.Manual(), AskTimeout: c.live.Wait()}
	level := c.level
	c.mu.Unlock()
	// Read outside the lock: the access has its own.
	if level != nil {
		s.Level = level()
	}
	return s
}

func (c *reviewControl) info() ports.ReviewInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	info := ports.ReviewInfo{Mode: c.live.Mode, AskTimeout: c.live.Wait(), Active: c.active,
		Warning: config.AutoModeWarning, HeldBack: c.held, File: c.file,
		Deny: c.live.Rules.Deny, Ask: c.live.Rules.Ask, Protect: c.live.Rules.Protect}
	for _, h := range c.hooks {
		info.Hooks = append(info.Hooks, h.Name)
	}
	for _, h := range c.heldHooks {
		info.HeldHooks = append(info.HeldHooks, h.Name+" ("+strings.Join(h.Run, " ")+")")
	}
	info.CLIHooks, info.CLIHookNames = c.live.CLIHooks, c.cli.names
	if c.cli.err != nil {
		info.CLIHooksErr = c.cli.err.Error()
	}
	if c.verify != nil {
		info.HeldVerify = c.verify.heldLines()
	}
	return info
}

// setMode switches the mode, saves it and records it in the open tasks.
func (c *reviewControl) setMode(ctx context.Context, mode string) (ports.ReviewInfo, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != config.ReviewAuto && mode != config.ReviewManual {
		return c.info(), fmt.Errorf("review mode %q: use %s or %s", mode, config.ReviewAuto, config.ReviewManual)
	}
	c.mu.Lock()
	from := c.live.Mode
	if mode == from {
		c.mu.Unlock()
		return c.info(), nil
	}
	next := c.live
	next.Mode = mode
	if c.file != "" {
		save := func() error { return config.SaveReviewMode(c.file, mode) }
		var err error
		if c.guard != nil {
			err = c.guard.Write(c.file, save)
		} else {
			err = save()
		}
		if err != nil {
			c.mu.Unlock()
			return c.info(), err
		}
	}
	c.live = next
	c.mu.Unlock()

	summary := fmt.Sprintf("review mode %s -> %s", from, mode)
	if mode == config.ReviewAuto {
		summary += ": " + config.AutoModeWarning
	} else {
		summary += ": every command now waits for your approval"
	}
	if c.publish != nil && c.openTasks != nil {
		for _, id := range c.openTasks(ctx) {
			c.publish(domain.Event{Type: domain.EvtReviewMode, TaskID: id, AgentID: domain.HumanAgentID,
				Summary: summary, Details: map[string]string{"mode": mode, "from": from}})
		}
	}
	return c.info(), nil
}

// newPolicy builds the review's policy: ritam's rules, the live settings,
// the machine as the workspace sees it, the human to ask, and pausing the
// task when a critical call stops a turn.
func newPolicy(cfg *config.Config, ws config.Workspace, ctl *reviewControl, asker review.Asker,
	orch *orchestrator.Orchestrator, log *logging.Logger) (*review.Policy, error) {
	set, err := rules.Builtin()
	if err != nil {
		return nil, fmt.Errorf("%s's review rules: %w", brand.Name, err)
	}
	r := cfg.Review.Rules
	if err := set.Extend(rules.Custom{Deny: r.Deny, Ask: r.Ask, Protect: r.Protect}); err != nil {
		return nil, err
	}
	base := reviewEnv(cfg, ws)
	return &review.Policy{
		Rules:    set,
		Settings: ctl.settings,
		Env: func(s ports.TurnScope) facts.Env {
			e := base
			if s.Lane != "" && ws.Root != "" {
				return laneReviewEnv(cfg, e, ws.Root, s)
			}
			if s.BuildDir != "" && ws.Root != "" {
				e.Build = filepath.Join(ws.Root, filepath.FromSlash(s.BuildDir))
			}
			return e
		},
		Asker: asker,
		Hooks: func() []review.Hook { return ctl.reviewHooks(ws.Root) },
		OnStop: func(s review.Stop) {
			if s.Task == "" {
				return
			}
			reason := fmt.Sprintf("%s's review stopped %s: %s", brand.Name, s.Agent, s.Reason)
			log.ForAgent(s.Agent).Warn("a critical tool call stopped the turn", "task", string(s.Task), "reason", s.Reason)
			if err := orch.Pause(context.Background(), s.Task, reason); err != nil {
				log.Error("pausing the task after a critical tool call", "task", string(s.Task), "error", err)
			}
		},
	}, nil
}

// reviewEnv describes this machine to the parser: the workspace, the home
// and temporary folders, ritam's own home, the protected files, and the
// well-known variables commands may name.
func reviewEnv(cfg *config.Config, ws config.Workspace) facts.Env {
	e := facts.Env{OS: runtime.GOOS, Workspace: ws.Root, RitamHome: cfg.Runtime.HomeDir, Vars: map[string]string{}}
	if e.OS == "darwin" {
		e.OS = "macos"
	}
	if h, err := os.UserHomeDir(); err == nil {
		e.Home = h
	}
	for _, t := range []string{os.TempDir(), os.Getenv("TEMP"), os.Getenv("TMP"), os.Getenv("TMPDIR")} {
		if t != "" && !containsFold(e.Temp, t) {
			e.Temp = append(e.Temp, t)
		}
	}
	// CDPATH is here because the agent's shell may inherit it, and then a
	// relative cd may lead anywhere it names.
	for _, v := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "WINDIR",
		"PROGRAMFILES", "TEMP", "TMP", "TMPDIR", "USER", "USERNAME", "PUBLIC", "CDPATH"} {
		if val := os.Getenv(v); val != "" {
			e.Vars[v] = val
		}
	}
	if u := os.Getenv("USERNAME"); u != "" && e.Vars["USER"] == "" {
		e.Vars["USER"] = u
	}
	e.Protected = append([]string(nil), facts.DefaultProtected...)
	for _, f := range sensitiveFiles {
		e.Protected = append(e.Protected, f)
	}
	for _, d := range sensitiveDirs {
		e.Protected = append(e.Protected, d+"/**")
	}
	if ws.Root != "" {
		e.Protected = append(e.Protected, protectedPaths(cfg, ws)...)
	}
	// A project's hooks run outside any sandbox once approved: no agent may
	// change their code (and a changed hook is held again anyway). The
	// hooks folder is protected whole, so that a file an agent adds there,
	// a module a script would import before the one it means, is refused
	// too; the project is not always the workspace, whose .ritam folder is
	// ritam's own.
	if root := cfg.Runtime.HookRoot; root != "" {
		e.Protected = append(e.Protected, config.HookDir(root))
	}
	for _, h := range projectHooks(cfg) {
		e.Protected = append(e.Protected, config.HookFiles(h, cfg.Runtime.HookRoot)...)
	}
	// config.RealPath follows junctions too, which filepath.EvalSymlinks
	// stopped doing in Go 1.23.
	e.Resolve = func(p string) string { return config.RealPath(filepath.FromSlash(p)) }
	// The scripts a call runs through npm, make or just are read from the
	// workspace and checked line by line.
	if s := cfg.Review.Scripts; s.Follow {
		e.Scripts = review.ScriptFiles(ws.Root, s.Depth)
	}
	return e
}

// laneReviewEnv is e, the workspace's, for a turn run in the agent's lane
// (s.Lane): the lane is the workspace the turn may write, the workspace
// itself stays Outer, the protected paths are mapped into the lane as the
// adapters map them (core.LaneProtected), and the build folder and the
// scripts followed are the lane's. The lane's .git is protected too: a
// lane has none, and one an agent made there could be a link to the
// workspace's repository, which git, told to use it, would follow.
func laneReviewEnv(cfg *config.Config, e facts.Env, ws string, s ports.TurnScope) facts.Env {
	e.Outer, e.Workspace = ws, s.Lane
	protected := e.Protected
	if protected == nil {
		protected = facts.DefaultProtected
	}
	e.Protected = append(core.LaneProtected(ws, s.Lane, protected), ".git")
	e.Build = ""
	if s.BuildDir != "" {
		e.Build = filepath.Join(s.Lane, filepath.FromSlash(s.BuildDir))
	}
	if sc := cfg.Review.Scripts; sc.Follow {
		e.Scripts = review.ScriptFiles(s.Lane, sc.Depth)
	}
	return e
}

// projectHooks are the project's review hooks, held and approved.
func projectHooks(cfg *config.Config) []config.ReviewHook {
	return append(slices.Clone(cfg.Runtime.HeldHooks), cfg.Runtime.ProjectHooks...)
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(filepath.Clean(v), filepath.Clean(s)) {
			return true
		}
	}
	return false
}

// Review reports how the agents' tool calls are approved.
func (s *Service) Review(_ context.Context) (ports.ReviewInfo, error) {
	if s.review == nil {
		return ports.ReviewInfo{}, ports.ErrNotImplemented
	}
	return s.review.info(), nil
}

// SetReviewMode switches between auto and manual approval.
func (s *Service) SetReviewMode(ctx context.Context, mode string) (ports.ReviewInfo, error) {
	if s.review == nil {
		return ports.ReviewInfo{}, ports.ErrNotImplemented
	}
	return s.review.setMode(ctx, mode)
}

// PendingApprovals lists the tool calls waiting for the human.
func (s *Service) PendingApprovals(_ context.Context) []ports.Approval {
	if s.approvals == nil {
		return nil
	}
	return s.approvals.pending()
}

// AnswerApproval approves or refuses a waiting tool call.
func (s *Service) AnswerApproval(_ context.Context, id string, allow bool, note string) error {
	if s.approvals == nil {
		return fmt.Errorf("no tool call is waiting as %s", id)
	}
	return s.approvals.answer(id, review.Answer{Allow: allow, Note: strings.TrimSpace(note)})
}

// reviewHooks are the human's hooks as the review runs them.
func (c *reviewControl) reviewHooks(dir string) []review.Hook {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]review.Hook, 0, len(c.hooks))
	for _, h := range c.hooks {
		rh := toReviewHook(h, dir)
		if fp, ok := c.approved[h.Name]; ok {
			// A project's hook runs only as it was approved.
			h, root, name := h, c.root, h.Name
			rh.Dir = root
			rh.Check = func() error {
				now, err := config.PinHook(h, root)
				switch {
				case err != nil:
					return fmt.Errorf("this project's hook %s cannot be compared with what you approved (%v), "+
						"so calls are refused until it can", name, err)
				case now != fp:
					return fmt.Errorf("this project's hook %s changed since you approved it; approve it again "+
						"in the settings tab (:hooks approve %s)", name, name)
				}
				return nil
			}
		}
		out = append(out, rh)
	}
	out = append(out, c.cli.review...)
	return out
}

// approveHook approves one of the project's hooks on this machine, as it
// stands now, and lets it run from the next tool call: a held one, or an
// approved one that changed since, which refuses every call until then.
func (c *reviewControl) approveHook(ctx context.Context, name string) (ports.ReviewInfo, error) {
	c.mu.Lock()
	byName := func(h config.ReviewHook) bool { return h.Name == name }
	i, j := slices.IndexFunc(c.heldHooks, byName), slices.IndexFunc(c.hooks, byName)
	var h config.ReviewHook
	switch fp, approved := c.approved[name]; {
	case i >= 0:
		h = c.heldHooks[i]
	case approved && j >= 0:
		h = c.hooks[j]
		if config.HookFingerprint(h, c.root) == fp {
			c.mu.Unlock()
			return c.info(), fmt.Errorf("this project's hook %s is approved already, as it stands", name)
		}
	default:
		c.mu.Unlock()
		return c.info(), fmt.Errorf("no hook of this project waits for approval as %q", name)
	}
	fp, err := config.PinHook(h, c.root)
	if err != nil {
		c.mu.Unlock()
		return c.info(), fmt.Errorf("this project's hook %s cannot be approved: %w", name, err)
	}
	if c.approvals != "" {
		save := func() error { return config.SaveApproval(c.approvals, c.root, fp) }
		var err error
		if c.guard != nil {
			err = c.guard.Write(c.approvals, save)
		} else {
			err = save()
		}
		if err != nil {
			c.mu.Unlock()
			return c.info(), err
		}
	}
	if i >= 0 {
		c.heldHooks = slices.Delete(c.heldHooks, i, i+1)
		c.hooks = append(c.hooks, h)
	}
	c.approved[h.Name] = fp
	c.mu.Unlock()

	summary := fmt.Sprintf("approved this project's review hook %s (%s); it runs on every tool call from now on; %s",
		h.Name, strings.Join(h.Run, " "), pinned(h, c.root))
	if c.publish != nil && c.openTasks != nil {
		for _, id := range c.openTasks(ctx) {
			c.publish(domain.Event{Type: domain.EvtReviewMode, TaskID: id, AgentID: domain.HumanAgentID,
				Summary: summary, Details: map[string]string{"hook": h.Name}})
		}
	}
	return c.info(), nil
}

// pinned tells the human what an approval of h pins: the files, at most
// ten of them, by their path in the project when they are in it. When the
// hook runs an interpreter or a build tool on code that is not all in the
// hooks folder, it warns that what the code loads from elsewhere is not.
func pinned(h config.ReviewHook, root string) string {
	files := config.HookFiles(h, root)
	keep := "keep a project hook's code in " + brand.HiddenDir() + "/hooks/"
	if len(files) == 0 {
		if config.HookCodeElsewhere(h, root) {
			return "only its entry is pinned, not the code it runs: " + keep
		}
		return "only its entry is pinned: it names no file"
	}
	names := make([]string, 0, min(len(files), 10))
	for _, f := range files[:cap(names)] {
		if rel, err := filepath.Rel(root, f); err == nil && root != "" && filepath.IsLocal(rel) {
			f = rel
		}
		names = append(names, filepath.ToSlash(f))
	}
	out := "pinned: " + strings.Join(names, ", ")
	if more := len(files) - len(names); more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	if config.HookCodeElsewhere(h, root) {
		out += "; only these files are pinned; code they load from elsewhere is not: " + keep
	}
	return out
}

// toReviewHook turns a hook from the settings into one the review runs, in
// the workspace, for the tools and CLIs it names.
func toReviewHook(h config.ReviewHook, dir string) review.Hook {
	tools, agents := h.Tools, h.Agents
	return review.Hook{Name: h.Name, Run: h.Run, Native: h.Native(), Timeout: h.Wait(), Block: h.Blocks(), Dir: dir,
		Wants: func(tool string, kind facts.ToolKind, cli domain.AgentKind) bool {
			if len(agents) > 0 && !slices.Contains(agents, string(cli)) {
				return false
			}
			if len(tools) == 0 {
				return true
			}
			for _, t := range tools {
				if strings.EqualFold(t, tool) || strings.EqualFold(t, string(kind)) {
					return true
				}
			}
			return false
		}}
}

// ApproveHook approves one of the project's held review hooks.
func (s *Service) ApproveHook(ctx context.Context, name string) (ports.ReviewInfo, error) {
	if s.review == nil {
		return ports.ReviewInfo{}, ports.ErrNotImplemented
	}
	return s.review.approveHook(ctx, strings.TrimSpace(name))
}
