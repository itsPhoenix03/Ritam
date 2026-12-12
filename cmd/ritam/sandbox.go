package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"ritam/internal/app"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/sandbox"
)

// cmdSandbox runs `ritam sandbox status` and `ritam sandbox cleanup`.
func cmdSandbox(args []string, out io.Writer) error {
	what := ""
	if len(args) > 0 {
		what = args[0]
	}
	switch what {
	case "status":
		return sandboxStatus(args[1:], out)
	case "cleanup":
		return sandboxCleanup(args[1:], out)
	}
	return fmt.Errorf("unknown sandbox command %q%s", what, commandUsage())
}

func sandboxStatus(args []string, out io.Writer) error {
	fs, cfgPath, err := commandFlags("sandbox status", args, nil)
	if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("sandbox status takes no arguments, got %q", fs.Arg(0))
	}
	cfg, _, err := prepare(cfgPath)
	if err != nil {
		return err
	}
	m, err := app.NewSandboxManager(cfg, os.Getenv, nil)
	if err != nil {
		return err
	}
	s := cfg.Sandbox
	fmt.Fprintf(out, "settings: backend %s, requireVerified %t, network %s\n\n", s.Backend, s.RequireVerified, s.Network.Mode)
	fmt.Fprintln(out, "backends, strongest first:")
	for _, b := range m.Status(context.Background()) {
		if !b.Available {
			fmt.Fprintf(out, "  %-22s not available: %s\n", b.Name, b.Why)
			continue
		}
		fmt.Fprintf(out, "  %-22s available\n", b.Name)
		fmt.Fprintf(out, "  %-22s claims:   %s\n", "", capList(b.Claims))
		verified := "nothing yet"
		if len(b.Verified) > 0 {
			verified = capList(b.Verified) + " (" + b.VerifiedAt.Format("2006-01-02 15:04") + ")"
		}
		fmt.Fprintf(out, "  %-22s verified: %s\n", "", verified)
	}
	need := m.BuilderNeeds()
	fmt.Fprintf(out, "\na builder's commands need: %s\n", capList(need))
	if b, err := m.Choose(sandbox.PurposeAgentCommand, need); err == nil {
		fmt.Fprintf(out, "they would run in: %s\n", b.Name())
	} else {
		fmt.Fprintf(out, "no backend serves them: %v\n", err)
	}
	return nil
}

// sandboxCleanup undoes what sandboxes left in the workspace after a crash:
// it puts back every label recorded there, and removes the private
// folders of tasks that are over. It runs only while ritam does not, which
// holding the database shows: a sandbox runs only while ritam serves its
// tickets, so none can lose its labels mid-command. The folders of a task
// the database does not know are kept, since it may be another project's.
func sandboxCleanup(args []string, out io.Writer) error {
	var task string
	fs, cfgPath, err := commandFlags("sandbox cleanup", args, func(fs *flag.FlagSet) {
		fs.StringVar(&task, "task", "", "clean up only this task's sandboxes")
	})
	if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("sandbox cleanup takes no arguments, got %q", fs.Arg(0))
	}
	cfg, _, err := prepare(cfgPath)
	if err != nil {
		return err
	}
	ws, err := config.ResolveWorkspace(cfg.Workspace)
	if err != nil {
		return err
	}
	db, err := openDatabase(cfg)
	if err != nil {
		return closeOrchFirst(err)
	}
	defer db.Close()
	tasks, err := db.Storage().Tasks.List(context.Background())
	if err != nil {
		return err
	}
	state := map[string]domain.TaskState{}
	for _, t := range tasks {
		state[string(t.ID)] = t.State
	}
	over := func(task string) bool {
		s, known := state[task]
		return known && s.IsTerminal()
	}

	reports, err := sandbox.Cleanup(ws.Root, task, over)
	if err != nil {
		return err
	}
	if len(reports) == 0 {
		fmt.Fprintf(out, "nothing to clean up in %s\n", ws.Root)
		return nil
	}
	failed := 0
	for _, r := range reports {
		if r.Task == "" {
			fmt.Fprintf(out, "%s: %v\n", r.Record, r.Err)
			failed++
			continue
		}
		fmt.Fprintf(out, "%s/%s: %d labels put back, %d folders removed\n", r.Task, r.Agent, r.Restored, len(r.Removed))
		why := "the task is not over"
		if _, known := state[r.Task]; !known {
			why = "the task is not in this project's database"
		}
		for _, k := range r.Kept {
			fmt.Fprintf(out, "  kept %s (%s)\n", k, why)
		}
		if r.Err != nil {
			fmt.Fprintf(out, "  not undone, kept on record for the next cleanup: %v\n", r.Err)
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d sandbox records could not be undone; see above, then run `%s sandbox cleanup` again",
			failed, brand.Name)
	}
	return nil
}

func capList(caps []sandbox.Capability) string {
	if len(caps) == 0 {
		return "none"
	}
	s := make([]string, len(caps))
	for i, c := range caps {
		s[i] = string(c)
	}
	return strings.Join(s, ", ")
}
