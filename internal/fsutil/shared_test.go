package fsutil

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// sharedHome is a home with a file in it, shared by every ritam.
func sharedHome(t *testing.T, content string) (s SharedWrites, file string) {
	t.Helper()
	home := t.TempDir()
	file = filepath.Join(home, "projects.json")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return SharedWrites{Home: home}, file
}

// writeShared writes content to file through s.
func writeShared(t *testing.T, s SharedWrites, file, content string) {
	t.Helper()
	if err := s.Write(file, func() error { return os.WriteFile(file, []byte(content), 0o600) }); err != nil {
		t.Fatal(err)
	}
}

// explains asks s whether writes made since took file from one content to
// another.
func explains(t *testing.T, s SharedWrites, file, from, to string, since time.Time) bool {
	t.Helper()
	var got bool
	if err := s.Locked(func(explained func(file, from, to string, since time.Time) bool) {
		got = explained(file, from, to, since)
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

// TestAWriteIsRecordedAsTheChangeItMade: a guard that last saw v1 accepts
// v2 only through a write recorded from v1 to v2, made since it saw v1.
func TestAWriteIsRecordedAsTheChangeItMade(t *testing.T) {
	s, file := sharedHome(t, "v1")
	seen := time.Now()
	writeShared(t, s, file, "v2")

	v0, v1, v2 := Version([]byte("v0")), Version([]byte("v1")), Version([]byte("v2"))
	if !explains(t, s, file, v1, v2, seen) {
		t.Error("the recorded write explains the change from v1 to v2")
	}
	if explains(t, s, file, v0, v2, seen) {
		t.Error("a write from v1 does not explain a change from v0: an unrecorded change led to v1")
	}
	if explains(t, s, file, v1, v2, time.Now()) {
		t.Error("a write made before the guard last read the file explains nothing")
	}
	if explains(t, s, filepath.Join(s.Home, "models.json"), v1, v2, seen) {
		t.Error("a write to one file explains nothing about another")
	}
	if explains(t, s, file, v2, v2, seen) {
		t.Error("a file whose content did not change, only its mode, was not written by a ritam")
	}
	if runtime.GOOS == "windows" && !explains(t, s, strings.ToUpper(file), v1, v2, seen) {
		t.Error("on Windows a file is the same file however its name is cased")
	}
}

// TestWritesAreFollowedInTheOrderTheyWereMade: two ritams writing one after
// the other lead from the first version to the last, but not backwards.
func TestWritesAreFollowedInTheOrderTheyWereMade(t *testing.T) {
	s, file := sharedHome(t, "v1")
	seen := time.Now()
	writeShared(t, s, file, "v2")
	writeShared(t, s, file, "v3")
	v1, v2, v3 := Version([]byte("v1")), Version([]byte("v2")), Version([]byte("v3"))
	if !explains(t, s, file, v1, v3, seen) {
		t.Error("v1 to v2, then v2 to v3, lead from v1 to v3")
	}
	if explains(t, s, file, v3, v1, seen) || explains(t, s, file, v2, v1, seen) {
		t.Error("no write leads back to v1")
	}

	s2, file2 := sharedHome(t, "v2")
	seen = time.Now()
	writeShared(t, s2, file2, "v3") // v2 to v3 first
	if err := os.WriteFile(file2, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeShared(t, s2, file2, "v2") // then v1 to v2
	if explains(t, s2, file2, v1, v3, seen) {
		t.Error("a write from v2 made before v1 became v2 does not lead from v1 to v3")
	}
}

// TestWritesAreFollowedByWhenTheyWereMade: the goroutines of one ritam
// share its hold of the lock, so a write can reach the record after one
// made later. The record is followed by when each write was made, not by
// where it stands.
func TestWritesAreFollowedByWhenTheyWereMade(t *testing.T) {
	s, file := sharedHome(t, "v3")
	v1, v2, v3 := Version([]byte("v1")), Version([]byte("v2")), Version([]byte("v3"))
	now := time.Now()
	writes := []sharedWrite{
		{File: file, From: v2, To: v3, At: now.Add(-time.Second)},
		{File: file, From: v1, To: v2, At: now.Add(-2 * time.Second)},
	}
	data, _ := json.Marshal(writes)
	if err := os.WriteFile(s.recordPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if !explains(t, s, file, v1, v3, now.Add(-time.Minute)) {
		t.Error("v1 to v2, made first but recorded second, then v2 to v3, lead from v1 to v3")
	}
}

// TestMakingAndRemovingTheFileAreRecorded: no file at all is a version
// too, so a ritam that makes the file (the models file moved into the app
// home) or takes it away (a torn record set aside) is followed.
func TestMakingAndRemovingTheFileAreRecorded(t *testing.T) {
	s := SharedWrites{Home: t.TempDir()}
	file := filepath.Join(s.Home, "models.json")
	seen := time.Now()
	writeShared(t, s, file, "v1")
	if err := s.Write(file, func() error { return os.Remove(file) }); err != nil {
		t.Fatal(err)
	}
	v1 := Version([]byte("v1"))
	if !explains(t, s, file, "", v1, seen) {
		t.Error("the file made is recorded as a write from no file")
	}
	if !explains(t, s, file, v1, "", seen) {
		t.Error("the file removed is recorded as a write that left no file")
	}
}

// TestAChangeToOrFromWhatCouldNotBeReadIsNotRecorded: a folder in the
// file's place has no version. A write that replaced it, or left one, is
// not recorded as a write from or to no file, which a guard that last saw
// no file there would take as explaining what it finds.
func TestAChangeToOrFromWhatCouldNotBeReadIsNotRecorded(t *testing.T) {
	s := SharedWrites{Home: t.TempDir()}
	file := filepath.Join(s.Home, "models.json")
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	seen := time.Now()
	err := s.Write(file, func() error {
		if err := os.Remove(file); err != nil {
			return err
		}
		return os.WriteFile(file, []byte("v1"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Write(file, func() error {
		if err := os.Remove(file); err != nil {
			return err
		}
		return os.Mkdir(file, 0o700)
	})
	if err != nil {
		t.Fatal(err)
	}
	v1 := Version([]byte("v1"))
	if explains(t, s, file, "", v1, seen) || explains(t, s, file, v1, "", seen) {
		t.Error("nothing is recorded to or from what could not be read")
	}
}

// TestTheSharedRecordForgetsOldWrites: writes older than a day are dropped
// as the record is added to; a guard never looks so far back.
func TestTheSharedRecordForgetsOldWrites(t *testing.T) {
	s, file := sharedHome(t, "v1")
	old := []sharedWrite{
		{File: file, From: "a", To: "b", At: time.Now().Add(-25 * time.Hour)},
		{File: file, From: "b", To: "c", At: time.Now().Add(-23 * time.Hour)},
	}
	data, _ := json.Marshal(old)
	if err := os.WriteFile(s.recordPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	writeShared(t, s, file, "v2")

	got := readSharedWrites(s.recordPath())
	if len(got) != 2 || got[0].From != "b" || got[1].To != Version([]byte("v2")) {
		t.Errorf("only the writes of the last day are kept: %+v", got)
	}
}

// TestAnUnreadableRecordHoldsNothing: a torn record explains no change, so
// every change is put back as an agent's would be, and the next write
// starts it again.
func TestAnUnreadableRecordHoldsNothing(t *testing.T) {
	s, file := sharedHome(t, "v1")
	seen := time.Now()
	if err := os.WriteFile(s.recordPath(), []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	v1, v2 := Version([]byte("v1")), Version([]byte("v2"))
	if explains(t, s, file, v1, v2, seen) {
		t.Error("a torn record explains nothing")
	}
	writeShared(t, s, file, "v2")
	if !explains(t, s, file, v1, v2, seen) {
		t.Error("the next write is recorded")
	}
}

// TestAWriteInsideAnotherDoesNotWaitForItself: the guard's write of the
// record of known projects runs the registry's save, which takes the lock
// too; a lock that does not know its own process would wait for itself.
func TestAWriteInsideAnotherDoesNotWaitForItself(t *testing.T) {
	s, file := sharedHome(t, "v1")
	s.Wait = 200 * time.Millisecond
	err := s.Write(file, func() error {
		return s.Write(file, func() error { return os.WriteFile(file, []byte("v2"), 0o600) })
	})
	if err != nil {
		t.Fatalf("the inner write must not wait for the outer one: %v", err)
	}
	if !explains(t, s, file, Version([]byte("v1")), Version([]byte("v2")), time.Now().Add(-time.Minute)) {
		t.Error("the write is recorded")
	}
}

// TestAnotherRitamsHoldIsWaitedForThenRefused: a write waits for another
// process's hold of the lock, and past the wait does not run at all.
func TestAnotherRitamsHoldIsWaitedForThenRefused(t *testing.T) {
	s, file := sharedHome(t, "v1")
	s.Wait = 50 * time.Millisecond
	unlock, err := Lock(filepath.Join(s.Home, "guard.lock"), time.Second) // another process
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	if err := s.Write(file, func() error { ran = true; return nil }); err == nil || ran {
		t.Errorf("the write must not run while another process holds the lock: %v, ran %v", err, ran)
	}
	if err := s.Locked(func(func(string, string, string, time.Time) bool) { ran = true }); err == nil || ran {
		t.Errorf("nor may a check: %v, ran %v", err, ran)
	}
	unlock()
	writeShared(t, s, file, "v2")
}
