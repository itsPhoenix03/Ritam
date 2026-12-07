package layout

import (
	"os"
	"testing"

	"ritam/internal/brand"
)

// TestASaveThatCannotReplaceTheFileKeepsItsChanges: on Windows a reader
// that holds the record open past the wait (a virus scanner, an indexer)
// stops the rename that writes it. The change is not lost: the next save
// writes it.
func TestASaveThatCannotReplaceTheFileKeepsItsChanges(t *testing.T) {
	h := Home{Root: setHome(t, brand.Name)}
	reg, _ := LoadRegistry(h.ProjectsFile())
	p := openIn(t, reg, "p")

	reader, err := os.Open(h.ProjectsFile())
	if err != nil {
		t.Fatal(err)
	}
	err = reg.SetKeep(p.ID)
	_ = reader.Close()
	if err == nil {
		t.Fatal("a save that cannot replace the file must fail")
	}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	fresh, _ := LoadRegistry(h.ProjectsFile())
	if e, ok := fresh.Find(p.ID); !ok || !e.Keep {
		t.Errorf("the change from the failed save is written by the next: %+v", e)
	}
}
