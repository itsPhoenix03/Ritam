package changes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/domain"
)

// writeTree writes files, by slash path relative to root.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func scan(t *testing.T, root string, o ScanOptions) *Manifest {
	t.Helper()
	m, err := Scan(context.Background(), root, o)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func paths(m *Manifest) []string { return slices.Sorted(maps.Keys(m.Entries)) }

// ageTree sets back the times of every file under root by an hour, as
// files written well before a snapshot have them: a snapshot reads a file
// written just before it again, since its time could not tell a later
// write in the same clock tick (racyWindow), so a test of hashes reused
// writes its files first and then ages them.
func ageTree(t *testing.T, root string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		return os.Chtimes(path, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// countHashes counts the files each snapshot reads, through the test hook.
func countHashes(t *testing.T) func() []string {
	var mu sync.Mutex
	var read []string
	onHash = func(rel string) {
		mu.Lock()
		read = append(read, rel)
		mu.Unlock()
	}
	t.Cleanup(func() { onHash = nil })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := slices.Sorted(slices.Values(read))
		read = nil
		return out
	}
}

// makeDirLink makes link point at the folder target: a junction on
// Windows, which needs no special privilege, a symbolic link elsewhere.
func makeDirLink(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v: %s", err, out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// TestScanDetectsAddModifyDelete: a snapshot records every file with the
// hash of its content and keeps the content; the next one, compared with
// it, shows what was added, modified (in content, or in mode alone) and
// deleted, in path order.
func TestScanDetectsAddModifyDelete(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{"a.txt": "one", "dir/b.txt": "two", "dir/c.txt": "three", "mode.txt": "mode"}
	writeTree(t, root, files)
	blobs, _ := openStore(t)
	before := scan(t, root, ScanOptions{Blobs: blobs})
	if got := paths(before); !slices.Equal(got, []string{"a.txt", "dir/b.txt", "dir/c.txt", "mode.txt"}) {
		t.Fatalf("entries %v", got)
	}
	abs, _ := filepath.Abs(root)
	if before.Root != abs || before.TakenAt.IsZero() {
		t.Errorf("the snapshot names its root and time: %q %v", before.Root, before.TakenAt)
	}
	for rel, content := range files {
		e := before.Entries[rel]
		if e.Path != rel || e.Hash != HashOf([]byte(content)) || e.Size != int64(len(content)) || e.ModTime == 0 ||
			!e.Mode.IsRegular() || e.Ignored {
			t.Errorf("%s: %+v", rel, e)
		}
		if !blobs.Has(e.Hash) {
			t.Errorf("the content of %s is kept", rel)
		}
	}

	writeTree(t, root, map[string]string{"a.txt": "one, changed", "new.txt": "new"})
	if err := os.Remove(filepath.Join(root, "dir", "b.txt")); err != nil {
		t.Fatal(err)
	}
	mode := filepath.Join(root, "mode.txt")
	if err := os.Chmod(mode, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(mode, 0o600) })
	after := scan(t, root, ScanOptions{Blobs: blobs, Prev: before})
	got := Compare(before, after)
	h := func(s string) string { return HashOf([]byte(s)) }
	want := []struct {
		path     string
		op       domain.FileOp
		old, new string
	}{
		{"a.txt", domain.FileModified, h("one"), h("one, changed")},
		{"dir/b.txt", domain.FileDeleted, h("two"), ""},
		{"mode.txt", domain.FileModified, h("mode"), h("mode")},
		{"new.txt", domain.FileAdded, "", h("new")},
	}
	if len(got) != len(want) {
		t.Fatalf("changes %+v", got)
	}
	for i, w := range want {
		g := got[i]
		if g.Path != w.path || g.Op != w.op || g.OldHash != w.old || g.NewHash != w.new {
			t.Errorf("change %d: %+v, want %+v", i, g, w)
		}
	}
	if m := got[2]; m.OldMode == m.NewMode || fs.FileMode(m.NewMode).Perm()&0o200 != 0 {
		t.Errorf("a change of mode alone is recorded with both modes: %o -> %o", m.OldMode, m.NewMode)
	}
	if a := got[0]; a.OldSize != 3 || a.NewSize != 12 {
		t.Errorf("sizes are recorded: %+v", a)
	}
	if len(Compare(after, after)) != 0 {
		t.Error("a snapshot does not differ from itself")
	}
	all := Compare(nil, before)
	if len(all) != 4 || all[0].Op != domain.FileAdded || !slices.IsSortedFunc(all, func(a, b domain.FileChange) int {
		return strings.Compare(a.Path, b.Path)
	}) {
		t.Errorf("against nothing, everything is added, in path order: %+v", all)
	}
}

// TestScanReusesHashes: a file whose size and modification time are those
// of the previous snapshot is not read again, unless its content is
// missing from the store; a file whose size or time changed is.
func TestScanReusesHashes(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "aaa", "b.txt": "bbb", "c.txt": "ccc"})
	ageTree(t, root)
	read := countHashes(t)
	blobs, _ := openStore(t)
	m1 := scan(t, root, ScanOptions{Blobs: blobs})
	if got := read(); len(got) != 3 {
		t.Fatalf("the first snapshot reads every file: %v", got)
	}
	m2 := scan(t, root, ScanOptions{Blobs: blobs, Prev: m1})
	if got := read(); len(got) != 0 {
		t.Errorf("nothing changed, nothing is read: %v", got)
	}
	if !maps.Equal(m1.Entries, m2.Entries) {
		t.Error("the reused snapshot is the same")
	}

	// A new time alone is enough to read a file again.
	later := time.Now().Add(-30 * time.Minute)
	if err := os.Chtimes(filepath.Join(root, "a.txt"), later, later); err != nil {
		t.Fatal(err)
	}
	m3 := scan(t, root, ScanOptions{Blobs: blobs, Prev: m2})
	if got := read(); !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("only the touched file is read: %v", got)
	}
	// So is a new size under the same time, as a tool that keeps the time
	// leaves it.
	b := filepath.Join(root, "b.txt")
	was := time.Unix(0, m3.Entries["b.txt"].ModTime)
	writeTree(t, root, map[string]string{"b.txt": "bbbb"})
	if err := os.Chtimes(b, was, was); err != nil {
		t.Fatal(err)
	}
	m4 := scan(t, root, ScanOptions{Blobs: blobs, Prev: m3})
	if got := read(); !slices.Equal(got, []string{"b.txt"}) {
		t.Errorf("only the resized file is read: %v", got)
	}
	if m4.Entries["b.txt"].Hash != HashOf([]byte("bbbb")) {
		t.Errorf("its new content is hashed: %+v", m4.Entries["b.txt"])
	}

	// A store that lacks the contents gets them, read again.
	other, _ := openStore(t)
	scan(t, root, ScanOptions{Blobs: other, Prev: m4})
	if got := read(); len(got) != 3 {
		t.Errorf("contents missing from the store are read: %v", got)
	}
	for _, e := range m4.Entries {
		if !other.Has(e.Hash) {
			t.Errorf("%s is now kept", e.Path)
		}
	}
	// With no store, nothing is missing.
	scan(t, root, ScanOptions{Prev: m4})
	if got := read(); len(got) != 0 {
		t.Errorf("hashes are reused without a store: %v", got)
	}
	// A snapshot of another folder is no previous snapshot of this one.
	elsewhere := *m4
	elsewhere.Root = filepath.Join(elsewhere.Root, "other")
	scan(t, root, ScanOptions{Prev: &elsewhere})
	if got := read(); len(got) != 3 {
		t.Errorf("another root's hashes are not reused: %v", got)
	}
}

// TestScanRereadsAFileChangedInTheSameTick: a file system's clock ticks
// coarsely, so a file written again at the same size within one tick keeps
// its size and time, and a snapshot that trusted them would miss the
// change. That is how a revert test found a turn's edit missing now and
// then. A file whose time is that close to the earlier snapshot is read
// again; one well before it is still trusted, and an earlier snapshot with
// no time trusts nothing.
func TestScanRereadsAFileChangedInTheSameTick(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"new.txt": "a\n", "old.txt": "o\n"})
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root, "old.txt"), old, old); err != nil {
		t.Fatal(err)
	}
	read := countHashes(t)
	m1 := scan(t, root, ScanOptions{})
	read()

	// The same tick: the same size, and the time it had.
	was := time.Unix(0, m1.Entries["new.txt"].ModTime)
	writeTree(t, root, map[string]string{"new.txt": "A\n"})
	if err := os.Chtimes(filepath.Join(root, "new.txt"), was, was); err != nil {
		t.Fatal(err)
	}
	m2 := scan(t, root, ScanOptions{Prev: m1})
	if got := read(); !slices.Equal(got, []string{"new.txt"}) {
		t.Errorf("only the file changed close to the snapshot is read again: %v", got)
	}
	if m2.Entries["new.txt"].Hash != HashOf([]byte("A\n")) {
		t.Errorf("its change is seen: %+v", m2.Entries["new.txt"])
	}

	untimed := *m2
	untimed.TakenAt = time.Time{}
	scan(t, root, ScanOptions{Prev: &untimed})
	if got := read(); len(got) != 2 {
		t.Errorf("an earlier snapshot with no time trusts nothing: %v", got)
	}
}

// TestScanSkipsExcluded: the default folders are skipped at any depth,
// globs leave out files and whole folders, and each agent's build folder
// is left out, but only for a name an agent could have.
func TestScanSkipsExcluded(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		".ritam/ritam.db":           "db",
		".git/config":               "[core]",
		"node_modules/x/index.js":   "x",
		"src/node_modules/y.js":     "y",
		"src/__pycache__/m.pyc":     "pyc",
		".venv/bin/python":          "py",
		".gradle/cache":             "c",
		".idea/workspace.xml":       "i",
		".vs/settings.json":         "v",
		"dist/out.js":               "out",
		"gen/api/client.go":         "generated",
		"src/debug.log":             "log",
		"src/main.go":               "package main",
		"build/opus-1/main.o":       "obj",
		"build/codex-1/main.o":      "obj",
		"build/not-an-agent/main.o": "obj",
		".gitignore":                "",
	})
	read := countHashes(t)
	agents := []domain.AgentID{"opus-1", "codex-1", "bad*", "../x"}
	if got := BuildExcludes(agents); !slices.Equal(got, []string{"build/opus-1/**", "build/codex-1/**"}) {
		t.Errorf("BuildExcludes = %v", got)
	}
	// "gen" names the folder alone, so only skipping the folder leaves out
	// what is inside it.
	m := scan(t, root, ScanOptions{Exclude: append([]string{"dist/**", "**/*.log", "gen"}, BuildExcludes(agents)...)})
	want := []string{".gitignore", "build/not-an-agent/main.o", "src/main.go"}
	if got := paths(m); !slices.Equal(got, want) {
		t.Errorf("entries %v, want %v", got, want)
	}
	if got := read(); !slices.Equal(got, want) {
		t.Errorf("nothing left out is read: %v", got)
	}
	m = scan(t, root, ScanOptions{ExcludeDirs: []string{}})
	for _, rel := range []string{".ritam/ritam.db", ".git/config", "src/node_modules/y.js", "dist/out.js"} {
		if _, ok := m.Entries[rel]; !ok {
			t.Errorf("an empty folder list skips nothing: %s is missing", rel)
		}
	}
	m = scan(t, root, ScanOptions{ExcludeDirs: []string{"src"}})
	if _, ok := m.Entries["src/main.go"]; ok {
		t.Error("a named folder is skipped")
	}
	if _, ok := m.Entries[".git/config"]; !ok {
		t.Error("a list given replaces the defaults")
	}
}

// TestScanDoesNotFollowLinks: a link to a folder (a junction on Windows)
// and a link to a file are recorded as links, with the hash of where they
// point; nothing behind them is read, listed or kept.
func TestScanDoesNotFollowLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeTree(t, outside, map[string]string{"secret.txt": "secret", "deep/key.pem": "key"})
	writeTree(t, root, map[string]string{"a.txt": "a"})
	dirLink := filepath.Join(root, "linkdir")
	makeDirLink(t, outside, dirLink)
	fileLink := filepath.Join(root, "linkfile")
	fileLinked := os.Symlink(filepath.Join(outside, "secret.txt"), fileLink) == nil
	if !fileLinked {
		t.Log("no symbolic link to a file: this account may not make one")
	}
	read := countHashes(t)
	blobs, _ := openStore(t)
	m := scan(t, root, ScanOptions{Blobs: blobs})
	want := []string{"a.txt", "linkdir"}
	if fileLinked {
		want = append(want, "linkfile")
	}
	if got := paths(m); !slices.Equal(got, want) {
		t.Fatalf("entries %v, want %v", got, want)
	}
	if got := read(); !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("only the file is read: %v", got)
	}
	for _, link := range want[1:] {
		target, err := os.Readlink(filepath.Join(root, link))
		if err != nil {
			t.Fatal(err)
		}
		e := m.Entries[link]
		if e.Mode&fs.ModeSymlink == 0 || e.Mode&fs.ModeIrregular != 0 || e.Hash != HashOf([]byte(target)) {
			t.Errorf("%s is recorded as a link to %s: %+v", link, target, e)
		}
	}
	for _, content := range []string{"secret", "key"} {
		if blobs.Has(HashOf([]byte(content))) {
			t.Errorf("nothing behind a link is kept: %q", content)
		}
	}

	// Pointing the link elsewhere is a change to it.
	other := t.TempDir()
	if err := os.Remove(dirLink); err != nil {
		t.Fatal(err)
	}
	makeDirLink(t, other, dirLink)
	changes := Compare(m, scan(t, root, ScanOptions{Blobs: blobs, Prev: m}))
	if len(changes) != 1 || changes[0].Path != "linkdir" || changes[0].Op != domain.FileModified {
		t.Errorf("a re-pointed link is modified: %+v", changes)
	}
}

// TestCompareRename: an added and a deleted file of the same content and
// kind are a rename, paired in path order; empty files, unknown content
// and a file whose content equals a link's target are not.
func TestCompareRename(t *testing.T) {
	h := func(s string) string { return HashOf([]byte(s)) }
	file := fs.FileMode(0o644)
	before := &Manifest{Entries: map[string]Entry{
		"old.txt":   {Path: "old.txt", Hash: h("moved"), Size: 5, Mode: file},
		"d2.txt":    {Path: "d2.txt", Hash: h("dup"), Size: 3, Mode: file},
		"d1.txt":    {Path: "d1.txt", Hash: h("dup"), Size: 3, Mode: file},
		"empty.txt": {Path: "empty.txt", Hash: h(""), Mode: file},
		"link":      {Path: "link", Hash: h("target"), Mode: fs.ModeSymlink | 0o777},
		"pipe":      {Path: "pipe", Mode: fs.ModeNamedPipe | 0o644},
		"same.txt":  {Path: "same.txt", Hash: h("same"), Size: 4, Mode: file},
	}}
	after := &Manifest{Entries: map[string]Entry{
		"new/moved.txt": {Path: "new/moved.txt", Hash: h("moved"), Size: 5, Mode: file},
		"e2.txt":        {Path: "e2.txt", Hash: h("dup"), Size: 3, Mode: file},
		"e1.txt":        {Path: "e1.txt", Hash: h("dup"), Size: 3, Mode: file, Ignored: true},
		"empty2.txt":    {Path: "empty2.txt", Hash: h(""), Mode: file},
		"target.txt":    {Path: "target.txt", Hash: h("target"), Size: 6, Mode: file},
		"pipe2":         {Path: "pipe2", Mode: fs.ModeNamedPipe | 0o644},
		"same.txt":      {Path: "same.txt", Hash: h("same"), Size: 4, Mode: file},
	}}
	type row struct {
		path, old string
		op        domain.FileOp
	}
	var got []row
	for _, c := range Compare(before, after) {
		got = append(got, row{c.Path, c.OldPath, c.Op})
	}
	want := []row{
		{"e1.txt", "d1.txt", domain.FileRenamed},
		{"e2.txt", "d2.txt", domain.FileRenamed},
		{"empty.txt", "", domain.FileDeleted},
		{"empty2.txt", "", domain.FileAdded},
		{"link", "", domain.FileDeleted},
		{"new/moved.txt", "old.txt", domain.FileRenamed},
		{"pipe", "", domain.FileDeleted},
		{"pipe2", "", domain.FileAdded},
		{"target.txt", "", domain.FileAdded},
	}
	if !slices.Equal(got, want) {
		t.Errorf("changes\n got %v\nwant %v", got, want)
	}
	for _, c := range Compare(before, after) {
		if c.Path == "e1.txt" && (!c.Ignored || c.OldHash != h("dup") || c.NewHash != h("dup") || c.OldSize != 3) {
			t.Errorf("a rename carries both sides: %+v", c)
		}
	}
}

// TestScanLargeFileHashOnly: a file over MaxFileBytes is hashed but its
// content not kept; one of exactly that size is kept. Zero means 4 MiB.
func TestScanLargeFileHashOnly(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"big.txt": "01234567890", "exact.txt": "0123456789", "small.txt": "012"})
	blobs, _ := openStore(t)
	m := scan(t, root, ScanOptions{Blobs: blobs, MaxFileBytes: 10})
	for rel, kept := range map[string]bool{"big.txt": false, "exact.txt": true, "small.txt": true} {
		e := m.Entries[rel]
		if e.Hash == "" || blobs.Has(e.Hash) != kept {
			t.Errorf("%s: hash %q, kept %v, want kept %v", rel, e.Hash, blobs.Has(e.Hash), kept)
		}
	}
	if m.Entries["big.txt"].Hash != HashOf([]byte("01234567890")) {
		t.Error("a large file still has its hash")
	}
	scan(t, root, ScanOptions{Blobs: blobs})
	if !blobs.Has(HashOf([]byte("01234567890"))) {
		t.Error("with no limit given, 4 MiB is the limit")
	}
}

// TestGitignoreSubset: the patterns of the git documentation's examples,
// and the rules for comments, escapes, negation, folders, anchoring and
// nested files.
func TestGitignoreSubset(t *testing.T) {
	for i, tc := range []struct {
		root, sub string // the root's .gitignore and a/.gitignore
		path      string
		dir       bool
		want      bool
	}{
		{root: "hello.*", path: "hello.txt", want: true},
		{root: "hello.*", path: "x/hello.c", want: true},
		{root: "hello.*", path: "hello", want: false},
		{root: "/hello.*", path: "hello.txt", want: true},
		{root: "/hello.*", path: "x/hello.txt", want: false},
		{root: "doc/frotz/", path: "doc/frotz", dir: true, want: true},
		{root: "doc/frotz/", path: "x/doc/frotz", dir: true, want: false},
		{root: "doc/frotz/", path: "doc/frotz", want: false},
		{root: "frotz/", path: "frotz", dir: true, want: true},
		{root: "frotz/", path: "x/frotz", dir: true, want: true},
		{root: "frotz/", path: "x/frotz", want: false},
		{root: "foo/*", path: "foo/test.json", want: true},
		{root: "foo/*", path: "foo/bar", dir: true, want: true},
		{root: "foo/*", path: "foo/bar/hello.c", want: false},
		{root: "*/x", path: "a/x", want: true},
		{root: "*/x", path: "a/b/x", want: false},
		{root: "**/foo", path: "foo", want: true},
		{root: "**/foo", path: "a/b/foo", dir: true, want: true},
		{root: "**/foo/bar", path: "x/foo/bar", want: true},
		{root: "**/foo/bar", path: "foo/bar", want: true},
		{root: "**/foo/bar", path: "x/foo/baz/bar", want: false},
		{root: "abc/**", path: "abc/x", want: true},
		{root: "abc/**", path: "abc/x/y/z", want: true},
		{root: "abc/**", path: "abc", dir: true, want: false},
		{root: "a/**/b", path: "a/b", want: true},
		{root: "a/**/b", path: "a/x/b", want: true},
		{root: "a/**/b", path: "a/x/y/b", want: true},
		{root: "a/**/b", path: "a/x/y/c", want: false},
		{root: "Documentation/*.html", path: "Documentation/git.html", want: true},
		{root: "Documentation/*.html", path: "Documentation/ppc/ppc.html", want: false},
		{root: "Documentation/*.html", path: "tools/perf/Documentation/perf.html", want: false},
		{root: "*.html\n!foo.html", path: "foo.html", want: false},
		{root: "*.html\n!foo.html", path: "bar.html", want: true},
		{root: "!foo.html\n*.html", path: "foo.html", want: true},
		{root: "/*\n!/foo\n/foo/*\n!/foo/bar", path: "foo", dir: true, want: false},
		{root: "/*\n!/foo\n/foo/*\n!/foo/bar", path: "foo/bar", dir: true, want: false},
		{root: "/*\n!/foo\n/foo/*\n!/foo/bar", path: "foo/baz", dir: true, want: true},
		{root: "/*\n!/foo\n/foo/*\n!/foo/bar", path: "other.txt", want: true},
		{root: "# comment\n\n   \n", path: "# comment", want: false},
		{root: `\#hash`, path: "#hash", want: true},
		{root: `\!important!.txt`, path: "!important!.txt", want: true},
		{root: "trailing   ", path: "trailing", want: true},
		{root: `space\ `, path: "space ", want: true},
		{root: `space\ `, path: "space", want: false},
		{root: "*.[oa]", path: "x.o", want: true},
		{root: "*.[oa]", path: "x.c", want: false},
		{root: "file[!0-9].txt", path: "filea.txt", want: true},
		{root: "file[!0-9].txt", path: "file1.txt", want: false},
		{root: "?.txt", path: "a.txt", want: true},
		{root: "?.txt", path: "ab.txt", want: false},
		{root: "*.log\r\n", path: "x.log", want: true},
		{root: "*.LOG", path: "x.log", want: false},
		{root: "/\n!\n", path: "x", want: false},
		{root: "[", path: "[", want: false},
		{root: "*.txt", sub: "!keep.txt", path: "a/keep.txt", want: false},
		{root: "*.txt", sub: "!keep.txt", path: "a/other.txt", want: true},
		{root: "*.txt", sub: "!keep.txt", path: "keep.txt", want: true},
		{sub: "/only", path: "a/only", want: true},
		{sub: "/only", path: "a/b/only", want: false},
		{sub: "/only", path: "only", want: false},
		{root: "!x", sub: "x", path: "a/x", want: true},
	} {
		ig := ignoreRules{".": parseIgnore([]byte(tc.root)), "a": parseIgnore([]byte(tc.sub))}
		if got := ig.ignored(tc.path, tc.dir); got != tc.want {
			t.Errorf("%d: root %q, a/ %q: %s (folder %v) ignored = %v, want %v", i, tc.root, tc.sub, tc.path, tc.dir, got, tc.want)
		}
	}
}

// TestGitignoreManyStarsStayCheap: a pattern of many "**" against a deep
// path is decided at once, not by trying every split.
func TestGitignoreManyStarsStayCheap(t *testing.T) {
	ig := ignoreRules{".": parseIgnore([]byte(strings.Repeat("**/", 40) + "nomatch"))}
	deep := strings.Repeat("d/", 60) + "file"
	start := time.Now()
	if ig.ignored(deep, false) {
		t.Error("nothing matches")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %s", d)
	}
}

// TestScanGitignore: an ignored folder is not looked into; an ignored file
// is recorded by hash, marked, and not kept; a negated one is kept; a
// nested .gitignore applies below its folder only; the .gitignore files
// themselves are never ignored; one too large to read is not applied.
func TestScanGitignore(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		".gitignore":       "out/\n*.tmp\n!keep.tmp\n.gitignore\n",
		"out/x.bin":        "bin",
		"a.tmp":            "scratch",
		"keep.tmp":         "keep",
		"sub/.gitignore":   "local.txt\n",
		"sub/local.txt":    "local",
		"local.txt":        "root local",
		"main.go":          "package main",
		"big/.gitignore":   "*\n" + strings.Repeat("#", maxIgnoreBytes),
		"big/f.txt":        "f",
		"edge/.gitignore":  "*\n" + strings.Repeat("#", maxIgnoreBytes-2),
		"edge/ignored.txt": "e",
	})
	blobs, _ := openStore(t)
	m := scan(t, root, ScanOptions{Blobs: blobs, RespectGitignore: true})
	if _, ok := m.Entries["out/x.bin"]; ok {
		t.Error("an ignored folder is not looked into")
	}
	for rel, ignored := range map[string]bool{
		"a.tmp": true, "sub/local.txt": true, "edge/ignored.txt": true,
		"keep.tmp": false, "local.txt": false, "main.go": false, ".gitignore": false, "sub/.gitignore": false,
		"big/f.txt": false, "big/.gitignore": false, "edge/.gitignore": false,
	} {
		e, ok := m.Entries[rel]
		if !ok {
			t.Errorf("%s is recorded", rel)
			continue
		}
		if e.Ignored != ignored || e.Hash == "" || blobs.Has(e.Hash) == ignored {
			t.Errorf("%s: ignored %v, hash %q, kept %v; want ignored %v", rel, e.Ignored, e.Hash, blobs.Has(e.Hash), ignored)
		}
	}
	m = scan(t, root, ScanOptions{Blobs: blobs})
	if _, ok := m.Entries["out/x.bin"]; !ok {
		t.Error("without respectGitignore everything is recorded")
	}
	for _, e := range m.Entries {
		if e.Ignored {
			t.Errorf("without respectGitignore nothing is ignored: %s", e.Path)
		}
	}
}

// TestScanIsDeterministic: two snapshots of an unchanged tree serialise to
// the same entries, in path order.
func TestScanIsDeterministic(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{}
	for i := range 50 {
		files[fmt.Sprintf("d%d/f%d.txt", i%7, i)] = fmt.Sprint(i)
	}
	writeTree(t, root, files)
	a, _ := json.Marshal(scan(t, root, ScanOptions{}).Entries)
	b, _ := json.Marshal(scan(t, root, ScanOptions{}).Entries)
	if string(a) != string(b) {
		t.Error("the same tree, the same snapshot")
	}
	if i, j := strings.Index(string(a), `"d0/f0.txt"`), strings.Index(string(a), `"d6/f6.txt"`); i < 0 || j < i {
		t.Error("entries are written in path order")
	}
}

// TestScanStopsWithItsContext: a cancelled snapshot returns the context's
// error.
func TestScanStopsWithItsContext(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "a", "b/c.txt": "c"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Scan(ctx, root, ScanOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Scan = %v", err)
	}
	if _, err := Scan(context.Background(), filepath.Join(root, "missing"), ScanOptions{}); err == nil {
		t.Error("a root that is not there is an error")
	}
}

// TestScanTimings is the acceptance measurement: a tree of 10,000 files and
// 200 MB, scanned first with a blob store and then again with nothing
// changed. It writes 200 MB, so it runs only with RITAM_SCAN_TIMING=1.
func TestScanTimings(t *testing.T) {
	if os.Getenv("RITAM_SCAN_TIMING") != "1" {
		t.Skip("set RITAM_SCAN_TIMING=1 to measure")
	}
	root := t.TempDir()
	chunk := strings.Repeat("timing content line\n", 1024) // 20 KiB
	for i := range 10000 {
		p := filepath.Join(root, fmt.Sprintf("d%02d", i%100), fmt.Sprintf("f%05d.txt", i))
		if i < 100 {
			_ = os.MkdirAll(filepath.Dir(p), 0o700)
		}
		if err := os.WriteFile(p, []byte(fmt.Sprintf("%d\n%s", i, chunk)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	blobs, _ := openStore(t)
	start := time.Now()
	first := scan(t, root, ScanOptions{Blobs: blobs, RespectGitignore: true})
	t.Logf("first scan with blobs: %s for %d files", time.Since(start), len(first.Entries))
	start = time.Now()
	second := scan(t, root, ScanOptions{Blobs: blobs, RespectGitignore: true, Prev: first})
	t.Logf("second scan, nothing changed: %s", time.Since(start))
	if len(Compare(first, second)) != 0 {
		t.Error("nothing changed")
	}
}
