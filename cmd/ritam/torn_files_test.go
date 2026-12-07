package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ritam/internal/brand"
	"ritam/internal/fsutil"
	"ritam/internal/layout"
)

// TestATornProjectsFileDoesNotStopEveryCommand: every command reads the
// record of known projects at start, and an empty one stopped them all,
// the TUI included, until the human found the file and deleted it.
func TestATornProjectsFileDoesNotStopEveryCommand(t *testing.T) {
	home, _ := inProject(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "projects.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if _, err := runCommand([]string{"where"}, &out); err != nil {
		t.Fatalf("a torn record must not stop the command: %v", err)
	}
	if !strings.Contains(out.String(), "projects.json.bad-") {
		t.Errorf("the human is told where the torn file was kept:\n%s", out.String())
	}
}

// TestATornProjectsFileIsToldByRename: rename reads the record of known
// projects on its own, so it too says where a torn one was kept.
func TestATornProjectsFileIsToldByRename(t *testing.T) {
	if len(brand.FormerNames) == 0 {
		t.Skip("there is no former name to rename from")
	}
	home, _ := inProject(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "projects.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if _, err := runCommand([]string{"rename", "-from", brand.FormerNames[0]}, &out); err != nil {
		t.Fatalf("a torn record must not stop the command: %v", err)
	}
	if !strings.Contains(out.String(), "projects.json.bad-") {
		t.Errorf("the human is told where the torn file was kept:\n%s", out.String())
	}
}

// TestTheOldModelsFileIsMovedAsARecordedWrite: what an older version
// learned about models moves from the project's hidden folder into the
// app home at start. The file guard of another ritam running a turn keeps
// it only if the move is recorded like every ritam's write to the app
// home's shared files.
func TestTheOldModelsFileIsMovedAsARecordedWrite(t *testing.T) {
	home, project := inProject(t)
	old := filepath.Join(project, brand.HiddenDir(), "models.json")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte(`{"models":{}}`)
	if err := os.WriteFile(old, content, 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var out strings.Builder
	if _, err := runCommand([]string{"where"}, &out); err != nil {
		t.Fatal(err)
	}
	models := layout.Home{Root: home}.ModelsFile()
	if got, err := os.ReadFile(models); err != nil || string(got) != string(content) {
		t.Fatalf("the old file is moved into the app home: %q %v", got, err)
	}
	var recorded bool
	err := fsutil.SharedWrites{Home: home}.Locked(func(explained func(file, from, to string, since time.Time) bool) {
		recorded = explained(models, "", fsutil.Version(content), start)
	})
	if err != nil || !recorded {
		t.Errorf("the move is recorded: %v", err)
	}
}
