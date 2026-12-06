package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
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
	awayFromUTC(t)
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

// The sessions file must parse, or the start sets it aside, so the two
// versions differ only in spacing.
const (
	archivedSessions = "[]"
	currentSessions  = "[ ]"
)

// archivedProject fills the project (two tasks, a team and sessions),
// archives it, then changes all three, as a week of work after the archive
// would. It gives the archive's path.
func archivedProject(t *testing.T, cfg *config.Config, pl place) string {
	t.Helper()
	withTasks(t, cfg, pl)
	writeFile(t, pl.proj.TeamFile(), "archived team")
	writeFile(t, cfg.Sessions.File, archivedSessions)
	var out bytes.Buffer
	if _, err := runCommand([]string{"archive"}, &out); err != nil {
		t.Fatalf("archive: %v", err)
	}
	zips := archivesOf(t, pl)
	if len(zips) != 1 {
		t.Fatalf("one archive is made: %v\n%s", zips, out.String())
	}
	db, err := openDatabase(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Storage().Tasks.Create(context.Background(), &domain.Task{ID: "TASK-003", Title: "after the archive"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, pl.proj.TeamFile(), "current team")
	writeFile(t, cfg.Sessions.File, currentSessions)
	return zips[0]
}

// archivesOf lists the project's archives folder.
func archivesOf(t *testing.T, pl place) []string {
	t.Helper()
	dir, err := pl.home.ProjectArchives(pl.proj.Key())
	if err != nil {
		t.Fatal(err)
	}
	zips, _ := filepath.Glob(filepath.Join(dir, "*.zip"))
	return zips
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// zipHolds reads what an archive holds, by entry name.
func zipHolds(t *testing.T, path string) map[string]string {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	holds := map[string]string{}
	for _, f := range zr.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			t.Fatal(err)
		}
		holds[f.Name] = string(b)
	}
	return holds
}

// TestAnArchiveRestoreKeepsTheCurrentTeam: an archive restore overwrote the
// team and sessions files, and only the database got a copy first.
func TestAnArchiveRestoreKeepsTheCurrentTeam(t *testing.T) {
	inProject(t)
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	zipPath := archivedProject(t, cfg, pl)

	var out bytes.Buffer
	if _, err := runCommand([]string{"restore", zipPath}, &out); err != nil {
		t.Fatalf("restore: %v\n%s", err, out.String())
	}
	if n := taskCount(t, cfg); n != 2 {
		t.Errorf("the archive's tasks are back: %d tasks", n)
	}
	if team, sessions := readFile(t, pl.proj.TeamFile()), readFile(t, cfg.Sessions.File); team != "archived team" || sessions != archivedSessions {
		t.Errorf("the archive's team and sessions are back: %q, %q", team, sessions)
	}
	var kept string
	for _, z := range archivesOf(t, pl) {
		if strings.HasSuffix(z, "Z-"+backup.BeforeRestore+".zip") {
			kept = z
		}
	}
	if kept == "" {
		t.Fatalf("a before-restore archive is kept: %v", archivesOf(t, pl))
	}
	holds := zipHolds(t, kept)
	if holds["team.json"] != "current team" || holds[filepath.Base(cfg.Sessions.File)] != currentSessions {
		t.Errorf("the kept archive holds the team and sessions as they were: %q", holds)
	}
	if _, ok := holds[filepath.Base(cfg.Storage.Path)]; !ok {
		t.Errorf("the kept archive holds the database: %q", holds)
	}
	if !strings.Contains(out.String(), "kept the current data as "+kept) || !strings.Contains(out.String(), "restore "+kept+"` undoes this restore") {
		t.Errorf("the output names the copy and how to undo the restore:\n%s", out.String())
	}

	// And it does undo it.
	out.Reset()
	if _, err := runCommand([]string{"restore", kept}, &out); err != nil {
		t.Fatalf("restore the kept archive: %v\n%s", err, out.String())
	}
	if n := taskCount(t, cfg); n != 3 {
		t.Errorf("the tasks from before the restore are back: %d tasks", n)
	}
	if team := readFile(t, pl.proj.TeamFile()); team != "current team" {
		t.Errorf("the team from before the restore is back: %q", team)
	}
}

// TestAnArchiveRestoreStopsWhenItsCopyFails: the -force rule of a restore
// holds for the archive an archive restore keeps.
func TestAnArchiveRestoreStopsWhenItsCopyFails(t *testing.T) {
	inProject(t)
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	zipPath := archivedProject(t, cfg, pl)
	takeArchive = func(context.Context, *storage.SQLite, []string, string) error {
		return errors.New("the disk is full")
	}
	t.Cleanup(func() { takeArchive = backup.Archive })

	var out bytes.Buffer
	_, err = runCommand([]string{"restore", zipPath}, &out)
	if err == nil || !strings.Contains(err.Error(), "restore -force") {
		t.Errorf("an archive restore that cannot keep a copy first stops, and says how to go on: %v\n%s", err, out.String())
	}
	if n, team := taskCount(t, cfg), readFile(t, pl.proj.TeamFile()); n != 3 || team != "current team" {
		t.Errorf("nothing was changed: %d tasks, team %q", n, team)
	}
	out.Reset()
	if _, err := runCommand([]string{"restore", "-force", zipPath}, &out); err != nil {
		t.Fatalf("restore -force: %v\n%s", err, out.String())
	}
	if n, team := taskCount(t, cfg), readFile(t, pl.proj.TeamFile()); n != 2 || team != "archived team" {
		t.Errorf("-force restores anyway: %d tasks, team %q", n, team)
	}
	if !strings.Contains(out.String(), "restoring anyway") {
		t.Errorf("-force says the copy failed:\n%s", out.String())
	}
}

// TestAnArchiveRestoreAfterClearNeedsNoCopy: after `archive -clear` there is
// no database, team or sessions to keep, so a copy that cannot be made stops
// nothing.
func TestAnArchiveRestoreAfterClearNeedsNoCopy(t *testing.T) {
	inProject(t)
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	withTasks(t, cfg, pl)
	writeFile(t, pl.proj.TeamFile(), "archived team")
	var out bytes.Buffer
	if _, err := runCommand([]string{"archive", "-clear"}, &out); err != nil {
		t.Fatalf("archive -clear: %v", err)
	}
	zips := archivesOf(t, pl)
	if len(zips) != 1 {
		t.Fatalf("one archive is made: %v", zips)
	}
	takeArchive = func(context.Context, *storage.SQLite, []string, string) error {
		return errors.New("the disk is full")
	}
	t.Cleanup(func() { takeArchive = backup.Archive })

	out.Reset()
	if _, err := runCommand([]string{"restore", zips[0]}, &out); err != nil {
		t.Fatalf("restore: %v\n%s", err, out.String())
	}
	if n, team := taskCount(t, cfg), readFile(t, pl.proj.TeamFile()); n != 2 || team != "archived team" {
		t.Errorf("the archive is restored: %d tasks, team %q", n, team)
	}
	if strings.Contains(out.String(), "kept the current data") {
		t.Errorf("nothing is kept when there is nothing to keep:\n%s", out.String())
	}
}

// TestARefusedArchiveKeepsNoCopy: an archive holding a file a project's
// archive never holds is refused before a copy is kept or anything changes.
func TestARefusedArchiveKeepsNoCopy(t *testing.T) {
	inProject(t)
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	withTasks(t, cfg, pl)
	writeFile(t, pl.proj.TeamFile(), "current team")
	zipPath := filepath.Join(t.TempDir(), "from-elsewhere.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, name := range []string{filepath.Base(cfg.Storage.Path), "team.json", "project.json"} {
		if _, err := zw.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	_, err = runCommand([]string{"restore", zipPath}, &out)
	if err == nil || !strings.Contains(err.Error(), `"project.json"`) || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("the archive is refused, naming the entry: %v\n%s", err, out.String())
	}
	if n, team := taskCount(t, cfg), readFile(t, pl.proj.TeamFile()); n != 2 || team != "current team" {
		t.Errorf("nothing was changed: %d tasks, team %q", n, team)
	}
	if zips := archivesOf(t, pl); len(zips) != 0 {
		t.Errorf("no copy is kept for a refused archive: %v", zips)
	}
	list, _ := backup.List(pl.home.BackupDir(pl.proj))
	for _, s := range list {
		if s.Reason == backup.BeforeRestore {
			t.Errorf("no backup is kept for a refused archive: %s", s.Path)
		}
	}
}

// TestTwoArchivesNeverShareAName: archives were named in local time to the
// second, so a second archive within the second overwrote the first, and
// they sat in one folder with copies named in UTC.
func TestTwoArchivesNeverShareAName(t *testing.T) {
	awayFromUTC(t)
	inProject(t)
	_, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for range 2 {
		if _, err := runCommand([]string{"archive"}, &out); err != nil {
			t.Fatalf("archive: %v", err)
		}
	}
	zips := archivesOf(t, pl)
	if len(zips) != 2 {
		t.Fatalf("both archives are kept: %v", zips)
	}
	for _, z := range zips {
		head, ok := strings.CutSuffix(filepath.Base(z), "Z.zip")
		taken, err := time.Parse("20060102-150405.000", head)
		if d := time.Since(taken); !ok || err != nil || d < -time.Minute || d > time.Minute {
			t.Errorf("%s is named by its time in UTC (%v, %v off)", filepath.Base(z), err, d)
		}
	}
}

// TestAnArchiveRestoreKeepsTheTeamWhenThereIsNoDatabase: the team and
// sessions an archive replaces are kept even when there is no database.
func TestAnArchiveRestoreKeepsTheTeamWhenThereIsNoDatabase(t *testing.T) {
	inProject(t)
	cfg, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	zipPath := archivedProject(t, cfg, pl)
	for _, f := range []string{cfg.Storage.Path, cfg.Storage.Path + "-wal", cfg.Storage.Path + "-shm"} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if _, err := runCommand([]string{"restore", zipPath}, &out); err != nil {
		t.Fatalf("restore: %v\n%s", err, out.String())
	}
	var kept []string
	for _, z := range archivesOf(t, pl) {
		if strings.HasSuffix(z, "Z-"+backup.BeforeRestore+".zip") {
			kept = append(kept, z)
		}
	}
	if len(kept) != 1 || zipHolds(t, kept[0])["team.json"] != "current team" {
		t.Errorf("the team as it was is kept: %v\n%s", kept, out.String())
	}
}

// TestACutShortArchiveRestoreNamesEveryFileLeft: an archive restore sets
// aside the team and sessions files too, wherever they are kept.
func TestACutShortArchiveRestoreNamesEveryFileLeft(t *testing.T) {
	hidden, elsewhere := t.TempDir(), t.TempDir()
	dbPath := filepath.Join(hidden, "ritam.db")
	team, sessions := filepath.Join(hidden, "team.json"), filepath.Join(elsewhere, "sessions.json")
	tag := ".20260101-120000.000Z.replaced"
	for _, p := range []string{dbPath + tag, team + tag, sessions + tag, team + ".restoring", sessions + ".restoring"} {
		writeFile(t, p, "")
	}
	msg := replacedNotice(dbPath, team, sessions, team)
	for _, want := range []string{"ritam.db" + tag, "team.json" + tag, sessions + tag, "team.json.restoring", sessions + ".restoring"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the notice names %s: %s", want, msg)
		}
	}
	if strings.Contains(msg, "ritam.db.restoring") {
		t.Errorf("the notice names only what is there: %s", msg)
	}
	if strings.Contains(msg, team+tag) || strings.Count(msg, "team.json"+tag) != 1 {
		t.Errorf("a file beside the database is named once, by its name alone: %s", msg)
	}
}

// awayFromUTC sets the local time zone to UTC+5:30 for the test, so a time
// read or written in the wrong zone shows whatever the machine's own zone
// is.
func awayFromUTC(t *testing.T) {
	saved := time.Local
	time.Local = time.FixedZone("UTC+5:30", 5*3600+1800)
	t.Cleanup(func() { time.Local = saved })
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
	// An archive restore sets the team aside too.
	_, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, pl.proj.TeamFile()+".20260101-120000.000Z.replaced", "old team")
	if _, pl, err = prepare(""); err != nil {
		t.Fatal(err)
	}
	notices := strings.Join(pl.notices, "\n")
	if !strings.Contains(notices, "20260101-120000.000Z.replaced") || !strings.Contains(notices, ".restoring") ||
		!strings.Contains(notices, "team.json.20260101-120000.000Z.replaced") {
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
