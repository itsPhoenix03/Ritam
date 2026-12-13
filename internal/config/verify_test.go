package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// unitCommand is a command the design's example gives, valid as it is.
func unitCommand() VerifyCommand {
	return VerifyCommand{Name: "unit", Run: []string{"go", "test", "-json", "./..."}, When: []string{VerifyBeforeDecision},
		Timeout: 10 * time.Minute, Sandbox: VerifySandboxRequired, Env: map[string]string{"GOFLAGS": "-count=1"},
		Parse: "go-test-json", Retries: 1}
}

// verifyErr validates cfg with cmds as its commands and returns the error.
func verifyErr(cmds ...VerifyCommand) error {
	c := Default()
	c.Verify.Commands = cmds
	return c.Validate()
}

// TestVerifyDefaults: verification is on, with auto isolation, no network,
// the tests protected and no command; a missing file keeps that, and
// ritam.example.yaml shows the same.
func TestVerifyDefaults(t *testing.T) {
	want := VerifyConfig{Enabled: true, Isolation: "auto", Network: "off",
		Protect: []string{"**/*_test.go", "**/testdata/**"}}
	same := func(got VerifyConfig) bool {
		return got.Enabled == want.Enabled && got.AllowShell == want.AllowShell && got.Isolation == want.Isolation &&
			got.Network == want.Network && slices.Equal(got.Protect, want.Protect) && len(got.Commands) == 0
	}
	if got := Default().Verify; !same(got) {
		t.Errorf("defaults:\n got %+v\nwant %+v", got, want)
	}
	c, err := Load(filepath.Join(t.TempDir(), "absent.yaml"))
	if err != nil || !same(c.Verify) {
		t.Errorf("no file keeps the defaults: %+v %v", c.Verify, err)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil || !same(example.Verify) {
		t.Errorf("ritam.example.yaml shows the defaults: %+v %v", example.Verify, err)
	}
	cmd := VerifyCommand{Name: "x", Run: []string{"go"}}
	if cmd.Wait() != DefaultVerifyTimeout || cmd.SandboxMode() != VerifySandboxRequired || !cmd.Blocks() {
		t.Errorf("an unset command waits %s, sandbox %q, blocks %v", cmd.Wait(), cmd.SandboxMode(), cmd.Blocks())
	}
	no := false
	cmd.Required, cmd.Timeout, cmd.Sandbox = &no, time.Minute, VerifySandboxOff
	if cmd.Wait() != time.Minute || cmd.SandboxMode() != VerifySandboxOff || cmd.Blocks() {
		t.Errorf("a set command waits %s, sandbox %q, blocks %v", cmd.Wait(), cmd.SandboxMode(), cmd.Blocks())
	}
}

// TestVerifyValidate: the design's three: a shell as the program, -json
// missing for go-test-json, and a name used twice.
func TestVerifyValidate(t *testing.T) {
	if err := verifyErr(unitCommand()); err != nil {
		t.Fatalf("the design's example is valid: %v", err)
	}
	shell := unitCommand()
	shell.Run, shell.Parse = []string{"bash", "-c", "go test ./..."}, ""
	noJSON := unitCommand()
	noJSON.Run = []string{"go", "test", "./..."}
	for _, tc := range []struct {
		name string
		cmds []VerifyCommand
		want string
	}{
		{"a shell", []VerifyCommand{shell}, "run starts with the shell bash"},
		{"no -json", []VerifyCommand{noJSON}, "parse: go-test-json needs -json in run"},
		{"a name twice", []VerifyCommand{unitCommand(), unitCommand()}, "verify.commands[1] (unit): the name is used twice"},
	} {
		if err := verifyErr(tc.cmds...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.want, err)
		}
	}
	c := Default()
	c.Verify.AllowShell = true
	c.Verify.Commands = []VerifyCommand{shell}
	if err := c.Validate(); err != nil {
		t.Errorf("allowShell lets a shell run: %v", err)
	}
	for _, flag := range []string{"--json", "-json=true", "--json=true"} {
		ok := unitCommand()
		ok.Run = []string{"go", "test", flag, "./..."}
		if err := verifyErr(ok); err != nil {
			t.Errorf("%s asks for JSON too: %v", flag, err)
		}
	}
	for _, notFlag := range []string{"json", "-jsonx", "---json", "-json=false"} {
		bad := unitCommand()
		bad.Run = []string{"go", "test", notFlag, "./..."}
		if err := verifyErr(bad); err == nil || !strings.Contains(err.Error(), "needs -json") {
			t.Errorf("%s is not -json: %v", notFlag, err)
		}
	}
}

// TestVerifyValidateEveryRule: each other rule refuses what it should,
// naming the key, and lets the edge values through.
func TestVerifyValidateEveryRule(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*VerifyCommand)
		want string
	}{
		{"a capital in the name", func(c *VerifyCommand) { c.Name = "Unit" }, "name must be lowercase"},
		{"a name starting with a hyphen", func(c *VerifyCommand) { c.Name = "-unit" }, "name must be lowercase"},
		{"an underscore", func(c *VerifyCommand) { c.Name = "unit_tests" }, "name must be lowercase"},
		{"no name", func(c *VerifyCommand) { c.Name = "" }, "name must be lowercase"},
		{"a long name", func(c *VerifyCommand) { c.Name = strings.Repeat("a", 65) }, "at most 64"},
		{"no run", func(c *VerifyCommand) { c.Run = nil }, "needs run"},
		{"an empty program", func(c *VerifyCommand) { c.Run = []string{" ", "test"} }, "needs run"},
		{"a short timeout", func(c *VerifyCommand) { c.Timeout = 9 * time.Second }, "timeout must be between 10s and 2h0m0s"},
		{"a long timeout", func(c *VerifyCommand) { c.Timeout = 2*time.Hour + time.Second }, "timeout must be between"},
		{"a negative timeout", func(c *VerifyCommand) { c.Timeout = -time.Minute }, "timeout must be between"},
		{"an unknown when", func(c *VerifyCommand) { c.When = []string{VerifyBeforeLand, "nightly"} }, `when must be after-change, before-land, before-decision, got "nightly"`},
		{"an unknown parse", func(c *VerifyCommand) { c.Parse = "xunit" }, "parse must be none, go-test-json, tap or junit"},
		{"junit with no glob", func(c *VerifyCommand) { c.Parse = "junit:" }, "parse must be"},
		{"junit outside", func(c *VerifyCommand) { c.Parse = "junit:../reports/*.xml" }, "parse must be"},
		{"an unknown sandbox", func(c *VerifyCommand) { c.Sandbox = "maybe" }, "sandbox must be required, preferred or off"},
		{"a workdir above the root", func(c *VerifyCommand) { c.Workdir = "../other" }, "workdir must be a folder relative to the root"},
		{"an absolute workdir", func(c *VerifyCommand) { c.Workdir = "C:/work" }, "workdir must be"},
		{"a write root above the root", func(c *VerifyCommand) { c.Writes = []string{"cover", "../x"} }, "writes must be folders"},
		{"an absolute write root", func(c *VerifyCommand) { c.Writes = []string{"/tmp"} }, "writes must be folders"},
		{"an empty write root", func(c *VerifyCommand) { c.Writes = []string{""} }, "writes must be folders"},
		{"a wildcard write root", func(c *VerifyCommand) { c.Writes = []string{"out/*"} }, "writes must be folders"},
		{"a path outside", func(c *VerifyCommand) { c.Paths = []string{"~/x"} }, "paths: \"~/x\" must be a glob relative"},
		{"an empty path", func(c *VerifyCommand) { c.Paths = []string{" "} }, "paths has an empty pattern"},
		{"a variable with =", func(c *VerifyCommand) { c.Env = map[string]string{"A=B": "c"} }, "env has a variable"},
		{"an empty variable", func(c *VerifyCommand) { c.Env = map[string]string{"": "c"} }, "env has a variable"},
		{"a NUL in a value", func(c *VerifyCommand) { c.Env = map[string]string{"A": "b\x00c"} }, "env has a variable"},
		{"negative retries", func(c *VerifyCommand) { c.Retries = -1 }, "retries must be 0 to 3"},
		{"many retries", func(c *VerifyCommand) { c.Retries = 4 }, "retries must be 0 to 3"},
	} {
		c := unitCommand()
		tc.set(&c)
		if err := verifyErr(c); err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "verify.commands[0]") {
			t.Errorf("%s: want %q naming verify.commands[0], got %v", tc.name, tc.want, err)
		}
	}
	for _, tc := range []struct {
		name string
		set  func(*VerifyCommand)
	}{
		{"the shortest timeout", func(c *VerifyCommand) { c.Timeout = 10 * time.Second }},
		{"the longest timeout", func(c *VerifyCommand) { c.Timeout = 2 * time.Hour }},
		{"no timeout", func(c *VerifyCommand) { c.Timeout = 0 }},
		{"a name of 64", func(c *VerifyCommand) { c.Name = "0" + strings.Repeat("a-", 31) + "z" }},
		{"every moment", func(c *VerifyCommand) { c.When = []string{"after-change", "before-land", "before-decision"} }},
		{"no moment", func(c *VerifyCommand) { c.When = nil }},
		{"no parse", func(c *VerifyCommand) { c.Parse = "" }},
		{"parse none", func(c *VerifyCommand) { c.Parse = "none" }},
		{"tap", func(c *VerifyCommand) { c.Parse = "tap" }},
		{"junit", func(c *VerifyCommand) { c.Parse = "junit:build/reports/**/*.xml" }},
		{"each sandbox", func(c *VerifyCommand) { c.Sandbox = "" }},
		{"preferred", func(c *VerifyCommand) { c.Sandbox = VerifySandboxPreferred }},
		{"off", func(c *VerifyCommand) { c.Sandbox = VerifySandboxOff }},
		{"a workdir and writes", func(c *VerifyCommand) { c.Workdir, c.Writes = "svc/api", []string{"coverage/", "out"} }},
		{"the last retry", func(c *VerifyCommand) { c.Retries = 3 }},
	} {
		c := unitCommand()
		tc.set(&c)
		if err := verifyErr(c); err != nil {
			t.Errorf("%s is valid: %v", tc.name, err)
		}
	}
	for _, tc := range []struct {
		set  func(*VerifyConfig)
		want string
	}{
		{func(v *VerifyConfig) { v.Isolation = "container" }, "verify.isolation must be auto, workspace or lane"},
		{func(v *VerifyConfig) { v.Isolation = "" }, "verify.isolation must be"},
		{func(v *VerifyConfig) { v.Network = "on" }, "verify.network must be off or proxy"},
		{func(v *VerifyConfig) { v.Network = "" }, "verify.network must be"},
		{func(v *VerifyConfig) { v.Protect = []string{""} }, "verify.protect has an empty pattern"},
		{func(v *VerifyConfig) { v.Protect = []string{"/etc/**"} }, "verify.protect: \"/etc/**\" must be a glob"},
	} {
		c := Default()
		tc.set(&c.Verify)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: want %q, got %v", c.Verify, tc.want, err)
		}
	}
	for _, set := range []func(*VerifyConfig){
		func(v *VerifyConfig) { v.Isolation = "workspace" },
		func(v *VerifyConfig) { v.Isolation = "lane" },
		func(v *VerifyConfig) { v.Network = "proxy" },
		func(v *VerifyConfig) { v.Protect = nil },
	} {
		c := Default()
		set(&c.Verify)
		if err := c.Validate(); err != nil {
			t.Errorf("%+v is valid: %v", c.Verify, err)
		}
	}
}

// TestAShellIsKnownByItsNameWhereverItIs: a shell given by its path, with
// .exe or in capitals is still a shell; a program that only starts with a
// shell's name is not.
func TestAShellIsKnownByItsNameWhereverItIs(t *testing.T) {
	for _, program := range []string{"sh", "bash", "zsh", "dash", "cmd", "powershell", "pwsh", "/bin/sh",
		"/usr/bin/bash", `C:\Windows\System32\cmd.exe`, "C:/Program Files/PowerShell/7/pwsh.exe", "PWSH.EXE",
		"powershell.exe", "bash.exe", `C:\Program Files\Git\bin\bash.exe`, "ksh93", " bash"} {
		c := unitCommand()
		c.Run, c.Parse = []string{program, "-c", "go test ./..."}, ""
		if err := verifyErr(c); err == nil || !strings.Contains(err.Error(), "run starts with the shell") {
			t.Errorf("%q is a shell: %v", program, err)
		}
	}
	for _, program := range []string{"go", "bashful", "shellcheck", "C:/tools/sh/go.exe", "/opt/bash/bin/make", "npm"} {
		c := unitCommand()
		c.Run, c.Parse = []string{program, "test"}, ""
		if err := verifyErr(c); err != nil {
			t.Errorf("%q is no shell: %v", program, err)
		}
	}
}

// TestTheVerifySectionReadsFromAFile: every key, under the names the
// example file documents.
func TestTheVerifySectionReadsFromAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.yaml")
	body := `verify:
  enabled: false
  allowShell: true
  isolation: lane
  network: proxy
  protect: ["**/*_test.go"]
  commands:
    - name: unit
      run: [go, test, -json, ./...]
      workdir: svc
      when: [before-decision, before-land]
      paths: ["**/*.go"]
      timeout: 15m
      sandbox: preferred
      writes: [coverage/]
      env: {GOFLAGS: -count=1}
      parse: go-test-json
      required: false
      retries: 2
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	v := c.Verify
	if v.Enabled || !v.AllowShell || v.Isolation != "lane" || v.Network != "proxy" || !slices.Equal(v.Protect, []string{"**/*_test.go"}) ||
		len(v.Commands) != 1 {
		t.Fatalf("read: %+v", v)
	}
	no := false
	want := VerifyCommand{Name: "unit", Run: []string{"go", "test", "-json", "./..."}, Workdir: "svc",
		When: []string{"before-decision", "before-land"}, Paths: []string{"**/*.go"}, Timeout: 15 * time.Minute,
		Sandbox: "preferred", Writes: []string{"coverage/"}, Env: map[string]string{"GOFLAGS": "-count=1"},
		Parse: "go-test-json", Required: &no, Retries: 2}
	if got := v.Commands[0]; !got.Same(want) || got.Required == nil || *got.Required {
		t.Errorf("read:\n got %+v\nwant %+v", got, want)
	}
}

// TestProjectVerifyHeld: a project's command is held, named and kept out of
// the commands that run, while the global settings' command runs; once
// approved on this machine for that project, it runs after the global one.
func TestProjectVerifyHeld(t *testing.T) {
	global := "verify:\n  commands:\n    - name: build\n      run: [go, build, ./...]\n"
	project := "verify:\n  commands:\n    - name: lint\n      run: [golangci-lint, run]\n"
	cfg, held := loadRestricted(t, global, project)
	if len(cfg.Verify.Commands) != 1 || cfg.Verify.Commands[0].Name != "build" {
		t.Errorf("only the global command runs: %+v", cfg.Verify.Commands)
	}
	if !slices.Contains(held, "verify.commands: lint") {
		t.Errorf("the project's command is named as held: %v", held)
	}
	hv := cfg.Runtime.HeldVerify
	if len(hv) != 1 || hv[0].Command.Name != "lint" || hv[0].Refused != "" || hv[0].Changed ||
		!strings.Contains(hv[0].Why(), "waits for your approval on this machine (:verify approve lint)") {
		t.Errorf("held: %+v", hv)
	}
	if len(cfg.Runtime.ProjectVerify) != 0 {
		t.Errorf("nothing of the project's runs: %+v", cfg.Runtime.ProjectVerify)
	}
	notice := HeldVerifyNotice(hv)
	for _, want := range []string{"lint (golangci-lint run)", "waits for your approval", VerifyApprovalNote} {
		if !strings.Contains(notice, want) {
			t.Errorf("the notice says %q: %s", want, notice)
		}
	}

	dir := t.TempDir()
	g, p := filepath.Join(dir, "global.yaml"), filepath.Join(dir, "project.yaml")
	for path, body := range map[string]string{g: global, p: project} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	trusted, err := LoadLayers(g)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadLayers(g, p)
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	cfg.Runtime.VerifyApproval = func(c VerifyCommand, root string) VerifyState {
		asked = append(asked, c.Name+"@"+root)
		return VerifyApproved
	}
	held = cfg.RestrictProject(trusted, dir)
	names := func(cmds []VerifyCommand) (out []string) {
		for _, c := range cmds {
			out = append(out, c.Name)
		}
		return out
	}
	if got := names(cfg.Verify.Commands); !slices.Equal(got, []string{"build", "lint"}) || len(held) != 0 ||
		len(cfg.Runtime.HeldVerify) != 0 || !slices.Equal(names(cfg.Runtime.ProjectVerify), []string{"lint"}) {
		t.Errorf("approved, it runs after the global one: %v, held %v %+v", got, held, cfg.Runtime.HeldVerify)
	}
	if !slices.Equal(asked, []string{"lint@" + dir}) {
		t.Errorf("only the project's own command is asked about, for its folder: %v", asked)
	}
	if HeldVerifyNotice(nil) != "" {
		t.Error("nothing held, nothing to say")
	}
}

// TestGlobalVerifyCommandsAreTrustedAsTheyAre: the global settings' commands
// run as written, unconfined or through a shell the user allowed, and a
// project can neither hold them nor drop them, whatever its list says.
func TestGlobalVerifyCommandsAreTrustedAsTheyAre(t *testing.T) {
	global := "verify:\n  allowShell: true\n  commands:\n" +
		"    - name: e2e\n      run: [bash, scripts/e2e.sh]\n      sandbox: off\n" +
		"    - name: unit\n      run: [go, test, ./...]\n      sandbox: preferred\n"
	for _, project := range []string{
		"",
		"verify:\n  commands: []\n",
		"verify:\n  commands:\n    - name: unit\n      run: [go, test, ./...]\n      sandbox: preferred\n",
	} {
		cfg, held := loadRestricted(t, global, project)
		if len(cfg.Verify.Commands) != 2 || cfg.Verify.Commands[0].Name != "e2e" || cfg.Verify.Commands[1].Name != "unit" ||
			cfg.Verify.Commands[0].SandboxMode() != VerifySandboxOff {
			t.Errorf("%q: the global commands run as they are: %+v", project, cfg.Verify.Commands)
		}
		if len(held) != 0 || len(cfg.Runtime.HeldVerify) != 0 || len(cfg.Runtime.ProjectVerify) != 0 {
			t.Errorf("%q: nothing is held or the project's: %v %+v %+v", project, held, cfg.Runtime.HeldVerify,
				cfg.Runtime.ProjectVerify)
		}
	}
}

// TestAProjectsUnconfinedCommandCannotBeApproved: sandbox preferred or off,
// a shell the global settings do not allow, or the name of a global
// command is the global settings' to decide, so such a command of a
// project's is held, saying why, even when an approval for it is on file,
// and it cannot be saved as approved.
func TestAProjectsUnconfinedCommandCannotBeApproved(t *testing.T) {
	global := "verify:\n  commands:\n    - name: unit\n      run: [go, test, ./...]\n"
	for _, tc := range []struct {
		project, why string
	}{
		{"verify:\n  commands:\n    - name: e2e\n      run: [node, e2e.js]\n      sandbox: preferred\n",
			"sandbox: preferred is for your global settings only; a project's command runs code its agents can " +
				"change, so it must use sandbox: required"},
		{"verify:\n  commands:\n    - name: e2e\n      run: [node, e2e.js]\n      sandbox: off\n",
			"sandbox: off is for your global settings only"},
		{"verify:\n  allowShell: true\n  commands:\n    - name: e2e\n      run: [/bin/bash, e2e.sh]\n",
			"it runs the shell bash, which only your global settings may allow (verify.allowShell)"},
		{"verify:\n  commands:\n    - name: unit\n      run: [go, test, -race, ./...]\n",
			"a command of your global settings has the name unit"},
	} {
		dir := t.TempDir()
		g, p := filepath.Join(dir, "global.yaml"), filepath.Join(dir, "project.yaml")
		_ = os.WriteFile(g, []byte(global), 0o600)
		_ = os.WriteFile(p, []byte(tc.project), 0o600)
		trusted, err := LoadLayers(g)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadLayers(g, p)
		if err != nil {
			t.Fatalf("%q: %v", tc.project, err)
		}
		cfg.Runtime.VerifyApproval = func(VerifyCommand, string) VerifyState { return VerifyApproved }
		cfg.RestrictProject(trusted, dir)
		hv := cfg.Runtime.HeldVerify
		if len(hv) != 1 || !strings.Contains(hv[0].Refused, tc.why) || !strings.HasPrefix(hv[0].Why(), "cannot be approved: ") {
			t.Errorf("%q: held as one that cannot be approved, saying %q: %+v", tc.project, tc.why, hv)
		}
		if len(cfg.Verify.Commands) != 1 || cfg.Verify.Commands[0].Name != "unit" || len(cfg.Verify.Commands[0].Run) != 3 ||
			len(cfg.Runtime.ProjectVerify) != 0 {
			t.Errorf("%q: only the global command runs: %+v", tc.project, cfg.Verify.Commands)
		}
	}
	file := filepath.Join(t.TempDir(), HookApprovalsFile)
	for _, mode := range []string{VerifySandboxPreferred, VerifySandboxOff} {
		c := unitCommand()
		c.Sandbox = mode
		if err := SaveVerifyApproval(file, c, t.TempDir()); err == nil || !strings.Contains(err.Error(), "cannot be approved") {
			t.Errorf("sandbox %s cannot be saved as approved: %v", mode, err)
		}
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("nothing was written: %v", err)
	}
}

// TestVerifyApprovalFingerprintChangeReholds: a command approved on this
// machine runs; once it changes it is held again, saying it changed since
// it was approved, and approving it again lets it run.
func TestVerifyApprovalFingerprintChangeReholds(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(t.TempDir(), HookApprovalsFile)
	cmd := unitCommand()
	if err := SaveVerifyApproval(file, cmd, dir); err != nil {
		t.Fatal(err)
	}
	restrict := func(c VerifyCommand) *Config {
		t.Helper()
		a, err := LoadHookApprovals(file)
		if err != nil {
			t.Fatal(err)
		}
		cfg := Default()
		cfg.Verify.Commands = []VerifyCommand{c}
		cfg.Runtime.VerifyApproval = a.Verify
		cfg.RestrictProject(Default(), dir)
		return cfg
	}
	if cfg := restrict(cmd); len(cfg.Verify.Commands) != 1 || len(cfg.Runtime.HeldVerify) != 0 {
		t.Fatalf("approved, it runs: %+v held %+v", cfg.Verify.Commands, cfg.Runtime.HeldVerify)
	}
	changed := cmd
	changed.Run = []string{"go", "test", "-json", "-run", "Nothing", "./..."}
	cfg := restrict(changed)
	hv := cfg.Runtime.HeldVerify
	if len(cfg.Verify.Commands) != 0 || len(hv) != 1 || !hv[0].Changed || hv[0].Refused != "" {
		t.Fatalf("changed, it is held again: %+v held %+v", cfg.Verify.Commands, hv)
	}
	if !strings.Contains(hv[0].Why(), "verify command unit changed since you approved it") ||
		!strings.Contains(HeldVerifyNotice(hv), "verify command unit changed since you approved it") {
		t.Errorf("it says it changed: %s", HeldVerifyNotice(hv))
	}
	other := cmd
	other.Name = "unit-2"
	if cfg := restrict(other); len(cfg.Runtime.HeldVerify) != 1 || cfg.Runtime.HeldVerify[0].Changed {
		t.Errorf("another name was never approved, so it did not change: %+v", cfg.Runtime.HeldVerify)
	}
	if err := SaveVerifyApproval(file, changed, dir); err != nil {
		t.Fatal(err)
	}
	if cfg := restrict(changed); len(cfg.Verify.Commands) != 1 || len(cfg.Runtime.HeldVerify) != 0 {
		t.Errorf("approved again, it runs: %+v held %+v", cfg.Verify.Commands, cfg.Runtime.HeldVerify)
	}
	a, err := LoadHookApprovals(file)
	if err != nil {
		t.Fatal(err)
	}
	if a.Approved(ReviewHook{Name: "unit", Run: cmd.Run}, dir) {
		t.Error("a command's approval approves no hook")
	}
}

// TestVerifyFingerprintCoversEveryField: the name, program and arguments,
// folder, variables, write roots, sandbox and root each make a different
// fingerprint; what decides only when a command runs or how its result
// counts does not, and nor do unset values written out.
func TestVerifyFingerprintCoversEveryField(t *testing.T) {
	root := t.TempDir()
	base := unitCommand()
	fp := VerifyFingerprint(base, root)
	if len(fp) != 64 {
		t.Fatalf("a sha256: %q", fp)
	}
	for _, tc := range []struct {
		field string
		set   func(*VerifyCommand)
	}{
		{"name", func(c *VerifyCommand) { c.Name = "unit-2" }},
		{"run", func(c *VerifyCommand) { c.Run = append(slices.Clone(c.Run), "-v") }},
		{"run order", func(c *VerifyCommand) { c.Run = []string{"go", "-json", "test", "./..."} }},
		{"workdir", func(c *VerifyCommand) { c.Workdir = "svc" }},
		{"env value", func(c *VerifyCommand) { c.Env = map[string]string{"GOFLAGS": "-count=2"} }},
		{"env name", func(c *VerifyCommand) { c.Env = map[string]string{"GOFLAG": "-count=1"} }},
		{"env added", func(c *VerifyCommand) { c.Env = map[string]string{"GOFLAGS": "-count=1", "CGO_ENABLED": "0"} }},
		{"writes", func(c *VerifyCommand) { c.Writes = []string{"coverage"} }},
		{"sandbox", func(c *VerifyCommand) { c.Sandbox = VerifySandboxPreferred }},
	} {
		c := unitCommand()
		tc.set(&c)
		if VerifyFingerprint(c, root) == fp {
			t.Errorf("the fingerprint does not cover %s", tc.field)
		}
	}
	if VerifyFingerprint(base, t.TempDir()) == fp {
		t.Error("the fingerprint does not cover the root")
	}
	for _, tc := range []struct {
		field string
		set   func(*VerifyCommand)
	}{
		{"when", func(c *VerifyCommand) { c.When = []string{VerifyAfterChange} }},
		{"paths", func(c *VerifyCommand) { c.Paths = []string{"**/*.go"} }},
		{"timeout", func(c *VerifyCommand) { c.Timeout = time.Hour }},
		{"parse", func(c *VerifyCommand) { c.Parse = "none" }},
		{"retries", func(c *VerifyCommand) { c.Retries = 0 }},
		{"required", func(c *VerifyCommand) { no := false; c.Required = &no }},
		{"sandbox unset", func(c *VerifyCommand) { c.Sandbox = "" }},
		{"writes empty", func(c *VerifyCommand) { c.Writes = []string{} }},
	} {
		c := unitCommand()
		tc.set(&c)
		if VerifyFingerprint(c, root) != fp {
			t.Errorf("%s changes the fingerprint", tc.field)
		}
	}
	noEnv := unitCommand()
	noEnv.Env = nil
	emptyEnv := unitCommand()
	emptyEnv.Env = map[string]string{}
	if VerifyFingerprint(noEnv, root) != VerifyFingerprint(emptyEnv, root) {
		t.Error("no variables and an empty list of them are the same")
	}
	if VerifyFingerprint(base, strings.ToUpper(root)) != fp || VerifyFingerprint(base, root+string(filepath.Separator)) != fp {
		t.Error("the root is compared as the approvals file keys it")
	}
}

// TestAVerifyApprovalIsForOneProject: a command approved for one project's
// folder is not approved in another, even when its approvals are copied
// over, as the fingerprint holds the folder.
func TestAVerifyApprovalIsForOneProject(t *testing.T) {
	one, two := t.TempDir(), t.TempDir()
	file := filepath.Join(t.TempDir(), HookApprovalsFile)
	cmd := unitCommand()
	if err := SaveVerifyApproval(file, cmd, one); err != nil {
		t.Fatal(err)
	}
	a, err := LoadHookApprovals(file)
	if err != nil {
		t.Fatal(err)
	}
	if a.Verify(cmd, one) != VerifyApproved {
		t.Fatal("approved where it was approved")
	}
	if a.Verify(cmd, two) != VerifyUnapproved {
		t.Error("not approved in another project")
	}
	a[approvalKey(two)] = a[approvalKey(one)]
	if a.Verify(cmd, two) == VerifyApproved {
		t.Error("an approval copied to another project's folder approves nothing there")
	}
	if (HookApprovals{}).Verify(cmd, one) != VerifyUnapproved || HookApprovals(nil).Verify(cmd, one) != VerifyUnapproved {
		t.Error("no approvals approve nothing")
	}
}

// TestVerifyConfigRestrictProject: what a project's settings could loosen
// is put back to the global settings and named.
func TestVerifyConfigRestrictProject(t *testing.T) {
	cfg, held := loadRestricted(t,
		"verify: {isolation: auto, network: \"off\", protect: [\"**/*_test.go\"]}\n",
		"verify: {enabled: false, allowShell: true, isolation: workspace, network: proxy, protect: []}\n")
	v := cfg.Verify
	if !v.Enabled || v.AllowShell || v.Isolation != "auto" || v.Network != "off" ||
		!slices.Equal(v.Protect, []string{"**/*_test.go"}) {
		t.Errorf("held back: %+v", v)
	}
	for _, key := range []string{"verify.enabled", "verify.allowShell", "verify.isolation", "verify.network"} {
		if !slices.Contains(held, key) {
			t.Errorf("%s is not named: %v", key, held)
		}
	}
}

// TestAProjectMayTightenVerification: turning it on, more isolation, less
// network and more globs to protect are the project's to ask for.
func TestAProjectMayTightenVerification(t *testing.T) {
	cfg, held := loadRestricted(t,
		"verify: {enabled: false, isolation: workspace, network: proxy, protect: [\"**/*_test.go\"]}\n",
		"verify: {enabled: true, isolation: lane, network: \"off\", protect: [\"e2e/**\"]}\n")
	if len(held) != 0 {
		t.Errorf("nothing to hold back: %v", held)
	}
	v := cfg.Verify
	if !v.Enabled || v.Isolation != "lane" || v.Network != "off" || !slices.Equal(v.Protect, []string{"**/*_test.go", "e2e/**"}) {
		t.Errorf("kept: %+v", v)
	}
}

// TestTheGlobalAllowShellIsHeldEitherWay: only the user decides on shells,
// so a project's file cannot switch them off either.
func TestTheGlobalAllowShellIsHeldEitherWay(t *testing.T) {
	global, project := Default(), Default()
	global.Verify.AllowShell = true
	held := project.RestrictProject(global, t.TempDir())
	if !project.Verify.AllowShell || !slices.Contains(held, "verify.allowShell") {
		t.Errorf("the user's choice stays: %v, held %v", project.Verify.AllowShell, held)
	}
}

// TestAProjectsIsolationMustBeAtLeastTheGlobal: a lane is more isolated than
// the workspace, and auto may come to either, so under auto a project may
// ask only for a lane, and under workspace for anything.
func TestAProjectsIsolationMustBeAtLeastTheGlobal(t *testing.T) {
	for _, tc := range []struct {
		global, project string
		kept            bool
	}{
		{"auto", "auto", true},
		{"auto", "lane", true},
		{"auto", "workspace", false},
		{"lane", "lane", true},
		{"lane", "auto", false},
		{"lane", "workspace", false},
		{"workspace", "workspace", true},
		{"workspace", "auto", true},
		{"workspace", "lane", true},
	} {
		global, project := Default(), Default()
		global.Verify.Isolation, project.Verify.Isolation = tc.global, tc.project
		held := project.RestrictProject(global, t.TempDir())
		gotKept := project.Verify.Isolation == tc.project && !slices.Contains(held, "verify.isolation")
		if gotKept != tc.kept {
			t.Errorf("global %s, project %s: kept %v, want %v (now %s, held %v)",
				tc.global, tc.project, gotKept, tc.kept, project.Verify.Isolation, held)
		}
		if !tc.kept && project.Verify.Isolation != tc.global {
			t.Errorf("global %s, project %s: put back to %s", tc.global, tc.project, project.Verify.Isolation)
		}
	}
}

// TestConfigCheckListsTheVerifySettings: every key shows in the explained
// settings, a command on one line, and a held one marks the list.
func TestConfigCheckListsTheVerifySettings(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	global, project := filepath.Join(dir, "global.yaml"), filepath.Join(root, "ritam.yaml")
	if err := os.WriteFile(global, []byte("verify:\n  commands:\n    - name: unit\n      run: [go, test, ./...]\n"+
		"      env: {GOFLAGS: -count=1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte("verify:\n  network: \"off\"\n  isolation: lane\n  commands:\n"+
		"    - name: lint\n      run: [golangci-lint, run]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := LoadLayers(global)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadLayers(global, project)
	if err != nil {
		t.Fatal(err)
	}
	held := cfg.RestrictProject(g, root)
	settings, err := Explain(cfg, []Layer{{"global", global}, {"project", project}}, held, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Setting{}
	for _, s := range settings {
		got[s.Key] = s
	}
	for _, key := range []string{"verify.enabled", "verify.allowShell", "verify.isolation", "verify.network",
		"verify.protect", "verify.commands"} {
		if _, ok := got[key]; !ok {
			t.Errorf("%s is not listed", key)
		}
	}
	if s := got["verify.isolation"]; s.Value != "lane" || s.Source != "project ("+project+")" {
		t.Errorf("isolation: %+v", s)
	}
	s := got["verify.commands"]
	if s.Value != "[{name: unit, run: [go, test, ./...], env: {GOFLAGS: -count=1}}]" ||
		!strings.HasSuffix(s.Source, "the project's value was held back") {
		t.Errorf("commands, one line each, the project's held: %+v", s)
	}
}

// TestVerifySummaryBytes: a summary is capped at 6 KB by default, and
// ritam.example.yaml shows it; 1 KB to 64 KB are allowed; a project may
// lower it, not raise it; and config check shows it with where it came
// from.
func TestVerifySummaryBytes(t *testing.T) {
	if got := Default().Verify.SummaryBytes; got != 6144 {
		t.Errorf("the default is 6 KB: %d", got)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil || example.Verify.SummaryBytes != DefaultVerifySummaryBytes {
		t.Errorf("ritam.example.yaml shows the default: %d %v", example.Verify.SummaryBytes, err)
	}
	for _, n := range []int{0, -1, 1023, 65537, 1 << 20} {
		c := Default()
		c.Verify.SummaryBytes = n
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "verify.summaryBytes must be 1024 to 65536") {
			t.Errorf("%d is refused, naming the key: %v", n, err)
		}
	}
	for _, n := range []int{1024, 65536} {
		c := Default()
		c.Verify.SummaryBytes = n
		if err := c.Validate(); err != nil {
			t.Errorf("%d is allowed: %v", n, err)
		}
	}

	cfg, held := loadRestricted(t, "verify: {summaryBytes: 4096}\n", "verify: {summaryBytes: 65536}\n")
	if cfg.Verify.SummaryBytes != 4096 || !slices.Contains(held, "verify.summaryBytes") {
		t.Errorf("a project's raise is held back: %d, held %v", cfg.Verify.SummaryBytes, held)
	}
	cfg, held = loadRestricted(t, "verify: {summaryBytes: 4096}\n", "verify: {summaryBytes: 2048}\n")
	if cfg.Verify.SummaryBytes != 2048 || len(held) != 0 {
		t.Errorf("a project may lower it: %d, held %v", cfg.Verify.SummaryBytes, held)
	}
	cfg, held = loadRestricted(t, "verify: {summaryBytes: 4096}\n", "verify: {summaryBytes: 4096}\n")
	if cfg.Verify.SummaryBytes != 4096 || len(held) != 0 {
		t.Errorf("the same value is kept: %d, held %v", cfg.Verify.SummaryBytes, held)
	}

	dir := t.TempDir()
	global, project := filepath.Join(dir, "global.yaml"), filepath.Join(dir, "project.yaml")
	if err := os.WriteFile(global, []byte("verify: {summaryBytes: 8192}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte("verify: {summaryBytes: 2048}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := LoadLayers(global)
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadLayers(global, project)
	if err != nil {
		t.Fatal(err)
	}
	held = c.RestrictProject(g, dir)
	settings, err := Explain(c, []Layer{{"global", global}, {"project", project}}, held, nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(settings, func(s Setting) bool { return s.Key == "verify.summaryBytes" })
	if i < 0 || settings[i].Value != "2048" || settings[i].Source != "project ("+project+")" {
		t.Errorf("config check shows the value and its source: %+v", settings)
	}
}
