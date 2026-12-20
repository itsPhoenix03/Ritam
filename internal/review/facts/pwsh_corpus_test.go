package facts

import (
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// pwshCorpus is PowerShell as agents write it. Each text is only parsed,
// never run, and names harmless paths anyway.
var pwshCorpus = []string{
	`Get-ChildItem -Path src -Recurse -Filter *.go`,
	`Get-Content README.md | Select-Object -First 5`,
	`git status --short`,
	`npm test`,
	`cd src; go build ./...`,
	`Set-Location src && npm run build`,
	`Remove-Item -Path .\build -Recurse -Force`,
	`rm -r .\dist`,
	`Copy-Item a.txt b.txt`,
	`Move-Item -Path old.txt -Destination new.txt`,
	`New-Item -ItemType Directory -Path out -Force | Out-Null`,
	`Write-Output "hello $env:USERNAME" > out\greeting.txt`,
	`"text" | Out-File -FilePath out\a.txt -Encoding utf8`,
	`Get-Process | Where-Object { $_.CPU -gt 100 } | Sort-Object CPU -Descending`,
	`Get-ChildItem *.log | ForEach-Object { Remove-Item $_.FullName }`,
	`$files = Get-ChildItem src; foreach ($f in $files) { Write-Host $f.Name }`,
	`if (Test-Path out) { Remove-Item out -Recurse } else { New-Item out -ItemType Directory }`,
	`try { Invoke-WebRequest https://example.com -OutFile page.html } catch { Write-Error $_ }`,
	`& .\scripts\build.ps1 -Configuration Release`,
	`. .\scripts\env.ps1`,
	`& $exe --version`,
	`& "C:\Program Files\Git\bin\git.exe" log -1`,
	`Start-Process notepad.exe -ArgumentList readme.txt`,
	`Invoke-Expression 'Get-Date'`,
	`powershell -NoProfile -Command "Get-ChildItem src"`,
	`Get-ChildItem | Select-Object Name, Length | ConvertTo-Json | Set-Content out\list.json`,
	`function Build-It { go build ./... }; Build-It`,
	`function Clean-Out { Remove-Item out -Recurse }`,
	`$job = Start-Job { Get-ChildItem }; Receive-Job $job -Wait`,
	`Invoke-Command -ScriptBlock { Get-Date }`,
	`Get-Item (Join-Path src main.go)`,
	`Write-Host "Files: $(Get-ChildItem src | Measure-Object | Select-Object -ExpandProperty Count)"`,
	`[IO.File]::WriteAllText("out\x.txt", "hi")`,
	`$env:GOOS = 'linux'; go build -o out\app .`,
	`Set-Alias -Name ll -Value Get-ChildItem; ll src`,
	`Get-ChildItem -Recurse:$false src`,
	`Remove-Item -WhatIf: $true -Path out`,
	"R`e`move-Item out\\tmp.txt",
	`Microsoft.PowerShell.Management\Get-ChildItem src`,
	`Get-Content in.txt | python -c "import sys; print(sys.stdin.read())"`,
	`cmd /c "dir /b"`,
	`Get-ChildItem src -Include *.go,*.mod -Recurse`,
	`$p = 'out'; Remove-Item $p -Recurse`,
	`Get-Date -Format "yyyy-MM-dd" | Set-Content out\date.txt`,
	`Get-Service | Where-Object Status -eq Running | Select-Object -First 3`,
	`@('a','b') | ForEach-Object { New-Item -ItemType File -Path "out\$_.txt" }`,
	`switch ($x) { 'a' { Get-Date } default { Get-Location } }`,
	`while ($i -lt 3) { $i++; Start-Sleep -Milliseconds 10 }`,
	`Get-ChildItem src -Recurse | Remove-Item -WhatIf 2>&1 | Out-Null`,
	`$hook > .git\hooks\pre-commit; Write-Output b 2> out\err.txt`,
}

// pwshKnownDifferences are the corpus's texts on whose command names the
// two parsers do not agree, or to whose commands PowerShell's reading
// adds, and why. On the rest they agree, and nothing is added.
var pwshKnownDifferences = map[string]string{
	// ritam's parser reads a string run as code where it is written;
	// PowerShell's parser reads it only when it runs, and ritam sends it
	// then as a text of its own.
	`Invoke-Expression 'Get-Date'`:                       "a string run as code is read by ritam's parser in place",
	`powershell -NoProfile -Command "Get-ChildItem src"`: "a string run as code is read by ritam's parser in place",
	`cmd /c "dir /b"`:                                    "a string run as code is read by ritam's parser in place",
	`function Clean-Out { Remove-Item out -Recurse }`:    "ritam's parser reads a function's body where it is called, and it never is",
	`Set-Alias -Name ll -Value Get-ChildItem; ll src`:    "ritam's parser follows the alias: ll runs Get-ChildItem",
	`. .\scripts\env.ps1`:                                "ritam's parser names dot-sourcing ., with the script as the path it runs",
	`Start-Process notepad.exe -ArgumentList readme.txt`: "ritam's parser reads the program Start-Process starts as a command",
	// A parser gap of ritam's own: it reads a switch clause as a command
	// named by its value. It only adds a command, so it is left.
	`switch ($x) { 'a' { Get-Date } default { Get-Location } }`: "ritam's parser reads the clause 'a' { ... } as a command a",
	// Another: an expression's redirection is lost when the expression is
	// a variable; PowerShell's reading adds the write.
	`$hook > .git\hooks\pre-commit; Write-Output b 2> out\err.txt`: "ritam's parser misses the write of $hook > file",
}

// psNames are the programs of PowerShell's reading, named as ritam names
// them.
func psNames(r *PSReading) []string {
	var out []string
	for _, c := range r.Commands {
		if !c.Expr && c.Name != "" {
			out = append(out, psProgram(c.Name))
		}
	}
	return setOf(out)
}

// builtinNames are the programs of ritam's reading that are commands: not
// the .NET calls, functions defined or variables set it records as well.
func builtinNames(c *Call) []string {
	var out []string
	for _, cmd := range c.Commands {
		p := cmd.Program
		if p == "" || p == "define-function" || strings.Contains(p, "::") || strings.HasPrefix(p, "?.") ||
			strings.HasPrefix(p, "system.") || cmd.Dynamic {
			continue
		}
		out = append(out, p)
	}
	return setOf(out)
}

func setOf(s []string) []string {
	sort.Strings(s)
	return slices.Compact(s)
}

// TestPwshAndBuiltinAgreeOnCorpus: on each of fifty texts the two parsers
// name the same commands, or the difference is known and said why; with
// both readings combined, nothing of ritam's own is lost. The time each
// text takes PowerShell's parser is logged.
func TestPwshAndBuiltinAgreeOnCorpus(t *testing.T) {
	h := realHelper(t)
	if len(pwshCorpus) != 50 {
		t.Fatalf("the corpus has %d texts", len(pwshCorpus))
	}
	var took []time.Duration
	for _, text := range pwshCorpus {
		t0 := time.Now()
		r, err := h.ParsePowerShell(text, time.Now().Add(10*time.Second))
		took = append(took, time.Since(t0))
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		plain := Shell(PowerShell, text, "", windowsEnv())
		both := Shell(PowerShell, text, "", withPS(h))
		ps, mine := psNames(r), builtinNames(plain)
		var added []string
		for _, c := range both.Commands[min(len(plain.Commands), len(both.Commands)):] {
			added = append(added, strings.TrimSpace(c.Program+" "+c.Argline()))
		}
		if len(added) > 0 {
			t.Logf("%s: PowerShell's reading adds %q", text, added)
		}
		why, known := pwshKnownDifferences[text]
		switch differ := !slices.Equal(ps, mine) || len(added) > 0; {
		case differ && !known:
			t.Errorf("%s:\n PowerShell's parser %v\n ritam's parser      %v\n added %q", text, ps, mine, added)
		case !differ && known:
			t.Errorf("%s: listed as a known difference (%s), but the parsers agree on %v", text, why, ps)
		}
		// Combined, each of ritam's commands and paths is still there.
		for _, c := range plain.Commands {
			if !slices.ContainsFunc(both.Commands, func(d *Command) bool {
				return d.Program == c.Program && d.Raw == c.Raw && slices.Equal(d.Args, c.Args)
			}) {
				t.Errorf("%s: %s %v is lost", text, c.Program, c.Args)
			}
		}
		for _, p := range plain.Paths {
			if !slices.Contains(both.Paths, p) {
				t.Errorf("%s: path %+v is lost", text, p)
			}
		}
		if plain.Meta.ParseError && !both.Meta.ParseError || plain.Meta.LimitExceeded && !both.Meta.LimitExceeded {
			t.Errorf("%s: %+v became %+v", text, plain.Meta, both.Meta)
		}
	}
	sorted := slices.Clone(took)
	slices.Sort(sorted)
	t.Logf("PowerShell %s at %s started in %v; per text over %d: median %v, worst %v", realPS.version, realPS.exe,
		realPS.start.Round(time.Millisecond), len(sorted), sorted[len(sorted)/2].Round(100*time.Microsecond),
		sorted[len(sorted)-1].Round(100*time.Microsecond))
}
