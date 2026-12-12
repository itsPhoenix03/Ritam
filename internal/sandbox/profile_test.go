package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ritam/internal/brand"
)

// place is a workspace and the guarded folders for one test, all under a
// temporary folder: no test looks at the real home or app home.
type place struct {
	base, ws, build, sbx string
	guarded              Guarded
}

func newPlace(t *testing.T) place {
	t.Helper()
	base := t.TempDir()
	// The temporary folder may be named with a link or a short name; the
	// checks see where it leads.
	if real, err := filepath.EvalSymlinks(base); err == nil {
		base = real
	}
	pl := place{
		base:  base,
		ws:    filepath.Join(base, "ws"),
		build: filepath.Join(base, "ws", "build", "opus"),
		sbx:   filepath.Join(base, "ws", ".ritam", "sbx", "TASK-001", "opus"),
		guarded: Guarded{
			UserHome: filepath.Join(base, "home"),
			AppHome:  filepath.Join(base, "home", "AppData", "Local", "ritam"),
		},
	}
	for _, d := range []string{pl.build, pl.guarded.AppHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return pl
}

// profile is a valid profile for an agent command in pl: it writes only to
// its build folder and its private folders, and starts in the workspace,
// which it may read.
func (pl place) profile() *Profile {
	return &Profile{
		Version: ProfileVersion, Purpose: PurposeAgentCommand, Backend: BackendNone,
		TaskID: "TASK-001", AgentID: "opus",
		WorkDir:    pl.ws,
		WriteRoots: []string{pl.build, pl.sbx},
		DenyWrite:  []string{filepath.Join(pl.build, "keep.txt")},
		ReadRoots:  []string{pl.ws},
		DenyRead:   []string{filepath.Join(pl.guarded.UserHome, ".ssh")},
		TempDir:    filepath.Join(pl.sbx, "tmp"),
		HomeDir:    filepath.Join(pl.sbx, "home"),
		Network:    NetworkOff,
		Shell:      "bash",
		ShellPath:  filepath.Join(pl.base, "bash.exe"),
	}
}

// volumeRoot is the root of the drive base is on.
func volumeRoot(base string) string {
	if runtime.GOOS == "windows" {
		return filepath.VolumeName(base) + `\`
	}
	return "/"
}

// TestProfileValidate: every rule a profile must meet, each broken alone.
func TestProfileValidate(t *testing.T) {
	pl := newPlace(t)
	if err := pl.profile().Validate(pl.guarded); err != nil {
		t.Fatalf("the base profile is valid: %v", err)
	}
	rel := filepath.Join("ws", "build")
	unclean := pl.build + string(filepath.Separator) + ".." + string(filepath.Separator) + "opus"
	for _, tc := range []struct {
		name  string
		edit  func(p *Profile, g *Guarded)
		valid bool
		want  string
	}{
		{name: "another version", edit: func(p *Profile, _ *Guarded) { p.Version = 2 }, want: "version"},
		{name: "an unknown purpose", edit: func(p *Profile, _ *Guarded) { p.Purpose = "fun" }, want: "purpose"},
		{name: "no backend", edit: func(p *Profile, _ *Guarded) { p.Backend = "" }, want: "backend"},
		{name: "an unknown network mode", edit: func(p *Profile, _ *Guarded) { p.Network = "lan" }, want: "network"},
		{name: "an unknown shell", edit: func(p *Profile, _ *Guarded) { p.Shell = "zsh" }, want: "shell"},
		{name: "a shell at a relative path", edit: func(p *Profile, _ *Guarded) { p.ShellPath = "bash.exe" }, want: "shellPath"},
		{name: "a shell with no path", edit: func(p *Profile, _ *Guarded) { p.ShellPath = "" }, want: "shellPath"},
		{name: "pwsh at a path", edit: func(p *Profile, _ *Guarded) { p.Shell = "pwsh" }, valid: true},
		{name: "cmd at a path", edit: func(p *Profile, _ *Guarded) { p.Shell = "cmd" }, valid: true},
		{name: "argv given directly needs no shell", edit: func(p *Profile, _ *Guarded) { p.Shell, p.ShellPath = "", "" }, valid: true},
		{name: "a relative working folder", edit: func(p *Profile, _ *Guarded) { p.WorkDir = rel }, want: "workDir"},
		{name: "no working folder", edit: func(p *Profile, _ *Guarded) { p.WorkDir = "" }, want: "workDir"},
		{name: "a working folder with ..", edit: func(p *Profile, _ *Guarded) { p.WorkDir = unclean }, want: "clean"},
		{name: "a relative temp folder", edit: func(p *Profile, _ *Guarded) { p.TempDir = "tmp" }, want: "tempDir"},
		{name: "no home folder", edit: func(p *Profile, _ *Guarded) { p.HomeDir = "" }, want: "homeDir"},
		{name: "a relative write root", edit: func(p *Profile, _ *Guarded) { p.WriteRoots = append(p.WriteRoots, rel) }, want: "writeRoots"},
		{name: "a write root with ..", edit: func(p *Profile, _ *Guarded) { p.WriteRoots = append(p.WriteRoots, unclean) }, want: "clean"},
		{name: "a relative protected path", edit: func(p *Profile, _ *Guarded) { p.DenyWrite = []string{"keep.txt"} }, want: "denyWrite"},
		{name: "a relative read root", edit: func(p *Profile, _ *Guarded) { p.ReadRoots = []string{"ws"} }, want: "readRoots"},
		{name: "a relative secret path", edit: func(p *Profile, _ *Guarded) { p.DenyRead = []string{".ssh"} }, want: "denyRead"},
		{name: "a workspace named", edit: func(p *Profile, _ *Guarded) { p.Workspace = pl.ws }, valid: true},
		{name: "a relative workspace", edit: func(p *Profile, _ *Guarded) { p.Workspace = "ws" }, want: "workspace"},
		{name: "a workspace with ..", edit: func(p *Profile, _ *Guarded) { p.Workspace = unclean }, want: "clean"},
		{name: "a negative timeout", edit: func(p *Profile, _ *Guarded) { p.Limits.Timeout = -time.Second }, want: "timeout"},
		{name: "a CPU cap over 100", edit: func(p *Profile, _ *Guarded) { p.Limits.CPUPercent = 101 }, want: "CPU"},
		{name: "a CPU cap of 100", edit: func(p *Profile, _ *Guarded) { p.Limits.CPUPercent = 100 }, valid: true},
		{name: "a negative output limit", edit: func(p *Profile, _ *Guarded) { p.Limits.OutputBytes = -1 }, want: "output"},
		{name: "a negative disk limit", edit: func(p *Profile, _ *Guarded) { p.Limits.DiskBytes = -1 }, want: "disk"},
		{name: "a working folder outside every root", edit: func(p *Profile, _ *Guarded) { p.WorkDir = filepath.Join(pl.base, "elsewhere") }, want: "outside every root"},
		{name: "a working folder in a write root only", edit: func(p *Profile, _ *Guarded) { p.ReadRoots, p.WorkDir = nil, pl.build }, valid: true},
		{name: "a working folder in no root once the read roots are gone", edit: func(p *Profile, _ *Guarded) { p.ReadRoots = nil }, want: "outside every root"},
		{name: "a temp folder outside the write roots", edit: func(p *Profile, _ *Guarded) { p.TempDir = filepath.Join(pl.ws, "tmp") }, want: "temp folder"},
		{name: "a home folder outside the write roots", edit: func(p *Profile, _ *Guarded) { p.HomeDir = filepath.Join(pl.ws, "home") }, want: "home folder"},
		{name: "a write root that is a whole drive", edit: func(p *Profile, _ *Guarded) { p.WriteRoots = append(p.WriteRoots, volumeRoot(pl.base)) }, want: "whole drive"},
		{name: "a write root that is the user's home", edit: func(p *Profile, g *Guarded) { p.WriteRoots = append(p.WriteRoots, g.UserHome) }, want: "user's home"},
		{name: "a write root that holds the user's home", edit: func(p *Profile, g *Guarded) { p.WriteRoots = append(p.WriteRoots, pl.base) }, want: "user's home"},
		{name: "a write root that is the app home", edit: func(p *Profile, g *Guarded) {
			p.WriteRoots = append(p.WriteRoots, g.AppHome)
			g.UserHome = filepath.Join(pl.base, "elsewhere")
		}, want: "app home"},
		{name: "a write root that holds the app home", edit: func(p *Profile, g *Guarded) {
			p.WriteRoots = append(p.WriteRoots, filepath.Dir(g.AppHome))
			g.UserHome = filepath.Join(pl.base, "elsewhere")
		}, want: "app home"},
		{name: "a write root inside the user's home", edit: func(p *Profile, g *Guarded) { p.WriteRoots = append(p.WriteRoots, filepath.Join(g.UserHome, "proj")) }, valid: true},
		{name: "an unknown user home", edit: func(_ *Profile, g *Guarded) { g.UserHome = "" }, want: "user's home"},
		{name: "an unknown app home", edit: func(_ *Profile, g *Guarded) { g.AppHome = "" }, want: "app home"},
		{name: "a relative user home", edit: func(_ *Profile, g *Guarded) { g.UserHome = "home" }, want: "user's home"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, g := pl.profile(), pl.guarded
			tc.edit(p, &g)
			err := p.Validate(g)
			switch {
			case tc.valid && err != nil:
				t.Errorf("refused: %v", err)
			case !tc.valid && err == nil:
				t.Error("accepted")
			case !tc.valid && !strings.Contains(err.Error(), tc.want):
				t.Errorf("refused for another reason: %v (want %q)", err, tc.want)
			}
		})
	}
	var nilProfile *Profile
	if nilProfile.Validate(pl.guarded) == nil {
		t.Error("no profile is no valid profile")
	}
}

// TestProfileValidateFoldsCase: on Windows and macOS a name in another
// case is the same folder, so the user's home in capitals is still the
// home.
func TestProfileValidateFoldsCase(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		t.Skip("names differing in case are different folders here")
	}
	pl := newPlace(t)
	p := pl.profile()
	p.WriteRoots = append(p.WriteRoots, strings.ToUpper(pl.guarded.UserHome))
	if err := p.Validate(pl.guarded); err == nil || !strings.Contains(err.Error(), "user's home") {
		t.Errorf("the home in capitals is the home: %v", err)
	}
	p = pl.profile()
	p.TempDir = strings.ToUpper(p.TempDir)
	if err := p.Validate(pl.guarded); err != nil {
		t.Errorf("a temp folder named in capitals is still inside its root: %v", err)
	}
}

// TestProfileValidateFollowsLinks: a write root that is a link to the
// home writes the home, whatever its name says.
func TestProfileValidateFollowsLinks(t *testing.T) {
	pl := newPlace(t)
	if err := os.MkdirAll(pl.guarded.UserHome, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(pl.ws, "build", "linked")
	if err := makeLink(link, pl.guarded.UserHome); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	p := pl.profile()
	p.WriteRoots = append(p.WriteRoots, link)
	if err := p.Validate(pl.guarded); err == nil || !strings.Contains(err.Error(), "user's home") {
		t.Errorf("a link to the home is the home: %v", err)
	}
	drive := filepath.Join(pl.ws, "build", "drive")
	if err := makeLink(drive, volumeRoot(pl.base)); err != nil {
		t.Skipf("cannot make a link to the drive: %v", err)
	}
	p = pl.profile()
	p.WriteRoots = append(p.WriteRoots, drive)
	if err := p.Validate(pl.guarded); err == nil || !strings.Contains(err.Error(), "whole drive") {
		t.Errorf("a link to the drive is the drive: %v", err)
	}
}

// TestGuardedFromTheCommandsEnvironment: exec works out the guarded folders
// from the environment it was given, and refuses when it cannot.
func TestGuardedFromTheCommandsEnvironment(t *testing.T) {
	base := t.TempDir()
	homeVar := "HOME"
	if runtime.GOOS == "windows" {
		homeVar = "USERPROFILE"
	}
	env := map[string]string{homeVar: filepath.Join(base, "home"), brand.HomeEnv(): filepath.Join(base, "app")}
	g, err := GuardedFrom(func(k string) string { return env[k] })
	if err != nil || g.UserHome != filepath.Join(base, "home") || g.AppHome != filepath.Join(base, "app") {
		t.Errorf("guarded %+v, %v", g, err)
	}
	delete(env, homeVar)
	if _, err := GuardedFrom(func(k string) string { return env[k] }); err == nil {
		t.Error("with no home in the environment there is nothing to check against")
	}
}
