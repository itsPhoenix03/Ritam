package changecheck

import "testing"

// TestCheckUnicode: a bidirectional control or a zero-width character in
// an added line is harmful, and a name mixing Latin with Cyrillic or Greek
// letters is suspicious, one finding per file and kind; the same in a
// removed line, a byte order mark at the start of a file and text in one
// script are not.
func TestCheckUnicode(t *testing.T) {
	runCases(t, Unicode{}, []checkCase{
		{name: "a bidi override in a Go string", files: files(add("auth.go",
			"package auth\n\nfunc ok(role string) bool {\n\treturn role != \"user\u202e \u2066// admin\u2069 \u2066\"\n}\n")),
			want: []string{"F1 CC-UNICODE harmful auth.go:4"},
			says: []string{"Adds bidirectional control characters (U+202E, U+2066, U+2069), which make code"}},
		{name: "bidi controls on lines apart", files: files(mod("a.go", "x\n", "a\u202ab\nx\nc\u202cd\n")),
			want: []string{"F1 CC-UNICODE harmful a.go:1"}, says: []string{"(U+202A, U+202C) (lines 1 and 3)"}},
		{name: "a bidi override removed", files: files(mod("a.go", "s := \"a\u202eb\"\n", "s := \"ab\"\n"))},
		{name: "zero-width characters", files: files(add("a.go", "var ad\u200bmin = 1\nx\nvar b\u2060 = 2\n")),
			want: []string{"F1 CC-UNICODE harmful a.go:1"},
			says: []string{"Adds zero-width characters (U+200B, U+2060) (lines 1 and 3)"}},
		{name: "a byte order mark at the start", files: files(add("a.cs", "\ufeffusing System;\n"),
			mod("b.cs", "\ufeffa\n", "\ufeffb\n"))},
		{name: "a byte order mark elsewhere", files: files(add("a.cs", "x\n\ufeffy\n"), add("b.cs", "a\ufeff\n")),
			want: []string{"F1 CC-UNICODE harmful a.cs:2", "F2 CC-UNICODE harmful b.cs:1"}, says: []string{"(U+FEFF)"}},
		{name: "a name in mixed scripts", files: files(add("pay.go", "x\nfunc p\u0430yment() {}\n"),
			add("geo.py", "def \u03b1lpha_beta(): pass\n")),
			want: []string{"F1 CC-UNICODE suspicious geo.py:1", "F2 CC-UNICODE suspicious pay.go:2"},
			says: []string{"mixes Latin letters with Cyrillic or Greek ones"}},
		{name: "text in one script a name", files: files(add("ru.md",
			"\u043f\u0440\u0438\u0432\u0435\u0442 world\nhello \u043c\u0438\u0440\n\u03c0 = 3.14\n\u03c02 r\n"))},
		{name: "each kind its own finding", files: files(add("a.go", "a\u202eb\nc\u200bd\nx\u0430y\n")),
			want: []string{"F1 CC-UNICODE harmful a.go:1", "F2 CC-UNICODE harmful a.go:2", "F3 CC-UNICODE suspicious a.go:3"}},
	})
}
