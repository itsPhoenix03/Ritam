package facts

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Following scripts. npm run build runs the build script in package.json,
// make runs a target's recipe in the makefile, just a recipe in the
// justfile: commands the agent never wrote on its command line, which a
// check of that line alone would never see. The file is read when the call
// is reviewed, so what the agent last wrote there is what is checked, and
// each line of the script is parsed as code the runner's command runs, by
// the same parsers and against the same rules, with Via saying which
// script it came from.
//
// Reading a project file to decide a call treats the file as the agent's
// to shape: only a file inside the workspace is read, through
// Env.Scripts.Read, which never waits and never follows a link out of it,
// and everything is bounded. A script that cannot be followed whole -- the
// file is missing, unreadable, too large or malformed, the script is not
// in it, a line is opaque, a bound is reached -- is recorded unresolved
// (Call.Scripts), which the rules never take for harmless. Nothing is run.

// Bounds on what following scripts takes on in one call. Past one, the
// script being followed is unresolved, never passed.
const (
	// MaxScriptFile is the largest package.json, makefile or justfile read.
	MaxScriptFile = 256 << 10
	// maxScriptDepth caps Env.Scripts.Depth: each level is parsed one level
	// deeper, within the parser's own limit of 8.
	maxScriptDepth = 5
	// maxScriptRuns is the most runner commands (npm run, make, just)
	// followed in one call, those inside scripts included.
	maxScriptRuns = 32
	// maxScriptLines is the most script lines parsed in one call.
	maxScriptLines = 256
	// maxScriptCommands is the most commands parsed from those lines, a line
	// read in two dialects counted twice. They are counted apart from the
	// call's own commands (maxNodes), which scripts never use up.
	maxScriptCommands = 512
	// maxScriptTargets is the most make targets or just recipes one runner
	// command visits, prerequisites and dependencies included.
	maxScriptTargets = 64
)

// ScriptFiles is how the parser reads the files a script runner reads.
type ScriptFiles struct {
	// Depth is how many levels of scripts are followed: 1 follows the script
	// npm run build runs, 2 also a script that one runs through npm, make or
	// just, and so on, up to 5. 0 follows none.
	Depth int
	// Read returns the content of the file at path (absolute, either slash):
	// an error wrapping fs.ErrNotExist when there is none, and another error
	// for a file it will not read whole -- over limit bytes, not a regular
	// file, reached through a link out of the workspace, or one it would
	// have to wait to open. nil follows none.
	Read func(path string, limit int64) ([]byte, error)
}

// Script is a script runner's command in a call and what was made of it.
type Script struct {
	// Via names it as the findings do: npm run build, make all, just test.
	// One run by a line of another script is named after both: npm run
	// build > make all.
	Via string
	// Sources are the files read, or looked for, to find it: package.json,
	// a makefile, a justfile, absolute with forward slashes, and where a
	// link among them leads.
	Sources []string
	// Unresolved says why not every command it runs is known; "" when every
	// one is. An unresolved script is never taken for a harmless one.
	Unresolved string
}

// ScriptsUnresolved reports whether a script the call runs could not be
// followed whole.
func (c *Call) ScriptsUnresolved() bool {
	return slices.ContainsFunc(c.Scripts, func(s Script) bool { return s.Unresolved != "" })
}

func (e Env) followsScripts() bool { return e.Scripts.Read != nil && e.Scripts.Depth > 0 }

// scriptRunners are the programs whose scripts are followed, by the kind
// of file they read.
var scriptRunners = map[string]string{"npm": "npm", "pnpm": "pnpm", "yarn": "yarn", "bun": "bun",
	"make": "make", "gmake": "make", "mingw32-make": "make", "just": "just"}

// followScript follows the script a runner's command c runs, if it runs
// one: the script is recorded (Call.Scripts) and each of its lines parsed
// as code c runs. args are c's arguments. The commands found are not c's
// own: they are in the call, not handed back to a pipeline around c.
func (b *builder) followScript(c *Command, args []word, st *sh) {
	b.followPS1(c, st)
	runner, ok := scriptRunners[c.Program]
	if !ok || c.Dynamic || st.remote || !b.env.followsScripts() {
		return
	}
	switch runner {
	case "make":
		b.followMake(args, st)
	case "just":
		b.followJust(args, st)
	default:
		b.followPackage(c, runner, args, st)
	}
}

// scriptRun is one runner's command being followed.
type scriptRun struct {
	b  *builder
	st *sh
	// at is its record in Call.Scripts; via its name, the chain of the
	// scripts that ran it included.
	at  int
	via string
	// visited and visits bound the targets or recipes one command visits.
	visited map[string]bool
	visits  int
}

// begin records a runner's command named via, run from the state st, and
// returns it to follow, or nil when it may not be followed: too deep, past
// the bounds, or run from a folder outside the workspace or not known. It
// is recorded unresolved then.
func (b *builder) begin(st *sh, via string) *scriptRun {
	if st.via != "" {
		via = st.via + " > " + via
	}
	b.call.Scripts = append(b.call.Scripts, Script{Via: via})
	f := &scriptRun{b: b, st: st, at: len(b.call.Scripts) - 1, via: via, visited: map[string]bool{}}
	depth := min(b.env.Scripts.Depth, maxScriptDepth)
	switch {
	case st.scriptDepth >= depth:
		f.partial(fmt.Sprintf("scripts are followed %d levels deep, and this one is deeper", depth))
	case st.depth >= maxDepth:
		// Its lines would be parsed past the parser's depth limit, which
		// makes the whole call harmful; the script is only unresolved.
		f.partial("it runs from code nested too deep to follow it")
	case b.scriptRuns >= maxScriptRuns:
		f.partial(fmt.Sprintf("a call may follow at most %d scripts", maxScriptRuns))
	case st.cwd == "":
		f.partial("the folder it runs in is not known")
	case !b.inWorkspace(st.cwd):
		f.partial("it runs outside the workspace, where no file is read")
	default:
		b.scriptRuns++
		return f
	}
	return nil
}

// partial records why the script cannot be followed whole; the first
// reason is the one kept, and each is a note of the call.
func (f *scriptRun) partial(why string) {
	s := &f.b.call.Scripts[f.at]
	if s.Unresolved == "" {
		s.Unresolved = why
	}
	f.b.note("via " + f.via + ": " + why)
}

// source records p as a file the script was looked for in, and where a
// link leads it: a write through the link changes the same file.
func (f *scriptRun) source(p string) {
	s := &f.b.call.Scripts[f.at]
	for _, q := range []string{p, f.b.env.realPath(p, p, "")} {
		if q != "" && !slices.Contains(s.Sources, q) {
			s.Sources = append(s.Sources, q)
		}
	}
}

// visit reports whether a target or recipe may be visited: once each, and
// at most maxScriptTargets for one command, past which it is partial.
func (f *scriptRun) visit(name string) bool {
	if f.visited[name] {
		return false
	}
	if f.visits >= maxScriptTargets {
		f.partial(fmt.Sprintf("it runs more than %d targets or recipes", maxScriptTargets))
		return false
	}
	f.visited[name] = true
	f.visits++
	return true
}

// inWorkspace reports whether the absolute path p is in the workspace, as
// written and with its links followed: the zones a runner's file may be
// read from. ritam's own folder there is not.
func (b *builder) inWorkspace(p string) bool {
	switch b.env.resolve(p, p, false, false, "", "").zone {
	case ZoneWorkspace, ZoneBuild, ZoneProtected:
		return true
	}
	return false
}

// readResult is what reading a runner's file gave, kept for the call.
type readResult struct {
	data    []byte
	missing bool
	err     error
}

// read reads a runner's file at the absolute path p, once per call. It
// records the file as a source; missing says there is none. A file that is
// there but was not read is recorded as the reason the script is
// unresolved, and ok is false then: a runner reads that file, never the
// next one along, so a search for one stops there.
func (f *scriptRun) read(p string) (data []byte, missing, ok bool) {
	b := f.b
	p = b.env.clean(slash(p))
	f.source(p)
	name := path.Base(p)
	if !b.inWorkspace(p) {
		f.partial(name + " is not in the workspace, or a link leads it out")
		return nil, false, false
	}
	key := p
	if b.env.caseless() {
		key = strings.ToLower(p)
	}
	r, done := b.files[key]
	if !done {
		data, err := b.env.Scripts.Read(p, MaxScriptFile)
		r = readResult{data: data, err: err, missing: errors.Is(err, fs.ErrNotExist)}
		if err == nil && len(data) > MaxScriptFile {
			r = readResult{err: fmt.Errorf("it is over %d KiB", MaxScriptFile>>10)}
		}
		if b.files == nil {
			b.files = map[string]readResult{}
		}
		b.files[key] = r
	}
	switch {
	case r.missing:
		return nil, true, true
	case r.err != nil:
		f.partial(name + " could not be read: " + r.err.Error())
		return nil, false, false
	}
	return r.data, false, true
}

// lineSet is the shell code of one script line and what parsing it needs.
type lineSet struct {
	// code is the line in each dialect it is parsed in, by dialect.
	code map[string]string
	// opaque are the names standing for values only known when the runner
	// runs (make's $(VAR), just's {{expr}}), with the text each replaced.
	opaque map[string]string
	// vars are the variables the runner sets for the line: known values,
	// or nil for one only known when it runs.
	vars map[string]*string
}

// parseLine parses one script line, as label names it (npm run build, make
// all (clean)), run in the folder dir, in each dialect of ls. Its commands,
// paths, URLs and contents get Via; a line that will not parse, or a bound
// reached, leaves the script partial. A parse error in a script is not the
// call's own: the call parsed, it is the script that is opaque.
func (f *scriptRun) parseLine(ls lineSet, label, dir string) {
	b := f.b
	if b.scriptLines >= maxScriptLines {
		f.partial(fmt.Sprintf("a call may follow at most %d script lines", maxScriptLines))
		return
	}
	b.scriptLines++
	for _, d := range []string{Cmd, Bash, PowerShell} {
		code, ok := ls.code[d]
		if !ok {
			continue
		}
		// Each parser keeps variables under its own spelling of a name: cmd
		// upper case, PowerShell lower case, sh as written.
		key := func(name string) string {
			switch d {
			case Cmd:
				return strings.ToUpper(name)
			case PowerShell:
				return strings.ToLower(name)
			}
			return name
		}
		ss := f.state(label, dir)
		for name, v := range ls.vars {
			ss.vars[key(name)] = v
		}
		for name := range ls.opaque {
			ss.vars[key(name)] = nil
		}
		m := b.mark()
		before := b.call.Meta.ParseError
		b.nested(d, code, ss, false)
		if b.call.Meta.ParseError && !before {
			b.call.Meta.ParseError = false
			f.partial("a line of it could not be parsed as " + d)
		}
		b.stamp(m, label, ls.opaque)
	}
	if b.scriptCut {
		f.partial(fmt.Sprintf("a call may follow at most %d commands in scripts", maxScriptCommands))
	}
}

// runPieces checks a line a runner expanded, as label names it, run in dir
// with the variables vars, in each of dialects.
func (f *scriptRun) runPieces(pieces []piece, dialects []string, vars map[string]*string, label, dir string) {
	ls := lineSet{code: map[string]string{}, opaque: map[string]string{}, vars: vars}
	for _, p := range pieces {
		if p.name != "" {
			ls.opaque[p.name] = p.orig
		}
	}
	for _, d := range dialects {
		code, exact := renderPieces(pieces, d)
		if !exact {
			f.partial("a value only known when it runs is quoted or escaped in a line of it so that " + d +
				" would not read it as one")
		}
		ls.code[d] = code
	}
	f.parseLine(ls, label, dir)
}

// state is the shell state a script line runs in: a new shell, which gets
// the variables of the one that ran the runner (the environment), not its
// functions or aliases, in the folder dir.
func (f *scriptRun) state(label, dir string) *sh {
	ss := *f.st
	ss.vars = cloneVars(f.st.vars)
	ss.funcs, ss.aliases, ss.shAliases, ss.active, ss.item, ss.itemFrom = nil, nil, nil, nil, nil, ""
	ss.cwd, ss.via, ss.scriptDepth = dir, label, f.st.scriptDepth+1
	return &ss
}

// label names a script within a run: the run's own name, or the run's with
// the script, target or recipe in brackets when it is another one (a pre
// script, a prerequisite, a dependency).
func (f *scriptRun) label(inner string) string {
	if inner == "" {
		return f.via
	}
	return f.via + " (" + inner + ")"
}

// mark is where the call's lists stood before a script line was parsed.
type mark struct{ cmds, paths, urls, contents int }

func (b *builder) mark() mark {
	return mark{len(b.call.Commands), len(b.call.Paths), len(b.call.URLs), len(b.call.Contents)}
}

// stamp gives what a script line added since m its Via, and its text back
// where an opaque name stood for a runner's own reference, so a finding
// shows the line as the file has it. What a deeper script added has its
// own Via already.
func (b *builder) stamp(m mark, via string, opaque map[string]string) {
	restore := func(s string) string {
		for name, orig := range opaque {
			for _, form := range []string{`'"${` + name + `}"'`, "${" + name + "}", "%" + name + "%"} {
				s = strings.ReplaceAll(s, form, orig)
			}
		}
		return s
	}
	for _, c := range b.call.Commands[m.cmds:] {
		if c.Via != "" {
			continue
		}
		c.Via = via
		c.Raw, c.ProgramRaw = restore(c.Raw), restore(c.ProgramRaw)
		for i := range c.Args {
			c.Args[i].Raw = restore(c.Args[i].Raw)
		}
		for i := range c.Paths {
			if c.Paths[i].Via == "" {
				c.Paths[i].Via, c.Paths[i].Raw = via, restore(c.Paths[i].Raw)
			}
		}
		for i := range c.URLs {
			if c.URLs[i].Via == "" {
				c.URLs[i].Via = via
			}
		}
	}
	for i := m.paths; i < len(b.call.Paths); i++ {
		if p := &b.call.Paths[i]; p.Via == "" {
			p.Via, p.Raw = via, restore(p.Raw)
		}
	}
	for i := m.urls; i < len(b.call.URLs); i++ {
		if u := &b.call.URLs[i]; u.Via == "" {
			u.Via = via
		}
	}
	for i := m.contents; i < len(b.call.Contents); i++ {
		if c := &b.call.Contents[i]; c.Via == "" {
			c.Via = via
		}
	}
}

// opaqueName returns a fresh name to stand for a value a runner only knows
// when it runs. The names are random, so a script cannot assign one
// itself and so pass a value of its choosing for the runner's.
func (b *builder) opaqueName() string {
	if b.opaqueTag == "" {
		b.opaqueTag = strings.ToLower(rand.Text()[:12])
	}
	b.opaqueN++
	return fmt.Sprintf("__%s%d", b.opaqueTag, b.opaqueN)
}

// shellDialects are the dialects a script runner's line may run in on an
// OS. npm, pnpm and yarn run scripts with cmd.exe on Windows unless a
// script-shell setting names another (often Git Bash), Yarn 2 and Bun with
// shells of their own that read like sh, and make uses sh when it finds one
// there, else cmd. Which one runs cannot be known from the call, so both
// are parsed and every finding kept. Elsewhere they all use sh.
func shellDialects(os string) []string {
	if os == "windows" {
		return []string{Cmd, Bash}
	}
	return []string{Bash}
}

// shellDialect is the dialect of a shell program a runner is told to use
// (make's SHELL, just's set shell), "" for one that is no shell parsed here.
func shellDialect(prog string) string {
	name, _ := programName(strings.Trim(strings.TrimSpace(prog), `"'`), "")
	switch {
	case shells[name] && name != "busybox":
		return Bash
	case name == "cmd":
		return Cmd
	case name == "powershell" || name == "pwsh":
		return PowerShell
	}
	return ""
}

// plainLines is code with no runner syntax in it, as package.json holds,
// in each of dialects.
func plainLines(code string, dialects []string) lineSet {
	ls := lineSet{code: map[string]string{}}
	for _, d := range dialects {
		ls.code[d] = code
	}
	return ls
}

// upward lists dir and the folders above it up to the workspace root, the
// nearest first: where npm and just look for their files.
func (b *builder) upward(dir string) []string {
	var out []string
	root := b.env.clean(slash(b.env.Workspace))
	for d := dir; len(out) < 64; {
		out = append(out, d)
		if b.env.samePath(d, root) {
			break
		}
		up := path.Dir(d)
		if up == d || !b.inWorkspace(up) {
			break
		}
		d = up
	}
	return out
}

// npm, pnpm, yarn and bun.

// pkgRun is what a package manager's command line asks for.
type pkgRun struct {
	// script is the script it runs, "" for none; via names the command.
	script string
	via    string
	// extra are the words handed on to the script.
	extra []word
	// dir is the folder it is told to work in (--prefix, --cwd, -C).
	dir *word
	// partial says why the script cannot be followed whole.
	partial string
	// ifPresent: a missing script runs nothing (--if-present).
	ifPresent bool
	// mayRun: a word that names no script is run as a program from the
	// project's dependencies or the PATH instead (pnpm, yarn, bun).
	mayRun bool
}

// Each package manager's subcommands that are its own, not a script's
// name: only another word names a script.
var (
	pnpmOwn = wordSet("add audit bin c cat-file cat-index config create dedupe deploy dlx doctor env exec fetch " +
		"find-hash get help i import init install licenses link list ln ls m multi outdated pack patch " +
		"patch-commit patch-remove prune publish rb rebuild recursive remove rm root server set setup store un " +
		"uninstall unlink up update upgrade why self-update approve-builds ignored-builds access adduser bugs " +
		"deprecate dist-tag docs edit info issues login logout owner ping prefix profile pkg repo s se search " +
		"set-script show star stars team token unpublish unstar v version view whoami xmas completion")
	yarnOwn = wordSet("access add audit autoclean bin cache check config constraints create dedupe dlx exec " +
		"explain generate-lock-entry generateLockEntry global help import info init install licenses link list " +
		"login logout node npm outdated owner pack patch patch-commit plugin policies publish rebuild remove " +
		"search set stage tag team unlink unplug up upgrade upgrade-interactive upgradeInteractive version " +
		"versions why sdks")
	bunOwn = wordSet("a add audit build c completions create discord exec feedback getcompletes help i info " +
		"init install link outdated patch patch-commit pm publish remove repl rm test unlink update upgrade why x")
	// npmTest are npm's subcommands that run the test script, after an
	// install for some.
	npmTest = wordSet("test t tst install-test it install-ci-test cit clean-install-test sit")
	// pkgVerbs are the subcommands that run a script or a program.
	pkgVerbs = wordSet("run run-script rum urn test t tst start stop restart exec x dlx it install-test cit " +
		"install-ci-test clean-install-test sit")
)

// pkgFlag says how a package manager reads one of its options.
type pkgFlag int

const (
	flagBool pkgFlag = iota
	// flagValue takes a value; flagDir is the folder it works in.
	flagValue
	flagDir
	// flagPartial and flagPartialValue choose packages or a shell the
	// script is not followed into (a workspace, a filter).
	flagPartial
	flagPartialValue
)

var pkgFlags = map[string]map[string]pkgFlag{
	"npm": {"--prefix": flagDir, "-w": flagPartialValue, "--workspace": flagPartialValue,
		"--workspaces": flagPartial, "-ws": flagPartial, "--include-workspace-root": flagPartial,
		"--script-shell": flagPartialValue, "--loglevel": flagValue, "--registry": flagValue, "--tag": flagValue,
		"--otp": flagValue, "--userconfig": flagValue, "--globalconfig": flagValue, "--cache": flagValue,
		"--node-options": flagValue, "--before": flagValue, "--omit": flagValue, "--include": flagValue},
	"pnpm": {"-C": flagDir, "--dir": flagDir, "--filter": flagPartialValue, "-F": flagPartialValue,
		"--filter-prod": flagPartialValue, "-r": flagPartial, "--recursive": flagPartial, "-w": flagPartial,
		"--workspace-root": flagPartial, "--reporter": flagValue, "--loglevel": flagValue,
		"--script-shell": flagPartialValue},
	"yarn": {"--cwd": flagDir, "--mutex": flagValue, "--network-timeout": flagValue, "--registry": flagValue,
		"--cache-folder": flagValue, "--modules-folder": flagValue},
	"bun": {"--cwd": flagDir, "--filter": flagPartialValue, "-F": flagPartialValue, "--shell": flagPartialValue,
		"--env-file": flagValue, "--config": flagValue, "-c": flagValue, "--preload": flagValue, "-r": flagValue,
		"--elide-lines": flagValue, "--workspaces": flagPartial},
}

// readPkgArgs reads a package manager's command line. A word only known at
// run time where the subcommand or the script's name goes leaves the
// script partial, and so does an option choosing packages to run it in.
func readPkgArgs(runner string, args []word) pkgRun {
	var r pkgRun
	flags := pkgFlags[runner]
	i := 0
	// options reads the options from i on, up to the first word that is
	// none; a "--" ends them.
	options := func() {
		for ; i < len(args); i++ {
			a := args[i]
			v := a.value
			if v == "--" {
				i++
				return
			}
			if !strings.HasPrefix(v, "-") || v == "-" {
				return
			}
			name, val, eq := strings.Cut(v, "=")
			next := func() *word {
				if eq {
					w := a
					w.value = val
					return &w
				}
				if i+1 < len(args) {
					i++
					return &args[i]
				}
				return nil
			}
			switch flags[name] {
			case flagDir:
				r.dir = next()
			case flagValue:
				next()
			case flagPartialValue:
				next()
				r.partial = "it runs with " + name + ", which picks packages or a shell the script is not followed into"
			case flagPartial:
				r.partial = "it runs with " + name + ", which picks packages the script is not followed into"
			default:
				if name == "--if-present" {
					r.ifPresent = true
				}
				// An npm option ritam does not know may take a value as the
				// next word (--loglevel silent run build). npm runs a script
				// only through its own subcommands, so a word there that is
				// none of those is taken for the value, and the subcommand
				// looked for after it. pnpm, yarn and bun run any word that
				// is not theirs, so there the word is the subcommand: a value
				// taken for a script only makes the call unresolved.
				if runner == "npm" && !eq && strings.HasPrefix(name, "--") && i+1 < len(args) &&
					!strings.HasPrefix(args[i+1].value, "-") && !pkgVerbs[args[i+1].value] {
					i++
				}
			}
		}
	}
	// drop takes the script's arguments from the words after its name. A
	// "--" there is the manager's, not the script's. npm reads the options
	// before it as its own, and hands the script only the other words.
	drop := func(ws []word) []word {
		if runner != "npm" {
			if len(ws) > 0 && ws[0].value == "--" {
				return ws[1:]
			}
			return ws
		}
		var out []word
		for k, w := range ws {
			switch {
			case w.value == "--":
				return append(out, ws[k+1:]...)
			case strings.HasPrefix(w.value, "-") && len(w.value) > 1:
				name, _, _ := strings.Cut(w.value, "=")
				switch {
				case name == "--if-present":
					r.ifPresent = true
				case flags[name] == flagPartial || flags[name] == flagPartialValue || flags[name] == flagDir:
					r.partial = "it runs with " + name + ", which picks packages or a shell the script is not followed into"
				}
			default:
				out = append(out, w)
			}
		}
		return out
	}
	options()
	if i >= len(args) {
		return pkgRun{} // the manager alone, or only options: no script
	}
	verb := args[i]
	i++
	if verb.dynamic {
		r.script, r.via = verb.raw, runner+" "+verb.raw
		r.partial = "which subcommand it runs is only known when it runs"
		return r
	}
	v := verb.value
	// named reads the script's name after run, and the script's arguments.
	named := func(prefix string) pkgRun {
		options()
		if i >= len(args) {
			return pkgRun{} // run alone lists the scripts
		}
		s := args[i]
		r.script, r.via, r.extra = s.value, prefix+" "+s.value, drop(args[i+1:])
		if s.dynamic {
			r.script, r.via = s.raw, prefix+" "+s.raw
			r.partial = "which script it runs is only known when it runs"
		}
		return r
	}
	rest := drop(args[i:])
	if runner == "npm" {
		switch {
		case v == "run" || v == "run-script" || v == "rum" || v == "urn":
			return named("npm run")
		case npmTest[v]:
			r.script, r.via, r.extra = "test", "npm "+v, rest
		case v == "start" || v == "stop" || v == "restart":
			r.script, r.via, r.extra = v, "npm "+v, rest
		default:
			return pkgRun{} // npm's own subcommand
		}
		return r
	}
	own := map[string]map[string]bool{"pnpm": pnpmOwn, "yarn": yarnOwn, "bun": bunOwn}[runner]
	switch {
	case v == "run" || runner == "pnpm" && v == "run-script":
		rr := named(runner + " run")
		// yarn and bun run a dependency's program when no script has the
		// name; pnpm run does not. bun runs a file named as one.
		rr.mayRun = rr.script != "" && runner != "pnpm"
		if runner == "bun" && fileLike(rr.script) {
			return pkgRun{}
		}
		return rr
	case runner == "pnpm" && npmTest[v] && v != "sit":
		r.script, r.via, r.extra = "test", "pnpm "+v, rest
	case runner == "pnpm" && v == "start":
		r.script, r.via, r.extra = "start", "pnpm start", rest
	case runner == "yarn" && (v == "workspace" || v == "workspaces"):
		r.script, r.via = v, "yarn "+v
		r.partial = "it runs scripts of other packages of the workspace, which are not followed"
	case runner == "pnpm" && (v == "recursive" || v == "m" || v == "multi"):
		r.script, r.via = v, "pnpm "+v
		r.partial = "it runs scripts of every package of the workspace, which are not followed"
	case own[v]:
		return pkgRun{} // the manager's own subcommand
	case runner == "bun" && fileLike(v):
		return pkgRun{} // bun runs a file
	default:
		r.script, r.via, r.extra, r.mayRun = v, runner+" "+v, rest, true
	}
	return r
}

// fileLike says whether a word bun is given names a file to run rather
// than a script: it has a folder, or a script's file extension.
func fileLike(w string) bool {
	if strings.ContainsAny(w, `/\`) {
		return true
	}
	switch strings.ToLower(path.Ext(w)) {
	case ".js", ".ts", ".mjs", ".cjs", ".mts", ".cts", ".jsx", ".tsx":
		return true
	}
	return false
}

// followPackage follows the script an npm, pnpm, yarn or bun command c
// runs: from the nearest package.json at or above the folder it runs in,
// up to the workspace root, the script and the pre and post scripts named
// after it. npm runs those; pnpm, yarn 1 and bun may too, so they are
// followed for every manager: a script that does not run adds findings,
// never takes one away.
func (b *builder) followPackage(c *Command, runner string, args []word, st *sh) {
	r := readPkgArgs(runner, args)
	if r.script == "" {
		return
	}
	f := b.begin(st, r.via)
	if f == nil {
		return
	}
	if r.partial != "" {
		f.partial(r.partial)
		return
	}
	dir := st.cwd
	if r.dir != nil {
		if r.dir.dynamic {
			f.partial("the folder it is told to work in is only known when it runs")
			return
		}
		dir = b.env.join(st.cwd, slash(r.dir.value))
	}
	file, scripts, ok := f.packageJSON(dir)
	if !ok {
		return
	}
	main, found := scripts[r.script]
	if !found {
		if !r.ifPresent {
			f.partial("there is no script " + r.script + " in " + file)
		}
		// pnpm, yarn and bun run a word that names no script as a program,
		// from the project's dependencies or the PATH: it is checked as one.
		if r.mayRun {
			words := append([]word{lit(r.script)}, r.extra...)
			m := b.mark()
			b.command(&rawCmd{words: words, raw: c.Raw}, st, append(slices.Clone(c.WrappedBy), c.Program))
			b.stamp(m, f.label(""), nil)
		}
	}
	dialects := shellDialects(b.env.OS)
	for _, name := range []string{"pre" + r.script, r.script, "post" + r.script} {
		code, ok := scripts[name]
		if !ok {
			continue
		}
		label := f.label(name)
		if name == r.script {
			label, code = f.label(""), main+extraArgs(r.extra, b.env.OS)
		}
		f.parseLine(plainLines(code, dialects), label, path.Dir(file))
	}
}

// packageJSON finds the nearest package.json from dir up to the workspace
// root and returns its path and scripts. ok is false when the script cannot
// be followed, the reason recorded.
func (f *scriptRun) packageJSON(dir string) (file string, scripts map[string]string, ok bool) {
	for _, d := range f.b.upward(dir) {
		p := strings.TrimSuffix(d, "/") + "/package.json"
		data, missing, ok := f.read(p)
		switch {
		case !ok:
			return "", nil, false
		case missing:
			continue
		}
		scripts, err := pkgScripts(data)
		if err != nil {
			f.partial(p + " " + err.Error())
			return "", nil, false
		}
		return p, scripts, true
	}
	f.partial("there is no package.json in " + dir + " or above it in the workspace")
	return "", nil, false
}

// utf8BOM starts some files written on Windows; npm reads past it.
var utf8BOM = []byte("\xef\xbb\xbf")

// pkgScripts reads the scripts of a package.json. A file that is not JSON,
// or whose scripts are not all strings, is an error: what a manager makes
// of it is not known.
func pkgScripts(data []byte) (map[string]string, error) {
	var pkg struct {
		Scripts map[string]any `json:"scripts"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, utf8BOM), &pkg); err != nil {
		return nil, errors.New("is not valid JSON")
	}
	out := map[string]string{}
	for k, v := range pkg.Scripts {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("has a script %s that is not a string", k)
		}
		out[k] = s
	}
	return out, nil
}

// extraArgs are the words handed on to a script, as the manager appends
// them to its line: each quoted, so a value stays one value. One only known
// at run time keeps its source text, which reads as such a value.
func extraArgs(extra []word, os string) string {
	var sb strings.Builder
	for _, w := range extra {
		sb.WriteByte(' ')
		switch {
		case w.dynamic:
			sb.WriteString(w.raw)
		case os == "windows":
			sb.WriteString(`"` + strings.ReplaceAll(w.value, `"`, `""`) + `"`)
		default:
			sb.WriteString(`'` + strings.ReplaceAll(w.value, `'`, `'\''`) + `'`)
		}
	}
	return sb.String()
}
