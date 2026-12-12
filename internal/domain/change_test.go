package domain

import (
	"strings"
	"testing"
)

// TestAChangeSetsHashNamesExactlyWhatChanged: the hash does not depend on
// the order the files are listed in, and any change to what a file's change
// is -- its operation, path, old path, either content or either mode -- is a
// different hash. A tab or a line break in a name cannot make two different
// sets hash alike.
func TestAChangeSetsHashNamesExactlyWhatChanged(t *testing.T) {
	a := FileChange{Path: "a.go", Op: FileModified, OldHash: "sha256:1", NewHash: "sha256:2", OldMode: 0o644, NewMode: 0o644}
	b := FileChange{Path: "b.go", Op: FileAdded, NewHash: "sha256:3", NewMode: 0o644}
	base := ChangeSetHash([]FileChange{a, b})
	if !strings.HasPrefix(base, "sha256:") || len(base) != len("sha256:")+64 {
		t.Fatalf("hash %q", base)
	}
	if ChangeSetHash([]FileChange{b, a}) != base {
		t.Fatal("the order the files are listed in does not matter")
	}
	// Line counts and flags are descriptions, not the change itself.
	described := a
	described.Added, described.Binary = 9, true
	if ChangeSetHash([]FileChange{described, b}) != base {
		t.Fatal("what describes a change is not part of it")
	}
	for name, edit := range map[string]func(f *FileChange){
		"op":       func(f *FileChange) { f.Op = FileRenamed },
		"path":     func(f *FileChange) { f.Path = "c.go" },
		"old path": func(f *FileChange) { f.OldPath = "z.go" },
		"old hash": func(f *FileChange) { f.OldHash = "sha256:9" },
		"new hash": func(f *FileChange) { f.NewHash = "sha256:9" },
		"old mode": func(f *FileChange) { f.OldMode = 0o755 },
		"new mode": func(f *FileChange) { f.NewMode = 0o755 },
	} {
		f := a
		edit(&f)
		if ChangeSetHash([]FileChange{f, b}) == base {
			t.Errorf("a different %s is a different hash", name)
		}
	}
	if ChangeSetHash([]FileChange{a}) == base {
		t.Error("a file less is a different hash")
	}
	// Two files, or one whose name holds what would separate them.
	x := FileChange{Path: "x", Op: FileAdded, NewHash: "sha256:1"}
	y := FileChange{Path: "y", Op: FileAdded, NewHash: "sha256:1"}
	joined := FileChange{Path: "x\t\t\tsha256:1\t0\t0\nadd\ty", Op: FileAdded, NewHash: "sha256:1"}
	if ChangeSetHash([]FileChange{x, y}) == ChangeSetHash([]FileChange{joined}) {
		t.Error("a name holding a tab and a line break hashes like two files")
	}
}

func TestChangeSetIDsAreReadAsTheHumanTypesThem(t *testing.T) {
	if FormatChangeSetID(7) != "CS-007" || FormatChangeSetID(1234) != "CS-1234" {
		t.Fatal("format")
	}
	for _, in := range []string{"CS-7", "cs-007", "7", " CS-0007 "} {
		if id, ok := ParseChangeSetID(in); !ok || id != "CS-007" {
			t.Errorf("%q: %q %v", in, id, ok)
		}
	}
	for _, in := range []string{"", "CS-", "CS-0", "CS--1", "CS-1a", "TASK-7", "CS-1234567890", "+7"} {
		if id, ok := ParseChangeSetID(in); ok {
			t.Errorf("%q was read as %q", in, id)
		}
	}
}

func TestAChangeSetIsSummarisedByWhoChangedHowMuch(t *testing.T) {
	cs := &ChangeSet{ID: "CS-007", AgentID: "codex", TurnID: "TURN-1", Hash: "sha256:ab",
		Files: []FileChange{{Path: "a", Added: 10, Removed: 3}, {Path: "b", Added: 2, Removed: 1}, {Path: "c"}}}
	if got := cs.Summary(); got != "codex changed 3 files (+12 −4) in CS-007" {
		t.Errorf("summary %q", got)
	}
	d := cs.Details()
	if d["changeSet"] != "CS-007" || d["files"] != "3" || d["added"] != "12" || d["removed"] != "4" ||
		d["turn"] != "TURN-1" || d["hash"] != "sha256:ab" || d["note"] != "" {
		t.Errorf("details %v", d)
	}
	ext := &ChangeSet{ID: "CS-008", Files: []FileChange{{Path: "a", Added: 1}}, Note: "interrupted turn of codex"}
	if !ext.External() || ext.Summary() != "changes made between turns: 1 file (+1 −0) in CS-008; interrupted turn of codex" {
		t.Errorf("external summary %q", ext.Summary())
	}
	if d := ext.Details(); d["note"] != "interrupted turn of codex" || d["turn"] != "" {
		t.Errorf("external details %v", d)
	}
	cp := cs.Clone()
	cp.Files[0].Path = "changed"
	if cs.Files[0].Path != "a" {
		t.Error("a clone shares its files")
	}
}
