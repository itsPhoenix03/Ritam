package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestAFailedRestoreLeavesTheDatabaseAsItWas: another process (an indexer, a
// virus scanner, a database browser) holding the -wal open made Restore fail
// after it had deleted the database, and the restored copy with it, so the
// next start made an empty database without a word.
func TestAFailedRestoreLeavesTheDatabaseAsItWas(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.db")
	db := openDB(t, path)
	addTask(t, db, "current")
	snap, err := Take(context.Background(), db, filepath.Join(dir, "backups"), "manual")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	err = Restore(snap, path)
	_ = held.Close()
	if err == nil {
		t.Error("a restore that cannot move the -wal aside must fail")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the database must be left where it was: %v", err)
	}
	if _, err := os.Stat(path + ".restoring"); err == nil {
		t.Error("the restored copy is not left behind")
	}
}
