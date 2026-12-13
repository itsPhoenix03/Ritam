package facts

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// just: a recipe's lines from the justfile, after the recipes it depends
// on and before those it runs after it. A parameter's value from the
// command line, or a quoted default, is put in for {{name}}; any other
// {{...}} stays a value only known when just runs. Backticks run commands
// while just reads the justfile, and are checked as script lines too. A
// recipe with a shebang or [script] runs as one script, not line by line;
// it is checked as such when its interpreter is a shell, and is unresolved
// all the same. What the justfile leaves to another file (import, mod) is
// not followed, and leaves it unresolved.

// justArgs is what a just command line asks for.
type justArgs struct {
	file, dir string
	// sets are the variables --set and NAME=VALUE give: a known value, or
	// nil for one only known when it runs.
	sets map[string]*string
	// recipes are the recipes and arguments named.
	recipes []word
	// partial says why not all it runs can be followed; lost that its
	// justfile cannot be known, so none is followed.
	partial string
	lost    bool
	// none: it runs no recipe (--list, --help and the like).
	none bool
}

var (
	// justNone are just's options that run no recipe.
	justNone = wordSet("-l --list --summary --dump --variables -s --show -e --edit --init --fmt --completions " +
		"--changelog --groups --man -h --help -V --version --usage --check --list-submodules --json")
	// justValue are its options that take a value.
	justValue = wordSet("-f --justfile -d --working-directory -c --command -s --show --completions --usage " +
		"--color --dump-format --list-heading --list-prefix --chooser --command-color --timestamp-format " +
		"--tempdir --alias-style --cygpath --dotenv-filename --dotenv-path -E --shell --shell-arg --ceiling")
	// justPartial are its options that run something else than the
	// justfile's recipes, or give them an environment not known here.
	justPartial = wordSet("-c --command --shell --shell-arg --shell-command --choose --evaluate --dotenv-filename " +
		"--dotenv-path -E --chooser -g --global-justfile")
)

// readJustArgs reads a just command line.
func readJustArgs(args []word) justArgs {
	r := justArgs{sets: map[string]*string{}}
	partial := func(why string) {
		if r.partial == "" {
			r.partial = why
		}
	}
	opts := true
	for i := 0; i < len(args); i++ {
		a := args[i]
		v := a.value
		if a.dynamic {
			v = a.prefix
		}
		if a.dynamic && opts && (v == "" || v == "-" || v == "--") {
			// An option, a variable or a recipe: the justfile read may be
			// another one.
			partial("an option or recipe it runs with is only known when it runs")
			r.lost = true
			continue
		}
		if !opts || !strings.HasPrefix(v, "-") || v == "-" {
			// NAME=VALUE before the first recipe sets a variable.
			if len(r.recipes) == 0 && strings.Contains(v, "=") {
				name, val, _ := strings.Cut(v, "=")
				r.sets[name] = nil
				if !a.dynamic {
					r.sets[name] = &val
				}
				continue
			}
			r.recipes = append(r.recipes, a)
			continue
		}
		if v == "--" {
			opts = false
			continue
		}
		// The option's name and value: --name=value, --name value, -xvalue,
		// -x value; in a cluster of short ones, -nf file, the first that
		// takes a value takes the rest.
		name, val, inline := strings.Cut(v, "=")
		if !strings.HasPrefix(v, "--") {
			name, val, inline = v[:2], "", false
			for k := 1; k < len(v); k++ {
				o := "-" + v[k:k+1]
				r.none = r.none || justNone[o]
				if justPartial[o] {
					partial("it runs with " + o + ", which runs what is not followed")
				}
				if justValue[o] {
					name, val, inline = o, v[k+1:], k+1 < len(v)
					break
				}
				name = o
			}
		}
		r.none = r.none || justNone[name]
		if justPartial[name] {
			partial("it runs with " + name + ", which runs what is not followed")
		}
		dynamic := a.dynamic
		switch {
		case name == "--set":
			// --set NAME VALUE
			if i+2 < len(args) {
				n, val := args[i+1], args[i+2]
				i += 2
				if n.dynamic {
					partial("a variable it is given has a name only known when it runs")
					continue
				}
				r.sets[n.value] = nil
				if !val.dynamic {
					r.sets[n.value] = &val.value
				}
			}
			continue
		case !justValue[name]:
			if dynamic {
				partial("an option it runs with is only known when it runs")
				r.lost = true
			}
			continue
		case !inline && !dynamic && i+1 < len(args):
			i++
			val, dynamic = args[i].value, args[i].dynamic
		}
		switch name {
		case "-f", "--justfile":
			if dynamic {
				partial("the justfile it is given is only known when it runs")
				r.lost = true
			}
			r.file = val
		case "-d", "--working-directory":
			if dynamic {
				partial("the folder it is told to work in is only known when it runs")
				r.lost = true
			}
			r.dir = val
		}
	}
	return r
}

// justfile is what was read from a justfile.
type justfile struct {
	recipes map[string]*justRecipe
	first   string
	aliases map[string]string
	// assigned are its variables.
	assigned              map[string]bool
	exportAll, positional bool
	// shell is the shell its recipes run in: the program of set shell, or
	// of set windows-shell on Windows; "" when unset.
	shell, windowsShell string
	windowsPS           bool
	workdir             *string
	// parseTime are backtick code just runs while it reads the justfile.
	parseTime []string
}

type justRecipe struct {
	name           string
	params         []justParam
	prior, after   []justDep
	body           []string
	noCD, script   bool
	isDefault      bool
	workdir        *string
	shebangDialect string
	// systems are the systems its attributes ([linux], [unix], [windows])
	// limit it to; none for every system.
	systems []string
}

// runsOn reports whether just runs the recipe on the system os, as Env.OS
// names it. On a system not known, every recipe may run.
func (rc *justRecipe) runsOn(os string) bool {
	if len(rc.systems) == 0 || os == "" {
		return true
	}
	return slices.ContainsFunc(rc.systems, func(s string) bool { return s == os || s == "unix" && os != "windows" })
}

type justParam struct {
	name string
	// def is the default's value when it is a quoted string, defExpr the
	// default as written.
	def      *string
	defExpr  string
	hasDef   bool
	variadic bool
	export   bool
}

type justDep struct {
	name string
	args []string
}

var justNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// followJust follows a just command: the justfile it reads, at or above
// the folder it runs in up to the workspace root, and the recipes it is
// given, or the default one, with those they depend on.
func (b *builder) followJust(args []word, st *sh) {
	r := readJustArgs(args)
	if r.none {
		return
	}
	via := "just"
	for _, w := range r.recipes {
		via += " " + w.raw
	}
	f := b.begin(st, via)
	if f == nil {
		return
	}
	if r.partial != "" {
		f.partial(r.partial)
		if r.lost {
			return
		}
	}
	file, data, ok := f.justfile(st.cwd, r.file)
	if !ok {
		return
	}
	jf := parseJustfile(f, string(data))
	jr := &justRun{scriptRun: f, jf: jf, home: path.Dir(file), cwd: st.cwd, vars: map[string]*string{}}
	if r.dir != "" {
		jr.cwd = b.env.join(st.cwd, slash(r.dir))
		jr.home = jr.cwd
	}
	for name := range jf.assigned {
		jr.vars[name] = nil
	}
	for name, v := range r.sets {
		jr.vars[name] = v
	}
	jr.dialects = jr.shellDialects()
	for _, code := range jf.parseTime {
		jr.line(code, nil, f.label("justfile"), jr.home)
	}
	type call struct {
		recipe *justRecipe
		args   []*string
	}
	var calls []call
	pos := r.recipes
	for i := 0; i < len(pos); {
		w := pos[i]
		if w.dynamic {
			f.partial("a recipe it runs is only known when it runs")
			break
		}
		name := w.value
		if a, ok := jf.aliases[name]; ok {
			name = a
		}
		rc := jf.recipes[name]
		if rc == nil {
			f.partial("there is no recipe " + w.value + " in " + file)
			break
		}
		// A recipe takes as many of the words after it as it has
		// parameters, all of them for a variadic one.
		most, least := len(rc.params), 0
		for _, p := range rc.params {
			if p.variadic {
				most = len(pos)
			}
			if !p.hasDef {
				least++
			}
		}
		n := min(most, len(pos)-i-1)
		if n < least {
			// just refuses it, and runs nothing; what it would run is
			// still checked.
			f.partial("recipe " + name + " is given fewer arguments than it takes")
		}
		var vals []*string
		for _, a := range pos[i+1 : i+1+n] {
			if a.dynamic {
				vals = append(vals, nil)
			} else {
				vals = append(vals, &a.value)
			}
		}
		calls = append(calls, call{rc, vals})
		i += 1 + n
	}
	if len(pos) == 0 {
		name := jf.first
		for _, rc := range jf.recipes {
			if rc.isDefault {
				name = rc.name
			}
		}
		if rc := jf.recipes[name]; rc != nil {
			calls = append(calls, call{rc, nil})
		} else {
			f.partial(file + " has no recipe")
		}
	}
	for _, c := range calls {
		label := f.label(c.recipe.name)
		if len(pos) > 0 && len(calls) == 1 {
			label = f.via
		}
		jr.recipe(c.recipe, c.args, label)
	}
}

// justfile finds the justfile just reads: the one -f names, or the nearest
// at or above dir up to the workspace root. just takes the name in any
// case; where the OS tells case apart, the usual spellings are looked for.
func (f *scriptRun) justfile(dir, given string) (string, []byte, bool) {
	if given != "" {
		p := f.b.env.join(dir, slash(given))
		data, missing, ok := f.read(p)
		if missing {
			f.partial("there is no justfile " + p)
		}
		return p, data, ok && !missing
	}
	names := []string{"justfile", ".justfile"}
	if !f.b.env.caseless() {
		names = []string{"justfile", "Justfile", "JUSTFILE", ".justfile"}
	}
	for _, d := range f.b.upward(dir) {
		var found string
		var data []byte
		for _, name := range names {
			p := strings.TrimSuffix(d, "/") + "/" + name
			got, missing, ok := f.read(p)
			switch {
			case !ok:
				return "", nil, false
			case missing:
				continue
			case found != "":
				f.partial("there is more than one justfile in " + d)
				return "", nil, false
			}
			found, data = p, got
		}
		if found != "" {
			return found, data, true
		}
	}
	f.partial("there is no justfile in " + dir + " or above it in the workspace")
	return "", nil, false
}

// parseJustfile reads a justfile. A line it cannot make sense of, or one
// that leaves part of it to another file, leaves the script partial.
func parseJustfile(f *scriptRun, text string) *justfile {
	jf := &justfile{recipes: map[string]*justRecipe{}, aliases: map[string]string{}, assigned: map[string]bool{}}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var attrs []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			f.partial("a line of its justfile is not one just reads: " + clip(t))
			continue
		}
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			attrs = append(attrs, justList(t[1:len(t)-1])...)
			continue
		}
		w, rest := cutWord(t)
		keyword := !strings.HasPrefix(rest, ":") && rest != ""
		switch {
		case keyword && (w == "import" || w == "import?" || w == "mod" || w == "mod?"):
			f.partial("its justfile has " + w + ", whose file is not followed")
		case keyword && w == "set":
			jf.setting(f, rest)
		case keyword && w == "alias":
			name, target, ok := strings.Cut(rest, ":=")
			if ok {
				jf.aliases[strings.TrimSpace(name)] = strings.TrimSpace(target)
			}
		case keyword && w == "unexport":
		case keyword && w == "export":
			jf.assign(f, rest)
		case justAssign(t):
			jf.assign(f, t)
		default:
			rc, ok := jf.header(f, t, attrs)
			attrs = nil
			if !ok {
				f.partial("a line of its justfile is not one just reads: " + clip(t))
				continue
			}
			// The lines after it that are indented are its body.
			var body []string
			for i+1 < len(lines) {
				next := lines[i+1]
				if strings.TrimSpace(next) != "" && next[0] != ' ' && next[0] != '\t' {
					break
				}
				i++
				body = append(body, next)
			}
			for len(body) > 0 && strings.TrimSpace(body[len(body)-1]) == "" {
				body = body[:len(body)-1]
			}
			rc.body = dedent(body)
			if len(rc.body) > 0 && strings.HasPrefix(rc.body[0], "#!") {
				rc.script = true
				prog, _ := cutWord(strings.TrimSpace(rc.body[0][2:]))
				if path.Base(slash(prog)) == "env" {
					_, rest := cutWord(strings.TrimSpace(rc.body[0][2:]))
					prog, _ = cutWord(strings.TrimPrefix(rest, "-S "))
				}
				rc.shebangDialect = shellDialect(prog)
			}
			if !rc.runsOn(f.b.env.OS) {
				continue
			}
			if _, dup := jf.recipes[rc.name]; dup {
				// just refuses a name given twice unless allow-duplicate-recipes
				// is set, and then runs the later recipe, which is kept.
				f.partial("its justfile has more than one recipe " + rc.name)
			}
			jf.recipes[rc.name] = rc
			if jf.first == "" {
				jf.first = rc.name
			}
		}
	}
	return jf
}

// justAssign reports whether a justfile line is NAME := value.
func justAssign(t string) bool {
	name, _, ok := strings.Cut(t, ":=")
	return ok && justNameRe.MatchString(strings.TrimSpace(name))
}

// assign records a variable, and the commands its backticks run.
func (jf *justfile) assign(f *scriptRun, t string) {
	name, value, ok := strings.Cut(t, ":=")
	if !ok {
		return // export NAME alone
	}
	jf.assigned[strings.TrimSpace(name)] = true
	jf.expr(f, value, &jf.parseTime)
}

// expr records the backtick code in a just expression in code, and leaves
// the script partial for one that runs a command otherwise (shell()).
func (jf *justfile) expr(f *scriptRun, e string, code *[]string) {
	for i := 0; i < len(e); i++ {
		switch e[i] {
		case '\'', '"':
			q := e[i]
			if strings.HasPrefix(e[i:], strings.Repeat(string(q), 3)) {
				end := strings.Index(e[i+3:], strings.Repeat(string(q), 3))
				if end < 0 {
					return
				}
				i += end + 5
				continue
			}
			for i++; i < len(e) && e[i] != q; i++ {
				if q == '"' && e[i] == '\\' {
					i++
				}
			}
		case '`':
			fence := "`"
			if strings.HasPrefix(e[i:], "```") {
				fence = "```"
			}
			end := strings.Index(e[i+len(fence):], fence)
			if end < 0 {
				f.partial("its justfile has a backtick left open")
				return
			}
			*code = append(*code, e[i+len(fence):i+len(fence)+end])
			i += len(fence) + end + len(fence) - 1
		default:
			if strings.HasPrefix(e[i:], "shell(") && (i == 0 || !isJustName(e[i-1])) {
				f.partial("its justfile runs a command with shell(), which is not followed")
			}
		}
	}
}

func isJustName(c byte) bool {
	return c == '_' || c == '-' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// setting reads a set line.
func (jf *justfile) setting(f *scriptRun, t string) {
	name, value, _ := strings.Cut(t, ":=")
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	on := value == "" || value == "true"
	switch name {
	case "shell":
		jf.shell = justShell(value)
	case "windows-shell":
		jf.windowsShell = justShell(value)
	case "windows-powershell":
		jf.windowsPS = on
	case "export":
		jf.exportAll = on
	case "positional-arguments":
		jf.positional = on
	case "working-directory":
		if s, ok := justString(value); ok {
			jf.workdir = &s
		} else {
			f.partial("its working-directory is only known when just runs")
		}
	case "dotenv-load", "dotenv-filename", "dotenv-path", "dotenv-required":
		if name != "dotenv-load" || on {
			f.partial("it loads variables from a .env file, which is not read")
		}
	case "script-interpreter", "tempdir":
	}
	if name == "shell" || name == "windows-shell" {
		if jf.shell == "?" || jf.windowsShell == "?" {
			f.partial("its shell setting is not one read here")
		}
	}
}

// justShell is the program of a shell setting, ["bash", "-c"]; "?" when it
// cannot be read.
func justShell(v string) string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		return "?"
	}
	items := justList(v[1 : len(v)-1])
	if len(items) == 0 {
		return "?"
	}
	s, ok := justString(items[0])
	if !ok {
		return "?"
	}
	return s
}

// justList splits a, b(c, d), 'e, f' at the commas outside brackets and
// quotes, each item trimmed.
func justList(t string) []string {
	var out []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i <= len(t); i++ {
		if i == len(t) {
			if s := strings.TrimSpace(t[start:]); s != "" {
				out = append(out, s)
			}
			break
		}
		c := t[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			depth--
		case c == ',' && depth == 0:
			out = append(out, strings.TrimSpace(t[start:i]))
			start = i + 1
		}
	}
	return out
}

// justString reads a quoted just string with no other expression around
// it: 'raw', or "escaped" with backslash escapes; not an indented one,
// in three quotes, whose value is not worked out here.
func justString(e string) (string, bool) {
	e = strings.TrimSpace(e)
	if len(e) < 2 {
		return "", false
	}
	q := e[0]
	if q != '\'' && q != '"' || e[len(e)-1] != q {
		return "", false
	}
	if len(e) >= 6 && strings.HasPrefix(e, strings.Repeat(string(q), 3)) &&
		strings.HasSuffix(e, strings.Repeat(string(q), 3)) {
		return "", false // an indented string: its value is not worked out here
	}
	body := e[1 : len(e)-1]
	if q == '\'' {
		if strings.ContainsRune(body, '\'') {
			return "", false
		}
		return body, true
	}
	var sb strings.Builder
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '"' {
			return "", false
		}
		if c != '\\' {
			sb.WriteByte(c)
			continue
		}
		i++
		if i >= len(body) {
			return "", false
		}
		switch body[i] {
		case 'n':
			sb.WriteByte('\n')
		case 't':
			sb.WriteByte('\t')
		case 'r':
			sb.WriteByte('\r')
		case '\\', '"':
			sb.WriteByte(body[i])
		default:
			return "", false
		}
	}
	return sb.String(), true
}

// header reads a recipe's first line: [@]name params: deps && deps.
func (jf *justfile) header(f *scriptRun, t string, attrs []string) (*justRecipe, bool) {
	t = strings.TrimPrefix(t, "@")
	colon := -1
	var quote byte
	depth := 0
	for i := 0; i < len(t) && colon < 0; i++ {
		c := t[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ':' && depth == 0 && (i+1 >= len(t) || t[i+1] != '='):
			colon = i
		}
	}
	if colon < 0 {
		return nil, false
	}
	words := justWords(t[:colon])
	if len(words) == 0 || !justNameRe.MatchString(words[0]) {
		return nil, false
	}
	rc := &justRecipe{name: words[0]}
	for _, w := range words[1:] {
		var p justParam
		switch {
		case strings.HasPrefix(w, "+"), strings.HasPrefix(w, "*"):
			p.variadic = true
			if w[0] == '*' {
				p.hasDef = true // zero or more
			}
			w = w[1:]
		}
		if strings.HasPrefix(w, "$") {
			p.export, w = true, w[1:]
		}
		name, def, hasDef := strings.Cut(w, "=")
		p.name = name
		if hasDef {
			p.hasDef, p.defExpr = true, def
			if s, ok := justString(def); ok {
				p.def = &s
			}
		}
		rc.params = append(rc.params, p)
	}
	deps := &rc.prior
	for _, w := range justWords(t[colon+1:]) {
		if w == "&&" {
			deps = &rc.after
			continue
		}
		var d justDep
		if strings.HasPrefix(w, "(") && strings.HasSuffix(w, ")") {
			parts := justWords(w[1 : len(w)-1])
			if len(parts) == 0 {
				return nil, false
			}
			d.name, d.args = parts[0], parts[1:]
		} else {
			d.name = w
		}
		*deps = append(*deps, d)
	}
	for _, a := range attrs {
		name, arg, _ := strings.Cut(a, "(")
		switch strings.TrimSpace(name) {
		case "default":
			rc.isDefault = true
		case "no-cd":
			rc.noCD = true
		case "script":
			rc.script = true
		case "linux", "macos", "unix", "windows", "openbsd", "freebsd", "netbsd", "dragonfly", "android", "ios":
			rc.systems = append(rc.systems, strings.TrimSpace(name))
		case "working-directory":
			if s, ok := justString(strings.TrimSuffix(arg, ")")); ok {
				rc.workdir = &s
			} else {
				f.partial("the working-directory of recipe " + rc.name + " is only known when just runs")
			}
		}
	}
	return rc, true
}

// justWords splits a recipe header at blanks outside quotes and brackets.
func justWords(t string) []string {
	var out []string
	var quote byte
	depth, start := 0, -1
	for i := 0; i <= len(t); i++ {
		if i == len(t) || quote == 0 && depth == 0 && (t[i] == ' ' || t[i] == '\t') {
			if start >= 0 {
				out = append(out, t[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
		c := t[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		}
	}
	return out
}

// dedent takes off the indentation of a recipe's first line from each.
func dedent(body []string) []string {
	if len(body) == 0 {
		return nil
	}
	first := body[0]
	indent := first[:len(first)-len(strings.TrimLeft(first, " \t"))]
	out := make([]string, len(body))
	for i, l := range body {
		out[i] = strings.TrimPrefix(l, indent)
	}
	return out
}

// justRun is a just command being followed.
type justRun struct {
	*scriptRun
	jf *justfile
	// home is the justfile's folder, where recipes run; cwd the folder
	// just was run in, where a [no-cd] recipe runs.
	home, cwd string
	dialects  []string
	vars      map[string]*string
}

// shellDialects are the dialects just runs recipe lines in.
func (jr *justRun) shellDialects() []string {
	shell := jr.jf.shell
	if jr.b.env.OS == "windows" {
		switch {
		case jr.jf.windowsShell != "":
			shell = jr.jf.windowsShell
		case jr.jf.windowsPS:
			return []string{PowerShell}
		}
	}
	if shell == "" || shell == "?" {
		return []string{Bash} // sh -cu, its default, Windows too
	}
	if d := shellDialect(shell); d != "" {
		return []string{d}
	}
	jr.partial("its shell, " + shell + ", is no shell whose code is checked")
	return []string{Bash}
}

// recipe follows a recipe run with the values args: those it depends on,
// its lines, then those it runs after.
func (jr *justRun) recipe(rc *justRecipe, args []*string, label string) {
	key := rc.name
	for _, a := range args {
		if a == nil {
			key += "\x00?"
		} else {
			key += "\x00=" + *a
		}
	}
	if !jr.visit(key) {
		return
	}
	// The parameters' values: those given, else the quoted defaults.
	params := map[string]*string{}
	env := map[string]*string{}
	for name, v := range jr.vars {
		env[name] = v
	}
	for i, p := range rc.params {
		var v *string
		switch {
		case p.variadic && i < len(args):
			var parts []string
			for _, a := range args[i:] {
				if a == nil {
					parts = nil
					break
				}
				parts = append(parts, *a)
			}
			if parts != nil {
				s := strings.Join(parts, " ")
				v = &s
			}
		case i < len(args):
			v = args[i]
		case p.hasDef:
			v = p.def
			var code []string
			jr.jf.expr(jr.scriptRun, p.defExpr, &code)
			for _, c := range code {
				jr.line(c, params, label, jr.home)
			}
		}
		params[p.name] = v
		if p.export || jr.jf.exportAll {
			env[p.name] = v
		}
	}
	for _, d := range rc.prior {
		jr.dep(d, params)
	}
	dir := jr.home
	switch {
	case rc.noCD:
		dir = jr.cwd
	case rc.workdir != nil:
		dir = jr.b.env.join(jr.home, slash(*rc.workdir))
	case jr.jf.workdir != nil:
		dir = jr.b.env.join(jr.home, slash(*jr.jf.workdir))
	}
	saved := jr.vars
	jr.vars = env
	if rc.script {
		jr.partial("recipe " + rc.name + " runs as one script, not line by line")
		if rc.shebangDialect != "" {
			pieces := jr.interpolate(strings.Join(rc.body, "\n"), params, label, dir)
			jr.runPieces(pieces, []string{rc.shebangDialect}, jr.vars, label, dir)
		}
	} else {
		for i := 0; i < len(rc.body); i++ {
			text := rc.body[i]
			for oddBackslashes(text) && i+1 < len(rc.body) {
				i++
				text = text[:len(text)-1] + strings.TrimLeft(rc.body[i], " \t")
			}
			text = strings.TrimLeft(text, "@- \t")
			if strings.TrimSpace(text) == "" {
				continue
			}
			jr.line(text, params, label, dir)
		}
	}
	jr.vars = saved
	for _, d := range rc.after {
		jr.dep(d, params)
	}
}

// dep follows a recipe one depends on, its arguments worked out where
// they are quoted strings or the parameters of the one depending.
func (jr *justRun) dep(d justDep, params map[string]*string) {
	name := d.name
	if a, ok := jr.jf.aliases[name]; ok {
		name = a
	}
	rc := jr.jf.recipes[name]
	if rc == nil {
		jr.partial("there is no recipe " + d.name + " for another to depend on")
		return
	}
	var args []*string
	for _, e := range d.args {
		var code []string
		jr.jf.expr(jr.scriptRun, e, &code)
		for _, c := range code {
			jr.line(c, params, jr.label(name), jr.home)
		}
		if s, ok := justString(e); ok {
			args = append(args, &s)
		} else if v, ok := params[e]; ok {
			args = append(args, v)
		} else {
			args = append(args, nil)
		}
	}
	jr.recipe(rc, args, jr.label(name))
}

// line checks one recipe line, or code a backtick runs, as label names it.
func (jr *justRun) line(text string, params map[string]*string, label, dir string) {
	jr.runPieces(jr.interpolate(text, params, label, dir), jr.dialects, jr.vars, label, dir)
}

// interpolate expands {{...}} in a recipe line: {{{{ is {{, a parameter
// with a known value is put in, and anything else stays a value only
// known when just runs. Backticks in it run their code, checked too.
func (jr *justRun) interpolate(t string, params map[string]*string, label, dir string) []piece {
	var out []piece
	var lit strings.Builder
	for {
		i := strings.Index(t, "{{")
		if i < 0 {
			lit.WriteString(t)
			break
		}
		lit.WriteString(t[:i])
		if strings.HasPrefix(t[i:], "{{{{") {
			lit.WriteString("{{")
			t = t[i+4:]
			continue
		}
		end := strings.Index(t[i+2:], "}}")
		if end < 0 {
			lit.WriteString(t[i:])
			break
		}
		expr := t[i+2 : i+2+end]
		orig := t[i : i+2+end+2]
		t = t[i+2+end+2:]
		name := strings.TrimSpace(expr)
		if v, ok := params[name]; ok && v != nil {
			lit.WriteString(*v)
			continue
		}
		var code []string
		jr.jf.expr(jr.scriptRun, expr, &code)
		for _, c := range code {
			jr.line(c, params, label, dir)
		}
		if lit.Len() > 0 {
			out = append(out, piece{text: lit.String(), known: true})
			lit.Reset()
		}
		out = append(out, piece{name: jr.b.opaqueName(), orig: orig})
	}
	if lit.Len() > 0 {
		out = append(out, piece{text: lit.String(), known: true})
	}
	return slices.Clip(out)
}
