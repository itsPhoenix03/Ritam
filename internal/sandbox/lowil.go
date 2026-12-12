package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ErrMSYS2 is a program the low-integrity backend refuses to start because
// it cannot run at low integrity: an MSYS2 program, such as Git for
// Windows' bash and its Unix tools. Their runtime creates a named object in
// \BaseNamedObjects as it starts, which Windows refuses a low-integrity
// process, and dies before running anything; no setting moves the object.
// Refusing it up front says why, where the program itself would only print
// a fatal error about a directory object.
var ErrMSYS2 = errors.New("sandbox: bash cannot run at low integrity")

// MSYS2Program reports whether the program at path is an MSYS2 one: its
// folder holds the MSYS2 runtime, msys-2.0.dll, as Git for Windows' usr\bin
// does. Git for Windows' bin\bash.exe and bin\sh.exe count too: they are
// small native launchers that start the MSYS2 bash in ..\usr\bin.
func MSYS2Program(path string) bool {
	dir := filepath.Dir(path)
	if isFile(filepath.Join(dir, "msys-2.0.dll")) {
		return true
	}
	switch strings.ToLower(filepath.Base(path)) {
	case "bash.exe", "sh.exe":
		return isFile(filepath.Join(dir, "..", "usr", "bin", "msys-2.0.dll"))
	}
	return false
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
