package changecheck

import "testing"

// TestCheckMarkers: a conflict marker in an added line is harmful, one
// finding per file naming each marker's line; ======= alone, a marker in
// a removed line and a line that only starts like one are not.
func TestCheckMarkers(t *testing.T) {
	conflict := "<<<<<<< HEAD\na := 1\n=======\na := 2\n>>>>>>> topic\n"
	runCases(t, Markers{}, []checkCase{
		{name: "a conflict left in", files: files(add("a.go", conflict)),
			want: []string{"F1 CC-MARKERS harmful a.go:1"},
			says: []string{"Adds merge conflict markers (lines 1, 3 and 5): a merge was left unresolved."}},
		{name: "a diff3 conflict, with CRLF", files: files(mod("b.txt", "x\r\n",
			"x\r\n<<<<<<<\r\na\r\n||||||| base\r\nb\r\n=======\r\nc\r\n>>>>>>>\r\n")),
			want: []string{"F1 CC-MARKERS harmful b.txt:2"}, says: []string{"(lines 2, 4, 6 and 8)"}},
		{name: "one marker", files: files(mod("c.go", "a\n", "a\n>>>>>>> topic\n")),
			want: []string{"F1 CC-MARKERS harmful c.go:2"}, says: []string{"Adds merge conflict markers: a merge"}},
		{name: "======= in a Markdown file", files: files(add("README.md", "Title\n=======\n\ntext\n"),
			mod("docs/a.rst", "x\n", "Heading\n=======\n"))},
		{name: "a conflict in a Markdown file", files: files(add("NOTES.md", conflict)),
			want: []string{"F1 CC-MARKERS harmful NOTES.md:1"}},
		{name: "markers removed", files: files(mod("a.go", conflict, "a := 1\n"))},
		{name: "lines that only start like markers", files: files(add("a.txt",
			"<<<<<<<< eight\n<<<<<<<x\n// <<<<<<< HEAD\n>>>>>>>>\n========\n= = =\n"))},
	})
}
