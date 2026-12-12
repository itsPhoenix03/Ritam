// Package sandbox confines the commands agents run, and the checks ritam
// runs for them, to what a profile allows: where they may write and read,
// their environment, the network, and limits on time and resources.
//
// A Profile is built by ritam, never by an agent, and checked again by
// Validate before every use. A Backend is one operating-system mechanism
// that enforces a profile; the Manager chooses one by the capabilities it
// claims and the ones a check verified on this machine, prepares it once per
// task and agent, and runs commands under it. The none backend confines
// nothing beyond a scrubbed environment and, on Windows, a job object: it
// exists so a profile can be run where nothing stronger is wanted, and it
// is never chosen where confinement is needed.
//
// The package imports no agent, review, orchestrator or app code: profiles
// reach the review server as opaque JSON, and `ritam sandbox exec` redeems
// them from it over HTTP.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"ritam/internal/layout"
)

// Purpose says why a process is sandboxed, for audit and for choosing a
// profile.
type Purpose string

const (
	PurposeAgentCommand Purpose = "agent-command"
	PurposeVerification Purpose = "verification"
	PurposeCanary       Purpose = "canary"
)

func (p Purpose) valid() bool {
	return p == PurposeAgentCommand || p == PurposeVerification || p == PurposeCanary
}

// NetworkMode is what network a sandboxed process may reach.
type NetworkMode string

const (
	// NetworkOff is no network at all, enforced only where the backend
	// claims CapNetworkOff.
	NetworkOff NetworkMode = "off"
	// NetworkProxy is the network only through ritam's egress proxy.
	NetworkProxy NetworkMode = "proxy"
	// NetworkOn is the network unrestricted; only the global settings may
	// choose it.
	NetworkOn NetworkMode = "on"
)

func (n NetworkMode) valid() bool { return n == NetworkOff || n == NetworkProxy || n == NetworkOn }

// ProfileVersion is the only profile shape this build reads.
const ProfileVersion = 1

// Profile is everything a backend needs to confine one process tree. It is
// built by ritam (never by an agent), serialised into a ticket, and checked
// again by Validate before use.
type Profile struct {
	Version int     `json:"v"`
	Purpose Purpose `json:"purpose"`
	// Backend is a registered backend's name, chosen by the Manager.
	Backend string `json:"backend"`
	TaskID  string `json:"task"`
	AgentID string `json:"agent"`
	TurnID  string `json:"turn,omitempty"`

	// Workspace is the root of the workspace the agents work in. A backend
	// that labels folders (windows-lowil) labels nothing outside it, and
	// keeps the record of what it labelled in its hidden folder. It labels
	// only paths written under this one as it is written here, so that
	// undoing a label can check no folder on the way became a link.
	Workspace string `json:"workspace,omitempty"`
	// LabelWorkspace lets such a backend make the workspace root itself a
	// write root of an agent's command (sandbox.windows.labelWorkspace,
	// which only the global settings decide). Without it that is refused:
	// any other low-integrity process could write the workspace too.
	LabelWorkspace bool `json:"labelWorkspace,omitempty"`

	// WorkDir is where the command starts: absolute, inside WriteRoots or
	// ReadRoots.
	WorkDir string `json:"workDir"`
	// WriteRoots are the absolute folders the tree may create, change and
	// delete in.
	WriteRoots []string `json:"writeRoots"`
	// DenyWrite are absolute paths inside WriteRoots that stay read-only:
	// the protected files.
	DenyWrite []string `json:"denyWrite"`
	// ReadRoots are extra readable folders, where the backend confines
	// reads.
	ReadRoots []string `json:"readRoots"`
	// DenyRead are absolute paths that must be unreadable, where the
	// backend can enforce it.
	DenyRead []string `json:"denyRead"`
	// TempDir and HomeDir are the tree's private temp folder and its
	// HOME/USERPROFILE, both inside WriteRoots.
	TempDir string `json:"tempDir"`
	HomeDir string `json:"homeDir"`

	// Env is the complete environment, KEY=VALUE, already scrubbed
	// (BuildEnv). Nothing of the parent's environment is added to it.
	Env      []string    `json:"env"`
	Network  NetworkMode `json:"network"`
	ProxyURL string      `json:"proxy,omitempty"`

	// Shell is "bash", "pwsh", "cmd", or "" when argv is given directly;
	// ShellPath is the shell executable's absolute path.
	Shell     string `json:"shell"`
	ShellPath string `json:"shellPath"`

	Limits Limits `json:"limits"`
}

// Limits bound one sandboxed process tree. Zero means no limit.
type Limits struct {
	// Timeout bounds one command; the CLI's own tool timeout still applies.
	Timeout time.Duration `json:"timeout"`
	// MemoryBytes bounds the whole tree's memory.
	MemoryBytes uint64 `json:"memory"`
	// MaxProcesses bounds the active processes in the tree.
	MaxProcesses uint32 `json:"processes"`
	// CPUPercent is a hard cap, 1 to 100.
	CPUPercent uint32 `json:"cpu"`
	// OutputBytes is how much stdout and stderr are passed through before
	// the rest is dropped.
	OutputBytes int64 `json:"output"`
	// DiskBytes bounds how much the write roots may grow.
	DiskBytes int64 `json:"disk"`
}

// Guarded are the folders no write root may be, or hold: the user's home
// and ritam's app home. A sandbox that may write the home can plant what
// runs at the next login or in the next shell; one that may write the app
// home can grant itself rights. They are passed in, rather than looked up
// where they are checked, so each caller says whose they are: the manager
// in ritam has its own, `ritam sandbox exec` works them out from the
// environment the CLI gave it, and a test uses folders of its own.
type Guarded struct {
	UserHome string
	AppHome  string
}

// GuardedFrom works out the guarded folders for a process whose
// environment getenv reads: its home from USERPROFILE on Windows and HOME
// elsewhere, as os.UserHomeDir does, and the app home as ritam itself finds
// it. Either one missing is an error: a profile cannot be checked against
// a folder nobody knows.
func GuardedFrom(getenv func(string) string) (Guarded, error) {
	userHome := func() (string, error) {
		name := "HOME"
		if runtime.GOOS == "windows" {
			name = "USERPROFILE"
		}
		if v := getenv(name); v != "" {
			return v, nil
		}
		return "", fmt.Errorf("%s is not set", name)
	}
	home, err := userHome()
	if err != nil {
		return Guarded{}, fmt.Errorf("sandbox: cannot tell where the user's home is: %w", err)
	}
	appHome, err := layout.HomeFrom(getenv, userHome)
	if err != nil {
		return Guarded{}, fmt.Errorf("sandbox: cannot tell where the app home is: %w", err)
	}
	return Guarded{UserHome: home, AppHome: appHome}, nil
}

// Validate refuses a profile that is malformed or that grants more than
// the fixed limits: a relative or uncleaned path, a WorkDir outside every
// root, a TempDir or HomeDir outside WriteRoots, a write root that is a
// volume root, or one that is g's user home or app home or holds either.
// Called by the Manager before every run, so `ritam sandbox exec` checks a
// redeemed profile too.
//
// The checks are made on the paths as written and, for a path that exists,
// on where its links (junctions too) lead, since a build folder that is a
// link to the home writes the home. A path that exists but cannot be
// followed is refused.
func (p *Profile) Validate(g Guarded) error {
	if p == nil {
		return errors.New("sandbox: no profile")
	}
	switch {
	case p.Version != ProfileVersion:
		return fmt.Errorf("sandbox: profile version %d, this build reads %d", p.Version, ProfileVersion)
	case !p.Purpose.valid():
		return fmt.Errorf("sandbox: profile purpose %q is not one ritam knows", p.Purpose)
	case p.Backend == "":
		return errors.New("sandbox: the profile names no backend")
	case !p.Network.valid():
		return fmt.Errorf("sandbox: profile network mode %q is not off, proxy or on", p.Network)
	}
	switch p.Shell {
	case "":
	case "bash", "pwsh", "cmd":
		if err := checkPath("shellPath", p.ShellPath); err != nil {
			return err
		}
	default:
		return fmt.Errorf("sandbox: profile shell %q is not bash, pwsh or cmd", p.Shell)
	}
	for _, f := range []struct{ name, path string }{
		{"workDir", p.WorkDir}, {"tempDir", p.TempDir}, {"homeDir", p.HomeDir},
	} {
		if err := checkPath(f.name, f.path); err != nil {
			return err
		}
	}
	// The workspace is optional, as only a backend that labels needs it,
	// but when given it must be a path like the others.
	if p.Workspace != "" {
		if err := checkPath("workspace", p.Workspace); err != nil {
			return err
		}
	}
	for _, l := range []struct {
		name  string
		paths []string
	}{{"writeRoots", p.WriteRoots}, {"denyWrite", p.DenyWrite}, {"readRoots", p.ReadRoots}, {"denyRead", p.DenyRead}} {
		for _, path := range l.paths {
			if err := checkPath(l.name, path); err != nil {
				return err
			}
		}
	}
	if err := p.Limits.check(); err != nil {
		return err
	}

	guarded, err := g.forms()
	if err != nil {
		return err
	}
	for _, root := range p.WriteRoots {
		forms, err := pathForms(root)
		if err != nil {
			return err
		}
		for _, f := range forms {
			if isVolumeRoot(f) {
				return fmt.Errorf("sandbox: the write root %s is a whole drive", root)
			}
			for _, gp := range guarded {
				if within(f, gp.path) {
					return fmt.Errorf("sandbox: the write root %s is the %s or holds it (%s)", root, gp.what, gp.path)
				}
			}
		}
	}
	for _, f := range []struct{ name, path string }{{"temp folder", p.TempDir}, {"home folder", p.HomeDir}} {
		if !withinAny(p.WriteRoots, f.path) {
			return fmt.Errorf("sandbox: the %s %s is outside every write root", f.name, f.path)
		}
	}
	if !withinAny(p.WriteRoots, p.WorkDir) && !withinAny(p.ReadRoots, p.WorkDir) {
		return fmt.Errorf("sandbox: the working folder %s is outside every root", p.WorkDir)
	}
	return nil
}

// check refuses limits no backend can mean.
func (l Limits) check() error {
	switch {
	case l.Timeout < 0:
		return fmt.Errorf("sandbox: profile timeout %s is negative", l.Timeout)
	case l.CPUPercent > 100:
		return fmt.Errorf("sandbox: profile CPU cap %d%% is over 100", l.CPUPercent)
	case l.OutputBytes < 0:
		return fmt.Errorf("sandbox: profile output limit %d is negative", l.OutputBytes)
	case l.DiskBytes < 0:
		return fmt.Errorf("sandbox: profile disk limit %d is negative", l.DiskBytes)
	}
	return nil
}

// checkPath refuses a path that is not absolute and clean. A path with ..
// in it is refused rather than cleaned: on Unix, .. after a link goes to
// the link target's parent, so the cleaned path can name another folder
// than the one the backend would use.
func checkPath(field, p string) error {
	switch {
	case p == "":
		return fmt.Errorf("sandbox: the profile's %s is empty", field)
	case !filepath.IsAbs(p):
		return fmt.Errorf("sandbox: the profile's %s %q is not an absolute path", field, p)
	case filepath.Clean(p) != p:
		return fmt.Errorf("sandbox: the profile's %s %q is not a clean path", field, p)
	}
	return nil
}

type guardedPath struct{ what, path string }

// forms are the guarded folders as written and where their links lead.
func (g Guarded) forms() ([]guardedPath, error) {
	var out []guardedPath
	for _, f := range []struct{ what, path string }{{"user's home", g.UserHome}, {"app home", g.AppHome}} {
		if f.path == "" || !filepath.IsAbs(f.path) {
			return nil, fmt.Errorf("sandbox: cannot tell where the %s is (%q), so no write root can be checked", f.what, f.path)
		}
		forms, err := pathForms(filepath.Clean(f.path))
		if err != nil {
			return nil, err
		}
		for _, p := range forms {
			out = append(out, guardedPath{what: f.what, path: p})
		}
	}
	return out, nil
}

// pathForms is p and, when p exists, where its links lead.
func pathForms(p string) ([]string, error) {
	if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
		return []string{p}, nil
	} else if err != nil {
		return nil, fmt.Errorf("sandbox: cannot check %s: %w", p, err)
	}
	real, err := resolveLinks(p)
	if err != nil {
		return nil, fmt.Errorf("sandbox: cannot tell where %s leads: %w", p, err)
	}
	if real == p {
		return []string{p}, nil
	}
	return []string{p, real}, nil
}

// isVolumeRoot reports whether the clean path p is a whole drive or share:
// C:\, \\server\share or /.
func isVolumeRoot(p string) bool {
	rest := p[len(filepath.VolumeName(p)):]
	return rest == "" || rest == string(filepath.Separator)
}

// within reports whether p is root or inside it. Names are compared without
// regard to case where the file system usually ignores it.
func within(root, p string) bool {
	rel, err := filepath.Rel(fold(root), fold(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func withinAny(roots []string, p string) bool {
	for _, r := range roots {
		if within(r, p) {
			return true
		}
	}
	return false
}

// fold lower-cases a path where names differing only in case are the same
// file: Windows, and macOS's default volumes.
func fold(p string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(p)
	}
	return p
}
