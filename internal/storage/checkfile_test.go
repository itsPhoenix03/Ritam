package storage

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestCheckFileTellsADatabaseFromAnythingElse: a restore replaces the
// database only with a file this build opens. The empty file passes
// SQLite's own check at version 0, which is why the version is checked.
func TestCheckFileTellsADatabaseFromAnythingElse(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenSQLite(filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	// Big enough that half of it lacks whole pages.
	if _, err := s.db.Exec("CREATE TABLE filler(x BLOB)"); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if _, err := s.db.Exec("INSERT INTO filler VALUES (randomblob(10000))"); err != nil {
			t.Fatal(err)
		}
	}
	snap := filepath.Join(dir, "snap.db")
	if err := s.Snapshot(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	newer := filepath.Join(dir, "newer.db")
	if err := s.Snapshot(context.Background(), newer); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	if err := CheckFile(snap); err != nil {
		t.Errorf("a snapshot is a database: %v", err)
	}
	for _, f := range []string{snap + "-wal", snap + "-shm", snap + ".lock"} {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("checking left %s beside the file", filepath.Base(f))
		}
	}

	data, err := os.ReadFile(snap)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	raw, err := OpenSQLite(newer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.db.Exec(fmt.Sprintf("PRAGMA user_version = %d", len(migrations)+1)); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	// A page whose type byte is wrong: quick_check reports it as a row
	// rather than failing the query, so the row itself must be read.
	pageSize := int(binary.BigEndian.Uint16(data[16:18]))
	if pageSize == 1 {
		pageSize = 65536
	}
	corrupt := append([]byte(nil), data...)
	corrupt[2*pageSize] = 0xFF
	missing := filepath.Join(dir, "missing.db")
	for name, path := range map[string]string{
		"text":    write("text.db", []byte("this is not a database")),
		"half":    write("half.db", data[:len(data)/2]),
		"corrupt": write("corrupt.db", corrupt),
		"empty":   write("empty.db", nil),
		"newer":   newer,
		"missing": missing,
	} {
		if err := CheckFile(path); err == nil {
			t.Errorf("%s: CheckFile must refuse it", name)
		}
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("checking a missing file created it: the check must only read")
	}
}

// TestCloseKeepingLockKeepsOtherRitamsOut: a restore closes the database
// but keeps its lock until the new file is in place.
func TestCloseKeepingLockKeepsOtherRitamsOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	release, err := s.CloseKeepingLock()
	if err != nil {
		t.Fatal(err)
	}
	// A deferred Close, say, must not drop the lock the caller still holds.
	_ = s.Close()
	var locked *ErrLocked
	if other, err := OpenSQLite(path); !errors.As(err, &locked) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("while the lock is kept, another open is refused: %v", err)
	}
	release()
	other, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("once the lock is released, the database opens: %v", err)
	}
	_ = other.Close()
}
