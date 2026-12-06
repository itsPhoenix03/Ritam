package proc

import (
	"os"
	"path/filepath"
	"strings"
)

// ResolveIn is Resolve for a program that is to run in dir. A relative path
// with a folder in it, such as bin/tool, is taken from dir, as exec takes
// it, not from this process's working folder; a bare name is still looked
// up on PATH.
func ResolveIn(dir, name string) (Target, error) {
	return Resolve(inDir(dir, name))
}

// inDir is name as a program run in dir finds it (see ResolveIn). A name
// with a volume (C:, \\server\share) or that starts at a root is left alone,
// which covers every absolute path.
func inDir(dir, name string) string {
	if dir == "" || name == "" || filepath.Base(name) == name ||
		filepath.VolumeName(name) != "" || os.IsPathSeparator(name[0]) {
		return name
	}
	return filepath.Join(dir, name)
}

// Target is what a Command's Name resolves to.
type Target struct {
	// Path is the program actually started.
	Path string
	// Prefix holds the arguments put before Command.Args: an npm shim's
	// script.
	Prefix []string
	// Shim is the .cmd or .bat file Name resolved to; "" if none.
	Shim string
	// ViaCmd says Path is cmd.exe, which is given a command line built here
	// to run Shim.
	ViaCmd bool
}

// unsafeForCmd are the characters cmd.exe acts on even inside double
// quotes, or that would end the quoting or the line: %VAR% is expanded in
// quotes, ! is too if the batch file turns delayed expansion on (/v:off
// covers only cmd.exe's own default), " ends the quoting, and CR, LF and NUL
// end the line.
const unsafeForCmd = "\"%!\r\n\x00"

// cmdLine is the command line for cmd.exe to run the batch file shim with
// args, each in double quotes, so & | < > ^ ( ) and spaces stay text. /d
// skips the AutoRun commands in the registry, and /s /c runs the rest with
// its outer quotes taken off. An argument, or the shim's path, holding one
// of unsafeForCmd is refused: no quoting keeps it from cmd.exe.
func cmdLine(cmdExe, shim string, args []string) (string, error) {
	if j := strings.IndexAny(shim, unsafeForCmd); j >= 0 {
		return "", &UnsafeArgError{Index: -1, Char: shim[j]}
	}
	var b strings.Builder
	b.WriteString(`"` + cmdExe + `" /d /v:off /s /c ""` + shim + `"`)
	for i, a := range args {
		if j := strings.IndexAny(a, unsafeForCmd); j >= 0 {
			return "", &UnsafeArgError{Index: i, Char: a[j]}
		}
		// Backslashes before the closing quote are doubled, so the
		// program's own parser does not read \" as a quote.
		n := len(a) - len(strings.TrimRight(a, `\`))
		b.WriteString(` "` + a + strings.Repeat(`\`, n) + `"`)
	}
	b.WriteString(`"`)
	return b.String(), nil
}
