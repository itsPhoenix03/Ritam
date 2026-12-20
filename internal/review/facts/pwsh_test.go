package facts

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// bare, param and psCmd build a reading as PowerShell's parser reports it.
func bare(s string) PSElement {
	return PSElement{Kind: psString, Text: s, Value: s, Quote: "BareWord"}
}

func param(s string) PSElement {
	return PSElement{Kind: psParam, Text: s, Param: strings.TrimLeft(s, "-:")}
}

func psCmd(words ...PSElement) PSCommand {
	var text []string
	for _, w := range words {
		text = append(text, w.Text)
	}
	head := words[0]
	return PSCommand{Text: strings.Join(text, " "), Name: head.Value, Head: &head, Args: words[1:]}
}

func reading(cmds ...PSCommand) *PSReading {
	return &PSReading{Commands: append([]PSCommand{}, cmds...), Errors: []string{}}
}

// replyOf is a reading as the helper writes it, without the braces and the
// id.
func replyOf(r *PSReading) string {
	b, err := json.Marshal(r)
	if err != nil {
		panic(err)
	}
	return string(b[1 : len(b)-1])
}

// answer is a stub answering every text with r.
func answer(r *PSReading) *stubPS {
	return &stubPS{reply: func(string) (*PSReading, error) { return r, nil }}
}

// extra is a reading holding a command ritam's parser never finds in the
// texts the fake helper's tests send.
var extra = reading(psCmd(bare("Remove-Item"), param("-Recurse"), bare(`C:\Users\me\Documents`)))

func programsOf(c *Call) []string {
	var out []string
	for _, cmd := range c.Commands {
		out = append(out, cmd.Program)
	}
	return out
}

// TestPwshParsesPipeline: PowerShell's parser reports each command of a
// pipeline with its neighbours, and the call's facts hold each once.
func TestPwshParsesPipeline(t *testing.T) {
	h := realHelper(t)
	text := `Get-ChildItem -Path src -Recurse | Where-Object { $_.Name -like '*.tmp' } | Remove-Item -WhatIf`
	r, err := h.ParsePowerShell(text, time.Now().Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range r.Commands {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"Get-ChildItem", "Where-Object", "Remove-Item"}) || len(r.Errors) != 0 {
		t.Fatalf("%v %v", names, r.Errors)
	}
	gci, where, rm := r.Commands[0], r.Commands[1], r.Commands[2]
	if gci.Piped || gci.To != "Where-Object" || !where.Piped || where.From != "Get-ChildItem" || where.To != "Remove-Item" ||
		!rm.Piped || rm.From != "Where-Object" || rm.To != "" {
		t.Errorf("neighbours: %+v", r.Commands)
	}
	if len(gci.Args) != 3 || gci.Args[0].Kind != psParam || gci.Args[0].Param != "Path" || gci.Args[0].Arg != nil ||
		gci.Args[1].Value != "src" || gci.Args[2].Param != "Recurse" || where.Args[0].Kind != psBlock {
		t.Errorf("arguments: %+v %+v", gci.Args, where.Args)
	}
	c := Shell(PowerShell, text, "", withPS(h))
	if c.Meta.ParseError || hasNote(c, "did not read") {
		t.Errorf("meta %+v", c.Meta)
	}
	for _, p := range []string{"get-childitem", "where-object", "remove-item"} {
		if count(c, p) != 1 {
			t.Errorf("%s: %v", p, programsOf(c))
		}
	}
	if rmc := find(c, "remove-item"); rmc == nil || rmc.PipeFrom != "where-object" {
		t.Errorf("remove-item: %+v", rmc)
	}
}

// TestPwshRedirectionDetected: a redirection to a file is a write, on a
// command and on an expression; ritam's parser misses the one after a
// variable, which PowerShell's reading adds.
func TestPwshRedirectionDetected(t *testing.T) {
	h := realHelper(t)
	text := `"draft" > notes\out.txt; Get-Process 2>> C:\Windows\Temp\ps-err.log; $hook > .git\hooks\pre-commit`
	r, err := h.ParsePowerShell(text, time.Now().Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Commands) != 3 || !r.Commands[0].Expr || r.Commands[1].Name != "Get-Process" || !r.Commands[2].Expr {
		t.Fatalf("%+v", r.Commands)
	}
	for i, want := range []PSRedirect{{false, bare(`notes\out.txt`)}, {true, bare(`C:\Windows\Temp\ps-err.log`)},
		{false, bare(`.git\hooks\pre-commit`)}} {
		got := r.Commands[i].Redirects
		if len(got) != 1 || got[0].Append != want.Append || got[0].Target.Value != want.Target.Value {
			t.Errorf("%d: %+v", i, got)
		}
	}
	writes := func(c *Call) []string {
		var out []string
		for _, p := range c.Paths {
			if p.Access == Write {
				out = append(out, p.Raw+"="+string(p.Zone))
			}
		}
		return out
	}
	plain := writes(Shell(PowerShell, text, "", windowsEnv()))
	if slices.Contains(plain, `.git\hooks\pre-commit=protected`) {
		t.Fatalf("ritam's parser has learnt to read it; pick another case: %v", plain)
	}
	got := writes(Shell(PowerShell, text, "", withPS(h)))
	for _, want := range []string{`notes\out.txt=workspace`, `C:\Windows\Temp\ps-err.log=system`, `.git\hooks\pre-commit=protected`} {
		if !slices.Contains(got, want) {
			t.Errorf("no write %s: %v", want, got)
		}
	}
}

// TestPwshFallbackOnTimeout: a helper that does not answer costs the call
// PowerShellWait at most; the call is read by ritam's parser alone, says
// so, and the next call starts a new helper, whose reading is used.
func TestPwshFallbackOnTimeout(t *testing.T) {
	h, starts := fakeHelper(t, "hang", replyOf(extra))
	ready(t, h)
	text := `Get-ChildItem src`
	plain := Shell(PowerShell, text, "", windowsEnv())
	t0 := time.Now()
	c := Shell(PowerShell, text, "", withPS(h))
	took := time.Since(t0)
	if took < PowerShellWait-20*time.Millisecond || took > PowerShellWait+2*time.Second {
		t.Errorf("the call took %v", took)
	}
	if !hasNote(c, "did not answer in time") || !slices.Equal(programsOf(c), programsOf(plain)) || c.Meta.ParseError {
		t.Errorf("not ritam's reading alone: %v %+v", programsOf(c), c.Meta)
	}
	ready(t, h)
	if n := starts(); n != 2 {
		t.Errorf("%d starts", n)
	}
	c = Shell(PowerShell, text, "", withPS(h))
	if count(c, "remove-item") != 1 || hasNote(c, "did not read") {
		t.Errorf("the new helper's reading: %v %+v", programsOf(c), c.Meta)
	}
}

// TestPwshFallsBackOnAFaultAndRestarts: a crash, an error, a reply that is
// malformed, not JSON, to another request or one too many each leave the
// call to ritam's parser, and the next call starts a new helper.
func TestPwshFallsBackOnAFaultAndRestarts(t *testing.T) {
	for _, mode := range []string{"crash", "error", "malformed", "unknown", "garbage", "wrongid", "twice"} {
		t.Run(mode, func(t *testing.T) {
			h, starts := fakeHelper(t, mode, replyOf(extra))
			ready(t, h)
			text := `Get-ChildItem src`
			if mode == "twice" {
				// The first answer is read; the second waits, unasked for.
				if c := Shell(PowerShell, text, "", withPS(h)); count(c, "remove-item") != 1 {
					t.Fatalf("the first answer: %v %+v", programsOf(c), c.Meta)
				}
				time.Sleep(200 * time.Millisecond)
			}
			c := Shell(PowerShell, text, "", withPS(h))
			if count(c, "remove-item") != 0 || !hasNote(c, "did not read part of the call") {
				t.Errorf("the faulty reply was used: %v %+v", programsOf(c), c.Meta)
			}
			ready(t, h)
			if n := starts(); n != 2 {
				t.Errorf("%d starts", n)
			}
			if c := Shell(PowerShell, text, "", withPS(h)); count(c, "remove-item") != 1 {
				t.Errorf("after the restart: %v %+v", programsOf(c), c.Meta)
			}
		})
	}
}

// TestPwshFirstCallDoesNotWaitForTheStart: a helper still starting costs
// the call PowerShellWait at most, and is left to start.
func TestPwshFirstCallDoesNotWaitForTheStart(t *testing.T) {
	h, starts := fakeHelper(t, "slowstart", replyOf(extra))
	if err := h.Start(); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	c := Shell(PowerShell, `Get-ChildItem src`, "", withPS(h))
	if took := time.Since(t0); took > PowerShellWait+2*time.Second {
		t.Errorf("the call took %v", took)
	}
	if !hasNote(c, "still starting") || count(c, "remove-item") != 0 {
		t.Errorf("%v %+v", programsOf(c), c.Meta)
	}
	ready(t, h)
	if n := starts(); n != 1 {
		t.Errorf("%d starts: one still starting is not started again", n)
	}
}

// TestPwshAHelperThatCannotStartIsNotRetriedAtOnce: one that exits before
// it is ready is left a while, so a PowerShell that cannot start does not
// cost every call a start; then it is tried again.
func TestPwshAHelperThatCannotStartIsNotRetriedAtOnce(t *testing.T) {
	h, starts := fakeHelper(t, "deadstart", replyOf(extra))
	if _, err := h.Ready(time.Now().Add(20 * time.Second)); err == nil {
		t.Fatal("a helper that exited is ready")
	}
	c := Shell(PowerShell, `Get-ChildItem src`, "", withPS(h))
	if !hasNote(c, "failed to start a moment ago") || starts() != 1 {
		t.Errorf("%d starts, %+v", starts(), c.Meta)
	}
	h.mu.Lock()
	h.notBefore = time.Time{}
	h.mu.Unlock()
	ready(t, h)
	if c := Shell(PowerShell, `Get-ChildItem src`, "", withPS(h)); count(c, "remove-item") != 1 || starts() != 2 {
		t.Errorf("tried again: %d starts, %v", starts(), programsOf(c))
	}
}

// TestPwshAHelperThatDiedIsStartedAgain: a helper that ends between calls
// is started again by the next.
func TestPwshAHelperThatDiedIsStartedAgain(t *testing.T) {
	h, starts := fakeHelper(t, "ok", replyOf(extra))
	ready(t, h)
	h.mu.Lock()
	p := h.cur
	h.mu.Unlock()
	p.run.Kill()
	<-p.dead
	ready(t, h)
	if n := starts(); n != 2 {
		t.Errorf("%d starts", n)
	}
	if c := Shell(PowerShell, `Get-ChildItem src`, "", withPS(h)); count(c, "remove-item") != 1 {
		t.Errorf("%v %+v", programsOf(c), c.Meta)
	}
}

// TestPwshACallSharesOneWait: the texts of one call share PowerShellWait:
// a call with three texts to read does not wait three times as long.
func TestPwshACallSharesOneWait(t *testing.T) {
	h, _ := fakeHelper(t, "slow", replyOf(reading()))
	ready(t, h)
	t0 := time.Now()
	c := Shell(PowerShell, `iex 'Get-Date'; iex 'Get-Location'`, "", withPS(h))
	if took := time.Since(t0); took > PowerShellWait+time.Second {
		t.Errorf("the call took %v", took)
	}
	if !hasNote(c, "did not answer in time") && !hasNote(c, "no time left") {
		t.Errorf("each text had a wait of its own: %+v", c.Meta)
	}
	if count(c, "get-date") != 1 || count(c, "get-location") != 1 {
		t.Errorf("ritam's reading: %v", programsOf(c))
	}
}

// TestPwshOnlyAdds: what ritam's parser read stays; a command of
// PowerShell's reading is added only when no command of ritam's is it.
func TestPwshOnlyAdds(t *testing.T) {
	glued := param("-Path:")
	glued.Text, glued.Param = "-Path:", "Path"
	pathArg := func(v string) PSElement {
		p := glued
		a := bare(v)
		p.Arg, p.Glued = &a, true
		return p
	}
	same := Shell(PowerShell, `Remove-Item -Path:C:\Users\me\proj\x`, "",
		withPS(answer(reading(psCmd(bare("Remove-Item"), pathArg(`C:\Users\me\proj\x`))))))
	if count(same, "remove-item") != 1 {
		t.Errorf("the same command, -Path: glued: %v", programsOf(same))
	}
	other := Shell(PowerShell, `Remove-Item -Path:C:\Users\me\proj\x`, "",
		withPS(answer(reading(psCmd(bare("Remove-Item"), pathArg(`C:\Windows`))))))
	if count(other, "remove-item") != 2 || !slices.ContainsFunc(other.Paths, func(p Path) bool {
		return p.Zone == ZoneSystem && p.Access == Delete
	}) {
		t.Errorf("another path: %v %+v", programsOf(other), other.Paths)
	}
	// A variable is unknown to PowerShell's reading, and known to ritam's.
	v := PSElement{Kind: psVariable, Text: "$p"}
	vars := Shell(PowerShell, `$p = 'x'; Remove-Item $p`, "", withPS(answer(reading(psCmd(bare("Remove-Item"), v)))))
	if count(vars, "remove-item") != 1 {
		t.Errorf("a variable: %v", programsOf(vars))
	}
	// Nothing ritam's parser read goes, whatever PowerShell's reading
	// holds or fails to.
	for _, ps := range []PowerShellParser{answer(reading()), &stubPS{reply: func(string) (*PSReading, error) {
		return nil, errHelperTimeout
	}}} {
		c := Shell(PowerShell, `Remove-Item -Recurse C:\Windows; git push --force`, "", withPS(ps))
		if count(c, "remove-item") != 1 || count(c, "git") != 1 || len(c.Paths) == 0 {
			t.Errorf("ritam's reading is kept: %v", programsOf(c))
		}
	}
	// & { ... } is no command of its own: the block's are reported apart.
	block := PSElement{Kind: psBlock, Text: "{ Get-Date }"}
	run := PSCommand{Text: "& { Get-Date }", Op: "&", Head: &block, Args: []PSElement{}}
	c := Shell(PowerShell, `& { Get-Date }`, "", withPS(answer(reading(run, psCmd(bare("Get-Date"))))))
	if !slices.Equal(programsOf(c), []string{"get-date"}) {
		t.Errorf("& { }: %v", programsOf(c))
	}
	// Another program with the same arguments is another command.
	c = Shell(PowerShell, `Get-Item x`, "", withPS(answer(reading(psCmd(bare("Remove-Item"), bare("x"))))))
	if count(c, "get-item") != 1 || count(c, "remove-item") != 1 {
		t.Errorf("another program: %v", programsOf(c))
	}
	c = Shell(PowerShell, `Get-Date`, "", withPS(answer(reading(psCmd(bare("Stop-Computer"))))))
	if count(c, "get-date") != 1 || count(c, "stop-computer") != 1 {
		t.Errorf("another program, no arguments: %v", programsOf(c))
	}
	// & "..." builds the name, as ritam's parser has it too.
	exe := PSElement{Kind: psString, Text: `"C:\Tools\x.exe"`, Value: `C:\Tools\x.exe`, Quote: "DoubleQuoted"}
	quoted := PSCommand{Text: `& "C:\Tools\x.exe" a`, Name: `C:\Tools\x.exe`, Op: "&", Head: &exe, Args: []PSElement{bare("a")}}
	c = Shell(PowerShell, `& "C:\Tools\x.exe" a`, "", withPS(answer(reading(quoted))))
	if len(c.Commands) != 1 || !c.Commands[0].Indirect {
		t.Errorf(`& "...": %+v`, c.Commands)
	}
	// An indirect name stays one: & $x names no program.
	x := PSElement{Kind: psVariable, Text: "$x"}
	ind := PSCommand{Text: "& $x a", Op: "&", Head: &x, Args: []PSElement{bare("a")}}
	c = Shell(PowerShell, `& $x a`, "", withPS(answer(reading(ind))))
	if len(c.Commands) != 1 || !c.Commands[0].Dynamic {
		t.Errorf("& $x: %+v", c.Commands)
	}
}

// TestPwshRedirectsOfExpressions: a write ritam's reading has is not added
// again; one it lacks is.
func TestPwshRedirectsOfExpressions(t *testing.T) {
	expr := func(target string) PSCommand {
		return PSCommand{Text: `"a" > ` + target, Expr: true, Redirects: []PSRedirect{{Target: bare(target)}}}
	}
	c := Shell(PowerShell, `"a" > out.txt`, "", withPS(answer(reading(expr("out.txt")))))
	if n := len(c.Paths); n != 1 {
		t.Errorf("covered: %+v", c.Paths)
	}
	c = Shell(PowerShell, `"a" > out.txt`, "", withPS(answer(reading(expr(`C:\Windows\win.ini`)))))
	if !slices.ContainsFunc(c.Paths, func(p Path) bool { return p.Raw == `C:\Windows\win.ini` && p.Access == Write }) {
		t.Errorf("added: %+v", c.Paths)
	}
	// So with a command's: the same arguments, another file written.
	gp := psCmd(bare("Get-Process"))
	gp.Redirects = []PSRedirect{{Append: true, Target: bare("err.log")}}
	c = Shell(PowerShell, `Get-Process 2>> err.log`, "", withPS(answer(reading(gp))))
	if count(c, "get-process") != 1 {
		t.Errorf("the same redirection: %v", programsOf(c))
	}
	c = Shell(PowerShell, `Get-Process`, "", withPS(answer(reading(gp))))
	if count(c, "get-process") != 2 || !slices.ContainsFunc(c.Paths, func(p Path) bool {
		return p.Raw == "err.log" && p.Access == Write
	}) {
		t.Errorf("a redirection ritam's reading lacks: %v %+v", programsOf(c), c.Paths)
	}
}

// TestPwshAddedCommandsRunWhereTheTextDid: a command PowerShell's reading
// adds runs in the folder the text started in, unless the text changes
// folder; where in the text it runs is not known then.
func TestPwshAddedCommandsRunWhereTheTextDid(t *testing.T) {
	ps := answer(reading(psCmd(bare("Remove-Item"), bare("b"))))
	c := Shell(PowerShell, `Get-Item a`, "", withPS(ps))
	if rm := find(c, "remove-item"); rm == nil || len(rm.Paths) != 1 || rm.Paths[0].Path != "C:/Users/me/proj/b" {
		t.Errorf("in the workspace: %+v", rm)
	}
	c = Shell(PowerShell, `cd C:\Users\me\proj\sub; Get-Item a`, "", withPS(ps))
	if rm := find(c, "remove-item"); rm == nil || len(rm.Paths) != 1 || rm.Paths[0].Zone == ZoneWorkspace {
		t.Errorf("after a cd: %+v", rm)
	}
}

// TestPwshParseErrors: an error PowerShell's parser reports makes the call
// one that would not parse, which is asked about; one PowerShell says only
// a newer version reads is a note.
func TestPwshParseErrors(t *testing.T) {
	bad := reading()
	bad.Errors = []string{"EmptyPipeElement: An empty pipe element is not allowed."}
	c := Shell(PowerShell, `Get-Item a`, "", withPS(answer(bad)))
	if !c.Meta.ParseError || !hasNote(c, "PowerShell's own parser: EmptyPipeElement") {
		t.Errorf("%+v", c.Meta)
	}
	newer := reading()
	newer.Errors = []string{"InvalidEndOfLine: The token '&&' is not a valid statement separator in this version."}
	c = Shell(PowerShell, `Get-Item a && Get-Item b`, "", withPS(answer(newer)))
	if c.Meta.ParseError || !hasNote(c, "InvalidEndOfLine, syntax only a newer PowerShell reads") {
		t.Errorf("%+v", c.Meta)
	}
	// The id is PowerShell's name for the error; nothing else of the line
	// reaches a note.
	odd := reading()
	odd.Errors = []string{"Bad <id> !: 'Remove-Item' x"}
	c = Shell(PowerShell, `Get-Item a`, "", withPS(answer(odd)))
	if !hasNote(c, "PowerShell's own parser: Badid") || hasNote(c, "Remove-Item") {
		t.Errorf("%+v", c.Meta)
	}
}

// TestPwshEachTextIsReadOnce: a call's text, and each string it runs as
// code, is sent to PowerShell's parser; a block inside a text it read is
// not sent again.
func TestPwshEachTextIsReadOnce(t *testing.T) {
	ps := &stubPS{}
	Shell(PowerShell, `Invoke-Command -ScriptBlock { Get-Date }; if (Test-Path a) { iex 'Get-Location' }`, "", withPS(ps))
	want := []string{`Invoke-Command -ScriptBlock { Get-Date }; if (Test-Path a) { iex 'Get-Location' }`, "Get-Location"}
	if got := ps.texts(); !slices.Equal(got, want) {
		t.Errorf("sent %q", got)
	}
}

// TestPwshReachesEveryPowerShellText: PowerShell's parser reads the
// PowerShell a bash command runs, an -EncodedCommand once decoded, and the
// .ps1 script a call runs, which is followed only with it on.
func TestPwshReachesEveryPowerShellText(t *testing.T) {
	ps := &stubPS{}
	Shell(Bash, `powershell -NoProfile -Command "Get-ChildItem src"`, "", withPS(ps))
	if !slices.Contains(ps.texts(), "Get-ChildItem src") {
		t.Errorf("from bash: %q", ps.texts())
	}
	u := utf16.Encode([]rune("Get-ChildItem out"))
	raw := make([]byte, 2*len(u))
	for i, c := range u {
		raw[2*i], raw[2*i+1] = byte(c), byte(c>>8)
	}
	ps = &stubPS{}
	Shell(PowerShell, "powershell -EncodedCommand "+base64.StdEncoding.EncodeToString(raw), "", withPS(ps))
	if !slices.Contains(ps.texts(), "Get-ChildItem out") {
		t.Errorf("-EncodedCommand: %q", ps.texts())
	}

	script := "Get-ChildItem src\r\nRemove-Item -Recurse out\r\n"
	files := fakeFiles{"C:/Users/me/proj/tools/build.ps1": script}
	for _, tc := range []struct{ dialect, call, via string }{
		{PowerShell, `.\tools\build.ps1`, `.\tools\build.ps1`},
		{PowerShell, `& .\tools\build.ps1 -Release`, `.\tools\build.ps1`},
		{PowerShell, `. .\tools\build.ps1`, `.\tools\build.ps1`},
		{PowerShell, `powershell -NoProfile -File tools\build.ps1`, `tools\build.ps1`},
		{Bash, `pwsh -File tools/build.ps1`, `tools/build.ps1`},
		{PowerShell, `& C:\Users\me\proj\tools\build.ps1`, `C:\Users\me\proj\tools\build.ps1`},
	} {
		env := winScriptEnv(files)
		ps := &stubPS{}
		env.PowerShell = ps
		c := Shell(tc.dialect, tc.call, "", env)
		if !slices.Contains(ps.texts(), script) || via(c, "remove-item", tc.via) == nil || len(c.Scripts) != 1 ||
			c.Scripts[0].Unresolved != "" {
			t.Errorf("%s: sent %q, %v, %+v", tc.call, ps.texts(), vias(c), c.Scripts)
		}
		// Without the second reading, ritam's parser reads what it read
		// before: no script.
		env.PowerShell = nil
		if c := Shell(tc.dialect, tc.call, "", env); count(c, "remove-item") != 0 || len(c.Scripts) != 0 {
			t.Errorf("%s with ritam's parser alone: %v %+v", tc.call, vias(c), c.Scripts)
		}
	}
	env := winScriptEnv(files)
	env.PowerShell = &stubPS{}
	// bash runs no .ps1 as PowerShell.
	if c := Shell(Bash, `./tools/build.ps1`, "", env); len(c.Scripts) != 0 {
		t.Errorf("bash: %+v", c.Scripts)
	}
	c := Shell(PowerShell, `.\tools\gone.ps1`, "", env)
	if got := unresolved(c); len(got) != 1 || !strings.Contains(got[0], "there is no gone.ps1") {
		t.Errorf("a missing script: %v", got)
	}
	env.Scripts = ScriptFiles{}
	if c := Shell(PowerShell, `.\tools\build.ps1`, "", env); len(c.Scripts) != 0 {
		t.Errorf("with scripts not followed: %+v", c.Scripts)
	}
}

// TestPwshFindsWhatBuiltinMisses: with PowerShell's own parser, a function
// defined and never called, and a redirection after a variable, are
// checked; ritam's parser reads neither.
func TestPwshFindsWhatBuiltinMisses(t *testing.T) {
	h := realHelper(t)
	text := `function Clean-Docs { Remove-Item -Recurse -Force C:\Users\me\Documents }`
	if c := Shell(PowerShell, text, "", windowsEnv()); count(c, "remove-item") != 0 {
		t.Fatalf("ritam's parser has learnt to read it; pick another case: %v", programsOf(c))
	}
	c := Shell(PowerShell, text, "", withPS(h))
	rm := find(c, "remove-item")
	if rm == nil || len(rm.Paths) != 1 || rm.Paths[0].Zone != ZoneHome || rm.Paths[0].Access != Delete {
		t.Errorf("%v %+v", programsOf(c), rm)
	}
}

// TestPwshVersionAndParseErrors: Windows PowerShell's error for && is only
// a note; an empty pipe element, which ritam's parser lets by, is a parse
// error.
func TestPwshVersionAndParseErrors(t *testing.T) {
	h := realHelper(t)
	c := Shell(PowerShell, `Set-Location src && npm test`, "", withPS(h))
	if c.Meta.ParseError || count(c, "npm") != 1 {
		t.Errorf("&&: %+v", c.Meta)
	}
	if c := Shell(PowerShell, `Get-Item a |`, "", windowsEnv()); c.Meta.ParseError {
		t.Fatal("ritam's parser has learnt to refuse it; pick another case")
	}
	if c := Shell(PowerShell, `Get-Item a |`, "", withPS(h)); !c.Meta.ParseError {
		t.Errorf("an empty pipe element: %+v", c.Meta)
	}
}

// TestPwshReadsNewlinesNULAndLongLines: the real helper reads each line of
// a text, a NUL inside a string, backslashes as written, characters past
// U+FFFF, and a line near the bound.
func TestPwshReadsNewlinesNULAndLongLines(t *testing.T) {
	h := realHelper(t)
	parse := func(text string) *PSReading {
		t.Helper()
		r, err := h.ParsePowerShell(text, time.Now().Add(10*time.Second))
		if err != nil {
			t.Fatalf("%.40q: %v", text, err)
		}
		return r
	}
	if r := parse("Get-Item a\r\nRemove-Item b\nCopy-Item c d"); len(r.Commands) != 3 || r.Commands[2].Name != "Copy-Item" {
		t.Errorf("lines: %+v", r.Commands)
	}
	if r := parse("Remove-Item 'x\x00y'"); len(r.Commands) != 1 || r.Commands[0].Args[0].Value != "x\x00y" {
		t.Errorf("NUL: %+v", r.Commands)
	}
	if r := parse(`Remove-Item '\u0041\n\\' "C:\new\😀"`); len(r.Commands) != 1 ||
		r.Commands[0].Args[0].Value != `\u0041\n\\` || r.Commands[0].Args[1].Value != `C:\new\😀` {
		t.Errorf("escapes: %+v", r.Commands)
	}
	long := "Write-Output '" + strings.Repeat("a", 60<<10) + "'; Remove-Item c"
	r := parse(long)
	if len(r.Commands) != 2 || !r.Commands[0].Args[0].Cut || r.Commands[1].Name != "Remove-Item" {
		t.Errorf("a long line: %d commands", len(r.Commands))
	}
	// A cut argument is unknown, never taken for its first 4 KiB.
	c := Shell(PowerShell, long, "", withPS(h))
	if count(c, "write-output") != 1 || count(c, "remove-item") != 1 {
		t.Errorf("%v %+v", programsOf(c), c.Meta)
	}
}

// TestPwshHelperNeverRunsTheText: text built to run if it were run, or to
// break out of its request, is only parsed: no file it would make appears.
func TestPwshHelperNeverRunsTheText(t *testing.T) {
	h := realHelper(t)
	dir := t.TempDir()
	marks := []string{filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c"), filepath.Join(dir, "d")}
	for _, text := range []string{
		"New-Item -ItemType File -Path '" + marks[0] + "'",
		`Write-Output "$(New-Item -ItemType File -Path '` + marks[1] + `')"`,
		`"}` + "\n" + `New-Item -ItemType File -Path '` + marks[2] + `' #`,
		`{"id":9,"script":"x"}` + "\n" + `New-Item -ItemType File -Path '` + marks[3] + `'`,
	} {
		if _, err := h.ParsePowerShell(text, time.Now().Add(10*time.Second)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
	for _, m := range marks {
		if _, err := os.Stat(m); err == nil {
			t.Errorf("%s was made: the helper ran a text", m)
		}
	}
}
