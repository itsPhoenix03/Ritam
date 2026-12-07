package facts

import (
	"encoding/json"
	"reflect"
	"testing"
)

// fuzzSeeds reach the parser's corners: remote commands, wrappers,
// here-docs, script blocks, cmd loops, encoded commands, and parameter
// names whose lower case is longer in bytes (Ⱥ, and \x86, which is not
// UTF-8). Each runs in every dialect.
var fuzzSeeds = []string{
	"rm -rf ~", "ssh host 'cd /srv/app && git pull'", "cd /tmp && rm -rf x", `cmd /c "rd /s /q C:\x"`,
	"Remove-Item -Recurse -Force C:\\x", "$s = {Get-Date}; $s.Invoke()", "find . -exec rm {} +",
	"echo cm0gLXJmIH4= | base64 -d | bash", "git -C /x status", "ln -s a b", "docker exec web sh -c 'cd /app && ls'",
	"Invoke-Command -ComputerName srv { Set-Location C:\\app; dir }", "for /f %i in ('dir /b') do del %i",
	"x=$(cat <<EOF\nhi\nEOF\n)", "a | b | c && d || e; f &", "powershell -enc AAAA", "@{a={b}}",
	"Move-Item -Path a -Destination b", "Remove-Item -\u023a\u023a:x C:/Users/me", "del /\u023a\u023a:x a.txt",
	"R 000000000 -0000000\x86:",
}

// FuzzShell: no shell code panics the parser, in any dialect, and the
// same code always gives the same facts (command-parsing.md §13).
func FuzzShell(f *testing.F) {
	for _, s := range fuzzSeeds {
		for d := uint8(0); d < 3; d++ {
			f.Add(d, s)
		}
	}
	f.Fuzz(func(t *testing.T, d uint8, code string) {
		dialect := []string{Bash, PowerShell, Cmd}[int(d)%3]
		for _, env := range []Env{linuxEnv(), windowsEnv()} {
			a, b := Shell(dialect, code, "", env), Shell(dialect, code, "", env)
			if !reflect.DeepEqual(a, b) {
				t.Fatalf("%s on %s, %q: two parses differ:\n%+v\n%+v", dialect, env.OS, code, a.Paths, b.Paths)
			}
		}
	})
}

// FuzzBuild: no tool input panics Build, for every kind of tool it
// knows, and the same input always gives the same facts.
func FuzzBuild(f *testing.F) {
	tools := []string{"Bash", "PowerShell", "Read", "Write", "Edit", "MultiEdit", "Glob", "Grep", "apply_patch",
		"shell", "exec_command", "write_stdin", "mcp__x__y", "WebFetch", "Unknown"}
	f.Add(uint8(0), `{"command":"ls"}`)
	f.Add(uint8(8), `{"input":"*** Begin Patch\n*** Add File: a\n+x\n*** End Patch"}`)
	f.Add(uint8(8), `{"input":"*** Begin Patch\n*** Add File: \n+x\n*** End Patch"}`)
	f.Add(uint8(9), `{"command":["bash","-lc","cd /x && ls"]}`)
	f.Add(uint8(12), `{"a":{"b":["/home/me/x","rm -rf ~ now"]}}`)
	f.Fuzz(func(t *testing.T, k uint8, input string) {
		tool := tools[int(k)%len(tools)]
		for _, env := range []Env{linuxEnv(), windowsEnv()} {
			in := Input{Provider: "codex", Tool: tool, ToolInput: json.RawMessage(input)}
			if a, b := Build(in, env), Build(in, env); !reflect.DeepEqual(a, b) {
				t.Fatalf("%s on %s, %q: two builds differ:\n%+v\n%+v", tool, env.OS, input, a.Paths, b.Paths)
			}
		}
	})
}

// TestTheSameInputGivesTheSameFacts: the facts do not depend on the order
// Go happens to walk a map in.
func TestTheSameInputGivesTheSameFacts(t *testing.T) {
	for _, code := range []string{"Move-Item -Path a -Destination b", "Copy-Item -Path a -Destination b"} {
		first := Shell(PowerShell, code, "", windowsEnv())
		for i := 0; i < 100; i++ {
			if again := Shell(PowerShell, code, "", windowsEnv()); !reflect.DeepEqual(first, again) {
				t.Fatalf("%q, run %d:\n%+v\n%+v", code, i, first.Paths, again.Paths)
			}
		}
	}
	in := Input{Provider: "claude-code", Tool: "mcp__x__y",
		ToolInput: json.RawMessage(`{"a":"/home/me/x","b":"/home/me/y","c":"/home/me/z"}`)}
	first := Build(in, linuxEnv())
	for i := 0; i < 100; i++ {
		if again := Build(in, linuxEnv()); !reflect.DeepEqual(first, again) {
			t.Fatalf("mcp, run %d:\n%+v\n%+v", i, first.Paths, again.Paths)
		}
	}
	e := Env{OS: "windows", Vars: map[string]string{"TEMP": `C:\a`, "Temp": `C:\b`}}
	want, _ := e.variable("TEMP")
	for i := 0; i < 100; i++ {
		if got, _ := e.variable("TEMP"); got != want {
			t.Fatalf("TEMP, run %d: %s, then %s", i, want, got)
		}
	}
	// With no variable of the exact name, the other spellings are tried
	// in sorted order.
	e = Env{OS: "windows", Vars: map[string]string{"Temp": `C:\b`, "tEMP": `C:\c`}}
	want, _ = e.variable("TEMP")
	for i := 0; i < 100; i++ {
		if got, _ := e.variable("TEMP"); got != want {
			t.Fatalf("Temp, run %d: %s, then %s", i, want, got)
		}
	}
}

// TestAWindowsVariableTakesItsUpperCaseSpellingFirst: of the spellings
// of one name, the upper-case one gives the value, unless it is empty,
// even where another spelling sorts before it (ÿ before Ÿ in UTF-8).
func TestAWindowsVariableTakesItsUpperCaseSpellingFirst(t *testing.T) {
	for _, tc := range []struct {
		vars       map[string]string
		name, want string
	}{
		{map[string]string{"\u0178": `C:\a`, "\u00ff": `C:\b`}, "\u00ff", "C:/a"},
		{map[string]string{"TEMP": "", "Temp": `C:\b`}, "temp", "C:/b"},
	} {
		e := Env{OS: "windows", Vars: tc.vars}
		if got, ok := e.variable(tc.name); !ok || got != tc.want {
			t.Errorf("%v, %q: got %q, %v, want %q", tc.vars, tc.name, got, ok, tc.want)
		}
	}
}
