package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// VerifyConfig is the verification gate: the build and test commands that
// must pass before a decision is accepted or a change lands, and how they
// run. A command is an argument list, never a shell string, so nothing in
// a settings file can smuggle in a command line of its own.
//
// The global settings' commands are trusted as they are. A project's are
// programs its settings would have ritam run, so each is held until the
// human approves it on this machine, for that project, and held again when
// it changes (RestrictProject, VerifyFingerprint).
type VerifyConfig struct {
	// Enabled turns verification on. Only the global settings may turn it
	// off.
	Enabled bool `yaml:"enabled"`
	// AllowShell lets a command's program be a shell, which reads its
	// arguments as a command line of its own. Only the global settings
	// decide it.
	AllowShell bool `yaml:"allowShell"`
	// Isolation is where the commands run: workspace (the workspace
	// itself), lane (a copy of it) or auto (a lane when lanes are on, else
	// the workspace). A project may only ask for more isolation.
	Isolation string `yaml:"isolation"`
	// Network is what the commands may reach: off, or proxy (only through
	// ritam's egress proxy). A project may only ask for less.
	Network string `yaml:"network"`
	// Protect are globs, relative to the workspace, of files whose change
	// needs an independent review or the human's: the tests that guard
	// the work. A project's globs join the global ones.
	Protect []string `yaml:"protect"`
	// SummaryBytes caps the condensed summary of a run, the part of its
	// output the agents and the human are shown, from MinVerifySummaryBytes
	// to MaxVerifySummaryBytes. A project may only lower it: the summary is
	// output of the project's code, and goes into the agents' prompts.
	SummaryBytes int `yaml:"summaryBytes"`
	// Commands are the verification commands.
	Commands []VerifyCommand `yaml:"commands"`
}

// VerifyCommand is one verification command.
type VerifyCommand struct {
	// Name says which command ran or failed; lowercase letters, digits and
	// hyphens, as it is also part of folder names.
	Name string `yaml:"name"`
	// Run is the program and its arguments; no shell is involved.
	Run []string `yaml:"run"`
	// Workdir is the folder it runs in, relative to the root; "" is the
	// root.
	Workdir string `yaml:"workdir,omitempty"`
	// When are the moments it runs: after-change, before-land and
	// before-decision. Empty: only when the human asks.
	When []string `yaml:"when,omitempty"`
	// Paths limit it to changes that touch these globs; empty: every
	// change.
	Paths []string `yaml:"paths,omitempty"`
	// Timeout bounds one run, from 10s to 2h; 0 is DefaultVerifyTimeout.
	Timeout time.Duration `yaml:"timeout,omitempty"`
	// Sandbox is required (the default: no sandbox, no run), preferred
	// (run unconfined when no sandbox is available) or off. A project's
	// command may only use required.
	Sandbox string `yaml:"sandbox,omitempty"`
	// Writes are folders, relative to the root, it may write besides its
	// own build folder (coverage/).
	Writes []string `yaml:"writes,omitempty"`
	// Env are variables set for it, on top of the sandbox's environment.
	Env map[string]string `yaml:"env,omitempty"`
	// Parse reads its results: none, go-test-json, tap, or junit:<glob>
	// for the report files a run leaves.
	Parse string `yaml:"parse,omitempty"`
	// Required makes its failure block; false reports it only. Unset means
	// required, so a command nobody marked never stops blocking by
	// accident.
	Required *bool `yaml:"required,omitempty"`
	// Retries is how many times a failed run is tried again, at most 3; a
	// pass on a retry counts as flaky.
	Retries int `yaml:"retries,omitempty"`
}

// The moments a verification command runs.
const (
	VerifyAfterChange    = "after-change"
	VerifyBeforeLand     = "before-land"
	VerifyBeforeDecision = "before-decision"
)

// The sandbox a verification command asks for.
const (
	VerifySandboxRequired  = "required"
	VerifySandboxPreferred = "preferred"
	VerifySandboxOff       = "off"
)

// The bounds of a verification command.
const (
	DefaultVerifyTimeout = 10 * time.Minute
	MinVerifyTimeout     = 10 * time.Second
	MaxVerifyTimeout     = 2 * time.Hour
	MaxVerifyRetries     = 3
	maxVerifyName        = 64
)

// The size of a run's summary: 6 KB holds the failures and the last lines
// of output; 1 KB still holds the headline and a few lines, and 64 KB is
// as much as one prompt should carry.
const (
	DefaultVerifySummaryBytes = 6 << 10
	MinVerifySummaryBytes     = 1 << 10
	MaxVerifySummaryBytes     = 64 << 10
)

// VerifyApprovalNote is what the human is told an approval of a project's
// verification command covers.
const VerifyApprovalNote = "its command line is pinned; the code it runs is the project's, which runs in the sandbox"

var (
	verifyWhen       = []string{VerifyAfterChange, VerifyBeforeLand, VerifyBeforeDecision}
	verifySandboxes  = []string{"", VerifySandboxRequired, VerifySandboxPreferred, VerifySandboxOff}
	verifyIsolations = []string{"auto", "workspace", "lane"}
	// The network modes, loosest first. On is not among them: a check runs
	// the code the agents wrote, which never gets the open network.
	verifyNetworks = []string{"proxy", "off"}
	verifyName     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	// Shells, by program name (programName: no folder, extension or
	// version). Each reads its arguments as a command line of its own.
	verifyShells = []string{"sh", "bash", "zsh", "dash", "ksh", "ash", "fish", "csh", "tcsh", "cmd", "powershell", "pwsh"}
)

func defaultVerify() VerifyConfig {
	return VerifyConfig{Enabled: true, Isolation: "auto", Network: "off",
		Protect: []string{"**/*_test.go", "**/testdata/**"}, SummaryBytes: DefaultVerifySummaryBytes}
}

// Wait is how long one run may take, the default when unset.
func (c VerifyCommand) Wait() time.Duration {
	if c.Timeout <= 0 {
		return DefaultVerifyTimeout
	}
	return c.Timeout
}

// SandboxMode is the sandbox the command asks for, required when unset.
func (c VerifyCommand) SandboxMode() string {
	if c.Sandbox == "" {
		return VerifySandboxRequired
	}
	return c.Sandbox
}

// Blocks reports whether the command's failure blocks.
func (c VerifyCommand) Blocks() bool { return c.Required == nil || *c.Required }

// Shell is the shell the command's program is, "" when it is none. It goes
// by the program's name, so a shell given by its path or with .exe is one.
func (c VerifyCommand) Shell() string {
	if len(c.Run) == 0 {
		return ""
	}
	if name := programName(strings.TrimSpace(c.Run[0])); slices.Contains(verifyShells, name) {
		return name
	}
	return ""
}

// Same reports whether two commands are the same entry, unset values taken
// as their defaults.
func (c VerifyCommand) Same(o VerifyCommand) bool {
	return c.Name == o.Name && slices.Equal(c.Run, o.Run) && c.Workdir == o.Workdir && slices.Equal(c.When, o.When) &&
		slices.Equal(c.Paths, o.Paths) && c.Wait() == o.Wait() && c.SandboxMode() == o.SandboxMode() &&
		slices.Equal(c.Writes, o.Writes) && maps.Equal(c.Env, o.Env) && c.Parse == o.Parse &&
		c.Blocks() == o.Blocks() && c.Retries == o.Retries
}

// Describe names the command and what it runs, for the human approving it:
// its program and arguments, and the folder, write roots and variables
// when it sets them.
func (c VerifyCommand) Describe() string {
	var more []string
	if c.Workdir != "" {
		more = append(more, "in "+c.Workdir)
	}
	if len(c.Writes) > 0 {
		more = append(more, "writes "+strings.Join(c.Writes, ", "))
	}
	for _, k := range slices.Sorted(maps.Keys(c.Env)) {
		more = append(more, k+"="+c.Env[k])
	}
	out := c.Name + " (" + strings.Join(c.Run, " ")
	if len(more) > 0 {
		out += "; " + strings.Join(more, "; ")
	}
	return out + ")"
}

func (v VerifyConfig) validate() []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("config: "+format, a...)) }
	if !slices.Contains(verifyIsolations, v.Isolation) {
		bad("verify.isolation must be auto, workspace or lane, got %q", v.Isolation)
	}
	if !slices.Contains(verifyNetworks, v.Network) {
		bad("verify.network must be off or proxy, got %q", v.Network)
	}
	globs := func(key string, list []string) {
		for _, p := range list {
			switch {
			case strings.TrimSpace(p) == "":
				bad("%s has an empty pattern", key)
			case !insideGlob(p):
				bad("%s: %q must be a glob relative to the workspace, inside it", key, p)
			}
		}
	}
	globs("verify.protect", v.Protect)
	if v.SummaryBytes < MinVerifySummaryBytes || v.SummaryBytes > MaxVerifySummaryBytes {
		bad("verify.summaryBytes must be %d to %d, got %d", MinVerifySummaryBytes, MaxVerifySummaryBytes, v.SummaryBytes)
	}
	names := map[string]bool{}
	for i, c := range v.Commands {
		where := fmt.Sprintf("verify.commands[%d] (%s)", i, c.Name)
		switch {
		case !verifyName.MatchString(c.Name) || len(c.Name) > maxVerifyName:
			bad("verify.commands[%d]: name must be lowercase letters, digits and hyphens, starting with a letter "+
				"or digit, at most %d, got %q", i, maxVerifyName, c.Name)
		case names[c.Name]:
			bad("%s: the name is used twice", where)
		}
		names[c.Name] = true
		if len(c.Run) == 0 || strings.TrimSpace(c.Run[0]) == "" {
			bad("%s needs run: the program and its arguments, as a list", where)
		}
		if sh := c.Shell(); sh != "" && !v.AllowShell {
			bad("%s: run starts with the shell %s, which would read its arguments as a command line; name the "+
				"program itself, or set verify.allowShell: true in your global settings", where, sh)
		}
		if c.Workdir != "" && !insidePath(c.Workdir) {
			bad("%s: workdir must be a folder relative to the root, inside it, got %q", where, c.Workdir)
		}
		for _, w := range c.When {
			if !slices.Contains(verifyWhen, w) {
				bad("%s: when must be %s, got %q", where, strings.Join(verifyWhen, ", "), w)
			}
		}
		globs(where+".paths", c.Paths)
		if c.Timeout != 0 && (c.Timeout < MinVerifyTimeout || c.Timeout > MaxVerifyTimeout) {
			bad("%s: timeout must be between %s and %s, got %s", where, MinVerifyTimeout, MaxVerifyTimeout, c.Timeout)
		}
		if !slices.Contains(verifySandboxes, c.Sandbox) {
			bad("%s: sandbox must be required, preferred or off, got %q", where, c.Sandbox)
		}
		for _, w := range c.Writes {
			if !insidePath(w) {
				bad("%s: writes must be folders relative to the root, inside it, got %q", where, w)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(c.Env)) {
			if k == "" || strings.ContainsAny(k, "=\x00") || strings.Contains(c.Env[k], "\x00") {
				bad("%s: env has a variable %q that cannot be set", where, k)
			}
		}
		kind, glob, _ := strings.Cut(c.Parse, ":")
		switch {
		case c.Parse == "" || c.Parse == "none" || c.Parse == "tap" || c.Parse == "go-test-json":
		case kind == "junit" && strings.TrimSpace(glob) != "" && insideGlob(glob):
		default:
			bad("%s: parse must be none, go-test-json, tap or junit:<glob relative to the root>, got %q", where, c.Parse)
		}
		if c.Parse == "go-test-json" && !slices.ContainsFunc(c.Run, isJSONFlag) {
			bad("%s: parse: go-test-json needs -json in run", where)
		}
		if c.Retries < 0 || c.Retries > MaxVerifyRetries {
			bad("%s: retries must be 0 to %d, got %d", where, MaxVerifyRetries, c.Retries)
		}
	}
	return errs
}

// isJSONFlag reports whether arg asks go test for its JSON events, in any
// of the spellings the flag package reads.
func isJSONFlag(arg string) bool {
	if !strings.HasPrefix(arg, "-") {
		return false
	}
	switch strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-") {
	case "json", "json=true":
		return true
	}
	return false
}

// insidePath reports whether p names a folder relative to the root and
// inside it: what insideGlob allows, with no wildcard.
func insidePath(p string) bool {
	return strings.TrimSpace(p) != "" && insideGlob(p) && !strings.ContainsAny(p, "*?")
}

// restrictVerify holds back what a project's settings may not decide about
// verification: turning it off, shells, less isolation, more network or a
// larger summary.
// Its globs to protect join the global ones. The global settings' commands
// are kept whatever the project's list says (a list in a settings file
// replaces the one before it). Each of the project's own commands runs only
// once the human approved it, as it stands, on this machine; one that only
// the global settings may run (sandbox preferred or off, a shell they do
// not allow, a name of theirs) is held and cannot be approved.
func (c *Config) restrictVerify(global *Config, root string, hold func(string)) {
	v, g := &c.Verify, global.Verify
	if g.Enabled && !v.Enabled {
		hold("verify.enabled")
		v.Enabled = true
	}
	// Held either way: the global settings' commands are kept, and the
	// shells the user allowed in them need the user's value in force.
	if v.AllowShell != g.AllowShell {
		hold("verify.allowShell")
		v.AllowShell = g.AllowShell
	}
	if v.Isolation != g.Isolation && v.Isolation != "lane" && g.Isolation != "workspace" {
		hold("verify.isolation")
		v.Isolation = g.Isolation
	}
	if slices.Index(verifyNetworks, v.Network) < slices.Index(verifyNetworks, g.Network) {
		hold("verify.network")
		v.Network = g.Network
	}
	v.Protect = unionStrings(g.Protect, v.Protect)
	if v.SummaryBytes > g.SummaryBytes {
		hold("verify.summaryBytes")
		v.SummaryBytes = g.SummaryBytes
	}

	commands := slices.Clone(g.Commands)
	c.Runtime.HeldVerify, c.Runtime.ProjectVerify = nil, nil
	for _, cmd := range v.Commands {
		if slices.ContainsFunc(g.Commands, cmd.Same) {
			continue
		}
		held := HeldVerify{Command: cmd, Refused: verifyRefusal(cmd, g)}
		state := VerifyUnapproved
		if c.Runtime.VerifyApproval != nil {
			state = c.Runtime.VerifyApproval(cmd, root)
		}
		if held.Refused == "" && state == VerifyApproved {
			commands = append(commands, cmd)
			c.Runtime.ProjectVerify = append(c.Runtime.ProjectVerify, cmd)
			continue
		}
		held.Changed = state == VerifyChanged
		hold("verify.commands: " + cmd.Name)
		c.Runtime.HeldVerify = append(c.Runtime.HeldVerify, held)
	}
	v.Commands = commands
}

// verifyRefusal says why a project's command cannot be approved, whatever
// the human would say, "" when it can be. global are the global settings.
func verifyRefusal(cmd VerifyCommand, global VerifyConfig) string {
	var why []string
	if mode := cmd.SandboxMode(); mode != VerifySandboxRequired {
		why = append(why, fmt.Sprintf("sandbox: %s is for your global settings only; a project's command runs "+
			"code its agents can change, so it must use sandbox: required", mode))
	}
	if sh := cmd.Shell(); sh != "" && !global.AllowShell {
		why = append(why, fmt.Sprintf("it runs the shell %s, which only your global settings may allow "+
			"(verify.allowShell)", sh))
	}
	if slices.ContainsFunc(global.Commands, func(g VerifyCommand) bool { return g.Name == cmd.Name }) {
		why = append(why, "a command of your global settings has the name "+cmd.Name+"; give this one another")
	}
	return strings.Join(why, "; ")
}

// HeldVerify is one of the project's verification commands that does not
// run, and why.
type HeldVerify struct {
	Command VerifyCommand
	// Changed: a command of this name was approved on this machine, but not
	// as it stands now.
	Changed bool
	// Refused says why it cannot be approved as it stands; "" when it can.
	Refused string
}

// Why says why the command does not run.
func (h HeldVerify) Why() string {
	switch {
	case h.Refused != "":
		return "cannot be approved: " + h.Refused
	case h.Changed:
		return fmt.Sprintf("verify command %s changed since you approved it; approve it again with "+
			":verify approve %s once you have read it", h.Command.Name, h.Command.Name)
	}
	return "waits for your approval on this machine (:verify approve " + h.Command.Name + ")"
}

// Describe names the held command and why it does not run.
func (h HeldVerify) Describe() string { return h.Command.Describe() + ": " + h.Why() }

// HeldVerifyNotice is what the human is told at start about the project's
// verification commands that do not run, "" when none is held.
func HeldVerifyNotice(held []HeldVerify) string {
	if len(held) == 0 {
		return ""
	}
	list := make([]string, 0, len(held))
	for _, h := range held {
		list = append(list, h.Describe())
	}
	return "this project's verification commands do not run until you approve them on this machine: " +
		strings.Join(list, "; ") + ". An approval covers the command as it stands: " + VerifyApprovalNote
}

// VerifyState is where a project's verification command stands with the
// human on this machine.
type VerifyState int

const (
	// VerifyUnapproved: no command of its name was approved.
	VerifyUnapproved VerifyState = iota
	// VerifyApproved: it was approved as it stands.
	VerifyApproved
	// VerifyChanged: a command of its name was approved, but not as it
	// stands now.
	VerifyChanged
)

// VerifyFingerprint identifies a verification command as the human
// approves it for the project at root: its name, program and arguments,
// folder, variables, write roots and sandbox, and the root. Only the
// command line is pinned, not the files it runs: those are the project's
// code, which its agents change and the command is there to check, and
// which runs in the sandbox.
func VerifyFingerprint(c VerifyCommand, root string) string {
	writes, env := c.Writes, c.Env
	if len(writes) == 0 {
		writes = nil
	}
	if len(env) == 0 {
		env = nil
	}
	data, _ := json.Marshal(struct {
		Name    string            `json:"name"`
		Run     []string          `json:"run"`
		Workdir string            `json:"workdir"`
		Env     map[string]string `json:"env"`
		Writes  []string          `json:"writes"`
		Sandbox string            `json:"sandbox"`
		Root    string            `json:"root"`
	}{c.Name, c.Run, c.Workdir, env, writes, c.SandboxMode(), approvalKey(root)})
	// The approvals file holds hooks' and recruits' fingerprints too; the
	// prefix keeps a command's from ever standing for one of theirs.
	sum := sha256.Sum256(append([]byte("verify\x00"), data...))
	return hex.EncodeToString(sum[:])
}

// verifyEntry is how an approval of a command is kept in the approvals
// file: with its name, so that a command approved once and changed since
// can be told from one never approved. A name holds no colon.
func verifyEntry(name, fp string) string { return verifyEntryPrefix(name) + fp }

func verifyEntryPrefix(name string) string { return "verify:" + name + ":" }

// Verify reports where c, as it stands now, stands for the project at root.
func (a HookApprovals) Verify(c VerifyCommand, root string) VerifyState {
	list := a[approvalKey(root)]
	if slices.Contains(list, verifyEntry(c.Name, VerifyFingerprint(c, root))) {
		return VerifyApproved
	}
	prefix := verifyEntryPrefix(c.Name)
	if slices.ContainsFunc(list, func(e string) bool { return strings.HasPrefix(e, prefix) }) {
		return VerifyChanged
	}
	return VerifyUnapproved
}

// SaveVerifyApproval records in the approvals file at path the approval of
// the project's command c, as it stands now, for the project at root. A
// command that does not require the sandbox cannot be approved: only the
// global settings may run one unconfined. Whether a shell is allowed is
// the caller's to check, against the global settings (HeldVerify.Refused).
func SaveVerifyApproval(path string, c VerifyCommand, root string) error {
	if mode := c.SandboxMode(); mode != VerifySandboxRequired {
		return fmt.Errorf("the verification command %s cannot be approved: sandbox: %s is for your global settings only",
			c.Name, mode)
	}
	return SaveApproval(path, root, verifyEntry(c.Name, VerifyFingerprint(c, root)))
}
