package layout

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"ritam/internal/brand"
)

// TestAStaleRegistryDoesNotUndoAnotherInstancesGrant: Save kept this
// process's copy of every entry it had loaded.
func TestAStaleRegistryDoesNotUndoAnotherInstancesGrant(t *testing.T) {
	h := Home{Root: setHome(t, brand.Name)}
	setup, _ := LoadRegistry(h.ProjectsFile())
	open := func(name string) Project {
		root := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		p, err := OpenProject(root, setup)
		if err != nil {
			t.Fatal(err)
		}
		if err := setup.Touch(p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p, q := open("p"), open("q")
	if err := setup.SetGrant(p.ID, AccessGrant{Path: p.Root, Level: 3}); err != nil {
		t.Fatal(err)
	}

	a, _ := LoadRegistry(h.ProjectsFile()) // the instance running in p
	b, _ := LoadRegistry(h.ProjectsFile()) // the instance running in q, started earlier
	if err := a.SetGrant(p.ID, AccessGrant{Path: p.Root, Level: 0}); err != nil {
		t.Fatal(err)
	}
	if err := b.SetGrant(q.ID, AccessGrant{Path: q.Root, Level: 1}); err != nil {
		t.Fatal(err)
	}

	fresh, _ := LoadRegistry(h.ProjectsFile())
	if g, ok := fresh.Grant(p.ID, p.Root); !ok || g.Level != 0 {
		t.Errorf("p's access was lowered to 0 and must stay there, got %d (%v)", g.Level, ok)
	}
	if g, ok := fresh.Grant(q.ID, q.Root); !ok || g.Level != 1 {
		t.Errorf("q's own change is kept, got %d (%v)", g.Level, ok)
	}
}

// openIn makes a project folder called name and opens it with reg, which
// records it.
func openIn(t *testing.T, reg *Registry, name string) Project {
	t.Helper()
	root := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := OpenProject(root, reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Touch(p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestTwoInstancesTouchingAtOnceKeepBothProjects: twenty instances start
// at once, each in its own project, and every project is recorded.
func TestTwoInstancesTouchingAtOnceKeepBothProjects(t *testing.T) {
	h := Home{Root: setHome(t, brand.Name)}
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		root := filepath.Join(t.TempDir(), fmt.Sprintf("p%02d", i))
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			reg, err := LoadRegistry(h.ProjectsFile())
			if err == nil {
				var p Project
				if p, err = OpenProject(root, reg); err == nil {
					err = reg.Touch(p)
				}
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	fresh, err := LoadRegistry(h.ProjectsFile())
	if err != nil {
		t.Fatal(err)
	}
	if got := len(fresh.Entries()); got != n {
		t.Errorf("all %d projects are recorded, got %d", n, got)
	}
}

// TestRemoveIsNotUndoneByAStaleInstance: A forgets a project, then B, which
// loaded the record before, records its own; the project stays forgotten.
func TestRemoveIsNotUndoneByAStaleInstance(t *testing.T) {
	h := Home{Root: setHome(t, brand.Name)}
	setup, _ := LoadRegistry(h.ProjectsFile())
	gone := openIn(t, setup, "gone")

	a, _ := LoadRegistry(h.ProjectsFile())
	b, _ := LoadRegistry(h.ProjectsFile())
	if err := a.Remove(gone.ID); err != nil {
		t.Fatal(err)
	}
	q := openIn(t, b, "q")

	fresh, _ := LoadRegistry(h.ProjectsFile())
	if _, ok := fresh.Find(gone.ID); ok {
		t.Error("the removed project came back")
	}
	if _, ok := fresh.Find(q.ID); !ok {
		t.Error("B's own project is recorded")
	}
	if _, ok := b.Find(gone.ID); ok {
		t.Error("B's copy is the file as it is after its save")
	}
}

// TestAFailedSaveKeepsItsChangesForTheNext: a save that cannot read the
// file writes nothing, and the next save writes the change all the same.
func TestAFailedSaveKeepsItsChangesForTheNext(t *testing.T) {
	h := Home{Root: setHome(t, brand.Name)}
	reg, _ := LoadRegistry(h.ProjectsFile())
	p := openIn(t, reg, "p")

	if err := os.Rename(h.ProjectsFile(), h.ProjectsFile()+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(h.ProjectsFile(), 0o700); err != nil { // in the file's way
		t.Fatal(err)
	}
	if err := reg.SetKeep(p.ID); err == nil {
		t.Fatal("a save that cannot read the file must fail")
	}
	if err := os.Remove(h.ProjectsFile()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(h.ProjectsFile()+".away", h.ProjectsFile()); err != nil {
		t.Fatal(err)
	}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	fresh, _ := LoadRegistry(h.ProjectsFile())
	if e, ok := fresh.Find(p.ID); !ok || !e.Keep {
		t.Errorf("the change from the failed save is written by the next: %+v", e)
	}
}

// TestASavedChangeIsNotMadeAgain: a change, once written, is not applied
// again by the next save, which would undo what another ritam changed
// since: a grant one ritam lowered and another then raised.
func TestASavedChangeIsNotMadeAgain(t *testing.T) {
	h := Home{Root: setHome(t, brand.Name)}
	setup, _ := LoadRegistry(h.ProjectsFile())
	p := openIn(t, setup, "p")
	a, _ := LoadRegistry(h.ProjectsFile())
	b, _ := LoadRegistry(h.ProjectsFile())
	if err := a.SetGrant(p.ID, AccessGrant{Path: p.Root, Level: 0}); err != nil {
		t.Fatal(err)
	}
	if err := b.SetGrant(p.ID, AccessGrant{Path: p.Root, Level: 2}); err != nil {
		t.Fatal(err)
	}
	if err := a.Touch(p); err != nil {
		t.Fatal(err)
	}
	fresh, _ := LoadRegistry(h.ProjectsFile())
	if g, ok := fresh.Grant(p.ID, p.Root); !ok || g.Level != 2 {
		t.Errorf("the grant raised since stays, got %d (%v)", g.Level, ok)
	}
}
