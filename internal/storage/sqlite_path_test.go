package storage

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"ritam/internal/domain"
)

// TestSQLiteOpensTheFileItWasGiven: the DSN is read as a URI, so a '#' in a
// project path ended the path there and '%41' was decoded to 'A'. Two C#
// projects then shared one database outside both, each under its own lock.
func TestSQLiteOpensTheFileItWasGiven(t *testing.T) {
	base := t.TempDir()
	names := []string{"C#ProjectA", "C#ProjectB", "100%41done", "50% off", "a&b=c", "x;y"}
	if runtime.GOOS != "windows" {
		names = append(names, "why?not") // '?' cannot be in a Windows file name
	}
	for i, name := range names {
		path := filepath.Join(base, name, ".ritam", "ritam.db")
		db, err := OpenSQLite(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Cleanup(func() { _ = db.Close() })
		file := mainFile(t, db.db)
		if !strings.EqualFold(filepath.Clean(file), filepath.Clean(path)) {
			t.Errorf("%s: SQLite opened %s instead of %s", name, file, path)
		}
		if tasks, _ := db.Storage().Tasks.List(ctx()); len(tasks) != 0 {
			t.Errorf("%s: a new project sees another project's tasks: %v", name, ids(tasks))
		}
		id := domain.TaskID(fmt.Sprintf("TASK-%03d", i+1))
		if err := db.Storage().Tasks.Create(ctx(), &domain.Task{ID: id}); err != nil {
			t.Fatal(err)
		}
		// The pragmas still ride on the DSN after the escaping.
		var mode string
		if err := db.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || !strings.EqualFold(mode, "wal") {
			t.Errorf("%s: journal_mode = %q (%v), want wal", name, mode, err)
		}
	}
}

// mainFile is the file SQLite opened as the main database.
func mainFile(t *testing.T, db *sql.DB) string {
	t.Helper()
	var file string
	if err := db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestFileURI(t *testing.T) {
	cases := []struct{ path, want string }{
		{`/home/me/app/.ritam/ritam.db`, `file:/home/me/app/.ritam/ritam.db`},
		{`/src/C#App/ritam.db`, `file:/src/C%23App/ritam.db`},
		{`/src/100%41done/ritam.db`, `file:/src/100%2541done/ritam.db`},
		{`/src/50%/ritam.db`, `file:/src/50%25/ritam.db`},
		{`/src/why?not/ritam.db`, `file:/src/why%3fnot/ritam.db`},
		{`/src/a b/ritam.db`, `file:/src/a b/ritam.db`},
		{`/src/a&b=c;d/ritam.db`, `file:/src/a&b=c;d/ritam.db`},
		{`/src/Projekt-Ünïcødé/ritam.db`, `file:/src/Projekt-Ünïcødé/ritam.db`},
		// '%' is escaped once only: the '%' the escapes add is never escaped again.
		{`/src/%23/ritam.db`, `file:/src/%2523/ritam.db`},
	}
	if runtime.GOOS == "windows" {
		cases = append(cases,
			struct{ path, want string }{`C:\Users\me\C#App\.ritam\ritam.db`, `file:C:/Users/me/C%23App/.ritam/ritam.db`},
			struct{ path, want string }{`\\server\share\p\ritam.db`, `file:////server/share/p/ritam.db`},
		)
	}
	for _, c := range cases {
		if got := fileURI(c.path); got != c.want {
			t.Errorf("fileURI(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

// TestSQLiteOpensADatabaseOnAShare: a project on a network share has a UNC
// path, which as file://server/share/... gave SQLite an authority it
// refuses, so such a project never opened. The test reaches its own
// temporary folder through the drive's admin share, and skips where that is
// not reachable (it needs administrator rights).
func TestSQLiteOpensADatabaseOnAShare(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("UNC paths are Windows paths")
	}
	base := t.TempDir()
	vol := filepath.VolumeName(base)
	if len(vol) != 2 || vol[1] != ':' {
		t.Skipf("the temporary folder %s is not on a drive letter", base)
	}
	for _, host := range []string{"127.0.0.1", "localhost"} {
		share := `\\` + host + `\` + vol[:1] + `$` + base[len(vol):]
		if _, err := os.Stat(share); err != nil {
			t.Skipf("the admin share is not reachable here: %v", err)
		}
		path := filepath.Join(share, host, "ritam.db")
		db, err := OpenSQLite(path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if err := db.Storage().Tasks.Create(ctx(), &domain.Task{ID: "TASK-001"}); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		// The same file, opened through the drive letter, holds the task.
		local, err := OpenSQLite(filepath.Join(base, host, "ritam.db"))
		if err != nil {
			t.Fatal(err)
		}
		tasks, _ := local.Storage().Tasks.List(ctx())
		_ = local.Close()
		if len(tasks) != 1 {
			t.Errorf("%s: the task written through the share is not in the file: %v", host, ids(tasks))
		}
	}
}

// TestOpenSQLiteChecksTheFileItOpened: a database whose main file is not the
// path asked for is refused, whatever made the two differ.
func TestOpenSQLiteChecksTheFileItOpened(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ritam.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := checkMainFile(db.db, path); err != nil {
		t.Fatalf("the file it opened: %v", err)
	}
	other := filepath.Join(dir, "other.db")
	err = checkMainFile(db.db, other)
	if err == nil || !strings.Contains(err.Error(), "instead of") {
		t.Fatalf("checkMainFile with another path = %v, want an \"opened ... instead of ...\" error", err)
	}
}
