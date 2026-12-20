package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"ritam/internal/app"
	"ritam/internal/backup"
	"ritam/internal/bench"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/layout"
	"ritam/internal/review/facts"
	"ritam/internal/sandbox"
	"ritam/internal/storage"
)

// Commands for managing where the app keeps its data. They run without the
// TUI and, except for where and backups list, need ritam closed in the
// project, since they replace or read its database directly.

// commandUsage lists the commands.
func commandUsage() string {
	n := brand.Name
	return strings.Join([]string{
		"",
		"Data commands (run in the project folder):",
		"  " + n + " where                      show where this project's data and backups are",
		"  " + n + " backups [list]             list this project's backups",
		"  " + n + " backups now                take a backup now",
		"  " + n + " backups projects           list every known project and its backups",
		"  " + n + " backups delete <project>   delete a project's backups (and forget it if it is gone)",
		"  " + n + " backups keep <project>     keep a deleted project's backups without asking again",
		"  " + n + " restore [latest|<file>]    restore this project from a backup or an archive",
		"  " + n + " restore -force <file>      restore even when the current data cannot be backed up first",
		"  " + n + " archive [-clear]           archive this project's tasks; -clear then starts it fresh",
		"  " + n + " rename -from <old name>    rename folders made by a version with another name",
		"  " + n + " config check               show the settings in force and where each came from",
		"  " + n + " sandbox status             show each sandbox backend: available, its claims, what was verified",
		"  " + n + " sandbox cleanup [-task id] undo what sandboxes left behind: their labels, the folders of finished tasks",
		"  " + n + " stats [-task <id>] [-since <date>] [-json]",
		"                                  what the agents' turns carried and cost, and the KPIs",
		"",
		"Run by the agent CLIs, not by people:",
		"  " + n + " hook pretool               check a tool call before it runs (the call on stdin)",
		"  " + n + " sandbox exec --ticket <id> run a reviewed command in its sandbox, once",
	}, "\n")
}

// runCommand runs the data command named by args[0], if it is one.
func runCommand(args []string, out io.Writer) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "where":
		return true, cmdWhere(args[1:], out)
	case "backups":
		return true, cmdBackups(args[1:], out)
	case "restore":
		return true, cmdRestore(args[1:], out)
	case "archive":
		return true, cmdArchive(args[1:], out)
	case "rename":
		return true, cmdRename(args[1:], out)
	case "config":
		return true, cmdConfig(args[1:], out)
	case "sandbox":
		return true, cmdSandbox(args[1:], out)
	case "stats":
		return true, cmdStats(args[1:], out)
	}
	return false, nil
}

// commandFlags parses a command's flags, including -config.
func commandFlags(name string, args []string, extra func(fs *flag.FlagSet)) (*flag.FlagSet, string, error) {
	fs := flag.NewFlagSet(brand.Name+" "+name, flag.ContinueOnError)
	configPath := fs.String("config", "", "the project's settings file (its folder is the project)")
	if extra != nil {
		extra(fs)
	}
	if err := fs.Parse(args); err != nil {
		return nil, "", err
	}
	return fs, *configPath, nil
}

func cmdWhere(args []string, out io.Writer) error {
	_, cfgPath, err := commandFlags("where", args, nil)
	if err != nil {
		return err
	}
	cfg, pl, err := prepare(cfgPath)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "app home:        %s\n", pl.home.Root)
	fmt.Fprintf(out, "global settings: %s\n", pl.home.ConfigPath())
	fmt.Fprintf(out, "project:         %s (id %s)\n", pl.proj.Root, pl.proj.ID)
	fmt.Fprintf(out, "project folder:  %s\n", pl.proj.Dir)
	fmt.Fprintf(out, "project settings:%s\n", " "+pl.proj.ConfigPath())
	fmt.Fprintf(out, "database:        %s\n", cfg.Storage.Path)
	fmt.Fprintf(out, "log:             %s\n", cfg.Logging.File)
	fmt.Fprintf(out, "backups:         %s\n", pl.home.BackupDir(pl.proj))
	printNotices(out, pl.notices)
	return nil
}

func cmdBackups(args []string, out io.Writer) error {
	fs, cfgPath, err := commandFlags("backups", args, nil)
	if err != nil {
		return err
	}
	cfg, pl, err := prepare(cfgPath)
	if err != nil {
		return err
	}
	rest := fs.Args()
	sub := "list"
	if len(rest) > 0 {
		sub = rest[0]
	}
	switch sub {
	case "list":
		list, err := backup.List(pl.home.BackupDir(pl.proj))
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Fprintf(out, "no backups of %s yet (%s)\n", pl.proj.Name, pl.home.BackupDir(pl.proj))
			return nil
		}
		fmt.Fprintf(out, "backups of %s, newest first (%s):\n", pl.proj.Name, pl.home.BackupDir(pl.proj))
		for _, s := range list {
			fmt.Fprintf(out, "  %s  %-16s %8s  %s\n", s.Taken.Local().Format("2006-01-02 15:04:05"), s.Reason, size(s.Size), filepath.Base(s.Path))
		}
	case "now":
		db, err := openDatabase(cfg)
		if err != nil {
			return closeOrchFirst(err)
		}
		defer db.Close()
		path, err := backup.Take(context.Background(), db, pl.home.BackupDir(pl.proj), "manual")
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "backup taken: %s\n", path)
		// The backup just asked for is spared by name: whatever keep says,
		// pruning must not undo the command.
		if err := backup.Prune(pl.home.BackupDir(pl.proj), cfg.Backups.Keep, path); err != nil {
			fmt.Fprintf(out, "note: older backups could not all be removed: %v\n", err)
		}
	case "projects":
		for _, e := range pl.reg.Entries() {
			dir, err := pl.home.ProjectBackups(e.Key())
			if err != nil {
				fmt.Fprintf(out, "  skipped: %v\n", err)
				continue
			}
			list, _ := backup.List(dir)
			state := "last opened " + e.LastSeen.Format("2006-01-02")
			if !e.MissingSince.IsZero() {
				state = "GONE since " + e.MissingSince.Format("2006-01-02")
				if e.Keep {
					state += " (backups kept)"
				}
			}
			fmt.Fprintf(out, "  %-28s %3d backups  %s  %s\n", e.Key(), len(list), state, e.Path)
		}
	case "delete", "keep":
		if len(rest) < 2 {
			return fmt.Errorf("usage: %s backups %s <project>", brand.Name, sub)
		}
		e, ok := pl.reg.Find(rest[1])
		if !ok {
			return fmt.Errorf("no known project %q (see `%s backups projects`)", rest[1], brand.Name)
		}
		if sub == "keep" {
			if err := pl.reg.SetKeep(e.ID); err != nil {
				return err
			}
			fmt.Fprintf(out, "keeping the backups of %s\n", e.Key())
			return nil
		}
		if e.ID == pl.proj.ID {
			return errors.New("that is this project; run the command from somewhere else, or use `archive -clear`")
		}
		// Only a folder directly inside the backups folder is ever removed.
		dir, err := pl.home.ProjectBackups(e.Key())
		if err != nil {
			return err
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		if !e.MissingSince.IsZero() {
			_ = pl.reg.Remove(e.ID)
		}
		fmt.Fprintf(out, "deleted the backups of %s\n", e.Key())
	default:
		return fmt.Errorf("unknown backups command %q%s", sub, commandUsage())
	}
	return nil
}

// restoreSnapshot is backup.Restore; a test replaces it to look at the
// database while it is being replaced.
var restoreSnapshot = backup.Restore

// takeSnapshot is backup.Take; a test replaces it to make the copy a
// restore keeps fail.
var takeSnapshot = backup.Take

// takeArchive is backup.Archive; a test replaces it to make the copy an
// archive restore keeps fail.
var takeArchive = backup.Archive

// keepArchive archives the project's database and the given files, as they
// are before an archive restore replaces them, into the project's archives
// folder, and gives the archive's path.
func (pl *place) keepArchive(db *storage.SQLite, files []string) (string, error) {
	dir, err := pl.home.ProjectArchives(pl.proj.Key())
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, archiveName("-"+backup.BeforeRestore))
	if err := takeArchive(context.Background(), db, files, out); err != nil {
		return "", err
	}
	return out, nil
}

// archiveName names an archive made now, ending in what it is for, if
// anything. Like a backup's, the time is in UTC to the millisecond, so the
// names in a project's archives folder sort in time order and a second
// archive never takes, and overwrites, the first one's name.
func archiveName(what string) string {
	return time.Now().UTC().Format("20060102-150405.000") + "Z" + what + ".zip"
}

func cmdRestore(args []string, out io.Writer) error {
	var force bool
	fs, cfgPath, err := commandFlags("restore", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&force, "force", false, "restore even when the current data cannot be backed up first")
	})
	if err != nil {
		return err
	}
	cfg, pl, err := prepare(cfgPath)
	if err != nil {
		return err
	}
	dir := pl.home.BackupDir(pl.proj)
	list, err := backup.List(dir)
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		if len(list) == 0 {
			fmt.Fprintf(out, "no backups of %s (%s)\n", pl.proj.Name, dir)
			return nil
		}
		fmt.Fprintf(out, "pick one: `%s restore latest` or `%s restore <file>`\n", brand.Name, brand.Name)
		for _, s := range list {
			fmt.Fprintf(out, "  %s  %-16s  %s\n", s.Taken.Local().Format("2006-01-02 15:04:05"), s.Reason, filepath.Base(s.Path))
		}
		return nil
	}
	src := fs.Arg(0)
	switch {
	case src == "latest":
		s, ok := backup.Latest(list)
		switch {
		case ok:
			src = s.Path
		case len(list) == 0:
			return fmt.Errorf("no backups of %s to restore", pl.proj.Name)
		default:
			return fmt.Errorf("the only backups of %s are copies earlier restores kept; name the one you want: "+
				"`%s restore <file>` (`%s restore` lists them)", pl.proj.Name, brand.Name, brand.Name)
		}
	case !filepath.IsAbs(src) && !fileExists(src):
		src = filepath.Join(dir, src)
	}
	if !fileExists(src) {
		return fmt.Errorf("no such backup: %s", src)
	}
	// An archive replaces the team and sessions files too. It may come from
	// another machine, so one holding anything else is refused before
	// anything is kept or changed.
	files := []string{pl.proj.TeamFile(), cfg.Sessions.File}
	isArchive := strings.HasSuffix(src, ".zip")
	if isArchive {
		if err := backup.CheckArchive(src, cfg.Storage.Path, files...); err != nil {
			return err
		}
	}

	// What is about to be replaced is backed up first, so a restore can be
	// undone, whatever the database holds: counting its tasks first skipped
	// the copy when there were none, or when the count failed. Opening the
	// database also proves ritam is not using it. It creates the file when
	// there is none, and then there is nothing of it to keep.
	existed := fileExists(cfg.Storage.Path)
	db, err := openDatabase(cfg)
	if err != nil {
		return closeOrchFirst(err)
	}
	var kept string
	var keepErr error
	if isArchive {
		// The copy of what an archive replaces is an archive too, made
		// when there is any of the three to keep.
		if existed || slices.ContainsFunc(files, fileExists) {
			kept, keepErr = pl.keepArchive(db, files)
		}
	} else if existed {
		var p string
		if p, keepErr = takeSnapshot(context.Background(), db, dir, backup.BeforeRestore); keepErr == nil {
			// A backup's name is enough for restore to find it.
			kept = filepath.Base(p)
		}
	}
	switch {
	case kept != "" && keepErr == nil:
		fmt.Fprintf(out, "kept the current data as %s (`%s restore %s` undoes this restore)\n", kept, brand.Name, kept)
	case keepErr != nil && !force:
		_ = db.Close()
		return fmt.Errorf("could not back up the current data first (%v); nothing was changed. "+
			"`%s restore -force <file>` restores anyway", keepErr, brand.Name)
	case keepErr != nil:
		fmt.Fprintf(out, "could not back up the current data (%v); restoring anyway, as -force says\n", keepErr)
	}
	// The lock is kept until the new file is in place, so a ritam started
	// meanwhile opens neither the old file nor a half-replaced one.
	release, err := db.CloseKeepingLock()
	defer release()
	if err != nil {
		return fmt.Errorf("closing the database: %w; nothing was changed", err)
	}
	if isArchive {
		err = backup.RestoreArchive(src, cfg.Storage.Path, files...)
	} else {
		err = restoreSnapshot(src, cfg.Storage.Path)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "restored %s from %s\n", pl.proj.Name, filepath.Base(src))
	return nil
}

func cmdArchive(args []string, out io.Writer) error {
	var clear bool
	_, cfgPath, err := commandFlags("archive", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&clear, "clear", false, "after archiving, clear the project's tasks, team and sessions")
	})
	if err != nil {
		return err
	}
	cfg, pl, err := prepare(cfgPath)
	if err != nil {
		return err
	}
	db, err := openDatabase(cfg)
	if err != nil {
		return closeOrchFirst(err)
	}
	n, _ := countTasks(db)
	archives, err := pl.home.ProjectArchives(pl.proj.Key())
	if err != nil {
		_ = db.Close()
		return err
	}
	zip := filepath.Join(archives, archiveName(""))
	err = backup.Archive(context.Background(), db, []string{pl.proj.TeamFile(), cfg.Sessions.File}, zip)
	_ = db.Close()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "archived %d tasks of %s to %s\n", n, pl.proj.Name, zip)
	if !clear {
		return nil
	}
	for _, f := range []string{cfg.Storage.Path, cfg.Storage.Path + "-wal", cfg.Storage.Path + "-shm",
		pl.proj.TeamFile(), cfg.Sessions.File} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("clear: %w", err)
		}
	}
	fmt.Fprintf(out, "cleared %s: it starts fresh next time (`%s restore %s` brings the tasks back)\n",
		pl.proj.Name, brand.Name, zip)
	return nil
}

func cmdRename(args []string, out io.Writer) error {
	var from string
	_, _, err := commandFlags("rename", args, func(fs *flag.FlagSet) {
		fs.StringVar(&from, "from", "", "the name the folders were made under")
	})
	if err != nil {
		return err
	}
	if from == "" {
		return fmt.Errorf("usage: %s rename -from <old name>", brand.Name)
	}
	msg, err := layout.RenameHome(from)
	if err != nil {
		return err
	}
	if msg != "" {
		fmt.Fprintln(out, msg)
	}
	home, err := layout.ResolveHome()
	if err != nil {
		return err
	}
	reg, err := layout.LoadRegistry(home.ProjectsFile())
	if err != nil {
		return err
	}
	printNotices(out, reg.Recovered())
	wd, _ := os.Getwd()
	done, err := layout.RenameAll(from, reg, wd)
	for _, d := range done {
		fmt.Fprintln(out, d)
	}
	if msg == "" && len(done) == 0 && err == nil {
		fmt.Fprintf(out, "nothing named %q found to rename\n", from)
	}
	return err
}

// cmdConfig is `config check`: the settings in force, after every layer and
// what was held back, and where each value that is not the default came
// from. A settings file that does not load stops it with the same error a
// start would give, naming the file and the key.
func cmdConfig(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "check" {
		args = args[1:]
	}
	fs, cfgPath, err := commandFlags("config check", args, nil)
	if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unknown config command %q%s", fs.Arg(0), commandUsage())
	}
	cfg, pl, err := prepare(cfgPath)
	if err != nil {
		return err
	}

	// The same layers prepare read, read again to see what each file sets
	// and what the project's files were not allowed to decide.
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	visible := filepath.Join(root, brand.ConfigFile())
	if cfgPath != "" {
		if visible, err = filepath.Abs(cfgPath); err != nil {
			return err
		}
		root = filepath.Dir(visible)
	}
	layers := []config.Layer{
		{Name: "global", Path: pl.home.ConfigPath()},
		{Name: "project", Path: visible},
		{Name: "project", Path: pl.proj.ConfigPath()},
	}
	global, err := config.LoadLayers(layers[0].Path)
	if err != nil {
		return err
	}
	all, err := config.LoadLayers(layers[0].Path, layers[1].Path, layers[2].Path)
	if err != nil {
		return err
	}
	// The approvals decide which of the project's hooks run, as at start-up;
	// without them every approved hook would be listed as held back.
	if msg := trustHooks(all, pl.home, root); msg != "" {
		fmt.Fprintf(out, "note: %s\n\n", msg)
	}
	held := all.RestrictProject(global, root)

	adjusted := map[string]string{}
	if cfg.ApplyRealAgentIdleFloor() {
		adjusted["orchestrator.idleTimeout"] = fmt.Sprintf("raised to %s for the real CLIs", config.RealAgentIdleFloor)
	}
	settings, err := config.Explain(cfg, layers, held, adjusted)
	if err != nil {
		return err
	}

	fmt.Fprintln(out, "settings files, each overriding the ones before:")
	for _, l := range layers {
		state := ""
		if !fileExists(l.Path) {
			state = "  (none)"
		}
		fmt.Fprintf(out, "  %-8s %s%s\n", l.Name, l.Path, state)
	}
	fmt.Fprintln(out, "\nsettings in force (a value with no note is the default):")
	for _, s := range settings {
		line := "  " + s.Key + ": " + s.Value
		if s.Source != "" {
			line += "    <- " + s.Source
		}
		fmt.Fprintln(out, line)
	}
	if len(held) > 0 {
		fmt.Fprintf(out, "\nheld back from the project's settings (set them in %s if you mean them):\n", layers[0].Path)
		for _, h := range held {
			fmt.Fprintln(out, "  "+h)
		}
	}
	if hv := all.Runtime.HeldVerify; len(hv) > 0 {
		fmt.Fprintf(out, "\nthis project's verification commands that do not run (an approval covers the command as "+
			"it stands: %s):\n", config.VerifyApprovalNote)
		for _, h := range hv {
			fmt.Fprintln(out, "  "+h.Describe())
		}
	}
	if len(cfg.Verify.Commands) > 0 || len(all.Runtime.HeldVerify) > 0 {
		fmt.Fprintln(out, "\nnote: verification commands are checked and approved, but nothing runs them yet")
	}
	// The review policy is stored on every new task, so say what it does
	// not do yet rather than let a setting look like a gate.
	fmt.Fprintln(out, "\nnote: review.changes.required, reviewers, allowSelf, human and settle are kept on each new "+
		"task (and :review-policy, :reviewers and :role change a running one), but no reviewer is asked and "+
		"no decision waits for one yet")
	for _, n := range sandboxNotes(runtime.GOOS, cfg.Sandbox) {
		fmt.Fprintf(out, "\nnote: %s\n", n)
	}
	if n := powerShellNote(cfg.Review.PowerShell, facts.FindPowerShell); n != "" {
		fmt.Fprintf(out, "\nnote: %s\n", n)
	}
	return nil
}

// powerShellNote says which PowerShell reads PowerShell a second time when
// the settings ask for it, or that none is installed to, so that nobody
// takes the review for more than it is.
func powerShellNote(p config.ReviewPowerShell, find func() string) string {
	if !p.UsesPwsh() {
		return ""
	}
	if exe := find(); exe != "" {
		return "review.powershell.parser: PowerShell is read a second time, by the parser of " + exe
	}
	return powerShellMissing
}

// powerShellMissing is what start-up and config check say when the
// settings ask for PowerShell's own parser and there is none.
const powerShellMissing = "review.powershell.parser is pwsh, but neither pwsh nor Windows PowerShell is " +
	"installed: PowerShell is read by the review's own parser alone"

// sandboxNotes say what the sandbox the settings choose on goos cannot
// confine, so nobody takes it for more than it is.
func sandboxNotes(goos string, s config.SandboxConfig) []string {
	if goos == "windows" && (s.Backend == sandbox.Auto || s.Backend == sandbox.BackendLowIL) {
		return []string{fmt.Sprintf("%s cannot stop network access or reads; use %s for those once it is built",
			sandbox.BackendLowIL, sandbox.BackendAppContainer)}
	}
	return nil
}

// cmdStats prints what the agents' turns were made of and what they cost,
// per agent and per task, then the communication KPIs. It reads the
// database, so like the other data commands it needs ritam closed.
func cmdStats(args []string, out io.Writer) error {
	var task, since string
	var asJSON bool
	_, cfgPath, err := commandFlags("stats", args, func(fs *flag.FlagSet) {
		fs.StringVar(&task, "task", "", "only this task")
		fs.StringVar(&since, "since", "", "only turns started on or after this date (2006-01-02) or time (RFC 3339)")
		fs.BoolVar(&asJSON, "json", false, "print the report as JSON")
	})
	if err != nil {
		return err
	}
	f := bench.Filter{Task: domain.TaskID(task)}
	if since != "" {
		if f.Since, err = parseSince(since); err != nil {
			return err
		}
	}
	cfg, pl, err := prepare(cfgPath)
	if err != nil {
		return err
	}
	printNotices(out, pl.notices)
	// Opening a database that is not there would create an empty one.
	if !fileExists(cfg.Storage.Path) {
		fmt.Fprintln(out, "no tasks recorded in this project yet")
		return nil
	}
	db, err := openDatabase(cfg)
	if err != nil {
		return closeOrchFirst(err)
	}
	defer db.Close()
	records, err := bench.Load(context.Background(), *db.Storage(), f)
	if err != nil {
		return err
	}
	report := bench.Summarize(records)
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	return report.WriteText(out)
}

// parseSince reads -since: a date, taken as local midnight, or a time.
func parseSince(s string) (time.Time, error) {
	if t, err := time.ParseInLocation(time.DateOnly, s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("-since %q: give a date (2006-01-02) or a time (RFC 3339)", s)
}

// openDatabase opens the project's database the way ritam itself does,
// backing it up first if it is about to be upgraded: these commands used to
// open it bare, and on an older database they migrated it with no backup.
func openDatabase(cfg *config.Config) (*storage.SQLite, error) {
	return app.OpenDatabase(cfg, nil)
}

func countTasks(db *storage.SQLite) (int, error) {
	tasks, err := db.Storage().Tasks.List(context.Background())
	return len(tasks), err
}

func closeOrchFirst(err error) error {
	var locked *storage.ErrLocked
	if errors.As(err, &locked) {
		return fmt.Errorf("%s is running in this project; quit it first (%v)", brand.Name, err)
	}
	return err
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func printNotices(out io.Writer, notices []string) {
	for _, n := range notices {
		fmt.Fprintln(out, "note: "+n)
	}
}
