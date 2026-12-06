package backup

import (
	"context"
	"maps"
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

// TestAFailedArchiveRestoreLeavesEveryFileAsItWas: an archive restore that
// stops part-way, here at a sessions file another process holds open, puts
// back every file it had set aside, the team file and database among them.
func TestAFailedArchiveRestoreLeavesEveryFileAsItWas(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	db := openDB(t, filepath.Join(src, "ritam.db"))
	addTask(t, db, "archived")
	team, sessions := filepath.Join(src, "team.json"), filepath.Join(src, "sessions.json")
	for _, p := range []string{team, sessions} {
		if err := os.WriteFile(p, []byte("archived"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(src, "a.zip")
	if err := Archive(ctx, db, []string{team, sessions}, out); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	hidden := currentProject(t)
	teamTo, sessionsTo := filepath.Join(hidden, "team.json"), filepath.Join(hidden, "sessions.json")
	if err := os.WriteFile(sessionsTo, []byte("current sessions"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := folderFiles(t, hidden)
	held, err := os.Open(sessionsTo)
	if err != nil {
		t.Fatal(err)
	}
	err = RestoreArchive(out, filepath.Join(hidden, "ritam.db"), teamTo, sessionsTo)
	_ = held.Close()
	if err == nil {
		t.Error("a restore that cannot set the sessions file aside must fail")
	}
	if after := folderFiles(t, hidden); !maps.Equal(before, after) {
		t.Errorf("every file is as it was:\nbefore %v\nafter  %v", before, after)
	}
}
