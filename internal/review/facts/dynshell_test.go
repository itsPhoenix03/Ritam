package facts

import (
	"encoding/base64"
	"slices"
	"testing"
	"unicode/utf16"
)

// TestShellFromAVariable: the code of $SHELL -c and %COMSPEC% /c is parsed,
// and the program stays indirect.
func TestShellFromAVariable(t *testing.T) {
	for _, tc := range []struct{ dialect, code, prog, want string }{
		{Bash, `$SHELL -c 'rm -rf ~'`, "rm", "delete:home"},
		{Cmd, `%COMSPEC% /c rd /s /q C:\Users\me`, "rd", "delete:home"},
		{PowerShell, `& $env:ComSpec /c rd /s /q C:\Users\me`, "rd", "delete:home"},
	} {
		env := linuxEnv()
		if tc.dialect != Bash {
			env = windowsEnv()
		}
		c := Shell(tc.dialect, tc.code, "", env)
		if p := find(c, tc.prog); p == nil || !slices.Contains(zones(p), tc.want) {
			t.Errorf("%q: programs %v, paths %v", tc.code, progs(c), c.Paths)
		}
		if !c.Commands[0].Indirect {
			t.Errorf("%q: the shell is no longer indirect", tc.code)
		}
	}
}

// TestCodeForAProgramFromAVariable: a variable set earlier still names the
// program, a program from a variable with no code option runs nothing that
// is parsed, and code that is only known at run time is dynamic.
func TestCodeForAProgramFromAVariable(t *testing.T) {
	c := Shell(Bash, `X=bash; $X -c 'rm -rf ~'`, "", linuxEnv())
	rms := 0
	for _, p := range progs(c) {
		if p == "rm" {
			rms++
		}
	}
	if rm := find(c, "rm"); rm == nil || !slices.Contains(zones(rm), "delete:home") || find(c, "bash") == nil || rms != 1 {
		t.Errorf("X=bash: programs %v", progs(c))
	}
	c = Shell(Bash, `$EDITOR file.txt`, "", linuxEnv())
	if len(c.Commands) != 1 || !c.Commands[0].Indirect || c.Commands[0].Inline != nil {
		t.Errorf("$EDITOR: %+v", c.Commands)
	}
	c = Shell(Bash, `$SHELL -c "$CMD"`, "", linuxEnv())
	if len(c.Commands) != 1 || c.Commands[0].Inline == nil || !c.Commands[0].Inline.Dynamic {
		t.Errorf("$SHELL -c \"$CMD\": %+v", c.Commands)
	}
	// bash's options are read as bash reads them, and -c with no code
	// after it runs nothing.
	if rm := find(Shell(Bash, `$SHELL -o pipefail -c 'rm -rf ~'`, "", linuxEnv()), "rm"); rm == nil ||
		!slices.Contains(zones(rm), "delete:home") {
		t.Errorf("-o pipefail -c: %+v", rm)
	}
	if c = Shell(Bash, `$SHELL -c`, "", linuxEnv()); len(c.Commands) != 1 || c.Commands[0].Inline != nil {
		t.Errorf("$SHELL -c alone: %+v", c.Commands)
	}
	// A program with a name is no shell from a variable.
	if c = Shell(Bash, `git -c user.name=x commit -m msg`, "", linuxEnv()); len(c.Commands) != 1 {
		t.Errorf("git -c: programs %v", progs(c))
	}
}

// TestPowerShellCodeForAProgramFromAVariable: -Command and -EncodedCommand
// in the spellings powershell.exe takes hand a program from a variable
// code, on Windows and in PowerShell on any machine. Elsewhere -e is read
// as other programs read it, and a script's own arguments are no options.
func TestPowerShellCodeForAProgramFromAVariable(t *testing.T) {
	const del = `Remove-Item -Recurse -Force C:\Users\me`
	for _, tc := range []struct {
		dialect, code string
		env           Env
	}{
		{Bash, `$X -Command '` + del + `'`, windowsEnv()},
		{PowerShell, `& $exe -Command '` + del + `'`, windowsEnv()},
		{PowerShell, `& $exe -CommandWithArgs '` + del + `'`, windowsEnv()},
		{PowerShell, `& $exe -EncodedCommand ` + utf16Base64(del), windowsEnv()},
		{PowerShell, `& $exe -ExecutionPolicy Bypass -Command '` + del + `'`, windowsEnv()},
		{PowerShell, `& $exe -Command 'Remove-Item -Recurse -Force /home/me'`, linuxEnv()},
	} {
		// Each reading that finds code is parsed, so look at every
		// Remove-Item: bash's reading of the same code deletes nothing.
		c := Shell(tc.dialect, tc.code, "", tc.env)
		if !slices.ContainsFunc(c.Commands, func(cmd *Command) bool {
			return cmd.Program == "remove-item" && slices.Contains(zones(cmd), "delete:home")
		}) {
			t.Errorf("%q: programs %v", tc.code, progs(c))
		}
	}
	for _, tc := range []struct {
		dialect, code string
		env           Env
	}{
		{Bash, `$NODE -e 'console.log(1)'`, linuxEnv()},
		{PowerShell, `& $exe build.ps1 -Command '` + del + `'`, windowsEnv()},
	} {
		if c := Shell(tc.dialect, tc.code, "", tc.env); len(c.Commands) != 1 || c.Commands[0].Inline != nil {
			t.Errorf("%q: %+v", tc.code, c.Commands)
		}
	}
}

// utf16Base64 encodes s as powershell.exe -EncodedCommand takes it.
func utf16Base64(s string) string {
	var b []byte
	for _, r := range utf16.Encode([]rune(s)) {
		b = append(b, byte(r), byte(r>>8))
	}
	return base64.StdEncoding.EncodeToString(b)
}
