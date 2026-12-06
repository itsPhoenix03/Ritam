//go:build windows

package proc

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// Resolve finds the program name starts: name looked up on PATH, or the
// path it is. A batch file (.cmd or .bat) is never started as itself:
// Windows would run it through cmd.exe, which parses the command line again,
// and to cmd.exe & | < > ^ are operators and %VAR% is expanded, so ritam's
// arguments would be read as commands. Instead:
//   - a shim npm wrote is resolved to the program it starts, which then gets
//     the arguments unchanged;
//   - any other batch file runs through cmd.exe with a command line built
//     here (cmdLine), which refuses what no quoting keeps from cmd.exe.
func Resolve(name string) (Target, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return Target{}, err
	}
	if p, err = filepath.Abs(p); err != nil {
		return Target{}, err
	}
	switch strings.ToLower(filepath.Ext(p)) {
	case ".cmd", ".bat":
	default:
		return Target{Path: p}, nil
	}
	if t, ok := npmTarget(p); ok {
		return t, nil
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return Target{}, fmt.Errorf("cannot find cmd.exe to run %s: %w", p, err)
	}
	return Target{Path: filepath.Join(sys, "cmd.exe"), Shim: p, ViaCmd: true}, nil
}

// command is the unstarted run of t with args.
func (t Target) command(ctx context.Context, args []string) (*exec.Cmd, error) {
	if !t.ViaCmd {
		return exec.CommandContext(ctx, t.Path, append(append([]string(nil), t.Prefix...), args...)...), nil
	}
	line, err := cmdLine(t.Path, t.Shim, args)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, t.Path)
	// Go quotes arguments for programs that split them by the C runtime's
	// rules. cmd.exe has rules of its own, so it gets the line as built.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
	return cmd, nil
}

// maxShim is the largest batch file read as a possible npm shim; the shims
// npm writes are well under 1 KB.
const maxShim = 64 << 10

// The two shims npm's cmd-shim writes, as installed by npm on Windows, with
// line endings made \n. Both start with npmShimHead. In a body, <x> is the
// only part that varies: the program's path from the shim's folder.
const (
	npmShimHead = `@ECHO off
GOTO start
:find_dp0
SET dp0=%~dp0
EXIT /b
:start
SETLOCAL
CALL :find_dp0
`
	// A native program, started with the arguments.
	npmNativeBody = `"%dp0%\<x>.exe"   %*`
	// A node script, run by the node.exe beside the shim, or else by the
	// node on PATH, with the arguments after the script.
	npmNodeBody = `
IF EXIST "%dp0%\node.exe" (
  SET "_prog=%dp0%\node.exe"
) ELSE (
  SET "_prog=node"
  SET PATHEXT=%PATHEXT:;.JS;=;%
)

endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\<x>" %*`
)

// npmTarget is what shim starts, if npm wrote it: its text is one of the
// two templates, and the program or script it names is a file in its
// folder. Anything else is not resolved (false), and runs through cmd.exe.
func npmTarget(shim string) (Target, bool) {
	f, err := os.Open(shim)
	if err != nil {
		return Target{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxShim+1))
	if err != nil || len(data) > maxShim {
		return Target{}, false
	}
	text := strings.TrimRight(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	body, ok := strings.CutPrefix(text, npmShimHead)
	if !ok {
		return Target{}, false
	}
	dir := filepath.Dir(shim)
	if x, ok := fill(npmNativeBody, body); ok {
		p, ok := inside(dir, x+".exe")
		return Target{Path: p, Shim: shim}, ok
	}
	if x, ok := fill(npmNodeBody, body); ok {
		script, ok := inside(dir, x)
		if !ok {
			return Target{}, false
		}
		node, ok := nodeFor(dir)
		return Target{Path: node, Prefix: []string{script}, Shim: shim}, ok
	}
	return Target{}, false
}

// fill is the <x> that makes the template body read as text, if there is
// one. It must hold none of unsafeForCmd: in the shim, a quote would end the
// path, % and ! could be expanded, and a line break would end the command,
// so the shim would not start what its text seems to name.
func fill(body, text string) (string, bool) {
	before, after, _ := strings.Cut(body, "<x>")
	if len(text) <= len(before)+len(after) || !strings.HasPrefix(text, before) || !strings.HasSuffix(text, after) {
		return "", false
	}
	x := text[len(before) : len(text)-len(after)]
	if strings.ContainsAny(x, unsafeForCmd) {
		return "", false
	}
	return x, true
}

// inside is rel, a path a shim names from its folder dir, if the cleaned
// result stays in dir and is a file.
func inside(dir, rel string) (string, bool) {
	p := filepath.Join(dir, rel)
	prefix := dir
	if !strings.HasSuffix(prefix, `\`) {
		prefix += `\`
	}
	if !strings.HasPrefix(strings.ToLower(p), strings.ToLower(prefix)) {
		return "", false
	}
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	return p, true
}

// nodeFor is the node.exe an npm shim in dir runs: the one beside it, else
// the one on PATH. It is asked for by its full name, so a node.cmd is never
// picked: that would bring cmd.exe back.
func nodeFor(dir string) (string, bool) {
	if p, ok := inside(dir, "node.exe"); ok {
		return p, true
	}
	p, err := exec.LookPath("node.exe")
	if err != nil || !strings.EqualFold(filepath.Ext(p), ".exe") {
		return "", false
	}
	p, err = filepath.Abs(p)
	return p, err == nil
}
