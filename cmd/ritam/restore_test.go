package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ritam/internal/backup"
	"ritam/internal/brand"
	"ritam/internal/config"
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

// TestRestoreLatestSkipsTheSafetyCopy: `restore latest` took the newest
// snapshot, which after a restore is the copy that restore kept.
func TestRestoreLatestSkipsTheSafetyCopy(t *testing.T) {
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
	periodic, err := backup.Take(ctx, db, pl.home.BackupDir(pl.proj), "periodic")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Storage().Tasks.Create(ctx, &domain.Task{ID: "TASK-002", Title: "replaced"}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	var out bytes.Buffer
	if _, err := runCommand([]string{"restore", "latest"}, &out); err != nil {
		t.Fatalf("first restore: %v\n%s", err, out.String())
	}
	out.Reset()
	if _, err := runCommand([]string{"restore", "latest"}, &out); err != nil {
		t.Fatalf("second restore: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), filepath.Base(periodic)) {
		t.Errorf("restore latest must not pick the copy the last restore kept:\n%s", out.String())
	}
}

func taskCount(t *testing.T, cfg *config.Config) int {
	t.Helper()
	db, err := openDatabase(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	n, err := countTasks(db)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// withTasks fills the project's database: one task, a periodic backup of
// it, then a second task the backup lacks.
func withTasks(t *testing.T, cfg *config.Config, pl place) {
	t.Helper()
	db, err := openDatabase(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.Storage().Tasks.Create(ctx, &domain.Task{ID: "TASK-001", Title: "in the backup"}); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Take(ctx, db, pl.home.BackupDir(pl.proj), "periodic"); err != nil {
		t.Fatal(err)
	}
	if err := db.Storage().Tasks.Create(ctx, &domain.Task{ID: "TASK-002", Title: "added after"}); err != nil {
		t.Fatal(err)
	}
}

func failToSnapshot(t *testing.T) {
	takeSnapshot = func(context.Context, *storage.SQLite, string, string) (string, error) {
		return "", errors.New("the disk is full")
	}
	t.Cleanup(func() { takeSnapshot = backup.Take })
}

// TestRestoreStopsWhenTheSafetyCopyFails: a copy that failed was dropped
// silently, and the restore replaced the data with no copy kept.
func TestRestoreStopsWhenTheSafetyCopyFails(t *testing.T) {
	inProject(t)
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	withTasks(t, cfg, pl)
	failToSnapshot(t)

	var out bytes.Buffer
	_, err = runCommand([]string{"restore", "latest"}, &out)
	if err == nil || !strings.Contains(err.Error(), "restore -force") {
		t.Errorf("a restore that cannot keep a copy first stops, and says how to go on: %v\n%s", err, out.String())
	}
	if n := taskCount(t, cfg); n != 2 {
		t.Errorf("nothing was changed: %d tasks", n)
	}
	out.Reset()
	if _, err := runCommand([]string{"restore", "-force", "latest"}, &out); err != nil {
		t.Fatalf("restore -force: %v\n%s", err, out.String())
	}
	if n := taskCount(t, cfg); n != 1 {
		t.Errorf("with -force the restore runs: %d tasks", n)
	}
	if !strings.Contains(out.String(), "the disk is full") {
		t.Errorf("-force still says the copy failed:\n%s", out.String())
	}
}

// TestRestoreKeepsACopyOfAnEmptyDatabase: the copy was skipped when the
// database held no tasks, and a count that failed read as none.
func TestRestoreKeepsACopyOfAnEmptyDatabase(t *testing.T) {
	inProject(t)
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	db, err := openDatabase(cfg)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := backup.Take(context.Background(), db, pl.home.BackupDir(pl.proj), "manual")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	var out bytes.Buffer
	if _, err := runCommand([]string{"restore", snap}, &out); err != nil {
		t.Fatalf("restore: %v\n%s", err, out.String())
	}
	list, _ := backup.List(pl.home.BackupDir(pl.proj))
	kept := false
	for _, s := range list {
		kept = kept || s.Reason == backup.BeforeRestore
	}
	if !kept || !strings.Contains(out.String(), "kept the current data as") {
		t.Errorf("a database with no tasks is kept too: %+v\n%s", list, out.String())
	}
}

// TestARestoreWhereThereIsNoDatabaseNeedsNoCopy: after `archive -clear`
// there is nothing to keep, so a copy that cannot be taken stops nothing.
func TestARestoreWhereThereIsNoDatabaseNeedsNoCopy(t *testing.T) {
	inProject(t)
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	withTasks(t, cfg, pl)
	for _, f := range []string{cfg.Storage.Path, cfg.Storage.Path + "-wal", cfg.Storage.Path + "-shm"} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	failToSnapshot(t)

	var out bytes.Buffer
	if _, err := runCommand([]string{"restore", "latest"}, &out); err != nil {
		t.Fatalf("restore: %v\n%s", err, out.String())
	}
	if n := taskCount(t, cfg); n != 1 {
		t.Errorf("the backup is restored: %d tasks", n)
	}
}

// TestRestoreLatestWithOnlyRestoreCopies: when every backup is a copy an
// earlier restore kept, latest picks none of them and says how to choose.
func TestRestoreLatestWithOnlyRestoreCopies(t *testing.T) {
	inProject(t)
	_, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	dir := pl.home.BackupDir(pl.proj)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "20260102-100000.000-before-restore.db.gz"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := runCommand([]string{"restore", "latest"}, &out); err == nil || !strings.Contains(err.Error(), "restore <file>") {
		t.Errorf("latest names no copy a restore kept, and says how to pick one: %v", err)
	}
}

// TestTheOfferToRestoreNamesTheBackupRestoreLatestPicks: the start-up offer
// gave the date of the newest snapshot, which may be a copy a restore kept.
func TestTheOfferToRestoreNamesTheBackupRestoreLatestPicks(t *testing.T) {
	_, project := inProject(t)
	_, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	dir := pl.home.BackupDir(pl.proj)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"20260101-100000.000-periodic", "20260102-100000.000-before-restore"} {
		if err := os.WriteFile(filepath.Join(dir, name+".db.gz"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(project, brand.HiddenDir())); err != nil {
		t.Fatal(err)
	}
	if _, pl, err = prepare(""); err != nil {
		t.Fatal(err)
	}
	notices := strings.Join(pl.notices, "\n")
	if !strings.Contains(notices, "2026-01-01 10:00") || strings.Contains(notices, "2026-01-02") {
		t.Errorf("the offer names the backup `restore latest` picks: %v", pl.notices)
	}
}

// TestBackupTimesAreShownInLocalTime: snapshots are named in UTC, and every
// place that shows one gives its time in the human's own.
func TestBackupTimesAreShownInLocalTime(t *testing.T) {
	saved := time.Local
	time.Local = time.FixedZone("UTC+5:30", 5*3600+1800)
	t.Cleanup(func() { time.Local = saved })
	_, project := inProject(t)
	_, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	dir := pl.home.BackupDir(pl.proj)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "20260101-090000.000Z-manual.db.gz"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"backups", "list"}, {"restore"}} {
		var out bytes.Buffer
		if _, err := runCommand(args, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(out.String(), "2026-01-01 14:30:00") {
			t.Errorf("%v shows the time in local time:\n%s", args, out.String())
		}
	}
	if err := os.RemoveAll(filepath.Join(project, brand.HiddenDir())); err != nil {
		t.Fatal(err)
	}
	if _, pl, err = prepare(""); err != nil {
		t.Fatal(err)
	}
	if notices := strings.Join(pl.notices, "\n"); !strings.Contains(notices, "2026-01-01 14:30") {
		t.Errorf("the offer to restore shows the time in local time: %v", pl.notices)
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
