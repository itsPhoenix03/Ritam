package facts

import (
	"path"
	"slices"
	"strings"
)

// make: a target's recipe from the makefile, after the recipes of its
// prerequisites. Variables stay unexpanded: $(CC) is a word only known
// when make runs, as $CC is to a shell, so a line built from them is
// checked as one with values only known then. What make itself does while
// reading the makefile ($(shell ...), !=) is checked as script lines too.
// What the makefile leaves to another file (include) or to code it builds
// at run time ($(eval ...)) is not followed, and leaves it unresolved.

// makeArgs is what a make command line asks for.
type makeArgs struct {
	// dirs are the -C folders, each from the one before; files the -f
	// makefiles; goals the targets named.
	dirs, files, goals []string
	// vars are the variables set on the command line: a known value, or
	// nil for one only known when it runs.
	vars map[string]*string
	// partial says why not all it runs can be followed; lost that no
	// makefile it reads can be known, so none is followed.
	partial string
	lost    bool
	// none: it runs no recipe (--version, --help).
	none bool
}

// make's options that take a value, by long name, and the short ones.
var (
	makeLong = map[string]byte{"directory": 'C', "file": 'f', "makefile": 'f', "eval": 'E', "include-dir": 'I',
		"old-file": 'o', "assume-old": 'o', "new-file": 'W', "assume-new": 'W', "what-if": 'W',
		"jobserver-auth": 'x', "jobserver-style": 'x', "temp-stdin": 'x',
		// These take a value only after =.
		"jobs": 'j', "load-average": 'l', "max-load": 'l', "output-sync": 'O', "debug": 'd', "shuffle": 'd',
		// These run no recipe.
		"help": 'h', "version": 'v'}
	makeShortValue = "CEfIoW"
)

// readMakeArgs reads a make command line.
func readMakeArgs(args []word) makeArgs {
	r := makeArgs{vars: map[string]*string{}}
	lost := func(why string) {
		if r.partial == "" {
			r.partial = why
		}
		r.lost = true
	}
	// value applies an option that takes a value; dynamic says the value
	// is only known when it runs.
	value := func(opt byte, v string, dynamic bool) {
		switch opt {
		case 'C':
			if dynamic {
				lost("the folder -C names is only known when it runs")
				return
			}
			r.dirs = append(r.dirs, v)
		case 'f':
			switch {
			case dynamic:
				lost("the makefile -f names is only known when it runs")
			case v == "-":
				lost("it reads its makefile from its input")
			default:
				r.files = append(r.files, v)
			}
		case 'E':
			if r.partial == "" {
				r.partial = "it runs with --eval, which adds to the makefile code only known when it runs"
			}
		}
	}
	opts := true
	for i := 0; i < len(args); i++ {
		a := args[i]
		v := a.value
		if a.dynamic {
			v = a.prefix
		}
		// next takes the word after an option as its value.
		next := func() (string, bool) {
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i].value, args[i].dynamic
		}
		switch {
		case a.dynamic && (v == "" || v == "-" || v == "--"):
			// A word only known when it runs may be an option, a variable
			// or a target: what is known is still followed.
			if r.partial == "" {
				r.partial = "an option or target it runs with is only known when it runs"
			}
		case opts && v == "--":
			opts = false
		case opts && strings.HasPrefix(v, "--"):
			name, val, eq := strings.Cut(v[2:], "=")
			opt, ok := makeLongOption(name)
			if !ok {
				if a.dynamic && !eq {
					lost("an option it runs with is only known when it runs")
				}
				continue // make stops at an option it does not know
			}
			switch {
			case opt == 'h' || opt == 'v':
				r.none = true
			case strings.IndexByte(makeShortValue, opt) >= 0:
				switch {
				case eq:
					value(opt, val, a.dynamic)
				case a.dynamic:
					lost("an option it runs with is only known when it runs")
				default:
					nv, nd := next()
					value(opt, nv, nd)
				}
			case !eq && a.dynamic:
				lost("an option it runs with is only known when it runs")
			}
		case opts && strings.HasPrefix(v, "-") && len(v) > 1:
			// A cluster of short options: -sk, -Cdir, -j4.
			for k := 1; k < len(v); k++ {
				opt := v[k]
				switch {
				case opt == 'h' || opt == 'v':
					r.none = true
				case strings.IndexByte(makeShortValue, opt) >= 0:
					if k+1 < len(v) || a.dynamic {
						value(opt, v[k+1:], a.dynamic)
					} else {
						nv, nd := next()
						value(opt, nv, nd)
					}
					k = len(v)
				case opt == 'j' || opt == 'l' || opt == 'O':
					// An optional number, attached or the next word.
					if k+1 == len(v) && !a.dynamic && opt != 'O' && i+1 < len(args) &&
						strings.Trim(args[i+1].value, "0123456789.") == "" && args[i+1].value != "" {
						i++
					}
					k = len(v)
				}
			}
			if a.dynamic && !strings.ContainsAny(v[1:], "jlO"+makeShortValue) && r.partial == "" {
				r.partial = "an option it runs with is only known when it runs"
			}
		case strings.Contains(v, "="):
			// A variable: NAME=value, NAME:=value, NAME+=value.
			name := strings.TrimSpace(strings.TrimRight(v[:strings.Index(v, "=")], ":+?!"))
			if a.dynamic {
				r.vars[name] = nil
			} else {
				val := v[strings.Index(v, "=")+1:]
				r.vars[name] = &val
			}
		case a.dynamic:
			if r.partial == "" {
				r.partial = "a target it runs is only known when it runs"
			}
		default:
			r.goals = append(r.goals, v)
		}
	}
	return r
}

// makeLongOption finds a long option as GNU make does: by its name, or by
// a start of one that no other has.
func makeLongOption(name string) (byte, bool) {
	if opt, ok := makeLong[name]; ok {
		return opt, true
	}
	var found []byte
	for long, opt := range makeLong {
		if name != "" && strings.HasPrefix(long, name) && !slices.Contains(found, opt) {
			found = append(found, opt)
		}
	}
	if len(found) == 1 {
		return found[0], true
	}
	return 0, false
}

// makefile is what was read from the makefiles make reads.
type makefile struct {
	rules    map[string][]*makeEntry
	patterns []*makePattern
	// first is the default goal, the first target of the first rule;
	// firstUnknown says that target's name is only known when make runs.
	first        string
	firstUnknown bool
	// goal is .DEFAULT_GOAL when it is set; goalUnknown when it is set to
	// a value only known when make runs.
	goal        string
	goalUnknown bool
	// assigned are the variables it sets.
	assigned map[string]bool
	// shell is SHELL's value when set; shellUnknown when it is only known
	// when make runs.
	shell        string
	shellSet     bool
	shellUnknown bool
	phony        map[string]bool
	oneshell     bool
	// parseTime are code make runs while it reads the makefile, as written
	// in it ($(shell ...), !=).
	parseTime []string
}

// defaultRecipe reports whether a .DEFAULT rule has a recipe, which make
// runs for any target it has no rule for.
func (mf *makefile) defaultRecipe() bool {
	return slices.ContainsFunc(mf.rules[".DEFAULT"], func(e *makeEntry) bool { return e.block != nil && len(e.block.recipe) > 0 })
}

// makeBlock is the recipe of a rule, shared by the targets it names.
type makeBlock struct{ recipe []string }

// makeEntry is an explicit rule for one target.
type makeEntry struct {
	prereqs, orderOnly []string
	// stem is what % stood for, for a static pattern rule.
	stem    string
	hasStem bool
	block   *makeBlock
}

// makePattern is a pattern rule, or a suffix rule taken as one.
type makePattern struct {
	target             string
	prereqs, orderOnly []string
	block              *makeBlock
}

// makeSpecial are GNU make's special targets: no goal, and no suffix rule.
var makeSpecial = wordSet(".PHONY .SUFFIXES .DEFAULT .PRECIOUS .INTERMEDIATE .NOTINTERMEDIATE .SECONDARY " +
	".SECONDEXPANSION .DELETE_ON_ERROR .IGNORE .LOW_RESOLUTION_TIME .SILENT .EXPORT_ALL_VARIABLES " +
	".NOTPARALLEL .ONESHELL .POSIX .WAIT")

// followMake follows a make command: the makefile it reads, from the
// folder it runs in, and the recipes of the targets it is given, or of the
// first target, with their prerequisites'.
func (b *builder) followMake(args []word, st *sh) {
	r := readMakeArgs(args)
	if r.none {
		return
	}
	via := "make"
	if len(r.goals) > 0 {
		via += " " + strings.Join(r.goals, " ")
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
	dir := st.cwd
	for _, d := range r.dirs {
		dir = b.env.join(dir, slash(d))
	}
	mf := &makefile{rules: map[string][]*makeEntry{}, assigned: map[string]bool{}, phony: map[string]bool{}}
	if !f.readMakefiles(mf, dir, r.files) {
		return
	}
	mr := &makeRun{scriptRun: f, mf: mf, dir: dir, vars: map[string]*string{}}
	for name := range mf.assigned {
		mr.vars[name] = nil
	}
	for name, v := range r.vars {
		mr.vars[name] = v
		mf.assigned[name] = true
	}
	mr.dialects = mr.shellDialects(r.vars)
	for _, code := range mf.parseTime {
		mr.run(code, nil, f.label("makefile"))
	}
	if mf.defaultRecipe() {
		f.partial("its .DEFAULT rule runs for any target it has no rule for")
	}
	goals := r.goals
	named := len(goals) > 0
	if !named {
		switch {
		case mf.goal != "":
			goals = []string{mf.goal}
		case mf.goalUnknown:
			f.partial("its .DEFAULT_GOAL is only known when make runs")
		case mf.first != "":
			goals = []string{mf.first}
		case mf.firstUnknown:
			f.partial("its first target is only known when make runs")
		default:
			f.partial("its makefile has no target")
		}
	}
	for _, g := range goals {
		label := f.label(g)
		if named && len(goals) == 1 {
			label = f.via
		}
		mr.target(g, label, true, false)
	}
}

// readMakefiles reads the makefiles make reads from dir: those -f names,
// or the first of GNUmakefile, makefile and Makefile there is. ok is false
// when none can be followed.
func (f *scriptRun) readMakefiles(mf *makefile, dir string, files []string) bool {
	if len(files) > 0 {
		for _, name := range files {
			p := f.b.env.join(dir, slash(name))
			data, missing, ok := f.read(p)
			switch {
			case !ok:
				return false
			case missing:
				f.partial("there is no makefile " + p)
				return false
			}
			mf.parse(f, string(data))
		}
		return true
	}
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		data, missing, ok := f.read(strings.TrimSuffix(dir, "/") + "/" + name)
		switch {
		case !ok:
			return false
		case missing:
			continue
		}
		mf.parse(f, string(data))
		return true
	}
	f.partial("there is no makefile in " + dir)
	return false
}

// parse reads one makefile into mf. A line it cannot make sense of, or one
// that leaves part of the makefile to another file or to run time, leaves
// the script partial.
func (mf *makefile) parse(f *scriptRun, text string) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var cur *makeBlock
	define := 0
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if define > 0 {
			switch w, _ := cutWord(strings.TrimSpace(line)); w {
			case "endef":
				define--
			case "define":
				define++
			}
			continue
		}
		if strings.HasPrefix(line, "\t") && cur != nil {
			// A recipe line. A backslash at its end goes to the shell with
			// the line break, and the tab starting the next line is make's.
			text := line[1:]
			for oddBackslashes(text) && i+1 < len(lines) {
				i++
				text += "\n" + strings.TrimPrefix(lines[i], "\t")
			}
			cur.recipe = append(cur.recipe, text)
			continue
		}
		text := line
		for oddBackslashes(text) && i+1 < len(lines) {
			i++
			text = strings.TrimRight(text[:len(text)-1], " \t") + " " + strings.TrimLeft(lines[i], " \t")
		}
		t := strings.TrimSpace(stripMakeComment(text))
		if t == "" {
			continue // a blank line or a comment keeps a rule's recipe going
		}
		mf.line(f, t, &cur, &define)
	}
}

// line reads one logical line of a makefile that is no recipe line.
func (mf *makefile) line(f *scriptRun, t string, cur **makeBlock, define *int) {
	w, rest := cutWord(t)
	switch w {
	case "ifeq", "ifneq", "ifdef", "ifndef", "else", "endif":
		// Both branches are followed: which one make takes is only known
		// when it runs. A condition may run a command.
		mf.parseTime = append(mf.parseTime, shellCalls(t)...)
		return
	case "include", "-include", "sinclude", "load", "-load":
		f.partial("its makefile has " + w + ", whose file is not followed")
		*cur = nil
		return
	case "define":
		name, _ := cutWord(rest)
		mf.assign(f, name, "", "=")
		*define = 1
		*cur = nil
		return
	case "undefine", "vpath":
		*cur = nil
		return
	case "override", "export", "unexport", "private":
		*cur = nil
		if rest == "" {
			return
		}
		if w2, _ := cutWord(rest); w2 == "define" || w2 == "override" || w2 == "export" || w2 == "private" {
			mf.line(f, rest, cur, define)
			return
		}
		if kind, _, _ := makeOp(rest); kind == 0 {
			return // export NAME: a variable exported, none set
		}
		mf.line(f, rest, cur, define)
		return
	}
	kind, at, n := makeOp(t)
	switch kind {
	case '=':
		op := t[at : at+n]
		mf.assign(f, strings.TrimSpace(t[:at]), strings.TrimSpace(t[at+n:]), op)
		*cur = nil
	case ':':
		*cur = mf.rule(f, t[:at], t[at+n:])
	default:
		f.partial("a line of its makefile is not one make reads: " + clip(t))
		*cur = nil
	}
}

// assign records a variable the makefile sets, with the operator op.
func (mf *makefile) assign(f *scriptRun, name, value, op string) {
	if strings.Contains(name, "$") {
		f.partial("its makefile sets a variable whose name is only known when make runs")
		return
	}
	mf.assigned[name] = true
	if op == "!=" {
		mf.parseTime = append(mf.parseTime, value)
	}
	mf.parseTime = append(mf.parseTime, shellCalls(value)...)
	unknown := strings.Contains(value, "$") || op == "!="
	switch name {
	case "SHELL":
		if op == "?=" && mf.shellSet || op == "+=" && mf.shellSet {
			return
		}
		mf.shell, mf.shellSet, mf.shellUnknown = value, true, unknown
	case ".DEFAULT_GOAL":
		mf.goal, mf.goalUnknown = value, unknown
		if unknown {
			mf.goal = ""
		}
	case ".RECIPEPREFIX":
		f.partial("its makefile sets .RECIPEPREFIX, so its recipe lines are not the ones read")
	}
}

// rule reads a rule line, targets: prerequisites, and returns the recipe
// the lines after it add to.
func (mf *makefile) rule(f *scriptRun, targets, after string) *makeBlock {
	// A target-specific variable sets one, and is no rule.
	if kind, at, n := makeOp(after); kind == '=' {
		name := strings.TrimSpace(after[:at])
		for _, p := range []string{"override ", "export ", "private ", "unexport "} {
			name = strings.TrimSpace(strings.TrimPrefix(name, p))
		}
		mf.assign(f, name, strings.TrimSpace(after[at+n:]), after[at:at+n])
		return nil
	}
	block := &makeBlock{}
	if i := topIndex(after, ';'); i >= 0 {
		block.recipe = append(block.recipe, after[i+1:])
		after = after[:i]
	}
	mf.parseTime = append(mf.parseTime, shellCalls(targets+" "+after)...)
	// A static pattern rule: targets: target-pattern: prereq-patterns.
	var static string
	isStatic := false
	if kind, at, n := makeOp(after); kind == ':' {
		static, after, isStatic = strings.TrimSpace(after[:at]), after[at+n:], true
	}
	prereqs, orderOnly := after, ""
	if i := topIndex(after, '|'); i >= 0 {
		prereqs, orderOnly = after[:i], after[i+1:]
	}
	pre, ord := makeWords(prereqs), makeWords(orderOnly)
	names := makeWords(targets)
	if len(names) > 0 && names[len(names)-1] == "&" {
		names = names[:len(names)-1] // grouped targets, a b &: c
	}
	for i, name := range names {
		if i == len(names)-1 {
			name = strings.TrimSuffix(name, "&")
		}
		switch {
		case strings.Contains(name, "$"):
			if mf.first == "" && !mf.firstUnknown {
				mf.firstUnknown = true
			}
		case isStatic:
			stem, ok := matchPattern(static, name)
			if !ok {
				continue // make skips a target its pattern does not match
			}
			mf.rules[name] = append(mf.rules[name], &makeEntry{prereqs: substStem(pre, stem),
				orderOnly: substStem(ord, stem), stem: stem, hasStem: true, block: block})
			mf.goalCandidate(name)
		case strings.Contains(name, "%"):
			mf.patterns = append(mf.patterns, &makePattern{target: name, prereqs: pre, orderOnly: ord, block: block})
		case name == ".PHONY":
			for _, p := range pre {
				mf.phony[p] = true
			}
		case name == ".ONESHELL":
			mf.oneshell = true
		case name == ".DEFAULT":
			mf.rules[name] = append(mf.rules[name], &makeEntry{block: block})
		default:
			// A suffix rule, .c.o: or .c:, is the pattern rule %.o: %.c or
			// %: %.c. It is followed as one whatever .SUFFIXES says: that adds
			// findings, never takes one away.
			if suffix, ok := suffixRule(name); ok && len(pre) == 0 && len(ord) == 0 {
				mf.patterns = append(mf.patterns, suffix)
				suffix.block = block
			}
			mf.rules[name] = append(mf.rules[name], &makeEntry{prereqs: pre, orderOnly: ord, block: block})
			mf.goalCandidate(name)
		}
	}
	return block
}

// goalCandidate makes name the default goal if none is yet: the first
// target of a rule that does not start with a dot, unless it has a slash.
func (mf *makefile) goalCandidate(name string) {
	if mf.first != "" || mf.firstUnknown {
		return
	}
	if strings.HasPrefix(name, ".") && !strings.Contains(name, "/") {
		return
	}
	mf.first = name
}

// suffixRule reads a target as a suffix rule: .c.o is %.o: %.c, .c is
// %: %.c.
func suffixRule(name string) (*makePattern, bool) {
	if !strings.HasPrefix(name, ".") || makeSpecial[name] || strings.ContainsAny(name, "/%") {
		return nil, false
	}
	from, to, two := strings.Cut(name[1:], ".")
	if from == "" || two && (to == "" || strings.Contains(to, ".")) {
		return nil, false
	}
	if two {
		return &makePattern{target: "%." + to, prereqs: []string{"%." + from}}, true
	}
	return &makePattern{target: "%", prereqs: []string{"%." + from}}, true
}

// makeOp finds what a makefile line is: an assignment ('=') or a rule
// (':'), by the first = or : outside a variable reference. at is where its
// operator starts and n its length.
func makeOp(t string) (kind byte, at, n int) {
	depth := 0
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case c == '$' && i+1 < len(t) && (t[i+1] == '(' || t[i+1] == '{'):
			depth++
			i++
		case (c == ')' || c == '}') && depth > 0:
			depth--
		case depth > 0:
		case c == '=':
			if i > 0 && strings.IndexByte("+?!", t[i-1]) >= 0 {
				return '=', i - 1, 2
			}
			return '=', i, 1
		case c == ':':
			j := i
			for j < len(t) && t[j] == ':' {
				j++
			}
			if j < len(t) && t[j] == '=' {
				return '=', i, j - i + 1
			}
			// A drive letter in a Windows path, C:/x, is no rule.
			if i == 1 && j < len(t) && (t[j] == '/' || t[j] == '\\') {
				i = j - 1
				continue
			}
			return ':', i, j - i
		}
	}
	return 0, 0, 0
}

// topIndex is the index of the first c outside a variable reference, -1
// for none.
func topIndex(t string, c byte) int {
	depth := 0
	for i := 0; i < len(t); i++ {
		switch {
		case t[i] == '$' && i+1 < len(t) && (t[i+1] == '(' || t[i+1] == '{'):
			depth++
			i++
		case (t[i] == ')' || t[i] == '}') && depth > 0:
			depth--
		case depth == 0 && t[i] == c:
			return i
		}
	}
	return -1
}

// makeWords splits text at blanks outside variable references.
func makeWords(t string) []string {
	var out []string
	depth, start := 0, -1
	for i := 0; i <= len(t); i++ {
		if i == len(t) || depth == 0 && (t[i] == ' ' || t[i] == '\t') {
			if start >= 0 {
				out = append(out, t[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
		switch {
		case t[i] == '$' && i+1 < len(t) && (t[i+1] == '(' || t[i+1] == '{'):
			depth++
			i++
		case (t[i] == ')' || t[i] == '}') && depth > 0:
			depth--
		}
	}
	return out
}

// cutWord splits the first blank-separated word from the rest.
func cutWord(t string) (string, string) {
	i := strings.IndexAny(t, " \t")
	if i < 0 {
		return t, ""
	}
	return t[:i], strings.TrimSpace(t[i:])
}

func oddBackslashes(s string) bool {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// stripMakeComment cuts a makefile line at a # outside a variable
// reference that no backslash escapes.
func stripMakeComment(t string) string {
	depth := 0
	for i := 0; i < len(t); i++ {
		switch {
		case t[i] == '\\':
			i++
		case t[i] == '$' && i+1 < len(t) && (t[i+1] == '(' || t[i+1] == '{'):
			depth++
			i++
		case (t[i] == ')' || t[i] == '}') && depth > 0:
			depth--
		case depth == 0 && t[i] == '#':
			return t[:i]
		}
	}
	return t
}

// clip shortens a line for a note.
func clip(t string) string {
	if len(t) > 80 {
		return t[:77] + "..."
	}
	return t
}

// shellCalls are the commands $(shell ...) runs in makefile text.
func shellCalls(t string) []string {
	var out []string
	for i := 0; i < len(t); i++ {
		if t[i] != '$' || i+1 >= len(t) || t[i+1] != '(' && t[i+1] != '{' {
			continue
		}
		end := matchClose(t, i+1)
		if end < 0 {
			return out
		}
		inner := t[i+2 : end]
		if fn, arg := cutWord(inner); fn == "shell" {
			out = append(out, arg)
		} else {
			out = append(out, shellCalls(inner)...)
		}
		i = end
	}
	return out
}

// matchClose is the index of the ) or } closing the ( or { at open, -1
// when it is not closed.
func matchClose(t string, open int) int {
	o := t[open]
	c := byte(')')
	if o == '{' {
		c = '}'
	}
	depth := 0
	for i := open; i < len(t); i++ {
		switch t[i] {
		case o:
			depth++
		case c:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// matchPattern matches name to a pattern with one %, returning what the %
// stood for. A pattern with no slash matches a name's last part, the
// folder kept in the stem, as make does.
func matchPattern(pattern, name string) (string, bool) {
	pre, suf, ok := strings.Cut(pattern, "%")
	if !ok {
		return "", false
	}
	dir := ""
	if !strings.Contains(pattern, "/") {
		if i := strings.LastIndex(name, "/"); i >= 0 {
			dir, name = name[:i+1], name[i+1:]
		}
	}
	if len(name) < len(pre)+len(suf) || !strings.HasPrefix(name, pre) || !strings.HasSuffix(name, suf) {
		return "", false
	}
	return dir + name[len(pre):len(name)-len(suf)], true
}

// substStem puts stem for the % of each pattern; one with a folder in the
// stem gets it in front, as make does.
func substStem(patterns []string, stem string) []string {
	out := make([]string, 0, len(patterns))
	for _, p := range patterns {
		if !strings.Contains(p, "%") {
			out = append(out, p)
			continue
		}
		s, dir := stem, ""
		if !strings.Contains(p, "/") {
			if i := strings.LastIndex(stem, "/"); i >= 0 {
				dir, s = stem[:i+1], stem[i+1:]
			}
		}
		out = append(out, dir+strings.Replace(p, "%", s, 1))
	}
	return out
}

// makeRun is a make command being followed.
type makeRun struct {
	*scriptRun
	mf       *makefile
	dir      string
	dialects []string
	// vars are the variables make gives its recipes: those it sets, and
	// those the command line sets.
	vars map[string]*string
}

// shellDialects are the dialects make runs recipe lines in: its SHELL's,
// or what it uses with none set.
func (mr *makeRun) shellDialects(cmdline map[string]*string) []string {
	shell, set, unknown := mr.mf.shell, mr.mf.shellSet, mr.mf.shellUnknown
	if v, ok := cmdline["SHELL"]; ok {
		set, unknown = true, v == nil
		if v != nil {
			shell = *v
		}
	}
	if !set {
		if mr.b.env.OS == "windows" {
			return []string{Bash, Cmd}
		}
		return []string{Bash}
	}
	prog, _ := cutWord(strings.TrimSpace(shell))
	d := shellDialect(prog)
	switch {
	case unknown:
		mr.partial("its SHELL is only known when make runs")
	case d == "":
		mr.partial("its SHELL, " + prog + ", is no shell whose code is checked")
	default:
		return []string{d}
	}
	return shellDialects(mr.b.env.OS)
}

// makeAutos are the values of a recipe's automatic variables.
type makeAutos struct {
	target             string
	prereqs, orderOnly []string
	stem               string
	hasStem            bool
}

// value is an automatic variable's value: $@, $<, $^, $(@D) and the like.
// false for any other variable, or one only known when make runs.
func (a *makeAutos) value(name string) (string, bool) {
	if a == nil {
		return "", false
	}
	base, mod := name, byte(0)
	if len(name) == 2 && (name[1] == 'D' || name[1] == 'F') {
		base, mod = name[:1], name[1]
	}
	var items []string
	switch base {
	case "@":
		items = []string{a.target}
	case "<":
		items = a.prereqs[:min(1, len(a.prereqs))]
	case "^", "?":
		for _, p := range a.prereqs {
			if !slices.Contains(items, p) {
				items = append(items, p)
			}
		}
	case "+":
		items = a.prereqs
	case "|":
		items = a.orderOnly
	case "*":
		if !a.hasStem {
			return "", false
		}
		items = []string{a.stem}
	default:
		return "", false
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if strings.Contains(it, "$") {
			return "", false
		}
		switch mod {
		case 'D':
			it = path.Dir(it)
		case 'F':
			it = path.Base(it)
		}
		out = append(out, it)
	}
	return strings.Join(out, " "), true
}

// target follows a target: its prerequisites' recipes, then its own. top
// says make was told to make it; fromPattern that a pattern rule named it,
// to which a match-anything rule does not apply again, as with make.
func (mr *makeRun) target(name, label string, top, fromPattern bool) {
	if !mr.visit(name) {
		return
	}
	type job struct {
		block *makeBlock
		autos makeAutos
	}
	var jobs []job
	var prereqs, orderOnly []string
	entries := mr.mf.rules[name]
	hasRecipe := false
	at := make([]int, len(entries))
	for i, e := range entries {
		at[i] = len(prereqs)
		prereqs = append(prereqs, e.prereqs...)
		orderOnly = append(orderOnly, e.orderOnly...)
		if len(e.block.recipe) > 0 {
			hasRecipe = true
		}
	}
	for i, e := range entries {
		if len(e.block.recipe) > 0 {
			// $< is the first prerequisite of the rule with the recipe, and
			// $^ has every rule's: that rule's first.
			end := at[i] + len(e.prereqs)
			own := slices.Concat(e.prereqs, prereqs[:at[i]], prereqs[end:])
			jobs = append(jobs, job{e.block, makeAutos{name, own, orderOnly, e.stem, e.hasStem}})
		}
	}
	fromRule := map[string]bool{}
	if !hasRecipe && !mr.mf.phony[name] {
		// make looks for a pattern rule for a target no explicit rule gives
		// a recipe; it takes one, but which depends on the files there are,
		// so each that matches is followed.
		for _, p := range mr.mf.patterns {
			if p.target == "%" && fromPattern {
				continue
			}
			stem, ok := matchPattern(p.target, name)
			if !ok || len(p.block.recipe) == 0 {
				continue
			}
			pre, ord := substStem(p.prereqs, stem), substStem(p.orderOnly, stem)
			// $< is the pattern rule's first prerequisite, $^ all of them.
			jobs = append(jobs, job{p.block, makeAutos{name, slices.Concat(pre, prereqs), ord, stem, true}})
			for _, q := range slices.Concat(pre, ord) {
				if !slices.Contains(prereqs, q) && !slices.Contains(orderOnly, q) {
					fromRule[q] = true
				}
			}
			prereqs = slices.Concat(prereqs, pre)
			orderOnly = slices.Concat(orderOnly, ord)
		}
	}
	if len(entries) == 0 && len(jobs) == 0 {
		if top {
			mr.partial("its makefile has no rule for " + name)
		}
		return // a file
	}
	for _, p := range slices.Concat(prereqs, orderOnly) {
		if strings.Contains(p, "$") {
			mr.partial("a prerequisite of " + name + " is only known when make runs")
			continue
		}
		mr.target(p, mr.label(p), false, fromRule[p])
	}
	for _, j := range jobs {
		if mr.mf.oneshell {
			var lines []string
			for _, l := range j.block.recipe {
				lines = append(lines, strings.TrimLeft(l, "@-+ \t"))
			}
			mr.run(strings.Join(lines, "\n"), &j.autos, label)
			continue
		}
		for _, l := range j.block.recipe {
			mr.run(l, &j.autos, label)
		}
	}
}

// piece is part of a recipe line once make has expanded it: text, or a
// reference whose value is only known when make runs, standing in for it
// under a name of its own.
type piece struct {
	text  string
	name  string
	orig  string
	known bool
}

// run checks a recipe line, or code make runs while reading the makefile,
// as label names it.
func (mr *makeRun) run(line string, a *makeAutos, label string) {
	line = strings.TrimLeft(line, "@-+ \t")
	if strings.TrimSpace(line) == "" {
		return
	}
	var shells []string
	mr.runPieces(mr.expand(line, a, &shells), mr.dialects, mr.vars, label, mr.dir)
	for _, s := range shells {
		mr.run(s, a, label)
	}
}

// expand expands a recipe line as make does: $$ is $, automatic variables
// their values, $(MAKE) make. Any other reference stays a value only known
// when make runs; the code of a $(shell ...) in it is added to shells.
func (mr *makeRun) expand(t string, a *makeAutos, shells *[]string) []piece {
	var out []piece
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			out = append(out, piece{text: lit.String(), known: true})
			lit.Reset()
		}
	}
	opaque := func(orig string) {
		flush()
		out = append(out, piece{name: mr.b.opaqueName(), orig: orig})
	}
	for i := 0; i < len(t); i++ {
		if t[i] != '$' || i+1 >= len(t) {
			lit.WriteByte(t[i])
			continue
		}
		c := t[i+1]
		switch {
		case c == '$':
			lit.WriteByte('$')
			i++
		case c == '(' || c == '{':
			end := matchClose(t, i+1)
			if end < 0 {
				// make refuses a reference left open, and runs nothing.
				opaque(t[i:])
				return out
			}
			inner, ref := t[i+2:end], t[i:end+1]
			i = end
			fn, arg := cutWord(inner)
			switch {
			case fn == "shell":
				*shells = append(*shells, arg)
				opaque(ref)
				continue
			case fn == "eval" || fn == "file" || fn == "guile" || fn == "load":
				mr.partial("its makefile uses $(" + fn + " ...), which makes what runs only known when make runs")
			case inner == "MAKE" && !mr.mf.assigned["MAKE"]:
				lit.WriteString("make")
				continue
			}
			if v, ok := a.value(inner); ok {
				lit.WriteString(v)
				continue
			}
			// A reference inside may hold a $(shell ...) of its own.
			mr.expand(inner, a, shells)
			opaque(ref)
		default:
			i++
			if v, ok := a.value(string(c)); ok {
				lit.WriteString(v)
				continue
			}
			opaque(t[i-1 : i+1])
		}
	}
	flush()
	return out
}

// renderPieces writes an expanded line as shell code in a dialect, each
// value only known when make or just runs as a reference to a variable of
// its name, one the parser takes for a value only known at run time. The
// runner puts a value in before the shell reads the line, so one in single
// quotes is still a value: in sh it is put outside them for a moment.
// exact is false where the reference cannot be written so that the parser
// sees a value only known at run time (in PowerShell's single quotes, or
// after a backslash or backtick that would escape it): the code is still
// parsed, and the script left unresolved.
func renderPieces(pieces []piece, dialect string) (code string, exact bool) {
	var sb strings.Builder
	exact = true
	// ansi is sh's $'...', where a backslash escapes even a quote.
	single, double, ansi, escaped := false, false, false, false
	for _, p := range pieces {
		if p.known {
			for i := 0; i < len(p.text); i++ {
				c := p.text[i]
				switch {
				case escaped:
					escaped = false
				case dialect == Bash && c == '\\' && (!single || ansi), dialect == PowerShell && c == '`' && !single:
					escaped = true
				case dialect == Bash && c == '$' && !single && !double && i+1 < len(p.text) && p.text[i+1] == '\'':
					single, ansi = true, true
					i++
				case c == '\'' && !double && dialect != Cmd:
					single, ansi = !single, false
				case c == '"' && !single:
					double = !double
				}
			}
			sb.WriteString(p.text)
			continue
		}
		if p.name == "" {
			continue
		}
		switch {
		case dialect == Cmd:
			sb.WriteString("%" + p.name + "%")
			continue
		case escaped:
			exact, escaped = false, false
		case dialect == Bash && single:
			sb.WriteString(`'"${` + p.name + `}"'`)
			continue
		case single:
			exact = false
		}
		sb.WriteString("${" + p.name + "}")
	}
	return sb.String(), exact
}
