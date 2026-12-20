package facts

import (
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
)

// The second reading of PowerShell. With Env.PowerShell set, each piece of
// PowerShell text the parser meets is read twice: by ritam's own parser,
// exactly as without it, and by PowerShell's (see PowerShellHelper). The
// two readings are combined so that the stricter wins:
//
//   - everything ritam's parser found stays, whatever PowerShell's found;
//   - a command PowerShell's parser found that no command of ritam's
//     reading of the same text matches is added, with its paths, URLs and
//     the code it runs, and checked like any other;
//   - a parse error PowerShell's parser reports is the call's parse error,
//     unless PowerShell says the syntax is only read by a newer version;
//   - a text PowerShell's parser could not read in time, or at all, is read
//     by ritam's parser alone.
//
// So the second reading can add findings, never take one away: the rules
// check each command, path and URL on its own.

// psSecond is the second reading's state for one call.
type psSecond struct {
	// deadline is when the call stops waiting for PowerShell's parser: set
	// at its first text, shared by the rest.
	deadline time.Time
	// parts are the texts of the blocks and groups inside a text PowerShell's
	// parser read: its reading holds their commands already, so ritam's
	// parser, which parses each on its own, does not send them again.
	parts map[string]bool
}

// psAsk has PowerShell's parser read src, when the call has one and src is
// a text of its own: a call's command, a string run as code, a decoded
// command, a script's text. It returns nil when there is no reading, with
// a note saying why when it failed.
func (b *builder) psAsk(src string) *PSReading {
	ps := b.env.PowerShell
	if ps == nil || b.ps.parts[src] || strings.TrimSpace(src) == "" {
		return nil
	}
	if b.ps.deadline.IsZero() {
		b.ps.deadline = time.Now().Add(PowerShellWait)
	}
	r, err := ps.ParsePowerShell(src, b.ps.deadline)
	if err != nil {
		if !errors.Is(err, ErrNoPowerShell) && !errors.Is(err, ErrHelperClosed) {
			b.note("PowerShell's own parser did not read part of the call (" + psWhy(err) +
				"); ritam's parser read it alone")
		}
		return nil
	}
	return r
}

// psWhy says why the helper gave no reading, in the helper's own words
// only: an error may quote what the helper wrote, which is not shown.
func psWhy(err error) string {
	for _, known := range []error{errHelperTimeout, errHelperNoTime, errHelperBusy, errHelperStarting,
		errHelperTooLong, errHelperWaiting, errHelperExited} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "it failed"
}

// psRegister records the blocks and groups of a text PowerShell's parser
// read, at every depth, as parts of it.
func (b *builder) psRegister(toks []psTok, depth int) {
	if depth > maxDepth {
		return
	}
	for _, t := range toks {
		switch t.kind {
		case tBlock, tParen, tSub, tArray, tHash:
			if b.ps.parts == nil {
				b.ps.parts = map[string]bool{}
			}
			if b.ps.parts[t.inner] {
				continue
			}
			b.ps.parts[t.inner] = true
			inner, _ := psLex(t.inner)
			b.psRegister(inner, depth+1)
		}
	}
}

// psCwdPrograms change the folder the commands after them run in.
var psCwdPrograms = map[string]bool{"set-location": true, "push-location": true, "pop-location": true,
	"cd": true, "chdir": true, "pushd": true, "popd": true}

// psMerge adds what PowerShell's reading r of a text holds and ritam's
// reading of it, the call's commands from start on, does not. st is the
// text's state after ritam's parser read it, cwd the folder it started in.
func (b *builder) psMerge(r *PSReading, start int, cwd string, st *sh) {
	mine := slices.Clone(b.call.Commands[start:])
	for _, e := range r.Errors {
		id, msg, _ := strings.Cut(e, ": ")
		id = psErrorID(id)
		// Windows PowerShell says so of && and ||, which PowerShell 7 reads:
		// the agent's PowerShell may well be the newer one, and ritam's
		// reading of the text stands.
		if strings.Contains(msg, "in this version") {
			b.note("PowerShell's own parser: " + id + ", syntax only a newer PowerShell reads")
			continue
		}
		b.parseError("PowerShell's own parser: " + id)
	}
	if r.Cut {
		b.note("PowerShell's own parser's reading of part of the call was cut short at its bounds")
	}
	// Variables are taken as unknown in PowerShell's reading: its commands
	// are not placed among ritam's, so the value a variable had when one ran
	// is not known.
	vars := map[string]*string{}
	for k := range st.vars {
		vars[k] = nil
	}
	base := sh{dialect: PowerShell, cwd: cwd, root: st.root, vars: vars, aliases: maps.Clone(st.aliases),
		depth: st.depth, remote: st.remote, via: st.via, scriptDepth: st.scriptDepth}
	// The commands are first made in a scratch call, to compare with ritam's
	// reading; what they would add there is not this call's.
	env := b.env
	env.PowerShell, env.Scripts = nil, ScriptFiles{}
	scratch := &builder{env: env, call: &Call{Kind: b.call.Kind, OS: b.call.OS}}
	var add []*rawCmd
	moved := false
	for _, c := range mine {
		moved = moved || psCwdPrograms[c.Program]
	}
	for i := range r.Commands {
		hc := &r.Commands[i]
		ss := base
		ss.vars = cloneVars(vars)
		rc, ok := psRawCmd(hc, &psParser{b: scratch, st: &ss})
		if !ok {
			continue
		}
		if hc.Expr {
			if !psRedirectsCovered(rc, mine) {
				add = append(add, rc)
			}
			continue
		}
		cmds := scratch.command(rc, &ss, nil)
		if len(cmds) == 0 {
			continue
		}
		moved = moved || psCwdPrograms[cmds[0].Program]
		if !psCovered(cmds[0], mine) {
			add = append(add, rc)
		}
	}
	// A command added runs in the folder the text started in, unless the
	// text changes folder: where in it the command runs is then not known.
	if moved {
		base.cwd = ""
	}
	for _, rc := range add {
		ss := base
		ss.vars = cloneVars(vars)
		b.command(rc, &ss, nil)
	}
}

// psErrorID keeps a parse error's id to its letters and digits: it is
// PowerShell's name for the error, never the text's.
func psErrorID(id string) string {
	id = strings.Map(func(r rune) rune {
		if r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, id)
	if len(id) > 60 {
		id = id[:60]
	}
	if id == "" {
		id = "an error"
	}
	return id
}

// psCovered reports whether one of ritam's commands is the command c of
// PowerShell's reading: the same program, named the same way, with the
// same arguments and paths. An argument PowerShell's reading has as only
// known at run time matches any: ritam's parser follows variables and the
// pipeline's items, which PowerShell's reading does not, so it knows at
// least as much. A command run on another machine has no paths here.
func psCovered(c *Command, mine []*Command) bool {
	for _, m := range mine {
		if m.Program != c.Program || m.Dynamic != c.Dynamic || m.Indirect != c.Indirect || len(m.Args) != len(c.Args) {
			continue
		}
		same := true
		for i, a := range c.Args {
			if !a.Dynamic && (m.Args[i].Dynamic || m.Args[i].Value != a.Value) {
				same = false
				break
			}
		}
		if same && (m.Remote || psPathsWithin(c.Paths, m.Paths)) {
			return true
		}
	}
	return false
}

// psPathsWithin reports whether each path of ps is in qs, as written and
// with the same access. One only known at run time is left out, as an
// argument is: ritam's reading knows what the pipeline feeds a command,
// PowerShell's reading of the text does not.
func psPathsWithin(ps, qs []Path) bool {
	for _, p := range ps {
		if !p.Dynamic && !slices.ContainsFunc(qs, func(q Path) bool { return q.Raw == p.Raw && q.Access == p.Access }) {
			return false
		}
	}
	return true
}

// psRedirectsCovered reports whether ritam's reading writes each file an
// expression's output is redirected to: "text" > file is a command to
// ritam's parser, a value to PowerShell's.
func psRedirectsCovered(rc *rawCmd, mine []*Command) bool {
	for _, r := range rc.redirs {
		hit := false
		for _, m := range mine {
			if m.Remote || slices.ContainsFunc(m.Paths, func(q Path) bool { return q.Raw == r.target.raw && q.Access == Write }) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

// psRawCmd makes the command PowerShell's parser reported into the words
// ritam's parser would have made of it, through p, whose state has every
// variable unknown. ok is false for a command that runs a script block,
// & { ... }: the block's commands are reported on their own.
func psRawCmd(hc *PSCommand, p *psParser) (*rawCmd, bool) {
	rc := &rawCmd{raw: hc.Text, piped: hc.Piped}
	if hc.From != "" {
		rc.pipeFrom = psProgram(hc.From)
	}
	for i := range hc.Redirects {
		r := &hc.Redirects[i]
		ws := psWords(&r.Target, p)
		if len(ws) == 0 {
			continue
		}
		op := ">"
		if r.Append {
			op = ">>"
		}
		rc.redirs = append(rc.redirs, redirect{op: op, target: ws[0]})
	}
	if hc.Expr {
		return rc, len(rc.redirs) > 0
	}
	if hc.Head.Kind == psBlock {
		return nil, false
	}
	rc.words = psWords(hc.Head, p)
	for i := range hc.Args {
		rc.words = append(rc.words, psWords(&hc.Args[i], p)...)
	}
	if len(rc.words) == 0 {
		return nil, false
	}
	// As ritam's parser does: . before a script dot-sources it, and & or .
	// before anything but a bare or single-quoted name builds the name.
	if hc.Op == "." && psDotSourced(rc.words[0]) {
		rc.words = append([]word{lit(".")}, rc.words...)
	}
	if hc.Op != "" && !(hc.Head.Kind == psString && (hc.Head.Quote == "BareWord" || strings.HasPrefix(hc.Head.Quote, "SingleQuoted"))) {
		rc.words[0].varEnd = len(rc.words[0].value)
	}
	return rc, true
}

// psProgram names a command as ritam's parser does: curl is
// Invoke-WebRequest, Microsoft.PowerShell.Management\Remove-Item is
// remove-item.
func psProgram(name string) string {
	n, dir := programName(name, PowerShell)
	if dir == "" {
		if a, ok := psAliases[strings.ToLower(name)]; ok {
			n = a
		}
	}
	return n
}

// psWords makes one element of PowerShell's reading into words: one, or
// one per item of an array (a, b), the items after the first marked as
// ritam's parser marks them. Text cut at the helper's bound is unknown.
func psWords(e *PSElement, p *psParser) []word {
	unknown := word{value: e.Text, raw: e.Text, dynamic: true, varEnd: len(e.Text)}
	if e.Cut {
		return []word{unknown}
	}
	switch e.Kind {
	case psString:
		if e.Quote != "BareWord" {
			return []word{{value: e.Value, raw: e.Text, prefix: e.Value, quoted: true, varEnd: -1}}
		}
		v := psDashed(e.Value)
		return []word{{value: v, raw: e.Text, prefix: v, varEnd: -1,
			glob: strings.ContainsAny(v, "*?[") && !strings.HasPrefix(v, "-")}}
	case psConstant:
		return []word{lit(e.Text)}
	case psBlock:
		// The block's commands are in the reading on their own.
		return []word{{value: e.Text, raw: e.Text, prefix: e.Text, varEnd: -1}}
	case psVariable, psExpandable:
		if e.Splatted {
			return []word{unknown}
		}
		w, ok := psTextWord(e.Text, p)
		if !ok {
			return []word{unknown}
		}
		return []word{w}
	case psArray:
		var out []word
		for i := range e.Items {
			ws := psWords(&e.Items[i], p)
			if len(out) > 0 && len(ws) > 0 {
				ws[0].listNext = true
			}
			out = append(out, ws...)
		}
		return out
	case psParam:
		name := unbacktick(psDashed(e.Text), false)
		w := word{value: name, raw: e.Text, prefix: name, varEnd: -1}
		if e.Arg == nil {
			return []word{w}
		}
		arg := psWords(e.Arg, p)
		if !e.Glued || len(arg) == 0 {
			return append([]word{w}, arg...)
		}
		// -Path:x is one word to ritam's parser, as it is written.
		p.join(&w, arg[0])
		return append([]word{w}, arg[1:]...)
	}
	return []word{unknown}
}

// psTextWord reads one element's text as ritam's parser reads a word: a
// variable, or a string with variables or $(...) in it.
func psTextWord(text string, p *psParser) (word, bool) {
	toks, ok := psLex(text)
	if !ok || len(toks) == 0 {
		return word{}, false
	}
	w := p.word(toks[0])
	for _, t := range toks[1:] {
		switch {
		case !t.glued:
			return word{}, false
		case t.kind == tMember:
			w.value += t.text
			w.raw += t.text
		default:
			p.join(&w, p.word(t))
		}
	}
	w.raw = text
	return w, true
}

// followPS1 checks the .ps1 scripts a PowerShell command runs, .\build.ps1
// or powershell -File build.ps1, as the scripts npm, make and just run are
// checked: read from the workspace when the call is made, each line parsed
// as the call's own, unresolved when they cannot be read whole. It does so
// only with the second reading on, so that ritam's parser alone reads what
// it read before.
func (b *builder) followPS1(c *Command, st *sh) {
	if b.env.PowerShell == nil || !b.env.followsScripts() || st.remote || c.Dynamic {
		return
	}
	if c.Dialect != PowerShell && c.Program != "powershell" && c.Program != "pwsh" {
		return
	}
	var seen []string
	for _, p := range c.Paths {
		if p.Access != Exec || p.Dynamic || p.Glob || !strings.HasSuffix(strings.ToLower(p.Path), ".ps1") ||
			slices.Contains(seen, p.Path) {
			continue
		}
		seen = append(seen, p.Path)
		f := b.begin(st, p.Raw)
		if f == nil {
			continue
		}
		data, missing, ok := f.read(p.Path)
		switch {
		case !ok:
		case missing:
			f.partial("there is no " + path.Base(p.Path))
		default:
			// A script runs in the caller's folder, not its own.
			f.parseLine(lineSet{code: map[string]string{PowerShell: string(data)}}, f.label(""), st.cwd)
		}
	}
}
