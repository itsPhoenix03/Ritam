package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/backup"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/fsutil"
	"ritam/internal/layout"
)

// place is where this run keeps its files: the app home, the record of known
// projects, and the project ritam was started in.
type place struct {
	home layout.Home
	reg  *layout.Registry
	proj layout.Project
	// notices are things the human should know at start: a restore that is
	// possible, a deleted project's backups, folders renamed.
	notices []string
}

// prepare finds or creates the app home and the project's hidden folder,
// loads the settings (defaults, then the app home's, then the project's),
// and points every file the run uses at the right place.
//
// configPath is the -config flag: a settings file for the project, whose
// folder is then the project. Empty means the folder ritam was started in,
// with its settings in <project>/<name>.yaml (if any) and
// <project>/.<name>/<name>.yaml.
func prepare(configPath string) (*config.Config, place, error) {
	var pl place
	// An app home kept under both names is the human's to sort out; ritam
	// uses the new one meanwhile rather than refuse to start.
	for _, old := range brand.FormerNames {
		msg, err := layout.RenameHome(old)
		var both *layout.BothExistError
		switch {
		case errors.As(err, &both):
			pl.notices = append(pl.notices, "warning: "+err.Error())
		case err != nil:
			return nil, pl, err
		case msg != "":
			pl.notices = append(pl.notices, msg)
		}
	}
	home, err := layout.ResolveHome()
	if err != nil {
		return nil, pl, err
	}
	pl.home = home
	if pl.reg, err = layout.LoadRegistry(home.ProjectsFile()); err != nil {
		return nil, pl, err
	}
	pl.notices = append(pl.notices, pl.reg.Recovered()...)

	root, err := os.Getwd()
	if err != nil {
		return nil, pl, err
	}
	visible := filepath.Join(root, brand.ConfigFile())
	if configPath != "" {
		if visible, err = filepath.Abs(configPath); err != nil {
			return nil, pl, err
		}
		root = filepath.Dir(visible)
	}
	for _, old := range brand.FormerNames {
		done, err := layout.MigrateFormerName(old, pl.reg, root)
		pl.notices = append(pl.notices, done...)
		if err != nil {
			return nil, pl, err
		}
	}

	// The global settings are the user's own; the project's travel with it,
	// and what they may decide is restricted (see RestrictProject).
	global, err := config.LoadLayers(home.ConfigPath())
	if err != nil {
		return nil, pl, err
	}

	// The workspace decides the project: normally the folder ritam started
	// in; after a global launch, ritam's own folder in the app home.
	cfg, err := config.LoadLayers(home.ConfigPath(), visible)
	if err != nil {
		return nil, pl, err
	}
	cfg.RestrictProject(global, root)
	ws, err := resolveWorkspace(cfg, root, home)
	if err != nil {
		return nil, pl, err
	}
	projectRoot := ws.Root
	if ws.Global {
		projectRoot = home.OwnWorkspace()
		if err := os.MkdirAll(projectRoot, 0o700); err != nil {
			return nil, pl, err
		}
	}
	if pl.proj, err = layout.OpenProject(projectRoot, pl.reg); err != nil {
		return nil, pl, err
	}
	if pl.proj.RefusedID != "" {
		pl.notices = append(pl.notices, fmt.Sprintf("this project's %s held the id %q, which ritam does not make; it now has the id %s",
			filepath.Join(brand.HiddenDir(), "project.json"), pl.proj.RefusedID, pl.proj.ID))
	}
	if err := pl.reg.Touch(pl.proj); err != nil {
		return nil, pl, err
	}

	// Now with the project's own settings on top.
	if cfg, err = config.LoadLayers(home.ConfigPath(), visible, pl.proj.ConfigPath()); err != nil {
		return nil, pl, err
	}
	// A project's review hooks and verification commands run only once
	// approved on this machine.
	if msg := trustHooks(cfg, home, root); msg != "" {
		pl.notices = append(pl.notices, msg)
	}
	if msg := config.HeldNotice(cfg.RestrictProject(global, root), home.ConfigPath()); msg != "" {
		pl.notices = append(pl.notices, msg)
	}
	if msg := config.HeldVerifyNotice(cfg.Runtime.HeldVerify); msg != "" {
		pl.notices = append(pl.notices, msg)
	}
	if _, err := resolveWorkspace(cfg, root, home); err != nil {
		return nil, pl, err
	}
	pl.place(cfg, root)
	pl.trustAccess(cfg, global.Access)
	// An unreadable sessions file (a power cut mid-write) is kept aside
	// here, so the human sees and the log records why the agents start
	// new conversations, instead of ritam refusing to start.
	msg, err := core.CheckSessionsFile(cfg.Sessions.File)
	if err != nil {
		return nil, pl, err
	}
	if msg != "" {
		pl.notices = append(pl.notices, msg)
	}
	if msg := replacedNotice(cfg.Storage.Path, pl.proj.TeamFile(), cfg.Sessions.File); msg != "" {
		pl.notices = append(pl.notices, msg)
	}
	// A sandbox check that was cut short can leave its folder behind; remove
	// the old ones at every start, never one a check may still be using.
	if err := layout.PruneCanary(home); err != nil {
		return nil, pl, err
	}
	pl.adoptOldModelsFile()
	pl.notices = append(pl.notices, pl.offerRestore()...)
	pl.notices = append(pl.notices, pl.handleMissing(cfg.Backups)...)
	return cfg, pl, nil
}

// trustHooks tells cfg which of the project's review hooks and verification
// commands the human approved on this machine, for RestrictProject to
// decide which run. prepare and `config check` both call it, so the two
// cannot disagree. An approvals file that cannot be read approves none, and
// the notice says so.
func trustHooks(cfg *config.Config, home layout.Home, root string) (notice string) {
	approvals, err := config.LoadHookApprovals(filepath.Join(home.Root, config.HookApprovalsFile))
	if err != nil {
		notice = fmt.Sprintf("the review's hook approvals could not be read (%v): this project's hooks and "+
			"verification commands are held", err)
		approvals = config.HookApprovals{}
	}
	cfg.Runtime.HookApproved, cfg.Runtime.HookRoot = approvals.Approved, root
	cfg.Runtime.VerifyApproval = approvals.Verify
	return notice
}

// resolveWorkspace settles the workspace's root (relative to the project)
// and ritam's own folder, and resolves it.
func resolveWorkspace(cfg *config.Config, root string, home layout.Home) (config.Workspace, error) {
	switch {
	case cfg.Workspace.Root == "":
		cfg.Workspace.Root = root
	case !filepath.IsAbs(cfg.Workspace.Root):
		cfg.Workspace.Root = filepath.Join(root, cfg.Workspace.Root)
	}
	cfg.Workspace.OwnDir = home.OwnWorkspace()
	return config.ResolveWorkspace(cfg.Workspace)
}

// place points the run's files at the app home and the project. A path a
// settings file gives explicitly is kept, relative to the project. It sets
// the paths only: cfg.Runtime already holds what RestrictProject decided
// about the project's hooks, which replacing the struct would drop.
func (pl *place) place(cfg *config.Config, root string) {
	h, p := pl.home, pl.proj
	rt := &cfg.Runtime
	rt.HomeDir, rt.ModelsFile, rt.OwnWorkspace = h.Root, h.ModelsFile(), h.OwnWorkspace()
	rt.ProjectID, rt.ProjectName = p.ID, p.Name
	rt.BackupDir, rt.ScratchDir, rt.TeamFile = h.BackupDir(p), p.TmpDir(), p.TeamFile()
	rt.ProjectConfig, rt.CanaryDir = p.ConfigPath(), h.CanaryDir()
	set := func(field *string, fallback string) {
		switch {
		case *field == "":
			*field = fallback
		case !filepath.IsAbs(*field):
			*field = filepath.Join(root, *field)
		}
	}
	set(&cfg.Storage.Path, p.DBPath())
	set(&cfg.Sessions.File, p.SessionsFile())
	set(&cfg.Logging.File, h.LogPath(p))
}

// trustAccess tells the run what access is trusted on this machine: the
// global settings, and what the human approved for this project in this
// folder, which a new approval updates.
func (pl *place) trustAccess(cfg *config.Config, global config.AccessConfig) {
	cfg.Runtime.GlobalAccess = global
	if g, ok := pl.reg.Grant(pl.proj.ID, pl.proj.Root); ok {
		cfg.Runtime.Grant = &config.AccessConfig{Level: g.Level, Commands: g.Commands}
	}
	id, root, reg := pl.proj.ID, pl.proj.Root, pl.reg
	cfg.Runtime.SaveGrant = func(a config.AccessConfig) error {
		return reg.SetGrant(id, layout.AccessGrant{Path: root, Level: a.Level, Commands: a.Commands, At: time.Now()})
	}
}

// adoptOldModelsFile moves what an older version learned about models from
// the project's hidden folder to the app home, where it now belongs. The
// move is recorded like every ritam's write to the app home's shared files,
// so the file guard of another ritam running a turn keeps it.
func (pl *place) adoptOldModelsFile() {
	old := filepath.Join(pl.proj.Dir, "models.json")
	if _, err := os.Stat(old); err != nil {
		return
	}
	models := pl.home.ModelsFile()
	_ = fsutil.SharedWrites{Home: pl.home.Root}.Write(models, func() error {
		if _, err := os.Stat(models); !errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return os.Rename(old, models)
	})
}

// replacedNotice names what a restore that was cut short left behind: the
// database gone, the files it was replacing set aside beside them as
// <name>.<time>Z.replaced, and the restored copies as <name>.restoring if it
// got that far. files are the other files an archive restore replaces (the
// team and sessions files); the database is put in last, so it is missing
// whenever any of them was left half done. "" when the database is there or
// nothing was set aside.
func replacedNotice(dbPath string, files ...string) string {
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		return ""
	}
	// A file outside the database's folder is named with its folder.
	name := func(p string) string {
		if filepath.Dir(p) == filepath.Dir(dbPath) {
			return filepath.Base(p)
		}
		return p
	}
	var aside, restoring []string
	seen := map[string]bool{}
	for _, p := range append([]string{dbPath}, files...) {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		dir, base := filepath.Dir(p), filepath.Base(p)
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if n := e.Name(); strings.HasPrefix(n, base) && strings.HasSuffix(n, ".replaced") {
				aside = append(aside, name(filepath.Join(dir, n)))
			}
		}
		if _, err := os.Stat(p + ".restoring"); err == nil {
			restoring = append(restoring, name(p+".restoring"))
		}
	}
	if len(aside) == 0 {
		return ""
	}
	msg := fmt.Sprintf("warning: the database %s is missing, and a restore that was cut short left the files it was "+
		"replacing beside them: %s. Quit, and rename them back without their .<time>Z.replaced ending to bring that "+
		"data back", dbPath, strings.Join(aside, ", "))
	if len(restoring) > 0 {
		msg += fmt.Sprintf(", or rename %s without the .restoring ending to finish the restore", strings.Join(restoring, ", "))
	}
	return msg
}

// offerRestore notices a project whose hidden folder was just recreated
// while backups of it exist: its data was probably deleted by accident.
func (pl *place) offerRestore() []string {
	if !pl.proj.Created {
		return nil
	}
	list, _ := backup.List(pl.home.BackupDir(pl.proj))
	if len(list) == 0 {
		return nil
	}
	// The one `restore latest` picks, which is never a copy a restore kept.
	s, ok := backup.Latest(list)
	if !ok {
		return []string{fmt.Sprintf("this project's %s folder was missing; copies earlier restores kept of it exist. "+
			"Quit and run `%s restore` to pick one.", brand.HiddenDir(), brand.Name)}
	}
	return []string{fmt.Sprintf("this project's %s folder was missing; a backup from %s exists. "+
		"Quit and run `%s restore latest` to bring its tasks back.",
		brand.HiddenDir(), s.Taken.Local().Format("2006-01-02 15:04"), brand.Name)}
}

// handleMissing applies the backups setting to projects whose folder is
// gone: "ask" says so (until the human keeps or deletes them), "keep" stays
// quiet, "delete" removes their backups once they have been gone long
// enough.
func (pl *place) handleMissing(bc config.BackupConfig) []string {
	var notices []string
	for _, e := range pl.reg.Missing() {
		if e.ID == pl.proj.ID || e.Keep {
			continue
		}
		// Only a folder directly inside the backups folder is ever removed.
		dir, err := pl.home.ProjectBackups(e.Key())
		if err != nil {
			notices = append(notices, fmt.Sprintf("the backups of deleted project %s (%s) were left alone: %v", e.Name, e.Path, err))
			continue
		}
		switch bc.WhenProjectDeleted {
		case "keep":
		case "delete":
			if time.Since(e.MissingSince) >= time.Duration(bc.DeleteAfterDays)*24*time.Hour {
				if err := os.RemoveAll(dir); err == nil {
					_ = pl.reg.Remove(e.ID)
					notices = append(notices, fmt.Sprintf("deleted the backups of %s (%s), gone since %s",
						e.Name, e.Path, e.MissingSince.Format("2006-01-02")))
				}
			}
		default: // ask
			notices = append(notices, fmt.Sprintf("project %s (%s) no longer exists; its backups are kept. "+
				"`%s backups delete %s` removes them, `%s backups keep %s` stops this message.",
				e.Name, e.Path, brand.Name, e.Key(), brand.Name, e.Key()))
		}
	}
	return notices
}
