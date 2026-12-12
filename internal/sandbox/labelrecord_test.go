package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLabelRecordName: a record is named for its task and agent, and only
// ids that make a plain file name may name one.
func TestLabelRecordName(t *testing.T) {
	if got, err := labelRecordName("TASK-001", "opus"); err != nil || got != "labels-TASK-001-opus.json" {
		t.Errorf("got %q %v", got, err)
	}
	for _, bad := range [][2]string{{"", "opus"}, {"TASK-001", ""}, {"../x", "opus"}, {"TASK-001", `a\b`},
		{"TASK-001", "a/b"}, {".hidden", "opus"}, {"TASK-001", strings.Repeat("a", 65)}} {
		if got, err := labelRecordName(bad[0], bad[1]); err == nil {
			t.Errorf("%q/%q named %q", bad[0], bad[1], got)
		}
	}
}

// TestOwnLabelOf: the entries a path takes from its parent are not its
// own, and a label with none of its own is "".
func TestOwnLabelOf(t *testing.T) {
	for _, tc := range []struct{ sddl, want string }{
		{"", ""},
		{"S:", ""},
		{"S:AI", ""},
		{"S:(ML;OICI;NW;;;LW)", "S:(ML;OICI;NW;;;LW)"},
		{"S:AI(ML;OICIID;NW;;;LW)", ""},
		{"S:(ML;IDOICI;NW;;;LW)", ""},
		{"S:(ML;;NW;;;ME)(ML;OICIID;NW;;;LW)", "S:(ML;;NW;;;ME)"},
		{"S:(ML;OICIIO;NW;;;LW)", "S:(ML;OICIIO;NW;;;LW)"},
	} {
		if got, err := ownLabelOf(tc.sddl); err != nil || got != tc.want {
			t.Errorf("%q: %q %v, want %q", tc.sddl, got, err, tc.want)
		}
	}
	for _, bad := range []string{"D:(A;;FA;;;WD)", "S:(AU;SA;FA;;;WD)", "S:(ML;;NW;;LW)", "S:(ML;;NW;;;LW"} {
		if got, err := ownLabelOf(bad); err == nil {
			t.Errorf("%q read as %q", bad, got)
		}
	}
}

// TestWithoutLowLabels: low entries, of any level under medium, go; the
// others stay.
func TestWithoutLowLabels(t *testing.T) {
	for _, tc := range []struct {
		own, want string
		changed   bool
	}{
		{"", "", false},
		{"S:(ML;;NW;;;LW)", "", true},
		{"S:(ML;OICI;NW;;;S-1-16-0)", "", true},
		{"S:(ML;OICI;NW;;;S-1-16-4096)", "", true},
		{"S:(ML;;NW;;;ME)", "S:(ML;;NW;;;ME)", false},
		{"S:(ML;;NW;;;S-1-16-8192)", "S:(ML;;NW;;;S-1-16-8192)", false},
		{"S:(ML;;NW;;;HI)", "S:(ML;;NW;;;HI)", false},
		{"S:(ML;;NW;;;LW)(ML;;NW;;;ME)", "S:(ML;;NW;;;ME)", true},
	} {
		got, changed, err := withoutLowLabels(tc.own)
		if err != nil || got != tc.want || changed != tc.changed {
			t.Errorf("%q: %q %v %v, want %q %v", tc.own, got, changed, err, tc.want, tc.changed)
		}
	}
	if _, _, err := withoutLowLabels("S:(AU;SA;FA;;;WD)"); err == nil {
		t.Error("an entry that is not a label is refused")
	}
}

// TestLabelStore: a record is written whole and read back; one that is
// empty is removed; one that cannot be read, of another version, or under
// another task's name, is set apart and never used.
func TestLabelStore(t *testing.T) {
	ws := t.TempDir()
	store := labelStore{dir: labelDir(ws)}
	if reports, err := Cleanup(ws, "", func(string) bool { return true }); err != nil || reports != nil {
		t.Errorf("a workspace with no records: %v %v", reports, err)
	}
	unlock, err := store.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	rec := &labelRecord{Version: labelRecordVersion, Task: "TASK-001", Agent: "opus", Workspace: ws,
		Labels: []labelEntry{{Path: filepath.Join(ws, "build"), Set: setLow, By: "a"}},
		Made:   []madeFolder{{Path: filepath.Join(ws, "tmp"), By: "a"}}}
	if err := store.write("labels-TASK-001-opus.json", rec); err != nil {
		t.Fatal(err)
	}
	// Records that name what ritam never would: undoing them could set a
	// label, or remove a folder, anywhere.
	forged := func(task string, edit func(r *labelRecord)) string {
		r := labelRecord{Version: labelRecordVersion, Task: task, Agent: "opus", Workspace: ws,
			Labels: []labelEntry{{Path: filepath.Join(ws, "build"), Set: setLow}}}
		edit(&r)
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	elsewhere := t.TempDir()
	files := map[string]string{
		"labels-TASK-002-opus.json": "{not json",
		"labels-TASK-003-opus.json": `{"v": 2, "task": "TASK-003", "agent": "opus"}`,
		"labels-TASK-004-opus.json": `{"v": 1, "task": "TASK-001", "agent": "opus"}`,
		"labels-TASK-005-opus.json": forged("TASK-005", func(r *labelRecord) {
			r.Workspace, r.Labels[0].Path = elsewhere, filepath.Join(elsewhere, "build")
		}),
		"labels-TASK-006-opus.json": forged("TASK-006", func(r *labelRecord) { r.Labels[0].Path = elsewhere }),
		"labels-TASK-007-opus.json": forged("TASK-007", func(r *labelRecord) {
			r.Labels[0].Path = filepath.Join(ws, "build", "..", "..")
		}),
		"labels-TASK-008-opus.json": forged("TASK-008", func(r *labelRecord) { r.Made = []madeFolder{{Path: ws}} }),
		"labels-TASK-009-opus.json": forged("TASK-009", func(r *labelRecord) {
			r.Made = []madeFolder{{Path: filepath.Join(elsewhere, "tmp")}}
		}),
		"labels-TASK-010-opus.json": forged("TASK-010", func(r *labelRecord) { r.Labels[0].Set = "high" }),
		"labels-TASK-011-opus.json": forged("TASK-011", func(r *labelRecord) { r.Labels[0].Before = "D:(A;;FA;;;WD)" }),
		"labels-TASK-012-opus.json": forged("TASK-012", func(r *labelRecord) { r.Workspace = "ws" }),
		"other.json":                "{not json",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(store.dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	recs, bad, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	got := recs["labels-TASK-001-opus.json"]
	if len(recs) != 1 || got == nil || len(got.Labels) != 1 || got.Labels[0] != rec.Labels[0] || len(got.Made) != 1 {
		t.Errorf("records: %+v", recs)
	}
	for name := range files {
		if name != "other.json" && bad[name] == nil {
			t.Errorf("%s is read: %s", name, files[name])
		}
	}
	if len(bad) != len(files)-1 {
		t.Errorf("bad records: %v", bad)
	}
	rec.Labels, rec.Made = nil, nil
	if err := store.write("labels-TASK-001-opus.json", rec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.dir, "labels-TASK-001-opus.json")); !os.IsNotExist(err) {
		t.Errorf("an empty record is removed: %v", err)
	}
}
