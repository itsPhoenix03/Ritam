package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ritam/internal/brand"
	"ritam/internal/layout"
)

// hostileProjectID climbs from <home>/backups/clone-x to a sibling of the
// app home. It is joined by hand because filepath.Join would clean it.
var hostileProjectID = strings.Join([]string{"x", "..", "..", "..", "victim"}, string(filepath.Separator))

// victimBeside makes a folder next to the app home that a hostile project
// id would name, with a file in it, and returns that file.
func victimBeside(t *testing.T, home string) string {
	t.Helper()
	victim := filepath.Join(filepath.Dir(home), "victim") // inProject puts the home and the project side by side
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(victim, "keep.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return keep
}

// TestBackupsDeleteStaysInsideTheBackupsFolder: a cloned project's
// project.json gave an id that climbed out of the backups folder, and
// `backups delete` removed the folder it named.
func TestBackupsDeleteStaysInsideTheBackupsFolder(t *testing.T) {
	home, project := inProject(t)
	keep := victimBeside(t, home)
	clone := filepath.Join(filepath.Dir(home), "clone")
	if err := os.MkdirAll(filepath.Join(clone, brand.HiddenDir()), 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]string{"id": hostileProjectID})
	if err := os.WriteFile(filepath.Join(clone, brand.HiddenDir(), "project.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(clone)
	_, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(pl.notices, "\n"), "does not make") {
		t.Errorf("the refused id is named in a start-up notice: %q", pl.notices)
	}
	// os.Chdir, not t.Chdir: t.Chdir keeps the folder it leaves open until
	// the test ends, and Windows cannot delete an open folder.
	if err := os.Chdir(project); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(clone); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	_, err = runCommand([]string{"backups", "delete", "clone"}, &out)
	if _, statErr := os.Stat(keep); statErr != nil {
		t.Errorf("a folder outside the backups folder was removed: %v (command: %v)\n%s", statErr, err, out.String())
	}
}

// TestBackupsDeleteOfARecordedHostileIDStaysInside: an earlier version may
// already have recorded the hostile id in projects.json.
func TestBackupsDeleteOfARecordedHostileIDStaysInside(t *testing.T) {
	home, _ := inProject(t)
	keep := victimBeside(t, home)
	writeRegistry(t, home, layout.Entry{ID: hostileProjectID, Name: "clone",
		Path: filepath.Join(filepath.Dir(home), "clone"), LastSeen: time.Now()})
	var out bytes.Buffer
	_, err := runCommand([]string{"backups", "delete", "clone"}, &out)
	if _, statErr := os.Stat(keep); statErr != nil {
		t.Errorf("a folder outside the backups folder was removed: %v (command: %v)\n%s", statErr, err, out.String())
	}
}

// TestHandleMissingNeverDeletesOutsideBackups: with whenProjectDeleted:
// delete, a deleted project's backups folder goes, and nothing else does,
// even when the registry holds a hostile id an earlier version recorded.
func TestHandleMissingNeverDeletesOutsideBackups(t *testing.T) {
	home, _ := inProject(t)
	keep := victimBeside(t, home)
	writeGlobal(t, home, "backups:\n  whenProjectDeleted: delete\n  deleteAfterDays: 1\n")
	base := filepath.Dir(home)
	twoDaysAgo := time.Now().Add(-48 * time.Hour)
	gone := layout.Entry{ID: "0a1b2c3d", Name: "gone", Path: filepath.Join(base, "gone"),
		LastSeen: twoDaysAgo, MissingSince: twoDaysAgo}
	hostile := layout.Entry{ID: hostileProjectID, Name: "clone", Path: filepath.Join(base, "clone"),
		LastSeen: twoDaysAgo, MissingSince: twoDaysAgo}
	writeRegistry(t, home, gone, hostile)
	goneBackups := filepath.Join(home, "backups", gone.Key())
	if err := os.MkdirAll(goneBackups, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goneBackups, "snap.db.gz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := prepare(""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(goneBackups); !os.IsNotExist(err) {
		t.Errorf("the deleted project's backups are removed: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("a folder outside the backups folder was removed: %v", err)
	}
}
