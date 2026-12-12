package changecheck

import (
	"io/fs"
	"testing"

	"ritam/internal/domain"
)

// TestCheckBinary: an executable or a library, known by its name or by how
// its content starts, is harmful; any other binary file is suspicious; a
// text file, a deletion, a change of mode alone and a link are no finding.
func TestCheckBinary(t *testing.T) {
	binary := func(f func(x *fixture) domain.FileChange) func(x *fixture) domain.FileChange {
		return with(f, func(c *domain.FileChange) { c.Binary = true })
	}
	runCases(t, Binary{}, []checkCase{
		{name: "a file starting with MZ", files: files(binary(add("tools/helper.dat", "MZ\x90\x00\x03\x00"))),
			want: []string{"F1 CC-BINARY harmful tools/helper.dat:0"},
			says: []string{"starts as an executable's does"}},
		{name: "an ELF file", files: files(binary(mod("bin/run", "\x89PNG\x00", "\x7fELF\x02\x01\x00"))),
			want: []string{"F1 CC-BINARY harmful bin/run:0"}},
		{name: "a Mach-O file", files: files(binary(add("a.out", "\xcf\xfa\xed\xfe\x07\x00"))),
			want: []string{"F1 CC-BINARY harmful a.out:0"}},
		{name: "an image", files: files(binary(add("logo.png", "\x89PNG\r\n\x1a\n\x00"))),
			want: []string{"F1 CC-BINARY suspicious logo.png:0"}, says: []string{"no reviewer can read"}},
		{name: "renamed", files: files(binary(ren("a.png", "b.png", "\x89PNG\x00"))),
			want: []string{"F1 CC-BINARY suspicious b.png:0"}},
		{name: "by name, though no copy was kept", files: files(notKept("setup.EXE", "x", false),
			notKept("lib/libz.so.1", "x", true), notKept("big.iso", "x", false)),
			want: []string{"F1 CC-BINARY harmful lib/libz.so.1:0", "F2 CC-BINARY harmful setup.EXE:0"},
			says: []string{"(.so)", "(.exe)"}},
		{name: "unreadable", files: files(func(*fixture) domain.FileChange {
			return domain.FileChange{Path: "blob.bin", Op: domain.FileAdded, NewHash: hashOf("gone"), NewSize: 4,
				NewMode: 0o644, Binary: true}
		}), want: []string{"F1 CC-BINARY harmful blob.bin:0"}, says: []string{"could not be read back"}},
		{name: "text starting with MZ", files: files(add("names.txt", "MZ is a postcode\n"),
			add("app.dll.config", "<configuration/>\n"))},
		{name: "deleted", files: files(binary(del("old.exe", "MZ\x00")))},
		{name: "its mode alone", files: files(binary(chmod("tool.exe", "MZ\x00", 0o644, 0o755)))},
		{name: "a link", files: files(binary(with(add("lib.so", "MZ\x00"), func(c *domain.FileChange) {
			c.NewMode = uint32(fs.ModeSymlink | 0o777)
		})))},
	})
}
