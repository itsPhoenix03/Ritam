package backup

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/storage"
)

func openDB(t *testing.T, path string) *storage.SQLite {
	t.Helper()
	db, err := storage.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func addTask(t *testing.T, db *storage.SQLite, title string) domain.TaskID {
	t.Helper()
	repo := db.Storage().Tasks
	n, err := repo.NextSequence(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tk := &domain.Task{ID: domain.TaskID(fmt.Sprintf("TASK-%03d", n)), Title: title, CreatedAt: time.Now()}
	if err := repo.Create(context.Background(), tk); err != nil {
		t.Fatal(err)
	}
	return tk.ID
}

func TestSnapshotsAreTakenOnlyWhenSomethingChanged(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db := openDB(t, filepath.Join(dir, "p.db"))
	defer db.Close()
	m := New(db, filepath.Join(dir, "backups"), 2, nil)

	if p, err := m.Snapshot(ctx, "exit"); err != nil || p != "" {
		t.Fatalf("nothing changed, so no snapshot: %q %v", p, err)
	}
	addTask(t, db, "one")
	first, err := m.Snapshot(ctx, "task-finished")
	if err != nil || first == "" {
		t.Fatalf("a change should be backed up: %q %v", first, err)
	}
	if p, _ := m.Snapshot(ctx, "periodic"); p != "" {
		t.Error("an unchanged database is not backed up twice")
	}

	// Only the newest two are kept.
	for i := 0; i < 3; i++ {
		time.Sleep(2 * time.Millisecond)
		addTask(t, db, "more")
		if _, err := m.Snapshot(ctx, "periodic"); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := List(m.Dir())
	if len(list) != 2 || list[0].Reason != "periodic" || !list[0].Taken.After(list[1].Taken) {
		t.Fatalf("want the newest 2 snapshots, newest first: %+v", list)
	}
}

// fakeSnapshots writes empty snapshot files with the given stamps.
func fakeSnapshots(t *testing.T, dir string, stamps ...string) []string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, s := range stamps {
		p := filepath.Join(dir, s+"-periodic"+suffix)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	return paths
}

// TestPruneNeverDeletesTheNewestWhateverKeepSays: a keep of -1 used to panic
// with an index out of range, and a keep of 0 deleted every snapshot, the
// one `ritam backups now` had just taken included.
func TestPruneNeverDeletesTheNewestWhateverKeepSays(t *testing.T) {
	for _, keep := range []int{0, -1} {
		t.Run(fmt.Sprint(keep), func(t *testing.T) {
			dir := t.TempDir()
			paths := fakeSnapshots(t, dir, "20260101-100000.000", "20260101-110000.000", "20260101-120000.000")
			if err := Prune(dir, keep); err != nil {
				t.Fatal(err)
			}
			list, _ := List(dir)
			if len(list) != 1 || list[0].Path != paths[2] {
				t.Errorf("only the newest is kept: %+v", list)
			}
		})
	}
}

// TestSafetySnapshotsSurvivePruning: Prune kept the newest N whatever their
// reason, so an hour of periodic snapshots removed the safety copies.
func TestSafetySnapshotsSurvivePruning(t *testing.T) {
	dir := t.TempDir()
	names := []string{"20260101-090000.000-before-upgrade-v3", "20260101-091000.000-before-restore",
		"20260101-092000.000-manual"}
	for i := 0; i < 7; i++ {
		names = append(names, fmt.Sprintf("20260101-1%d0000.000-periodic", i))
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n+suffix), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Prune(dir, 5); err != nil {
		t.Fatal(err)
	}
	list, _ := List(dir)
	var reasons []string
	for _, s := range list {
		reasons = append(reasons, s.Reason)
	}
	for _, want := range []string{"before-upgrade-v3", "before-restore", "manual"} {
		if !slices.Contains(reasons, want) {
			t.Errorf("the %s snapshot was pruned: %v", want, reasons)
		}
	}
	if len(list) != 8 {
		t.Errorf("5 periodic and 3 safety snapshots are kept: %v", reasons)
	}
}

// TestPruneKeepsKeepPerSafetyClass: a kind of safety copy has keep of its
// own, and routine snapshots do not count against it.
func TestPruneKeepsKeepPerSafetyClass(t *testing.T) {
	dir := t.TempDir()
	var names []string
	for i := range 7 {
		names = append(names, fmt.Sprintf("20260101-1%d0000.000-manual", i))
	}
	names = append(names, "20260102-100000.000-periodic", "20260102-110000.000Z-periodic")
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n+suffix), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Prune(dir, 5); err != nil {
		t.Fatal(err)
	}
	list, _ := List(dir)
	var manual []string
	periodic := 0
	for _, s := range list {
		switch s.Reason {
		case "manual":
			manual = append(manual, filepath.Base(s.Path))
		case "periodic":
			periodic++
		}
	}
	if len(manual) != 5 || manual[4] != "20260101-120000.000-manual"+suffix || periodic != 2 {
		t.Errorf("the newest five manual and both periodic snapshots are kept: %v, %d periodic", manual, periodic)
	}
}

// TestSnapshotClasses: routine snapshots replace each other, every upgrade's
// copy is one kind, and a reason not known is a kind of its own.
func TestSnapshotClasses(t *testing.T) {
	for reason, want := range map[string]string{
		"periodic": "routine", "task-finished": "routine", "exit": "routine",
		"before-upgrade-v3": "before-upgrade", "before-upgrade-v12": "before-upgrade",
		"manual": "manual", "before-restore": "before-restore", "task-done": "task-done",
	} {
		if got := class(reason); got != want {
			t.Errorf("class(%q) = %q, want %q", reason, got, want)
		}
	}
}

// TestNewSnapshotsAreNamedInUTC: a name in local time repeats an hour when
// the clocks go back.
func TestNewSnapshotsAreNamedInUTC(t *testing.T) {
	awayFromUTC(t)
	dir := t.TempDir()
	db := openDB(t, filepath.Join(dir, "p.db"))
	defer db.Close()
	path, err := Take(context.Background(), db, filepath.Join(dir, "backups"), "manual")
	if err != nil {
		t.Fatal(err)
	}
	list, _ := List(filepath.Join(dir, "backups"))
	if len(list) != 1 || list[0].Reason != "manual" {
		t.Fatalf("the snapshot lists with its reason: %+v", list)
	}
	if d := time.Since(list[0].Taken); d < -time.Second || d > time.Second {
		t.Errorf("the time read back is %v off", d)
	}
	if want := list[0].Taken.UTC().Format(stamp) + "Z-manual" + suffix; filepath.Base(path) != want {
		t.Errorf("name %s, want %s", filepath.Base(path), want)
	}
}

// TestOldLocalNamesStillList: names written before, in local time, list and
// restore as they did.
func TestOldLocalNamesStillList(t *testing.T) {
	awayFromUTC(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "20260101-100000.000-before-upgrade-v3"+suffix), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 1, 1, 4, 30, 0, 0, time.UTC) // 10:00 at UTC+5:30
	list, _ := List(dir)
	if len(list) != 1 || !list[0].Taken.Equal(want) || list[0].Reason != "before-upgrade-v3" {
		t.Errorf("an old name lists as before: %+v, want %v", list, want)
	}
}

// TestSnapshotsListInTimeOrderWhateverTheirNames: names in local time and in
// UTC do not sort together by name.
func TestSnapshotsListInTimeOrderWhateverTheirNames(t *testing.T) {
	awayFromUTC(t)
	dir := t.TempDir()
	// 12:00 there is 06:30 UTC: older than 09:00 UTC, though its name sorts
	// after it.
	older := filepath.Join(dir, "20260101-120000.000-periodic"+suffix)
	newer := filepath.Join(dir, "20260101-090000.000Z-periodic"+suffix)
	for _, p := range []string{older, newer} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := List(dir)
	if len(list) != 2 || list[0].Path != newer {
		t.Errorf("newest first by time: %+v", list)
	}
	if err := Prune(dir, 1); err != nil {
		t.Fatal(err)
	}
	if list, _ := List(dir); len(list) != 1 || list[0].Path != newer {
		t.Errorf("pruning keeps the newest by time: %+v", list)
	}
}

// TestPruneSparesTheSnapshotJustTaken: with the clock set back, the snapshot
// just taken sorts behind an older one; it is kept all the same.
func TestPruneSparesTheSnapshotJustTaken(t *testing.T) {
	dir := t.TempDir()
	paths := fakeSnapshots(t, dir, "20260101-100000.000", "20991231-235959.000")
	if err := Prune(dir, 1, paths[0]); err != nil {
		t.Fatal(err)
	}
	list, _ := List(dir)
	if len(list) != 2 {
		t.Errorf("the spared snapshot and the newest are both kept: %+v", list)
	}
}

func TestASnapshotRestoresTheDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "p.db")
	db := openDB(t, path)
	id := addTask(t, db, "keep me")
	snap, err := Take(ctx, db, filepath.Join(dir, "backups"), "manual")
	if err != nil {
		t.Fatal(err)
	}
	addTask(t, db, "after the snapshot")
	_ = db.Close()

	if err := Restore(snap, path); err != nil {
		t.Fatal(err)
	}
	db = openDB(t, path)
	defer db.Close()
	tasks, _ := db.Storage().Tasks.List(ctx)
	if len(tasks) != 1 || tasks[0].ID != id {
		t.Errorf("the restored database should hold just the snapshot's task: %+v", tasks)
	}
}

// TestLatestSkipsTheCopiesRestoresKept: right after a restore, the copy it
// kept is the newest snapshot, and restoring it would undo the restore.
func TestLatestSkipsTheCopiesRestoresKept(t *testing.T) {
	list := []Snapshot{{Path: "c", Reason: BeforeRestore}, {Path: "b", Reason: "periodic"}, {Path: "a", Reason: "manual"}}
	if s, ok := Latest(list); !ok || s.Path != "b" {
		t.Errorf("Latest = %+v, %v; want b", s, ok)
	}
	if s, ok := Latest(list[:1]); ok {
		t.Errorf("only a copy a restore kept: Latest = %+v, want none", s)
	}
	if _, ok := Latest(nil); ok {
		t.Error("no snapshots: Latest must find none")
	}
}

// TestRestoreRefusesAFileThatIsNotADatabase: any gzip file replaced the
// database, and ritam then failed to start with "file is not a database".
func TestRestoreRefusesAFileThatIsNotADatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.db")
	db := openDB(t, path)
	addTask(t, db, "current")
	_ = db.Close()

	bogus := filepath.Join(dir, "bogus"+suffix)
	f, err := os.Create(bogus)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(f)
	_, _ = zw.Write([]byte("this is not a database"))
	_ = zw.Close()
	_ = f.Close()

	if err := Restore(bogus, path); err == nil {
		t.Error("restoring a file that is not a database must fail")
	}
	db, err = storage.OpenSQLite(path)
	if err != nil {
		t.Fatalf("the database must be left as it was: %v", err)
	}
	defer db.Close()
	if tasks, _ := db.Storage().Tasks.List(context.Background()); len(tasks) != 1 {
		t.Errorf("the current task must still be there: %d tasks", len(tasks))
	}
}

// TestRestoreLeavesNoOldWalBesideTheRestoredDatabase: SQLite would replay
// an old -wal into the database put in its place.
func TestRestoreLeavesNoOldWalBesideTheRestoredDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "p.db")
	db := openDB(t, path)
	id := addTask(t, db, "in the snapshot")
	snap, err := Take(ctx, db, filepath.Join(dir, "backups"), "manual")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	for _, f := range []string{path + "-wal", path + "-shm"} {
		if err := os.WriteFile(f, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := Restore(snap, path); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if name := e.Name(); name != "p.db" && name != "p.db.lock" && name != "backups" {
			t.Errorf("left beside the restored database: %s", name)
		}
	}
	db = openDB(t, path)
	defer db.Close()
	if tasks, _ := db.Storage().Tasks.List(ctx); len(tasks) != 1 || tasks[0].ID != id {
		t.Errorf("the restored database holds the snapshot's task: %+v", tasks)
	}
}

// TestSwapInPutsEverythingBackOnAFailure: a failure part-way through the
// swap leaves every file as it was.
func TestSwapInPutsEverythingBackOnAFailure(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	for name, content := range map[string]string{"a": "old a", "b": "old b", "a.new": "new a"} {
		if err := os.WriteFile(at(name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := swapIn([]string{at("a"), at("missing"), at("b")},
		[]move{{from: at("a.new"), to: at("a")}, {from: at("b.new"), to: at("b")}})
	if err == nil {
		t.Fatal("a move whose new file is missing must fail")
	}
	for name, want := range map[string]string{"a": "old a", "b": "old b", "a.new": "new a"} {
		if got, err := os.ReadFile(at(name)); err != nil || string(got) != want {
			t.Errorf("%s holds %q (%v), want %q", name, got, err, want)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 3 {
		t.Errorf("nothing else is left: %v", entries)
	}
}

// TestAnArchiveWhoseDatabaseIsNotOneLeavesTheCurrentOne: an archive's
// database goes through the same check and swap as a snapshot.
func TestAnArchiveWhoseDatabaseIsNotOneLeavesTheCurrentOne(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.db")
	db := openDB(t, path)
	addTask(t, db, "current")
	_ = db.Close()

	out := filepath.Join(dir, "bad.zip")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("p.db")
	_, _ = w.Write([]byte("this is not a database"))
	_ = zw.Close()
	_ = f.Close()

	if err := RestoreArchive(out, path); err == nil {
		t.Error("an archive whose database is not one must be refused")
	}
	db = openDB(t, path)
	defer db.Close()
	if tasks, _ := db.Storage().Tasks.List(context.Background()); len(tasks) != 1 {
		t.Errorf("the current task must still be there: %d tasks", len(tasks))
	}
	if _, err := os.Stat(path + ".restoring"); err == nil {
		t.Error("the refused copy is not left behind")
	}
}

func TestAnArchiveRestoresTheProject(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "p.db")
	db := openDB(t, path)
	addTask(t, db, "archived")
	out := filepath.Join(dir, "archives", "a.zip")
	if err := Archive(ctx, db, []string{filepath.Join(dir, "missing.json")}, out); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	other := filepath.Join(t.TempDir(), "p.db")
	if err := RestoreArchive(out, other); err != nil {
		t.Fatal(err)
	}
	db2 := openDB(t, other)
	defer db2.Close()
	if tasks, _ := db2.Storage().Tasks.List(ctx); len(tasks) != 1 || tasks[0].Title != "archived" {
		t.Errorf("the archive should bring back the tasks: %+v", tasks)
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
