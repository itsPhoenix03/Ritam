package app

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"ritam/internal/agents/claude"
	"ritam/internal/agents/codex"
	"ritam/internal/agents/core"
	mockagent "ritam/internal/agents/mock"
	"ritam/internal/backup"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/decisions"
	"ritam/internal/domain"
	"ritam/internal/fsutil"
	"ritam/internal/knowledge"
	"ritam/internal/layout"
	"ritam/internal/logging"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
	"ritam/internal/proxy"
	"ritam/internal/review"
	"ritam/internal/review/facts"
	"ritam/internal/storage"
)

// System is everything Build assembled, so a caller (the TUI, a test) can hold
// one value and shut it down cleanly.
type System struct {
	Service      *Service
	Orchestrator *orchestrator.Orchestrator
	Agents       *core.Manager
	Storage      ports.Storage
	Knowledge    *knowledge.Store
	Proxy        ports.LLMProxy
	Config       *config.Config
	// Recovered lists the tasks whose runs were lost when ritam last exited,
	// now paused: those that were mid-run as INTERRUPTED, and those whose run
	// never began (queued for a slot) as NOT STARTED.
	Recovered []domain.TaskID
	// Workspace is where the agents work and the only place they may write.
	Workspace config.Workspace
	// Access is the workspace's live access policy.
	Access *core.Access
	// Backups snapshots the project's database into the app home; nil when
	// backups are off or there is no app home (as in tests).
	Backups *backup.Manager
	// Review is the server ritam's tool hook asks before an agent's CLI runs
	// a tool; nil with mock agents, which run no tools.
	Review *review.Server

	// honey holds each task's planted secrets, which a command's sandbox
	// is given through its Plant; nil when sandbox.honeytokens is off.
	honey *honeyPot

	closeStore  func() error
	stopBackups context.CancelFunc
	backupsBusy sync.WaitGroup
	backupsMu   sync.Mutex
	closing     bool
	log         *logging.Logger
}

// Close takes a last backup and releases the storage. Call it once, after
// the TUI or demo is done.
func (s *System) Close() error {
	if s.Review != nil {
		// The runs are stopped by now; a hook still asking is refused.
		_ = s.Review.Close()
		s.Review = nil
	}
	if s.closeStore == nil {
		return nil
	}
	if s.Backups != nil {
		s.backupsMu.Lock()
		s.closing = true // no new backup starts from here
		s.backupsMu.Unlock()
		s.stopBackups()
		s.backupsBusy.Wait()
		if _, err := s.Backups.Snapshot(context.Background(), "exit"); err != nil {
			s.log.Warn("backup on exit", "error", err)
		}
	}
	err := s.closeStore()
	s.closeStore = nil
	return err
}

// openStorage builds the configured backend. For SQLite it also returns the
// database, for backups, and takes a backup before upgrading an existing
// database's schema when backups are on.
func openStorage(cfg *config.Config, log *logging.Logger) (*ports.Storage, *storage.SQLite, func() error, error) {
	switch cfg.Storage.Backend {
	case "", "memory":
		return storage.NewInMemory(), nil, func() error { return nil }, nil
	case "sqlite":
		db, err := OpenDatabase(cfg, log)
		if err != nil {
			return nil, nil, nil, err
		}
		return db.Storage(), db, db.Close, nil
	default:
		return nil, nil, nil, fmt.Errorf("unknown storage backend %q", cfg.Storage.Backend)
	}
}

// OpenDatabase opens the project's SQLite database, taking a backup before
// it upgrades an older schema when backups are on. Every way of opening the
// database goes through it: the data commands (backups now, restore,
// archive) used to open it bare, and on an older database they applied the
// schema migrations with no backup taken.
func OpenDatabase(cfg *config.Config, log *logging.Logger) (*storage.SQLite, error) {
	if log == nil {
		log = logging.NewDiscard()
	}
	if cfg.Storage.Path == "" {
		return nil, fmt.Errorf("storage: no database path")
	}
	var opts storage.Options
	if cfg.Backups.Enabled && cfg.Runtime.BackupDir != "" {
		opts.BeforeUpgrade = func(db *storage.SQLite, from, to int) error {
			path, err := backup.Take(context.Background(), db, cfg.Runtime.BackupDir, fmt.Sprintf("before-upgrade-v%d", from))
			if err == nil {
				log.Info("backup taken before upgrading the database", "from", from, "to", to, "file", path)
			}
			return err
		}
	}
	return storage.OpenSQLiteWith(cfg.Storage.Path, opts)
}

// Build wires the whole application from configuration.
//
// This is the only place that knows which concrete adapter backs which agent.
// Everything above it works through interfaces, so swapping the in-memory
// storage for SQLite, or a mock agent for real Claude Code, is a change here
// and nowhere else.
func Build(cfg *config.Config, log *logging.Logger) (*System, error) {
	if log == nil {
		log = logging.NewDiscard()
	}

	store, db, closeStore, err := openStorage(cfg, log)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = closeStore()
		}
	}()
	know := knowledge.New(store.Knowledge)
	dec := decisions.NewInStorage(store)

	registry := core.NewRegistry()
	agentMgr := core.NewManager(registry, log)

	// One registry for every agent: it maps (task, agent) to the CLI session
	// that agent resumes each turn.
	var sessions *core.SessionRegistry
	sessions, err = core.OpenSessionRegistry(cfg.Sessions.File)
	if err != nil {
		return nil, err
	}

	ws, err := config.ResolveWorkspace(cfg.Workspace)
	if err != nil {
		return nil, err
	}
	if ws.Notice != "" {
		log.Warn(ws.Notice)
	}
	access := newAccessControl(cfg, ws)
	acc := access.live

	// ritam's own files, put back if an agent's turn changes them.
	guard := newGuard(cfg, ws)
	sessions.UseGuard(guard)
	access.guard = guard

	// What each turn of an agent that may write changes in the workspace.
	capture := newChangeCapture(cfg, ws, store, teamOf(registry), log)
	// With lanes.enabled, where each agent that writes works on a task.
	lanes := newLaneControl(cfg, ws, capture, store, teamOf(registry), guard, log)
	if capture != nil {
		release := closeStore
		closeStore = func() error {
			lanes.close()
			capture.close()
			return release()
		}
	}

	// ritam's tool hook: a real agent's CLI asks the review server before
	// every tool call. Mock agents run no tools, so they need none.
	var (
		reviewer *review.Server
		hooks    ports.HookMonitor // stays a nil interface without a server
		// pwshParser is PowerShell's own parser, if the review uses it.
		pwshParser facts.PowerShellParser
	)
	if !cfg.TUI.UseMockAgents {
		if reviewer, err = startReview(log); err != nil {
			return nil, err
		}
		hooks = reviewer
		defer func() {
			if !ok {
				_ = reviewer.Close()
			}
		}()
		var stop func()
		pwshParser, stop = startPowerShellParser(cfg, log)
		release := closeStore
		closeStore = func() error {
			stop()
			return release()
		}
	}

	// Register in a stable order so the TUI and the logs are reproducible.
	names := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		ac := cfg.Agents[name]
		if !ac.Enabled {
			continue
		}
		if ac, err = applyWorkspace(ac, ws, cfg); err != nil {
			return nil, fmt.Errorf("agent %s: %w", name, err)
		}
		// The same rule as a recruit's (Team.register): an agent writes only
		// when its provider may. Entries here once skipped it, so a provider
		// made read-only still had a writing agent under its older name.
		ac.AllowWrites = ac.AllowWrites && cfg.Providers[ac.Type].MayWrite()
		id := domain.AgentID(name)
		role := parseRole(ac.Role)

		// Built once here to validate the config and learn its kind; each
		// task the agent works on then gets a fresh adapter from the factory.
		_, kind, err := buildAdapter(id, ac, role, cfg.TUI.UseMockAgents, sessions, acc, guard, hooks, capture.changeMonitor(),
			lanes.provider(), log)
		if err != nil {
			return nil, err
		}
		factory := agentFactory(id, ac, role, cfg.TUI.UseMockAgents, sessions, acc, guard, hooks, capture.changeMonitor(),
			lanes.provider(), log)
		acc.SetWrites(id, ac.AllowWrites && kind != domain.AgentKindMock)
		// A reviewer or an observer is read-only whatever it may write.
		acc.SetRole(id, role)

		display := ac.DisplayName
		if display == "" {
			display = strings.ToUpper(name)
		}
		if err := registry.RegisterFactory(domain.Agent{
			ID:          id,
			DisplayName: display,
			Kind:        kind,
			Role:        role,
			Model:       ac.Model,
			Enabled:     true,
			State:       domain.AgentStateStopped,
		}, factory); err != nil {
			return nil, fmt.Errorf("register agent %s: %w", name, err)
		}
	}

	// The secrets planted for each task, searched for in every message,
	// tool call and sandboxed command.
	honey := newHoneyPot(cfg.Sandbox, log)
	checker := newChangeChecker(cfg, ws, capture, honey.scanner())
	if checker != nil {
		// A landing never writes what the checks find protected.
		capture.monitor.UseProtected(checker.landingProtected)
	}
	// The verification commands, a project's only once approved here. Like
	// recruits, they are approved for the project; a run without a project
	// (a test) has only the workspace to go by. The runner takes them from
	// here alone, and runs them in the workspace under its writer lock.
	verifyCtl := newVerifyControl(cfg, cmp.Or(cfg.Runtime.HookRoot, ws.Root))
	verifyCtl.guard = guard
	verifier := newVerifier(cfg, ws.Root, verifyCtl, capture.changeMonitor(), store.Artifacts, log)

	orch := orchestrator.New(orchestrator.Deps{
		Storage:   *store,
		Agents:    agentMgr,
		Knowledge: know,
		Decisions: dec,
		Logger:    log,
		Limits: domain.TaskLimits{
			MaxDeliberationRounds: cfg.Orchestrator.MaxDeliberationRounds,
			MaxMessages:           cfg.Orchestrator.MaxMessages,
			MaxDuration:           cfg.Orchestrator.MaxTaskDuration,
			StallMessages:         cfg.Orchestrator.StallMessages,
			MaxTotalMessages:      cfg.Orchestrator.MaxTotalMessages,
			MaxCostUSD:            cfg.Orchestrator.MaxTaskCostUSD,
			MaxTokens:             cfg.Orchestrator.MaxTaskTokens,
		},
		MaxConcurrentTasks:   cfg.Orchestrator.MaxConcurrentTasks,
		IdleTimeout:          cfg.Orchestrator.IdleTimeout,
		RequireHumanApproval: cfg.Orchestrator.RequireHumanApproval,
		Daily:                dailyLedger(cfg),
		MaxDailyCostUSD:      cfg.Orchestrator.MaxDailyCostUSD,
		MaxDailyTokens:       cfg.Orchestrator.MaxDailyTokens,
		RateLimitWait:        cfg.Orchestrator.MaxRateLimitWait,
		Communication:        communication(cfg.Communication),
		Secrets:              honey.scanner(),
		Checker:              checker.checker(),
		Verifier:             verifier,
		VerifyPlan:           verifyCtl,
		GateChanges:          cfg.Review.Changes.Gate,
		// A settle of 0s asks for reviews at once; the orchestrator's 0 is
		// its default.
		ReviewSettle: cmp.Or(cfg.Review.Changes.Settle, orchestrator.NoReviewSettle),
	})
	honey.follow(orch)

	// Who may write and build, for the team roster every delivery carries and
	// for refusing a change asked of an agent that cannot make it.
	agentMgr.UseAccess(acc)
	orch.Authority.Rights = agentMgr

	// The review decides every call of a real agent: ritam's rules, the
	// mode from the settings, and the human for what they leave open.
	reviewCtl := newReviewControl(cfg, reviewer != nil)
	reviewCtl.guard = guard
	reviewCtl.verify = verifyCtl
	reviewCtl.level = func() domain.AccessLevel { l, _ := acc.Get(); return l }
	asks := newApprovals(func(e domain.Event) { orch.Events.Publish(context.Background(), e) })
	if reviewer != nil {
		recordToolCalls(reviewer, orch, log)
		// The human's own Claude Code hooks, if review.cliHooks brings them back.
		ch := loadCLIHooks(cfg.Review.CLIHooks, claudeSettingsFile(), ws.Root)
		if ch.err != nil {
			log.Warn("your Claude Code hooks could not be read; they stay out", "error", ch.err)
		}
		reviewer.Native = map[domain.AgentKind]map[string][]any{domain.AgentKindClaudeCode: ch.native}
		reviewCtl.cli = ch
		pol, err := newPolicy(cfg, ws, reviewCtl, asks, orch, log)
		if err != nil {
			return nil, err
		}
		withPowerShell(pol, pwshParser)
		// A narrowing of the access reaches running turns through the review.
		pol.Grant = access.grantCheck
		// So does a role on a task narrowed to a read-only one, read from
		// the task as it stands at each call.
		pol.Role = roleCheck(acc, store.Tasks)
		honey.guard(pol, orch)
		reviewer.Policy = pol
	}

	// The agent manager reports runtime state changes as events so the TUI can
	// show an agent crashing without polling.
	agentMgr.OnStateChange = func(a domain.Agent) {
		orch.Events.Publish(context.Background(), domain.Event{
			Type:    domain.EvtAgentStateChanged,
			AgentID: a.ID,
			Summary: fmt.Sprintf("%s is %s", a.DisplayName, a.State),
			Details: map[string]string{"state": string(a.State)},
		})
	}

	// Each task's instance of an agent reports going WORKING and IDLE. That
	// is display state, published without being stored; a failure is kept.
	agentMgr.OnInstanceChange = func(task domain.TaskID, a domain.Agent) {
		ev := domain.Event{
			Type:    domain.EvtAgentStateChanged,
			TaskID:  task,
			AgentID: a.ID,
			Summary: fmt.Sprintf("%s is %s", a.DisplayName, a.State),
			Details: map[string]string{"state": string(a.State)},
		}
		if a.State == domain.AgentStateError || a.State == domain.AgentStateUnavailable {
			orch.Events.Publish(context.Background(), ev)
			return
		}
		orch.Events.PublishEphemeral(ev)
	}

	// Agents recruited in earlier sessions rejoin the team.
	team := &Team{
		path: teamFile(cfg), reg: registry, cfg: cfg, ws: ws, sessions: sessions, access: acc, guard: guard, hooks: hooks,
		changes:  capture.changeMonitor(),
		lanes:    lanes.provider(),
		log:      log,
		catalogs: catalogsFor(cfg),
		publish:  func(e domain.Event) { orch.Events.Publish(context.Background(), e) },
		inUse:    orch.AgentInUse,
		// Recruits are approved for the project, as its hooks are; a run
		// without a project (a test) has only the workspace to go by.
		root: cmp.Or(cfg.Runtime.HookRoot, ws.Root),
	}
	if cfg.Runtime.HomeDir != "" {
		team.approvals = filepath.Join(cfg.Runtime.HomeDir, config.HookApprovalsFile)
	}
	if err := team.load(); err != nil {
		return nil, err
	}
	// Agents may build at the sandboxed builder level once their model
	// passed the sandbox check (canary.go).
	team.syncBuilders()
	// A turn that showed the account cannot run a model marks it so the
	// team view says why and the form will not offer it.
	orch.Events.Subscribe(func(e domain.Event) {
		if e.Type == domain.EvtModelUnavailable {
			team.MarkUnavailable(e.Details["provider"], e.Details["model"],
				domain.FailureKind(e.Details["kind"]), domain.FailureKind(e.Details["kind"]).Advice())
		}
	})

	// A task that was running when ritam last exited has no run loop behind
	// it now; pause it so it says so and can be resumed.
	access.publish = func(e domain.Event) { orch.Events.Publish(context.Background(), e) }
	guard.OnRestore = capture.noteRestored(guardReport(orch, log))
	if capture != nil {
		capture.announce = func(cs *domain.ChangeSet) { orch.ChangeCaptured(context.Background(), cs) }
		capture.reverted = func(cs *domain.ChangeSet, r ports.RevertReport) {
			orch.ChangeReverted(context.Background(), cs, r)
		}
		capture.landed = func(cs *domain.ChangeSet, r ports.LandReport) {
			orch.ChangeLanded(context.Background(), cs, r)
		}
		capture.notLanded = func(cs *domain.ChangeSet, r ports.LandReport) {
			orch.ChangeNotLanded(context.Background(), cs, r)
		}
		capture.publish = access.publish
	}
	if lanes != nil {
		lanes.publish = access.publish
		// A task that ends may leave lanes past keeping: its own, with
		// lanes.keep 0, and those of tasks that ended before.
		orch.Events.Subscribe(func(e domain.Event) {
			switch e.Type {
			case domain.EvtTaskCompleted, domain.EvtTaskFailed, domain.EvtTaskCancelled:
				lanes.gcLater()
			}
		})
	}
	guard.OnChangedBetweenTurns = betweenTurnsReport(orch, log)
	guard.OnWarning = func(msg string, err error) { log.Warn(msg, "error", err) }
	access.openTasks = func(ctx context.Context) []domain.TaskID {
		tasks, err := store.Tasks.List(ctx)
		if err != nil {
			log.Warn("listing tasks to record an access change", "error", err)
			return nil
		}
		var ids []domain.TaskID
		for _, t := range tasks {
			if !t.State.IsTerminal() {
				ids = append(ids, t.ID)
			}
		}
		return ids
	}
	reviewCtl.publish, reviewCtl.openTasks = access.publish, access.openTasks
	verifyCtl.publish, verifyCtl.openTasks = access.publish, access.openTasks

	recovered, err := orch.RecoverInterrupted(context.Background())
	if err != nil {
		return nil, err
	}
	if len(recovered) > 0 {
		log.Info("paused tasks interrupted by the last exit", "tasks", fmt.Sprint(recovered))
	}
	capture.recover(context.Background(), log)
	// Lanes kept past lanes.keep while ritam was not running go now.
	lanes.gc(context.Background())

	sys := &System{
		Recovered:  recovered,
		Workspace:  ws,
		Access:     acc,
		closeStore: closeStore,
		Service: &Service{orch: orch, storage: *store, knowledge: know, team: team, access: access,
			review: reviewCtl, approvals: asks, changes: capture, verify: verifyCtl,
			reviewDefaults: reviewDefaultsFrom(cfg)},
		Orchestrator: orch,
		Agents:       agentMgr,
		Storage:      *store,
		Knowledge:    know,
		Proxy:        proxy.New(cfg.Proxy, log),
		Config:       cfg,
		Review:       reviewer,
		honey:        honey,
		log:          log,
	}
	if db != nil && cfg.Backups.Enabled && cfg.Runtime.BackupDir != "" {
		sys.startBackups(db, orch)
	}
	ok = true
	return sys, nil
}

// startBackups snapshots the project's database when a task finishes and
// every so often while work goes on; Close takes the last one. Each skips
// when nothing changed, so an idle project writes nothing.
func (s *System) startBackups(db *storage.SQLite, orch *orchestrator.Orchestrator) {
	cfg := s.Config
	s.Backups = backup.New(db, cfg.Runtime.BackupDir, cfg.Backups.Keep, s.log)
	ctx, cancel := context.WithCancel(context.Background())
	s.stopBackups = cancel
	s.backupsBusy.Add(1)
	go func() {
		defer s.backupsBusy.Done()
		s.Backups.Run(ctx, cfg.Backups.Interval)
	}()
	orch.Events.Subscribe(func(e domain.Event) {
		switch e.Type {
		case domain.EvtTaskCompleted, domain.EvtTaskFailed, domain.EvtTaskCancelled:
		default:
			return
		}
		s.backupsMu.Lock()
		defer s.backupsMu.Unlock()
		if s.closing {
			return
		}
		s.backupsBusy.Add(1)
		go func() {
			defer s.backupsBusy.Done()
			// Not tied to ctx: a snapshot is short, and Close waits for it.
			if _, err := s.Backups.Snapshot(context.Background(), "task-finished"); err != nil {
				s.log.Warn("backup after a task finished", "task", string(e.TaskID), "error", err)
			}
		}()
	})
}

// scratchDir is the project's tmp folder for the agents, inside the
// project's hidden folder.
func scratchDir(cfg *config.Config, ws config.Workspace) string {
	if cfg != nil && cfg.Runtime.ScratchDir != "" {
		return cfg.Runtime.ScratchDir
	}
	return filepath.Join(ws.Root, brand.HiddenDir(), "tmp")
}

// applyWorkspace confines an agent to the workspace: it runs there (or in a
// folder inside it), and may write only when the workspace allows writing at
// all, never to ritam's own files. What it may run is the workspace's access
// policy (core.Access), with its own commands added to the workspace's list.
func applyWorkspace(ac config.AgentConfig, ws config.Workspace, cfg *config.Config) (config.AgentConfig, error) {
	dir, err := ws.AgentDir(ac.WorkingDir)
	if err != nil {
		return ac, err
	}
	ac.WorkingDir = dir
	if ac.WriteResponseTimeout <= 0 && cfg != nil {
		// The turn limit of an agent that may write or run commands comes
		// from its provider, as the read-only one does (templateFor).
		ac.WriteResponseTimeout = cfg.Providers[ac.Type].WriteResponseTimeout
	}
	ac.ScratchDir = scratchDir(cfg, ws)
	ac.WorkspaceRoot = ws.Root
	ac.ConfineReads = ws.ConfineReads
	ac.Protected = agentProtected(cfg, ws)
	if !ws.Writable {
		ac.AllowWrites = false
	}
	ac.AllowedCommands = core.CleanCommands(ac.AllowedCommands)
	return ac, nil
}

// agentProtected are the files and folders the agents' file tools are
// denied (config.AgentConfig.Protected): ritam's own and the workspace's
// sensitive ones.
func agentProtected(cfg *config.Config, ws config.Workspace) []string {
	out := append(protectedPaths(cfg, ws), sensitivePaths(ws.Root)...)
	if cfg != nil && cfg.Runtime.HomeDir != "" {
		// Outside the workspace edits are refused anyway; the app home holds
		// the approvals, so it is denied by name as well.
		out = append(out, cfg.Runtime.HomeDir)
	}
	return out
}

// protectedPaths are ritam's own files and folders inside the workspace,
// which the agents' file tools may not edit: the project's hidden folder
// (settings, database, sessions, team), the settings file in the workspace,
// and wherever the settings put the database, sessions or team instead.
func protectedPaths(cfg *config.Config, ws config.Workspace) []string {
	out := []string{filepath.Join(ws.Root, brand.HiddenDir()), filepath.Join(ws.Root, brand.ConfigFile())}
	if cfg == nil {
		return out
	}
	for _, p := range []string{cfg.Storage.Path, cfg.Sessions.File, cfg.Runtime.TeamFile, cfg.Runtime.ProjectConfig} {
		if p == "" || !config.Within(ws.Root, p) || config.Within(out[0], p) {
			continue
		}
		out = append(out, p)
		if p == cfg.Storage.Path {
			out = append(out, p+"-wal", p+"-shm", p+"-journal")
		}
	}
	return out
}

// sensitiveFiles and sensitiveDirs, in a workspace, decide what runs later
// on the human's machine, outside any agent's turn: git's settings and
// hooks, editor tasks, CI workflows, the settings and instructions other AI
// tools load, and environment files a shell loads on entering the folder.
// An agent has no business writing them: Claude's file tools are denied
// them, and the guard puts back what an agent's commands change.
// .codex/hooks.json also matters to ritam's own hook: Codex runs it outside
// its sandbox, and the Codex adapter withholds the hook-trust bypass while
// one exists (codex/hooks.go).
var (
	sensitiveFiles = []string{
		".git/config", ".claude/settings.json", ".claude/settings.local.json", ".mcp.json",
		".codex/config.toml", ".codex/hooks.json", ".vscode/tasks.json", ".vscode/settings.json",
		".vscode/launch.json", ".envrc", "CLAUDE.md", "CLAUDE.local.md", "AGENTS.md",
	}
	sensitiveDirs = []string{".git/hooks", ".github/workflows", ".husky"}
)

// sensitivePaths are the sensitive files and folders of the workspace at
// root, for Claude's deny rules: all of .git, which no file tool needs, and
// the rest by name.
func sensitivePaths(root string) []string {
	out := []string{filepath.Join(root, ".git")}
	for _, p := range append(append([]string(nil), sensitiveFiles...), sensitiveDirs...) {
		if !strings.HasPrefix(p, ".git/") {
			out = append(out, filepath.Join(root, filepath.FromSlash(p)))
		}
	}
	return out
}

// newGuard guards ritam's own settings and records, in the project and in
// the app home: what decides how agents run next time. The database is
// left out; ritam writes it all the time. It guards the workspace's
// sensitive files and folders too (see sensitiveFiles).
//
// The app home's files are shared: every ritam on the machine writes them
// and the user edits them, so they are guarded as of when agent activity
// starts (core.FileGuard.GuardShared), not as of this start, and a write
// another ritam records while a turn runs here is kept
// (core.FileGuard.ShareWrites). The project's own files and the workspace's
// are this ritam's alone.
func newGuard(cfg *config.Config, ws config.Workspace) *core.FileGuard {
	paths := []string{filepath.Join(ws.Root, brand.ConfigFile()), cfg.Runtime.ProjectConfig, cfg.Sessions.File,
		teamFile(cfg)}
	if ws.Writable {
		for _, f := range sensitiveFiles {
			paths = append(paths, filepath.Join(ws.Root, filepath.FromSlash(f)))
		}
	}
	shared := []string{cfg.Runtime.ModelsFile}
	keep := ""
	if h := cfg.Runtime.HomeDir; h != "" {
		home := layout.Home{Root: h}
		shared = append(shared, home.ConfigPath(), home.ProjectsFile(), filepath.Join(h, config.HookApprovalsFile))
		keep = home.RejectedDir()
	}
	if cfg.Runtime.ProjectConfig != "" {
		paths = append(paths, filepath.Join(filepath.Dir(cfg.Runtime.ProjectConfig), "project.json"))
	}
	// A project's hooks run outside any sandbox once approved. The review
	// refuses the writes to their code it sees; the guard puts back those it
	// does not (a script's), whether or not the workspace is writable: the
	// hooks folder whole, so a file planted there is taken away, and the
	// files a hook names elsewhere in the project. A program named by its
	// path outside the project, an interpreter, is the machine's to update.
	hookDir := ""
	if root := cfg.Runtime.HookRoot; root != "" && len(projectHooks(cfg)) > 0 {
		hookDir = config.HookDir(root)
		for _, h := range projectHooks(cfg) {
			for _, f := range config.HookFiles(h, root) {
				if config.Within(root, f) && !config.Within(hookDir, f) && !slices.Contains(paths, f) {
					paths = append(paths, f)
				}
			}
		}
	}
	g := core.NewFileGuard(keep, paths...)
	g.SetRoots(guardRoots(cfg, ws)...)
	g.GuardShared(shared...)
	if h := cfg.Runtime.HomeDir; h != "" {
		g.ShareWrites(fsutil.SharedWrites{Home: h})
	}
	if ws.Writable {
		for _, d := range sensitiveDirs {
			g.WatchDirs(filepath.Join(ws.Root, filepath.FromSlash(d)))
		}
	}
	if hookDir != "" {
		g.WatchDirs(hookDir)
	}
	return g
}

// guardRoots are the folders the guard writes under: the workspace, the app
// home, and the project's folder and its .ritam folder (the project's
// settings, its hooks' code), which lie outside the workspace when the
// workspace is set elsewhere. One that lies in a folder listed before it,
// the workspace first, is left out: its files are written under that root,
// where a link put in its place is refused (core.FileGuard.SetRoots).
// Agents write in the workspace, so no root may lie in it.
func guardRoots(cfg *config.Config, ws config.Workspace) []string {
	var roots []string
	more := []string{ws.Root, cfg.Runtime.HomeDir, cfg.Runtime.HookRoot}
	if cfg.Runtime.ProjectConfig != "" {
		more = append(more, filepath.Dir(cfg.Runtime.ProjectConfig))
	}
	for _, r := range more {
		if r != "" && !slices.ContainsFunc(roots, func(in string) bool { return config.Within(in, r) }) {
			roots = append(roots, r)
		}
	}
	return roots
}

// guardReport tells the human of each protected file the guard found
// changed after agents' turns, on each running task of every agent whose
// turn ran since the guard last looked: with turns overlapping, it cannot
// tell which made the change. A file the guard could not put back may
// still hold the agent's version, which runs later (a git hook, an editor
// task) or decides how agents run next time, so those agents' tasks are
// paused too, for the human to look before any more turns. The guard tries
// again after the next turn and says so again.
func guardReport(orch *orchestrator.Orchestrator, log *logging.Logger) func(core.Restore) {
	return func(r core.Restore) {
		names := make([]string, len(r.Agents))
		var tasks []domain.TaskID
		for i, a := range r.Agents {
			names[i] = string(a)
			for _, id := range orch.TasksOf(a) {
				if !slices.Contains(tasks, id) {
					tasks = append(tasks, id)
				}
			}
		}
		who := strings.Join(names, ", ")
		turns := "the turns of " + who
		switch len(names) {
		case 0:
			turns = "an agent's turn"
		case 1:
			turns = "the turn of " + who
		}
		ev := domain.Event{Type: domain.EvtProtectedFileRestored,
			Details: map[string]string{"file": r.Path, "kept": r.Kept, "agents": who}}
		if len(r.Agents) == 1 {
			ev.AgentID = r.Agents[0]
		}
		var after string
		if r.Found != "" {
			ev.Details["found"] = r.Found
			after += "; " + r.Found + " was in its place"
		}
		// A folder is reported when a link or a file took its place on the
		// way to protected files (.git, .vscode, .git/hooks).
		what := "a protected file"
		if r.Folder {
			what = "a folder that holds protected files"
		}
		if r.Err == nil {
			ev.Summary = fmt.Sprintf("%s, %s, changed during %s; it was put back%s", r.Path, what, turns, after)
			if r.Kept != "" {
				ev.Summary += ". If you made this change yourself, copy it back from " + r.Kept
			}
			log.Warn("a protected file changed during agents' turns; put back", "agents", who, "file", r.Path,
				"found", r.Found, "kept", r.Kept)
		} else {
			ev.Type = domain.EvtProtectedFileNotRestored
			ev.Details["error"] = r.Err.Error()
			ev.Summary = fmt.Sprintf("%s, %s, changed during %s, and %s could not put it back: %v%s",
				r.Path, what, turns, brand.Name, r.Err, after)
			if r.Kept != "" {
				ev.Summary += "; the changed version is kept in " + r.Kept
			}
			switch {
			case len(tasks) == 1:
				ev.Summary += "; the task is paused"
			case len(tasks) > 1:
				ev.Summary += "; the tasks are paused"
			}
			log.Error("a protected file changed during agents' turns and could not be put back", "agents", who,
				"file", r.Path, "found", r.Found, "kept", r.Kept, "error", r.Err)
		}
		if len(tasks) == 0 {
			orch.Events.Publish(context.Background(), ev)
		}
		for _, id := range tasks {
			ev.TaskID = id
			orch.Events.Publish(context.Background(), ev)
		}
		if r.Err == nil {
			return
		}
		reason := fmt.Sprintf("%s could not put back %s, a protected file that changed during %s: %v",
			brand.Name, r.Path, turns, r.Err)
		for _, id := range tasks {
			if err := orch.Pause(context.Background(), id, reason); err != nil {
				log.Error("pausing a task after a protected file was not put back", "task", string(id), "error", err)
			}
		}
	}
}

// betweenTurnsReport tells the human of each protected file the guard found
// changed when an agent's turn was about to start: changed while no turn
// ran, most likely by the human, and kept. It may still be something an
// agent arranged to happen later, a scheduled task for one, so the human
// hears of it, on the tasks of the agent whose turn found it, which did
// not make it and is not named.
func betweenTurnsReport(orch *orchestrator.Orchestrator, log *logging.Logger) func(core.Change) {
	return func(c core.Change) {
		what := "a protected file"
		if c.Folder {
			what = "a folder that holds protected files"
		}
		var summary string
		switch {
		case c.Was == "nothing":
			summary = fmt.Sprintf("%s, %s, appeared while no agent turn was running; it was kept", c.Path, what)
		case c.Now == "nothing":
			summary = fmt.Sprintf("%s, %s, was removed while no agent turn was running; that was kept", c.Path, what)
		case c.Was != c.Now:
			summary = fmt.Sprintf("%s, %s, changed while no agent turn was running: %s is in its place now; "+
				"the change was kept", c.Path, what, c.Now)
		default:
			summary = fmt.Sprintf("%s, %s, changed while no agent turn was running; the change was kept", c.Path, what)
		}
		switch {
		case c.Previous != "":
			summary += fmt.Sprintf(". If you did not make it, %s's previous version is in %s", brand.Name, c.Previous)
		case c.Was == "nothing":
			summary += ". If you did not make it, remove it"
		default:
			summary += ". If you did not make it, put it back yourself"
		}
		ev := domain.Event{Type: domain.EvtProtectedFileChangedBetweenTurns, Summary: summary,
			Details: map[string]string{"file": c.Path, "was": c.Was, "now": c.Now, "previous": c.Previous}}
		log.Warn("a protected file changed while no agent turn ran; kept", "file", c.Path, "was", c.Was,
			"now", c.Now, "previous", c.Previous)
		tasks := orch.TasksOf(c.Starting)
		if len(tasks) == 0 {
			orch.Events.Publish(context.Background(), ev)
		}
		for _, id := range tasks {
			ev.TaskID = id
			orch.Events.Publish(context.Background(), ev)
		}
	}
}

// startReview starts the review server, with ritam's own executable, by its
// absolute path, as the hook the CLIs run.
func startReview(log *logging.Logger) (*review.Server, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("finding %s's own executable, the agents' tool hook: %w", brand.Name, err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return review.Start(exe, log)
}

// recordToolCalls puts what the review server sees into the tasks' events:
// every tool call an agent's CLI was about to make, the first failure of
// each of the human's hooks in a task, every turn whose calls did not all
// go through the hook, and how each sandboxed command ended.
func recordToolCalls(r *review.Server, orch *orchestrator.Orchestrator, log *logging.Logger) {
	var mu sync.Mutex
	told := map[string]bool{} // task|hook
	r.OnCall = func(c review.Call) {
		orch.Events.Publish(context.Background(), toolCallEvent(c))
		for _, f := range c.HooksFailed {
			key := string(c.Task) + "|" + f.Hook
			mu.Lock()
			again := told[key]
			told[key] = true
			mu.Unlock()
			if again {
				continue
			}
			log.ForAgent(c.Agent).Warn("a hook of the human's failed on a tool call", "task", string(c.Task),
				"hook", f.Hook, "reason", f.Reason, "refused", f.Refused)
			orch.Events.Publish(context.Background(), hookFailedEvent(c, f))
		}
	}
	r.OnSandboxReport = func(scope ports.TurnScope, t review.Ticket) {
		for _, e := range sandboxEvents(scope, t) {
			orch.Events.Publish(context.Background(), e)
		}
	}
	r.OnTurnEnd = func(rep review.Report) {
		problem := rep.Problem()
		if problem == "" {
			log.ForAgent(rep.Agent).Debug("every tool call went through the hook",
				"task", string(rep.Task), "seen", rep.Seen, "reported", rep.Reported)
			return
		}
		var missed []string
		for _, c := range rep.Missed {
			missed = append(missed, c.Tool)
		}
		log.ForAgent(rep.Agent).Warn("tool calls did not go through the hook", "task", string(rep.Task),
			"kind", string(rep.Kind), "seen", rep.Seen, "reported", rep.Reported, "missed", strings.Join(missed, ","))
		orch.Events.Publish(context.Background(), domain.Event{
			Type:    domain.EvtHookMissed,
			TaskID:  rep.Task,
			AgentID: rep.Agent,
			Summary: fmt.Sprintf("%s: %s", rep.Agent, problem),
			Details: map[string]string{
				"seen":     strconv.Itoa(rep.Seen),
				"reported": strconv.Itoa(rep.Reported),
				"missed":   strings.Join(missed, ","),
			},
		})
	}
}

// toolCallEvent is the event recording one tool call, e.g. "opus Bash: go
// test ./...", or "opus Bash refused: rm -rf ~ (refused: Recursive delete
// ...)". A refused call is a ToolBlocked event, so it shows as one.
func toolCallEvent(c review.Call) domain.Event {
	who := string(c.Agent)
	if c.Tool != "" {
		who += " " + c.Tool
	}
	if c.Subagent != "" {
		who += " (subagent)"
	}
	summary := who
	typ := domain.EvtToolCall
	switch {
	case c.Decision == review.Deny:
		typ = domain.EvtToolBlocked
		summary += " refused"
		if c.Summary != "" {
			summary += ": " + c.Summary
		}
		if c.Note != "" {
			summary += " (" + c.Note + ")"
		}
	case c.Summary != "":
		summary += ": " + c.Summary
		if c.Answer == "approved" {
			summary += " (approved by you)"
		}
	}
	var ruleIDs []string
	for _, f := range c.Findings {
		ruleIDs = append(ruleIDs, f.Rule)
	}
	var failed []string
	for _, f := range c.HooksFailed {
		failed = append(failed, f.Hook+": "+f.Reason)
	}
	details := map[string]string{"decision": string(c.Decision)}
	for k, v := range map[string]string{"tool": c.Tool, "toolUseId": c.ToolUseID, "cwd": c.Cwd,
		"session": c.SessionID, "subagent": c.Subagent, "note": c.Note, "severity": c.Severity,
		"rules": strings.Join(ruleIDs, ","), "answer": c.Answer, "approval": c.Question,
		"hooksFailed": strings.Join(failed, "; ")} {
		if v != "" {
			details[k] = v
		}
	}
	if c.Stopped {
		details["stopped"] = "true"
	}
	return domain.Event{Type: typ, TaskID: c.Task, AgentID: c.Agent, Summary: summary, Details: details}
}

// hookFailedEvent tells the human that one of their hooks failed on an
// agent's call. A hook that does not block when it fails raises no
// objection then, as in Claude Code, so a broken safety hook would pass
// every call without a word.
func hookFailedEvent(c review.Call, f review.HookFailure) domain.Event {
	then := "it is set to raise no objection when it fails, so it did not stop the call"
	if f.Refused {
		then = "it is set to refuse calls when it fails, so it refused the call"
	}
	return domain.Event{Type: domain.EvtHookFailed, TaskID: c.Task, AgentID: c.Agent,
		Summary: fmt.Sprintf("your hook %s failed (%s); %s. Its later failures in this task are only in "+
			"the calls' details", f.Hook, f.Reason, then),
		Details: map[string]string{"hook": f.Hook, "reason": f.Reason, "refused": strconv.FormatBool(f.Refused),
			"tool": c.Tool, "toolUseId": c.ToolUseID}}
}

// Attend says a human is at the TUI to answer the review's questions.
// Without it (a headless run) a call that needs approval is refused at once.
func (s *System) Attend() {
	if s.Service != nil && s.Service.approvals != nil {
		s.Service.approvals.attend(true)
	}
}

// agentFactory makes a fresh adapter for agent id, one per task it works on.
func agentFactory(id domain.AgentID, ac config.AgentConfig, role domain.AgentRole, forceMock bool, sessions *core.SessionRegistry, acc *core.Access, guard *core.FileGuard, hooks ports.HookMonitor, changes ports.ChangeMonitor, lanes ports.LaneProvider, log *logging.Logger) core.AdapterFactory {
	return func() (ports.AgentAdapter, error) {
		ad, _, err := buildAdapter(id, ac, role, forceMock, sessions, acc, guard, hooks, changes, lanes, log)
		return ad, err
	}
}

// buildAdapter selects the adapter implementation for one agent. Mock agents
// are the default in the scaffold so that the orchestration flow can be
// exercised end to end without any provider access. hooks may be nil: the
// agent's tool calls then go through no hook of ritam's. changes may be nil
// too: what the agent's turns change is then not recorded.
func buildAdapter(id domain.AgentID, ac config.AgentConfig, role domain.AgentRole, forceMock bool, sessions *core.SessionRegistry, acc *core.Access, guard *core.FileGuard, hooks ports.HookMonitor, changes ports.ChangeMonitor, lanes ports.LaneProvider, log *logging.Logger) (ports.AgentAdapter, domain.AgentKind, error) {
	// Every adapter is built here (ritam.yaml's agents, recruits, the
	// sandbox check), and the model goes on the CLI's command line. Mock
	// agents are checked too, so a name that a real start would refuse is
	// refused in a mock run as well.
	if err := domain.CheckModelName(ac.Model); err != nil {
		return nil, "", fmt.Errorf("agent %s: %w", id, err)
	}
	if forceMock || ac.Type == "mock" {
		// A mock plays whichever part it has on the task: the task's
		// authority can be any participant, and can change mid-task.
		authority, implementer := mockagent.AuthorityBehavior(), mockagent.ImplementerBehavior()
		// Otherwise it plays its role: a reviewer's or an observer's script
		// sends only what that role may send.
		reviewer, observer := mockagent.ReviewerBehavior(), mockagent.ObserverBehavior()
		behavior := func(self domain.AgentID, t *domain.Task, m domain.Message) []domain.Message {
			if t != nil && t.AuthorityAgent == self {
				return authority(self, t, m)
			}
			switch domain.RoleOn(t, self, role) {
			case domain.RoleReviewer:
				return reviewer(self, t, m)
			case domain.RoleObserver:
				return observer(self, t, m)
			}
			return implementer(self, t, m)
		}
		return mockagent.New(id, domain.AgentKindMock, behavior), domain.AgentKindMock, nil
	}

	switch ac.Type {
	case "claude-code":
		a := claude.New(id, ac, log)
		a.UseSessions(sessions)
		a.UseAccess(acc)
		a.UseGuard(guard)
		a.UseHooks(hooks)
		a.UseChanges(changes)
		a.UseLanes(lanes)
		return a, domain.AgentKindClaudeCode, nil
	case "codex":
		a := codex.New(id, ac, log)
		a.UseSessions(sessions)
		a.UseAccess(acc)
		a.UseGuard(guard)
		a.UseHooks(hooks)
		a.UseChanges(changes)
		a.UseLanes(lanes)
		return a, domain.AgentKindCodex, nil
	default:
		return nil, "", fmt.Errorf("agent %s: unknown type %q", id, ac.Type)
	}
}

func parseRole(s string) domain.AgentRole {
	switch strings.ToUpper(s) {
	case "AUTHORITY":
		return domain.RoleAuthority
	case "REVIEWER":
		return domain.RoleReviewer
	case "OBSERVER":
		return domain.RoleObserver
	default:
		return domain.RoleImplementer
	}
}

// communication is how the orchestrator shows messages to agents, as the
// settings say.
func communication(c config.CommunicationConfig) orchestrator.Communication {
	return orchestrator.Communication{ShortIDs: c.ShortIDs, Passive: c.Passive, MaxPassiveAge: c.MaxPassiveAge,
		Recap: c.Recap, RecapBytes: c.RecapBytes, DeltaBoard: c.DeltaBoard, BoardFullEvery: c.BoardFullEvery,
		DropAcks: c.DropAcks, AckMaxBytes: c.AckMaxBytes,
		BatchBoundary: c.BatchBoundary, Settle: c.Settle, MaxSettle: c.MaxSettle,
		KnowledgeDedup: c.KnowledgeDedup, KnowledgeLimit: c.KnowledgeLimit, KnowledgeBytes: c.KnowledgeBytes,
		KnowledgeRanking: c.KnowledgeRanking}
}
