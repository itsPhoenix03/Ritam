//go:build windows

package proc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The shims npm's cmd-shim writes, copied from ones npm installed on
// Windows (opencode.cmd for a native program, pnpm.cmd for a node script),
// with <x> for the part that varies; writeShim gives them npm's \r\n line
// endings. They are kept apart from the templates in resolve_windows.go, so
// a slip in either shows here.
const (
	nativeShimText = `@ECHO off
GOTO start
:find_dp0
SET dp0=%~dp0
EXIT /b
:start
SETLOCAL
CALL :find_dp0
"%dp0%\<x>.exe"   %*
`
	nodeShimText = `@ECHO off
GOTO start
:find_dp0
SET dp0=%~dp0
EXIT /b
:start
SETLOCAL
CALL :find_dp0

IF EXIST "%dp0%\node.exe" (
  SET "_prog=%dp0%\node.exe"
) ELSE (
  SET "_prog=node"
  SET PATHEXT=%PATHEXT:;.JS;=;%
)

endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\<x>" %*
`
	// npm's own npm.cmd, as Node's installer puts it in place.
	npmCmdText = `:: Created by npm, please don't edit manually.
@ECHO OFF

SETLOCAL

SET "NODE_EXE=%~dp0\node.exe"
IF NOT EXIST "%NODE_EXE%" (
  SET "NODE_EXE=node"
)

SET "NPM_CLI_JS=%~dp0\node_modules\npm\bin\npm-cli.js"
FOR /F "delims=" %%F IN ('CALL "%NODE_EXE%" "%NPM_CLI_JS%" prefix -g') DO (
  SET "NPM_PREFIX_NPM_CLI_JS=%%F\node_modules\npm\bin\npm-cli.js"
)
IF EXIST "%NPM_PREFIX_NPM_CLI_JS%" (
  SET "NPM_CLI_JS=%NPM_PREFIX_NPM_CLI_JS%"
)

"%NODE_EXE%" "%NPM_CLI_JS%" %*
`
)

// writeShim writes text, with x for <x>, to path with \r\n line endings.
func writeShim(t *testing.T, path, text, x string) string {
	t.Helper()
	text = strings.ReplaceAll(strings.ReplaceAll(text, "<x>", x), "\n", "\r\n")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// touch makes an empty file, folders included.
func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// viaCmd is the target of a batch file left to cmd.exe.
func viaCmd(t *testing.T, shim string) Target {
	t.Helper()
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	return Target{Path: filepath.Join(sys, "cmd.exe"), Shim: shim, ViaCmd: true}
}

func checkTarget(t *testing.T, what, name string, want Target) {
	t.Helper()
	if got, err := Resolve(name); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %+v, %v\nwant %+v", what, got, err, want)
	}
}

func TestResolveReadsTheNpmNativeShim(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "node_modules", "fake-cli", "bin", "fake.exe")
	touch(t, exe)
	shim := writeShim(t, filepath.Join(dir, "fake.cmd"), nativeShimText, `node_modules\fake-cli\bin\fake`)
	checkTarget(t, "by path", shim, Target{Path: exe, Shim: shim})
	t.Setenv("PATH", dir)
	checkTarget(t, "by name on PATH", "fake", Target{Path: exe, Shim: shim})
	upper := writeShim(t, filepath.Join(dir, "LOUD.CMD"), nativeShimText, `node_modules\fake-cli\bin\fake`)
	checkTarget(t, "an upper-case extension", upper, Target{Path: exe, Shim: upper})
	// A shim whose program is not there is left to cmd.exe, which says so;
	// so is one with a folder in its program's place.
	gone := writeShim(t, filepath.Join(dir, "gone.cmd"), nativeShimText, `node_modules\gone\gone`)
	checkTarget(t, "a missing program", gone, viaCmd(t, gone))
	if err := os.MkdirAll(filepath.Join(dir, "node_modules", "odd", "prog.exe"), 0o700); err != nil {
		t.Fatal(err)
	}
	folder := writeShim(t, filepath.Join(dir, "folder.cmd"), nativeShimText, `node_modules\odd\prog`)
	checkTarget(t, "a folder in the program's place", folder, viaCmd(t, folder))
}

func TestResolveReadsTheNpmNodeShim(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "node_modules", "fake-cli", "cli.js")
	touch(t, script)
	shim := writeShim(t, filepath.Join(dir, "fake.cmd"), nodeShimText, `node_modules\fake-cli\cli.js`)
	onPath := t.TempDir()
	t.Setenv("PATH", onPath)
	// cmd.exe would look further for node than ritam does (the current
	// folder, a node.cmd), so with no node.exe the shim is left to it.
	checkTarget(t, "no node.exe", shim, viaCmd(t, shim))
	touch(t, filepath.Join(onPath, "node.cmd"))
	checkTarget(t, "only a node.cmd on PATH", shim, viaCmd(t, shim))
	pathNode := filepath.Join(onPath, "node.exe")
	touch(t, pathNode)
	checkTarget(t, "node.exe on PATH", shim, Target{Path: pathNode, Prefix: []string{script}, Shim: shim})
	besideNode := filepath.Join(dir, "node.exe")
	touch(t, besideNode)
	checkTarget(t, "node.exe beside the shim", shim, Target{Path: besideNode, Prefix: []string{script}, Shim: shim})
}

func TestResolveFallsBackForOtherShims(t *testing.T) {
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "node.exe"))
	touch(t, filepath.Join(dir, "node_modules", "npm", "bin", "npm-cli.js"))
	touch(t, filepath.Join(dir, "real.exe"))
	touch(t, filepath.Join(dir, "100%.exe"))
	for _, s := range []struct{ name, text, x string }{
		{"npm.cmd", npmCmdText, ""},
		{"hand.bat", "@echo off\n\"" + filepath.Join(dir, "real.exe") + "\" %*\n", ""},
		// The template, but the path holds a % that cmd.exe would expand.
		{"percent.cmd", nativeShimText, "100%"},
		// The template, followed by enough blank lines to be too long to
		// be one that npm wrote.
		{"long.cmd", nativeShimText + strings.Repeat("\n", maxShim), "real"},
		// The template with a line of its own added.
		{"edited.cmd", strings.Replace(nativeShimText, "SETLOCAL\n", "SETLOCAL\nSET X=1\n", 1), "real"},
	} {
		shim := writeShim(t, filepath.Join(dir, s.name), s.text, s.x)
		checkTarget(t, s.name, shim, viaCmd(t, shim))
	}
	// Without its oddity, the same shim is resolved: the cases above fall
	// back for the reason they name.
	plain := writeShim(t, filepath.Join(dir, "plain.cmd"), nativeShimText, "real")
	checkTarget(t, "the plain template", plain, Target{Path: filepath.Join(dir, "real.exe"), Shim: plain})
}

func TestResolveRejectsAShimPointingOutsideItsFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "npm")
	touch(t, filepath.Join(root, "x.exe"))
	touch(t, filepath.Join(root, "cli.js"))
	touch(t, filepath.Join(root, "npm2", "x.exe"))
	touch(t, filepath.Join(dir, "node.exe"))
	for _, shim := range []string{
		writeShim(t, filepath.Join(dir, "up.cmd"), nativeShimText, `..\x`),
		writeShim(t, filepath.Join(dir, "script.cmd"), nodeShimText, `..\cli.js`),
		// A folder whose name starts with the shim folder's is not in it.
		writeShim(t, filepath.Join(dir, "sibling.cmd"), nativeShimText, `..\npm2\x`),
	} {
		checkTarget(t, filepath.Base(shim), shim, viaCmd(t, shim))
	}
}

// runArgv runs name with args, Env telling the helper to print what it got.
func runArgv(t *testing.T, name string, args []string) []string {
	t.Helper()
	res, err := Run(context.Background(), Command{Name: name, Args: args, Env: helperEnvFor("argv"), Timeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("%v (%+v)", err, res)
	}
	var got []string
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("%v: %q", err, res.Stdout)
	}
	return got
}

// TestTheFallbackPassesArgumentsUnchanged: through cmd.exe, with the command
// line built here, what cmd.exe treats as operators stays text.
func TestTheFallbackPassesArgumentsUnchanged(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	shim := filepath.Join(t.TempDir(), "hand.cmd")
	if err := os.WriteFile(shim, []byte("@\""+exe+"\" %*\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"a&b", "c|d", "<e>", "^f", "(g)", "h i", `j\`, ""}
	if got := runArgv(t, shim, args); !reflect.DeepEqual(got, args) {
		t.Errorf("sent %q, got %q", args, got)
	}
}

// TestAnUnsafeArgumentIsRefusedBeforeAnythingRuns: an argument cmd.exe
// would rewrite is refused, and the batch file never runs.
func TestAnUnsafeArgumentIsRefusedBeforeAnythingRuns(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	shim := filepath.Join(dir, "hand.cmd")
	if err := os.WriteFile(shim, []byte("@echo ran>\""+ran+"\"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Run(context.Background(), Command{Name: shim, Args: []string{"fine", "50%"}, Timeout: 30 * time.Second})
	var ue *UnsafeArgError
	if res != nil || !errors.As(err, &ue) || ue.Index != 1 || ue.Char != '%' {
		t.Fatalf("want argument 1 refused for its %%, got %+v, %v", res, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the batch file ran")
	}
	if _, err := Run(context.Background(), Command{Name: shim, Args: []string{"fine"}, Timeout: 30 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Error("with safe arguments the batch file runs, so the check above means something")
	}
}

// TestAnNpmNativeShimStartsItsProgramDirectly: cmd.exe would refuse the
// quote, expand %PATH%, and run what follows the &; the program gets them
// all unchanged.
func TestAnNpmNativeShimStartsItsProgramDirectly(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	copyFile(t, exe, filepath.Join(dir, "fake.exe"))
	shim := writeShim(t, filepath.Join(dir, "fake.cmd"), nativeShimText, "fake")
	args := []string{`say "hi"`, "%PATH%", "!x!", "a & b"}
	if got := runArgv(t, shim, args); !reflect.DeepEqual(got, args) {
		t.Errorf("sent %q, got %q", args, got)
	}
}

// TestAnNpmNodeShimStartsNodeWithItsScript: node (here a stand-in that
// prints what it got) receives the script, then the arguments unchanged.
func TestAnNpmNodeShimStartsNodeWithItsScript(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	copyFile(t, exe, filepath.Join(dir, "node.exe"))
	script := filepath.Join(dir, "node_modules", "fake-cli", "cli.js")
	touch(t, script)
	shim := writeShim(t, filepath.Join(dir, "fake.cmd"), nodeShimText, `node_modules\fake-cli\cli.js`)
	args := []string{"a & b", "%PATH%"}
	want := append([]string{script}, args...)
	if got := runArgv(t, shim, args); !reflect.DeepEqual(got, want) {
		t.Errorf("want %q, got %q", want, got)
	}
}
