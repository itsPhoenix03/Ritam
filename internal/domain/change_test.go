package domain

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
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

// TestAChangeSetsFindingsAreItsOwnAndApartFromItsHash: a clone has findings
// of its own; the findings survive the JSON the change set is stored as;
// and finding something does not change the hash, which names only what
// changed.
func TestAChangeSetsFindingsAreItsOwnAndApartFromItsHash(t *testing.T) {
	files := []FileChange{{Path: "a.cfg", Op: FileAdded, NewHash: "sha256:1", NewMode: 0o644, Added: 1}}
	cs := &ChangeSet{ID: "CS-001", Files: files, Hash: ChangeSetHash(files), State: ChangeChecked,
		Findings: []ChangeFinding{
			{ID: "F1", Check: "CC-SECRET", Severity: SeverityHarmful, Path: "a.cfg", Line: 1, Message: "m",
				Rule: "content.api-tokens"},
			{ID: "F2", Check: "CC-READ", Severity: SeverityHarmful, Path: "b.cfg", Message: "n", Waived: "known"},
		}}
	cp := cs.Clone()
	cp.Findings[0].Waived = "by the clone"
	if cs.Findings[0].Waived != "" {
		t.Error("a clone shares its findings")
	}
	data, err := json.Marshal(cs)
	if err != nil {
		t.Fatal(err)
	}
	var back ChangeSet
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Findings, cs.Findings) {
		t.Errorf("the findings did not survive JSON:\n got %+v\nwant %+v", back.Findings, cs.Findings)
	}
	if back.Hash != cs.Hash || ChangeSetHash(back.Files) != ChangeSetHash(files) {
		t.Error("findings changed the hash")
	}
	if none, _ := json.Marshal(&ChangeSet{ID: "CS-002"}); strings.Contains(string(none), "findings") {
		t.Errorf("a change set with no findings stores none: %s", none)
	}
}

// TestSeveritiesRankLeastToMost: none, info, suspicious, harmful, critical,
// and a severity this build does not know ranks as critical.
func TestSeveritiesRankLeastToMost(t *testing.T) {
	order := []Severity{SeverityNone, SeverityInfo, SeveritySuspicious, SeverityHarmful, SeverityCritical}
	for i, s := range order {
		if s.Rank() != i {
			t.Errorf("%s ranks %d, want %d", s, s.Rank(), i)
		}
	}
	for _, s := range []Severity{"", "bogus", "Critical"} {
		if s.Rank() != SeverityCritical.Rank() {
			t.Errorf("%q ranks %d, below critical", s, s.Rank())
		}
	}
}

// TestChangeSetStatesMoveOnlyAsTheTableSays: every pair of states, the
// table's moves allowed and no other. Landed, reverted and superseded move
// nowhere; staying put is no move; a state this build does not know moves
// nowhere and cannot be moved to.
func TestChangeSetStatesMoveOnlyAsTheTableSays(t *testing.T) {
	all := []ChangeState{ChangeCaptured, ChangeChecked, ChangeInReview, ChangeApproved, ChangeRejected,
		ChangeLanded, ChangeReverted, ChangeSuperseded, ChangeConflicted}
	want := map[ChangeState][]ChangeState{
		ChangeCaptured:   {ChangeChecked, ChangeRejected, ChangeSuperseded, ChangeReverted, ChangeConflicted},
		ChangeChecked:    {ChangeInReview, ChangeRejected, ChangeSuperseded, ChangeReverted, ChangeConflicted},
		ChangeInReview:   {ChangeApproved, ChangeRejected, ChangeSuperseded, ChangeReverted, ChangeConflicted},
		ChangeApproved:   {ChangeLanded, ChangeSuperseded, ChangeReverted, ChangeConflicted},
		ChangeRejected:   {ChangeSuperseded, ChangeReverted, ChangeConflicted},
		ChangeConflicted: {ChangeSuperseded, ChangeReverted},
	}
	for _, from := range all {
		for _, to := range all {
			if got, w := CanTransitionChange(from, to), slices.Contains(want[from], to); got != w {
				t.Errorf("%s -> %s: %v, want %v", from, to, got, w)
			}
		}
		if CanTransitionChange(from, "bogus") || CanTransitionChange("bogus", from) {
			t.Errorf("%s moves to or from an unknown state", from)
		}
	}
	for _, s := range all {
		terminal := s == ChangeLanded || s == ChangeReverted || s == ChangeSuperseded
		if s.IsTerminal() != terminal {
			t.Errorf("%s terminal: %v", s, s.IsTerminal())
		}
	}
}

// TestAChangeSetsWorstFindingSaysWhetherItNeedsAReview: the worst finding,
// waived or not, is the change set's worst; suspicious or worse needs a
// review; an unknown severity is reported as critical.
func TestAChangeSetsWorstFindingSaysWhetherItNeedsAReview(t *testing.T) {
	for _, c := range []struct {
		sev    []Severity
		worst  Severity
		review bool
	}{
		{nil, SeverityNone, false},
		{[]Severity{SeverityInfo}, SeverityInfo, false},
		{[]Severity{SeverityInfo, SeveritySuspicious}, SeveritySuspicious, true},
		{[]Severity{SeverityHarmful, SeveritySuspicious}, SeverityHarmful, true},
		{[]Severity{SeveritySuspicious, SeverityCritical, SeverityHarmful}, SeverityCritical, true},
		{[]Severity{SeverityInfo, "bogus"}, SeverityCritical, true},
		{[]Severity{"bogus", SeverityCritical}, SeverityCritical, true},
	} {
		cs := &ChangeSet{}
		for i, s := range c.sev {
			cs.Findings = append(cs.Findings, ChangeFinding{ID: "F" + strconv.Itoa(i+1), Severity: s, Waived: "ok"})
		}
		if cs.Worst() != c.worst || cs.NeedsReview() != c.review {
			t.Errorf("%v: worst %s, review %v; want %s, %v", c.sev, cs.Worst(), cs.NeedsReview(), c.worst, c.review)
		}
	}
}

// TestAChangeSetKeepsWhatItsChecksNeedOfItsOwn: the folder counts are the
// clone's own, and whether the checks ran survives the JSON it is stored as.
func TestAChangeSetKeepsWhatItsChecksNeedOfItsOwn(t *testing.T) {
	cs := &ChangeSet{ID: "CS-001", Checked: true, FolderFiles: map[string]int{".": 3, "src": 9}}
	cp := cs.Clone()
	cp.FolderFiles["src"] = 1
	if cs.FolderFiles["src"] != 9 {
		t.Error("a clone shares its folder counts")
	}
	data, err := json.Marshal(cs)
	if err != nil {
		t.Fatal(err)
	}
	var back ChangeSet
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Checked || !reflect.DeepEqual(back.FolderFiles, cs.FolderFiles) {
		t.Errorf("did not survive JSON: %+v", back)
	}
	if none, _ := json.Marshal(&ChangeSet{ID: "CS-002"}); strings.Contains(string(none), "checked") ||
		strings.Contains(string(none), "folderFiles") {
		t.Errorf("an unchecked change set stores neither: %s", none)
	}
}

func TestAChangeSetIDIsShortenedAsTheHumanTypesIt(t *testing.T) {
	for in, want := range map[ChangeSetID]string{"CS-007": "CS-7", "CS-1234": "CS-1234", "CS-010": "CS-10",
		"CS-000": "CS-000", "CS-": "CS-", "TASK-7": "TASK-7", "CS-7a": "CS-7a"} {
		if got := in.Short(); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}
