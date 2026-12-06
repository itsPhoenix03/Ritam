package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"ritam/internal/backup"
	"ritam/internal/domain"
	"ritam/internal/storage"
)

// TestRestoreKeepsTheLockWhileItReplacesTheFile: the restore closed the
// database, which dropped its lock, before the swap, so a ritam started
// meanwhile could open the old file and keep writing to it.
func TestRestoreKeepsTheLockWhileItReplacesTheFile(t *testing.T) {
	inProject(t)
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	db, err := openDatabase(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := db.Storage().Tasks.Create(ctx, &domain.Task{ID: "TASK-001", Title: "kept"}); err != nil {
		t.Fatal(err)
	}
	snap, err := backup.Take(ctx, db, pl.home.BackupDir(pl.proj), "manual")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	var during error
	restoreSnapshot = func(snapshot, dbPath string) error {
		other, err := storage.OpenSQLite(dbPath)
		if err == nil {
			_ = other.Close()
		}
		during = err
		return backup.Restore(snapshot, dbPath)
	}
	t.Cleanup(func() { restoreSnapshot = backup.Restore })
	var out bytes.Buffer
	if _, err := runCommand([]string{"restore", snap}, &out); err != nil {
		t.Fatalf("restore: %v\n%s", err, out.String())
	}
	var locked *storage.ErrLocked
	if !errors.As(during, &locked) {
		t.Errorf("while the file is replaced, another ritam is kept out: %v", during)
	}
	if other, err := storage.OpenSQLite(cfg.Storage.Path); err != nil {
		t.Errorf("once restored, the database opens: %v", err)
	} else {
		_ = other.Close()
	}
}

// TestACutShortRestoreIsNamedAtStart: a restore stopped mid-swap leaves the
// database missing and the old one set aside; the next start would make an
// empty database without a word.
func TestACutShortRestoreIsNamedAtStart(t *testing.T) {
	inProject(t)
	cfg, _, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	aside := cfg.Storage.Path + ".20260101-120000.000Z.replaced"
	if err := os.WriteFile(aside, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Storage.Path+".restoring", []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	notices := strings.Join(pl.notices, "\n")
	if !strings.Contains(notices, "20260101-120000.000Z.replaced") || !strings.Contains(notices, ".restoring") {
		t.Errorf("the start names what the restore left: %v", pl.notices)
	}

	// With the database in place, what is left is only a leftover.
	if err := os.WriteFile(cfg.Storage.Path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, pl, err = prepare(""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(pl.notices, "\n"), ".replaced") {
		t.Errorf("nothing to say when the database is there: %v", pl.notices)
	}
}
