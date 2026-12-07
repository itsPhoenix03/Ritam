package layout

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"ritam/internal/brand"
)

// hostileID climbs out of the backups folder. It is joined by hand because
// filepath.Join would clean the ".." away.
var hostileID = strings.Join([]string{"x", "..", "..", "..", "victim"}, string(filepath.Separator))

// clonedProject makes a project folder whose hidden folder holds a
// project.json with id, as a clone or a copy would bring it.
func clonedProject(t *testing.T, id string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "cloned")
	hidden := filepath.Join(root, brand.HiddenDir())
	if err := os.MkdirAll(hidden, 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]string{"id": id})
	if err := os.WriteFile(filepath.Join(hidden, "project.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestAProjectIDFromAClonedFolderStaysInsideTheAppHome: the id in
// .ritam/project.json travels with clones, and it became part of the
// backups folder and the log file without any check.
func TestAProjectIDFromAClonedFolderStaysInsideTheAppHome(t *testing.T) {
	setHome(t, brand.Name)
	h, err := ResolveHome()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := LoadRegistry(h.ProjectsFile())
	if err != nil {
		t.Fatal(err)
	}
	p, err := OpenProject(clonedProject(t, hostileID), reg)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(p.ID) {
		t.Errorf("an id that is not ritam's own form is replaced, got %q", p.ID)
	}
	if p.RefusedID != hostileID {
		t.Errorf("the refused id is reported for the start-up notice, got %q", p.RefusedID)
	}
	if got := filepath.Dir(h.BackupDir(p)); got != h.BackupsDir() {
		t.Errorf("backups go to %s, outside %s", h.BackupDir(p), h.BackupsDir())
	}
	if got := filepath.Dir(h.LogPath(p)); got != h.LogsDir() {
		t.Errorf("the log goes to %s, outside %s", h.LogPath(p), h.LogsDir())
	}
	// The replacement is written back, so the project keeps it.
	again, err := OpenProject(p.Root, reg)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != p.ID || again.RefusedID != "" {
		t.Errorf("the next start keeps the new id %s, got %q (refused %q)", p.ID, again.ID, again.RefusedID)
	}
}

// TestARecordedHostileIDIsNotReused: a registry an earlier version wrote may
// hold a hostile id for the project's path; a project whose project.json is
// gone must not take it back from there.
func TestARecordedHostileIDIsNotReused(t *testing.T) {
	setHome(t, brand.Name)
	h, err := ResolveHome()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "plain")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	reg := &Registry{entries: []Entry{{ID: hostileID, Name: "plain", Path: root, LastSeen: time.Now()}}}
	p, err := OpenProject(root, reg)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidID(p.ID) {
		t.Errorf("the registry's hostile id was reused: %q", p.ID)
	}
	if filepath.Dir(h.BackupDir(p)) != h.BackupsDir() {
		t.Errorf("backups go to %s, outside %s", h.BackupDir(p), h.BackupsDir())
	}
}

func TestValidID(t *testing.T) {
	if !ValidID("0a1b2c3d") {
		t.Error("0a1b2c3d is the form ritam makes")
	}
	for _, id := range []string{"0A1B2C3D", "0a1b2c3", "0a1b2c3d4", "../x", "x/..", "C:", "", hostileID} {
		if ValidID(id) {
			t.Errorf("%q must not be a valid id", id)
		}
	}
}

// TestRegistryDropsUnsafeIDs: an id that could name anything but one folder
// is dropped when the registry is read, reported, and never written back.
func TestRegistryDropsUnsafeIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "projects.json")
	data, _ := json.Marshal([]Entry{
		{ID: "x/../../victim", Name: "bad", Path: filepath.Join(t.TempDir(), "bad")},
		{ID: "away1", Name: "good", Path: filepath.Join(t.TempDir(), "good")},
	})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(es []Entry) (out []string) {
		for _, e := range es {
			out = append(out, e.ID)
		}
		return out
	}
	if got := ids(reg.Entries()); !slices.Equal(got, []string{"away1"}) {
		t.Errorf("entries = %v, want only away1", got)
	}
	if got := reg.Recovered(); len(got) != 1 || !strings.Contains(got[0], "x/../../victim") {
		t.Errorf("the dropped entry is reported: %v", got)
	}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	if got := reg.Recovered(); len(got) != 1 {
		t.Errorf("the dropped entry is reported once, not again at every save: %v", got)
	}
	saved, _ := os.ReadFile(path)
	if strings.Contains(string(saved), "victim") {
		t.Errorf("the unsafe id was written back:\n%s", saved)
	}
}

// TestProjectBackupsRefusesOtherFolders: only a folder directly inside the
// backups folder may be named, so nothing outside it is ever removed.
func TestProjectBackupsRefusesOtherFolders(t *testing.T) {
	h := Home{Root: t.TempDir()}
	if dir, err := h.ProjectBackups("myproj-0a1b2c3d"); err != nil || filepath.Dir(dir) != h.BackupsDir() {
		t.Errorf("a project's key names its folder: %q, %v", dir, err)
	}
	bad := []string{"", ".", "..", "a/b", "../x", "x/../../y"}
	if runtime.GOOS == "windows" {
		bad = append(bad, `a\b`, `..\x`, `C:\x`)
	}
	for _, key := range bad {
		if dir, err := h.ProjectBackups(key); err == nil {
			t.Errorf("%q must be refused, got %s", key, dir)
		}
		if dir, err := h.ProjectArchives(key); err == nil {
			t.Errorf("archives: %q must be refused, got %s", key, dir)
		}
	}
}

// TestProjectKeyFiltersTheID: the id goes through the same filter as the
// name, so even an id that got past the checks cannot add a separator.
func TestProjectKeyFiltersTheID(t *testing.T) {
	if got := projectKey("myproj", "0a1b2c3d"); got != "myproj-0a1b2c3d" {
		t.Errorf("a valid key is unchanged, got %q", got)
	}
	if got := projectKey("myproj", hostileID); strings.ContainsAny(got, `/\`) {
		t.Errorf("the key must not hold a separator: %q", got)
	}
}
