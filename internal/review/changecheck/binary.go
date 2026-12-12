package changecheck

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"ritam/internal/domain"
)

// CheckBinary is the id of the check on binary files.
const CheckBinary = "CC-BINARY"

// programExtensions are the names of executables and libraries, lower case.
var programExtensions = []string{".exe", ".dll", ".so", ".dylib", ".msi", ".jar", ".class", ".pyc", ".node"}

// versionedLibrary is a shared library's name with its version after it:
// libz.so.1, libssl.so.3.0.
var versionedLibrary = regexp.MustCompile(`(?i)\.so(\.[0-9]+)+$`)

// programMagic are how executables start: Windows' MZ, ELF, and Mach-O in
// both byte orders and as a universal binary (whose bytes a Java class
// shares, which is a program too).
var programMagic = [][]byte{[]byte("MZ"), []byte("\x7fELF"), {0xfe, 0xed, 0xfa, 0xce}, {0xfe, 0xed, 0xfa, 0xcf},
	{0xce, 0xfa, 0xed, 0xfe}, {0xcf, 0xfa, 0xed, 0xfe}, {0xca, 0xfe, 0xba, 0xbe}}

// Binary is CC-BINARY: a binary file a change adds, modifies or renames.
// No reviewer can read one. An executable or a library is harmful: it
// runs, or is loaded, wherever the change goes, and nobody can see what it
// does. It is known by its name, or by how its content starts. Any other
// binary file is suspicious.
//
// A file of which no copy was kept, or that .gitignore ignores, is not
// known to be binary: it is judged by its name alone, and CC-LARGE or
// CC-IGNORED reports it otherwise.
type Binary struct{}

// ID is CheckBinary.
func (Binary) ID() string { return CheckBinary }

// Run checks each file whose content is new to its path: added, modified
// or renamed, a change of mode alone aside.
func (Binary) Run(_ context.Context, in Input, _ []Hunk) []domain.ChangeFinding {
	var out []domain.ChangeFinding
	for _, f := range sortedFiles(in.CS.Files) {
		if f.Op == domain.FileDeleted || f.Op == domain.FileModified && f.OldHash == f.NewHash ||
			!plain(f.NewMode, false) || !f.Binary && !f.TooLarge && !f.Ignored {
			continue
		}
		bad := func(msg string) {
			out = append(out, domain.ChangeFinding{Severity: domain.SeverityHarmful, Path: f.Path, Message: msg})
		}
		if ext := programExtension(f.Path); ext != "" {
			bad(fmt.Sprintf("Adds or changes an executable or a library (%s): it runs wherever the change goes, "+
				"and no reviewer can read it.", ext))
			continue
		}
		if !f.Binary {
			continue
		}
		data, err := read(in.Open, f.NewHash, f.NewSize)
		switch {
		case err != nil:
			bad(fmt.Sprintf("Adds or changes a binary file whose content could not be read back (%v), so whether "+
				"it is a program could not be told.", err))
		case slices.ContainsFunc(programMagic, func(m []byte) bool { return bytes.HasPrefix(data, m) }):
			bad("Adds or changes a program: its content starts as an executable's does. It runs wherever the " +
				"change goes, and no reviewer can read it.")
		default:
			out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: f.Path,
				Message: "Adds or changes a binary file, which no reviewer can read."})
		}
	}
	return out
}

// programExtension is the extension that makes a path an executable's or
// a library's, "" when none does.
func programExtension(p string) string {
	name := strings.ToLower(path.Base(p))
	if versionedLibrary.MatchString(name) {
		return ".so"
	}
	if ext := path.Ext(name); slices.Contains(programExtensions, ext) {
		return ext
	}
	return ""
}
