// Command ritam is the local multi-agent orchestrator.
//
// It starts a terminal UI that lets a human submit a task to an authoritative
// agent, watch that agent deliberate with supporting agents through the
// orchestrator, and intervene at any point.
//
// The scaffold ships with mock agents enabled, so `ritam` runs end to end with
// no Claude Code, no Codex, no network and no API keys.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"ritam/internal/app"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/review"
	"ritam/internal/review/facts"
	"ritam/internal/sandbox"
	"ritam/internal/tui"
)

func main() {
	// The agent CLIs run `ritam hook pretool` before every tool call. It is
	// handled before anything else -- no settings are read, no log opened --
	// because it runs once per call and the CLI waits for it; and it picks its
	// own exit code, 2 being what blocks a call.
	if len(os.Args) > 1 && os.Args[1] == "hook" {
		os.Exit(review.RunHook(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}
	// A rewritten shell call runs `ritam sandbox exec` in place of the
	// agent's command, once per command, so it too reads no settings and
	// opens no log, and its exit code is the command's.
	if len(os.Args) > 2 && os.Args[1] == "sandbox" && os.Args[2] == "exec" {
		os.Exit(sandbox.ExecMain(os.Args[3:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}
	if ok, err := runCommand(os.Args[1:], os.Stdout); ok {
		if err != nil {
			fmt.Fprintln(os.Stderr, brand.Name+":", err)
			os.Exit(1)
		}
		return
	}
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: %s [flags]\n", brand.Name)
		flag.PrintDefaults()
		fmt.Fprintln(flag.CommandLine.Output(), commandUsage())
	}
	var (
		configPath = flag.String("config", "", "the project's settings file (its folder is the project); "+
			"default: the folder "+brand.Name+" is started in")
		demo     = flag.Bool("demo", false, "create and run the built-in demo task on start")
		headless = flag.Bool("headless", false, "run the demo without the TUI and print the event log")
		real     = flag.Bool("real", false, "use the real Claude Code / Codex CLIs instead of mock agents")
		mock     = flag.Bool("mock", false, "force the offline mock agents, overriding the config")
		title    = flag.String("task", "", "with -headless: the task to run instead of the built-in demo")
	)
	flag.Parse()

	if err := run(*configPath, *demo, *headless, *real, *mock, *title); err != nil {
		fmt.Fprintln(os.Stderr, brand.Name+":", err)
		os.Exit(1)
	}
}

func run(configPath string, demo, headless, useReal, useMock bool, taskTitle string) error {
	cfg, pl, err := prepare(configPath)
	if err != nil {
		return err
	}

	if err := chooseAgents(cfg, useReal, useMock); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(cfg.Logging.File), 0o700); err != nil {
		return err
	}
	log, err := logging.New(logging.Options{
		Level:  cfg.Logging.Level,
		Format: cfg.Logging.Format,
		File:   cfg.Logging.File,
	})
	if err != nil {
		return err
	}
	defer log.Close()
	log.Info("starting", "project", pl.proj.Root, "projectId", pl.proj.ID, "home", pl.home.Root)
	for _, n := range pl.notices {
		log.Info("notice", "text", n)
	}

	sys, err := app.Build(cfg, log)
	if err != nil {
		return err
	}
	defer sys.Close()
	// Registered after Close, so it runs before it: every run is stopped and
	// waited for before the exit backup is taken and the database closed.
	defer stopRuns(sys.Service, log)
	if info, err := sys.Service.Access(context.Background()); err == nil && info.HeldBack != "" {
		log.Warn("access held back", "reason", info.HeldBack)
		pl.notices = append(pl.notices, "access "+info.HeldBack)
	}
	if msg := heldRecruitsNotice(sys.Service.HeldRecruits(context.Background())); msg != "" {
		log.Warn("recruits held", "notice", msg)
		pl.notices = append(pl.notices, msg)
	}
	if !cfg.TUI.UseMockAgents && powerShellNote(cfg.Review.PowerShell, facts.FindPowerShell) == powerShellMissing {
		log.Warn("no PowerShell for the review's second reading", "notice", powerShellMissing)
		pl.notices = append(pl.notices, powerShellMissing)
	}

	// The local LLM proxy is optional and disabled by default. It is not the
	// orchestrator: it only handles provider traffic.
	if sys.Proxy.Enabled() {
		if err := sys.Proxy.Start(context.Background()); err != nil {
			log.Warn("llm proxy not started", "error", err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if headless {
		printNotices(os.Stdout, pl.notices)
		return runHeadlessDemo(ctx, sys, taskTitle)
	}

	// A human is at the screen to answer the review's questions.
	sys.Attend()
	return tui.Run(ctx, sys.Service, tui.Options{
		DemoOnStart:      demo || cfg.TUI.DemoOnStart,
		DefaultAuthority: domain.AgentID(cfg.Orchestrator.DefaultAuthority),
		WorkspaceNotice:  sys.Workspace.Notice,
		Notices:          pl.notices,
	})
}

// chooseAgents applies the -real and -mock flags over the settings, then the
// real-agent idle floor. The floor follows the agents actually used, not the
// flag: settings that say useMockAgents: false get it too.
func chooseAgents(cfg *config.Config, useReal, useMock bool) error {
	if useReal && useMock {
		return fmt.Errorf("-real and -mock are mutually exclusive")
	}
	switch {
	case useMock:
		// An explicit request for mocks wins over anything in the config.
		cfg.TUI.UseMockAgents = true
	case useReal:
		cfg.TUI.UseMockAgents = false
	}
	cfg.ApplyRealAgentIdleFloor()
	return nil
}

// heldRecruitsNotice tells the human at start-up of the recruits team.json
// brings that are not on the team, why, and how to bring them in; "" when
// there are none. After an upgrade that is every recruit, once.
func heldRecruitsNotice(held []ports.HeldRecruit) string {
	if len(held) == 0 {
		return ""
	}
	parts := make([]string, len(held))
	for i, h := range held {
		what := h.Provider
		if h.Model != "" {
			what += " " + h.Model
		}
		if h.AllowWrites {
			what += ", writes"
		}
		parts[i] = fmt.Sprintf("%s (%s: %s)", h.Name, what, h.Why)
	}
	return "recruits in team.json that are not on the team: " + strings.Join(parts, "; ") +
		". The team tab lists them; :team approve <name|all> brings in those you trust on this machine"
}

// stopRunsWait bounds how long quitting waits for the agents' runs to stop.
// A CLI turn being ended usually returns within a second or two; past this
// the exit goes ahead and says what was still running.
const stopRunsWait = 15 * time.Second

// stopRuns cancels the background runs and waits for them, saying so on
// stderr: the TUI has already left the screen, and a silent pause of several
// seconds reads as a hang.
func stopRuns(svc *app.Service, log *logging.Logger) {
	if len(svc.ActiveRuns()) > 0 {
		fmt.Fprintln(os.Stderr, brand.Name+": stopping agents...")
	}
	ctx, cancel := context.WithTimeout(context.Background(), stopRunsWait)
	defer cancel()
	if err := svc.Shutdown(ctx); err != nil {
		log.Warn("shutdown", "error", err)
		fmt.Fprintln(os.Stderr, brand.Name+":", err)
	}
}

// runHeadlessDemo exercises the full mock orchestration flow and prints the
// task's event log. It exists so the architecture can be verified without a
// terminal, which is also how the end-to-end test reads.
func runHeadlessDemo(ctx context.Context, sys *app.System, taskTitle string) error {
	svc := sys.Service

	agents, err := svc.Agents(ctx)
	if err != nil {
		return err
	}
	if len(agents) < 2 && sys.Config.TUI.UseMockAgents {
		// The team starts empty; the scripted demo recruits two mock agents.
		for _, in := range []ports.RecruitInput{
			{Name: "demo-lead", Provider: "claude-code", Model: "opus", Role: domain.RoleAuthority},
			{Name: "demo-helper", Provider: "codex", Model: "gpt-6-sol"},
		} {
			if _, err := svc.Recruit(ctx, in); err != nil {
				return err
			}
		}
		if agents, err = svc.Agents(ctx); err != nil {
			return err
		}
	}
	if len(agents) < 2 {
		return fmt.Errorf("the demo needs at least two agents, found %d: recruit them in the TUI first", len(agents))
	}

	var authority domain.AgentID
	participants := make([]domain.AgentID, 0, len(agents))
	for _, a := range agents {
		participants = append(participants, a.ID)
		if a.Role == domain.RoleAuthority && authority == "" {
			authority = a.ID
		}
	}
	if authority == "" {
		authority = participants[0]
	}

	title := "Fix the authentication cookie bug"
	description := "Logged-out users keep an authenticated session cookie."
	if taskTitle != "" {
		title, description = taskTitle, ""
	}

	task, err := svc.CreateTask(ctx, ports.CreateTaskInput{
		Title:        title,
		Description:  description,
		Authority:    authority,
		Participants: participants,
	})
	if err != nil {
		return err
	}
	fmt.Printf("created %s  authority=%s  participants=%v\n\n", task.ID, task.AuthorityAgent, task.Participants)

	if err := svc.RunTask(ctx, task.ID); err != nil {
		return err
	}

	events, err := svc.TaskEvents(ctx, task.ID)
	if err != nil {
		return err
	}
	for _, e := range events {
		fmt.Println(e.String())
	}

	final, err := svc.GetTask(ctx, task.ID)
	if err != nil {
		return err
	}
	fmt.Printf("\n%s final state: %s\n", final.ID, final.State)

	ds, err := svc.TaskDecisions(ctx, task.ID)
	if err != nil {
		return err
	}
	for _, d := range ds {
		fmt.Printf("%s [%s] %s\n", d.ID, d.Status, d.Decision)
	}
	return nil
}
