package changes

import (
	"bytes"
	"compress/gzip"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"ritam/internal/domain"
)

// applyPatch applies a unified diff to files, by path, the way patch -p1
// does, but strictly: every kept and removed line must be the file's, and
// every hunk must hold the lines its header counts. Lines that are not part
// of a file's diff are passed over, as both tools pass them over.
func applyPatch(t *testing.T, files map[string]string, patch string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for k, v := range files {
		out[k] = v
	}
	ls := strings.SplitAfter(patch, "\n")
	for i := 0; i < len(ls); {
		if !strings.HasPrefix(ls[i], "--- ") || i+1 >= len(ls) || !strings.HasPrefix(ls[i+1], "+++ ") {
			if strings.HasPrefix(ls[i], "@@") || strings.HasPrefix(ls[i], "+") || strings.HasPrefix(ls[i], "-") {
				t.Fatalf("a hunk line outside a file's diff: %q", ls[i])
			}
			i++
			continue
		}
		from, to := patchPath(t, ls[i][4:], "a/"), patchPath(t, ls[i+1][4:], "b/")
		i += 2
		var src []string
		if from != "" {
			old, ok := out[from]
			if !ok {
				t.Fatalf("the patch changes %s, which does not exist", from)
			}
			src = SplitLines([]byte(old))
		}
		var dst []string
		pos := 0
		for i < len(ls) && strings.HasPrefix(ls[i], "@@ ") {
			var a0, na, b0, nb int
			if _, err := fmtSscan(ls[i], &a0, &na, &b0, &nb); err != nil {
				t.Fatalf("hunk header %q: %v", ls[i], err)
			}
			start := a0 - 1
			if na == 0 {
				start = a0
			}
			if start < pos || start > len(src) || len(dst)+start-pos != max(b0-1, 0) && nb > 0 {
				t.Fatalf("hunk %q does not fit (at %d, %d lines out)", ls[i], pos, len(dst))
			}
			dst = append(dst, src[pos:start]...)
			pos = start
			i++
			seenA, seenB := 0, 0
			for i < len(ls) && seenA+seenB < na+nb || i < len(ls) && strings.HasPrefix(ls[i], `\ `) {
				l := ls[i]
				i++
				if strings.HasPrefix(l, `\ `) {
					continue
				}
				text := l[1:]
				if i < len(ls) && strings.HasPrefix(ls[i], `\ No newline at end of file`) {
					text = strings.TrimSuffix(text, "\n")
				}
				switch l[0] {
				case ' ', '-':
					if pos >= len(src) || src[pos] != text {
						t.Fatalf("%s: line %d is not %q:\n%s", from, pos+1, text, patch)
					}
					if l[0] == ' ' {
						dst = append(dst, text)
						seenB++
					}
					pos++
					seenA++
				case '+':
					dst = append(dst, text)
					seenB++
				default:
					t.Fatalf("a hunk line that is not kept, removed or added: %q", l)
				}
			}
			if seenA != na || seenB != nb {
				t.Fatalf("a hunk counts %d,%d lines and holds %d,%d", na, nb, seenA, seenB)
			}
		}
		dst = append(dst, src[pos:]...)
		switch {
		case to == "":
			if len(dst) != 0 {
				t.Fatalf("deleting %s leaves %q", from, dst)
			}
			delete(out, from)
		default:
			out[to] = strings.Join(dst, "")
		}
	}
	return out
}

// fmtSscan reads "@@ -a0,na +b0,nb @@".
func fmtSscan(header string, a0, na, b0, nb *int) (int, error) {
	f := strings.Fields(header)
	if len(f) < 4 || f[0] != "@@" || f[3] != "@@" {
		return 0, errors.New("not a hunk header")
	}
	read := func(s, sign string, at, n *int) error {
		s, ok := strings.CutPrefix(s, sign)
		l, c, ok2 := strings.Cut(s, ",")
		if !ok || !ok2 {
			return errors.New("a range without its count")
		}
		var err error
		if *at, err = strconv.Atoi(l); err == nil {
			*n, err = strconv.Atoi(c)
		}
		return err
	}
	if err := read(f[1], "-", a0, na); err != nil {
		return 0, err
	}
	return 4, read(f[2], "+", b0, nb)
}

// patchPath reads a header's file name: "" for /dev/null.
func patchPath(t *testing.T, s, prefix string) string {
	t.Helper()
	s = strings.TrimSuffix(s, "\n")
	if s == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		u, err := strconv.Unquote(s)
		if err != nil {
			t.Fatalf("name %s: %v", s, err)
		}
		s = u
	}
	p, ok := strings.CutPrefix(s, prefix)
	if !ok {
		t.Fatalf("name %q lacks %q", s, prefix)
	}
	return p
}

func hunks(a, b string) string {
	var w bytes.Buffer
	WriteHunks(&w, SplitLines([]byte(a)), SplitLines([]byte(b)))
	return w.String()
}

// TestUnifiedApplies: the hunks of thousands of random pairs of texts, with
// CRLF lines and files that do not end in a line break among them, turn
// the first into the second when applied strictly.
func TestUnifiedApplies(t *testing.T) {
	r := rand.New(rand.NewPCG(4, 2))
	pick := []string{"a\n", "b\n", "c\n", "d\r\n", "e\n", "\n"}
	text := func(n int) string {
		var s strings.Builder
		for range n {
			s.WriteString(pick[r.IntN(len(pick))])
		}
		if r.IntN(4) == 0 {
			s.WriteString("tail")
		}
		return s.String()
	}
	for i := range 3000 {
		a := text(r.IntN(40))
		var b string
		switch i % 3 {
		case 0:
			b = text(r.IntN(40))
		default:
			// A few edits to a, so hunks are apart and merge.
			ls := SplitLines([]byte(a))
			for range 1 + r.IntN(4) {
				at := r.IntN(len(ls) + 1)
				switch r.IntN(3) {
				case 0:
					ls = append(ls[:at], append([]string{pick[r.IntN(len(pick))]}, ls[at:]...)...)
				case 1:
					if at < len(ls) {
						ls = append(ls[:at], ls[at+1:]...)
					}
				default:
					if at < len(ls) {
						ls[at] = "x\n"
					}
				}
			}
			b = strings.Join(ls, "")
		}
		patch := "--- a/f\n+++ b/f\n" + hunks(a, b)
		if got := applyPatch(t, map[string]string{"f": a}, patch)["f"]; got != b {
			t.Fatalf("pair %d: %q to %q: the patch makes %q:\n%s", i, a, b, got, patch)
		}
	}
}

// TestUnifiedHunks: the headers count from 1, an empty side is named by the
// line before it, changes up to six lines apart share a hunk with three
// lines of context, and a last line without a break is marked.
func TestUnifiedHunks(t *testing.T) {
	for _, c := range []struct{ name, a, b, want string }{
		{"same", "a\nb\n", "a\nb\n", ""},
		{"into empty", "", "a\nb\n", "@@ -0,0 +1,2 @@\n+a\n+b\n"},
		{"to empty", "a\n", "", "@@ -1,1 +0,0 @@\n-a\n"},
		{"insert at start", "b\nc\n", "a\nb\nc\n", "@@ -1,2 +1,3 @@\n+a\n b\n c\n"},
		{"insert at end", "a\nb\nc\nd\ne\n", "a\nb\nc\nd\ne\nf\n", "@@ -3,3 +3,4 @@\n c\n d\n e\n+f\n"},
		{"no break", "a\nb", "a\nb\n", "@@ -1,2 +1,2 @@\n a\n-b\n\\ No newline at end of file\n+b\n"},
		{"crlf", "a\r\nb\n", "a\nb\n", "@@ -1,2 +1,2 @@\n-a\r\n+a\n b\n"},
		{"six apart: one hunk", "1\n2\n3\n4\n5\n6\n7\n8\n", "x\n2\n3\n4\n5\n6\n7\ny\n",
			"@@ -1,8 +1,8 @@\n-1\n+x\n 2\n 3\n 4\n 5\n 6\n 7\n-8\n+y\n"},
		{"seven apart: two hunks", "1\n2\n3\n4\n5\n6\n7\n8\n9\n", "x\n2\n3\n4\n5\n6\n7\n8\ny\n",
			"@@ -1,4 +1,4 @@\n-1\n+x\n 2\n 3\n 4\n@@ -6,4 +6,4 @@\n 6\n 7\n 8\n-9\n+y\n"},
	} {
		if got := hunks(c.a, c.b); got != c.want {
			t.Errorf("%s: got\n%q\nwant\n%q", c.name, got, c.want)
		}
	}
}

// patchEnv records one turn's changes to a workspace through a monitor and
// returns the change set, with the files before the turn.
func patchEnv(t *testing.T, tweak func(*MonitorOptions), before map[string]string, turn func(root string)) (*monitorEnv, *domain.ChangeSet) {
	t.Helper()
	e := newMonitorEnv(t, tweak)
	writeTree(t, e.root, before)
	ct := begin(t, e.mon, writing("TASK-001", "codex", "TURN-1"))
	turn(e.root)
	return e, end(t, ct)
}

// TestPatchOfAChangeSet: a change set's patch turns the text files as they
// were into the files as the turn left them, a rename as a deletion and an
// addition; what cannot be shown as lines is said in a line both tools
// pass over.
func TestPatchOfAChangeSet(t *testing.T) {
	big := strings.Repeat("l\n", 30)
	before := map[string]string{
		"edit.go": "package x\n\nfunc a() {}\n", "gone.txt": "bye\n", "old/name.txt": "moved\n",
		"crlf.txt": "one\r\ntwo\r\n", "pic.bin": "\x00\x01", "long.txt": big, "huge.txt": strings.Repeat("h", 200),
		".gitignore": "*.log\n", "build.log": "x\n", "tail.txt": "no break",
	}
	e, cs := patchEnv(t, func(o *MonitorOptions) { o.MaxDiffLines = 40; o.Scan.MaxFileBytes = 100 }, before, func(root string) {
		writeTree(t, root, map[string]string{
			"edit.go": "package x\n\nfunc a() {}\n\nfunc b() {}\n", "new/file.txt": "hello\n",
			"crlf.txt": "one\ntwo\n", "pic.bin": "\x00\x02", "long.txt": big + "more\n", "huge.txt": strings.Repeat("H", 200),
			"build.log": "y\n", "tail.txt": "no break\n", "sp ü.txt": "q\n",
		})
		removeFile(t, root, "gone.txt")
		if err := os.MkdirAll(filepath.Join(root, "new"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(root, "old", "name.txt"), filepath.Join(root, "new", "name.txt")); err != nil {
			t.Fatal(err)
		}
	})
	data, err := e.mon.Patch(cs)
	if err != nil {
		t.Fatal(err)
	}
	patch := string(data)
	text := map[string]string{}
	for _, p := range []string{"edit.go", "gone.txt", "old/name.txt", "tail.txt"} {
		text[p] = before[p]
	}
	got := applyPatch(t, text, patch)
	want := map[string]string{"edit.go": "package x\n\nfunc a() {}\n\nfunc b() {}\n", "new/file.txt": "hello\n",
		"new/name.txt": "moved\n", "tail.txt": "no break\n", "sp ü.txt": "q\n"}
	if len(got) != len(want) {
		t.Errorf("the patch leaves %v", got)
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s: the patch makes %q, not %q\n%s", p, got[p], w, patch)
		}
	}
	for _, line := range []string{
		"# codex changed ", "# old/name.txt: renamed to new/name.txt\n",
		"# crlf.txt: line endings changed (CRLF→LF)\n",
		"# Binary files a/pic.bin and b/pic.bin differ\n",
		"# long.txt: large file changed (old 30 lines, new 31 lines)\n",
		"# huge.txt: modify; no copy was kept (over changes.maxFileBytes)\n",
		"# build.log: modify; .gitignore ignores it, so no copy was kept\n",
		"--- /dev/null\n+++ b/sp ü.txt\n",
		"--- a/gone.txt\n+++ /dev/null\n",
	} {
		if !strings.Contains(patch, line) {
			t.Errorf("the patch lacks %q:\n%s", line, patch)
		}
	}
}

// TestPatchLineEndings: a file whose line breaks alone changed is one line,
// saying which way; one that also changed a line is diffed.
func TestPatchLineEndings(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{"a\r\nb\r\n", "a\nb\n", "CRLF→LF"},
		{"a\nb\n", "a\r\nb\r\n", "LF→CRLF"},
		{"a\r\nb\n", "a\nb\r\n", "mixed"},
	} {
		how, ok := lineEndingsOnly([]byte(c.a), []byte(c.b))
		if !ok || how != c.want {
			t.Errorf("%q to %q: %q %v, want %q", c.a, c.b, how, ok, c.want)
		}
	}
	for _, c := range [][2]string{{"a\r\nb\r\n", "a\nc\n"}, {"a\n", "a\n"}, {"a\n", "a"}} {
		if how, ok := lineEndingsOnly([]byte(c[0]), []byte(c[1])); ok {
			t.Errorf("%q to %q is not a change of line endings alone: %q", c[0], c[1], how)
		}
	}
}

// TestPatchRefusesWhatItCannotTrust: a kept copy that was damaged, and a
// change set whose files no longer match its hash, are errors, never a
// patch.
func TestPatchRefusesWhatItCannotTrust(t *testing.T) {
	e, cs := patchEnv(t, nil, map[string]string{"a.txt": "one\n"}, func(root string) {
		writeTree(t, root, map[string]string{"a.txt": "two\n"})
	})
	forged := cs.Clone()
	forged.Files[0].NewHash = HashOf([]byte("three\n"))
	if _, err := e.mon.Patch(forged); err == nil || !strings.Contains(err.Error(), "do not match its hash") {
		t.Errorf("a change set whose files were changed: %v", err)
	}
	name, err := blobName(cs.Files[0].OldHash)
	if err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(e.root, ".ritam", "blobs", filepath.FromSlash(name))
	if err := os.WriteFile(blob, gzipped(t, "not one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.mon.Patch(cs); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a damaged copy: %v", err)
	}
	var off *Monitor
	if _, err := off.Patch(cs); err == nil {
		t.Error("no monitor, no patch")
	}
}

// gzipped is s as a blob file holds it.
func gzipped(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestPatchNames: a name with a quote, a backslash or a control character
// is quoted as git quotes it; others are written as they are.
func TestPatchNames(t *testing.T) {
	for in, want := range map[string]string{
		"src/a b.go": "a/src/a b.go", "ü.txt": "a/ü.txt", `q"x`: `"a/q\"x"`, `b\s`: `"a/b\\s"`,
		"t\tab": `"a/t\tab"`, "n\nl": `"a/n\nl"`, "c\x01": `"a/c\001"`,
	} {
		if got := patchName("a/", in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}
