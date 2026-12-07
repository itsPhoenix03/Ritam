package layout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ritam/internal/brand"
	"ritam/internal/fsutil"
)

// TestATornProjectsFileIsKeptAside: an empty projects.json, left by a power
// cut, stopped every command with "unexpected end of JSON input" until the
// human found the file and deleted it.
func TestATornProjectsFileIsKeptAside(t *testing.T) {
	h := Home{Root: setHome(t, brand.Name)}
	if err := os.MkdirAll(h.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.ProjectsFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	reg, err := LoadRegistry(h.ProjectsFile())
	if err != nil {
		t.Fatalf("a torn record must not stop ritam: %v", err)
	}
	if got := reg.Entries(); len(got) != 0 {
		t.Errorf("no entries can be read from it: %+v", got)
	}
	kept, _ := filepath.Glob(h.ProjectsFile() + ".bad-*")
	if len(kept) != 1 {
		t.Fatalf("the torn file is kept aside once: %v", kept)
	}
	if got := reg.Recovered(); len(got) != 1 || !strings.Contains(got[0], "could not be read") ||
		!strings.Contains(got[0], kept[0]) || !strings.Contains(got[0], h.BackupsDir()) {
		t.Errorf("the notice says where the file was kept and where the backups are: %v", got)
	}
	// Setting it aside is recorded like any ritam's write to the app home, so
	// the file guard of another ritam running a turn does not put it back.
	var recorded bool
	err = fsutil.SharedWrites{Home: h.Root}.Locked(func(explained func(file, from, to string, since time.Time) bool) {
		recorded = explained(h.ProjectsFile(), fsutil.Version(nil), "", start)
	})
	if err != nil || !recorded {
		t.Errorf("setting the torn file aside is recorded: %v", err)
	}

	// Projects are recorded again as they are opened.
	root := filepath.Join(t.TempDir(), "p")
	_ = os.MkdirAll(root, 0o755)
	p, err := OpenProject(root, reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Touch(p); err != nil {
		t.Fatal(err)
	}
	if fresh, err := LoadRegistry(h.ProjectsFile()); err != nil || len(fresh.Entries()) != 1 {
		t.Errorf("a new record is written: %v", err)
	}
}
