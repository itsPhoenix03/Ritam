package fsutil

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// SharedWrites is the record every ritam on the machine keeps of its
// writes to the app home's shared files: the record of known projects, the
// hook approvals, what was learned about models. Each ritam's file guard
// reads it to tell another ritam's write, or its own, from an agent's,
// which it puts back.
//
// A write is recorded as the change it made, from one version of the file
// to the next, not as the version it left, and a guard accepts a change
// only when recorded writes lead from the version it last saw to the one it
// finds. So a ritam that saves the record of known projects on top of an
// agent's edit, which no ritam recorded, does not make that edit look like
// its own: the guard still finds no way to it.
//
// An agent that can write the app home can forge this record: one at
// access level 3, outside any sandbox. Such an agent can do worse already.
//
// The files and the record are written under one lock that holds across
// processes, guard.lock in the home. Within a process it is taken by the
// first caller and let go by the last, so a write made inside another (a
// grant saved inside the guard's write of the record of known projects)
// does not wait for itself. It does not keep this process's goroutines
// apart: the callers' own locks do that.
type SharedWrites struct {
	// Home is the app home, where the record and the lock are kept.
	Home string
	// Wait is how long another ritam's hold of the lock is waited for; ten
	// seconds when zero.
	Wait time.Duration
}

// sharedWrite is one recorded write: it took File from the version From
// to the version To (see Version) at At.
type sharedWrite struct {
	File string    `json:"file"`
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
}

// keepSharedWrites is how long a write stays in the record. A guard looks
// only at writes made since it last read a file, at most a turn ago.
const keepSharedWrites = 24 * time.Hour

// Version names a version of a file in the record: the SHA-256 of its
// content, in hex. No file at all is the version "".
func Version(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// versionAt is the version of the file at path now, and false when it
// cannot be read: a change to or from that is never recorded.
func versionAt(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", true
	}
	if err != nil {
		return "", false
	}
	return Version(data), true
}

// Write takes the lock, runs write, and records the change it made to
// file, if any. A record that cannot be written leaves the change
// unrecorded, and the other ritams' guards then put it back as they would
// an agent's. When the lock cannot be taken, write does not run.
func (s SharedWrites) Write(file string, write func() error) error {
	h, err := s.hold()
	if err != nil {
		return err
	}
	defer h.release()
	from, readFrom := versionAt(file)
	err = write()
	if to, readTo := versionAt(file); readFrom && readTo && to != from {
		h.note(s.recordPath(), sharedWrite{File: filepath.Clean(file), From: from, To: to, At: time.Now()})
	}
	return err
}

// Locked runs fn under the lock. explained reports whether recorded
// writes, made at or after since, took file from the version from to the
// version to. When the lock cannot be taken, fn does not run.
func (s SharedWrites) Locked(fn func(explained func(file, from, to string, since time.Time) bool)) error {
	h, err := s.hold()
	if err != nil {
		return err
	}
	defer h.release()
	h.mu.Lock()
	writes := readSharedWrites(s.recordPath())
	h.mu.Unlock()
	slices.SortStableFunc(writes, func(a, b sharedWrite) int { return a.At.Compare(b.At) })
	fn(func(file, from, to string, since time.Time) bool { return leads(writes, file, from, to, since) })
	return nil
}

// leads reports whether writes, oldest first and made at or after since,
// took file from the version from to the version to, each starting from
// where an earlier one left it. A file whose version did not change, only
// its mode, was not written by a ritam.
func leads(writes []sharedWrite, file, from, to string, since time.Time) bool {
	reached := map[string]bool{from: true}
	for _, w := range writes {
		if reached[w.From] && !w.At.Before(since) && samePath(w.File, file) {
			reached[w.To] = true
		}
	}
	return from != to && reached[to]
}

// samePath compares paths the way the OS does.
func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (s SharedWrites) recordPath() string { return filepath.Join(s.Home, "guard-writes.json") }

// readSharedWrites reads the record at path. A missing or unreadable one
// holds nothing: what it held is then put back as an agent's change would
// be, which fails closed.
func readSharedWrites(path string) []sharedWrite {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var writes []sharedWrite
	if json.Unmarshal(data, &writes) != nil {
		return nil
	}
	return writes
}

// holds are this process's holds of each home's lock, by its file.
var (
	holdsMu sync.Mutex
	holds   = map[string]*sharedHold{}
)

// sharedHold is this process's hold of one home's lock: taken by the first
// caller and let go by the last.
type sharedHold struct {
	// mu guards count and unlock, and the reading and writing of the record.
	mu     sync.Mutex
	count  int
	unlock func()
}

// hold takes the home's lock for this process, or counts one more caller
// when this process holds it already.
func (s SharedWrites) hold() (*sharedHold, error) {
	path := filepath.Clean(filepath.Join(s.Home, "guard.lock"))
	holdsMu.Lock()
	h := holds[path]
	if h == nil {
		h = &sharedHold{}
		holds[path] = h
	}
	holdsMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.count == 0 {
		unlock, err := Lock(path, cmp.Or(s.Wait, 10*time.Second))
		if err != nil {
			return nil, err
		}
		h.unlock = unlock
	}
	h.count++
	return h, nil
}

// release lets go of one caller's hold, and of the lock with the last.
func (h *sharedHold) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.count--; h.count == 0 {
		h.unlock()
		h.unlock = nil
	}
}

// note adds w to the record at path, and forgets the writes older than
// keepSharedWrites.
func (h *sharedHold) note(path string, w sharedWrite) {
	h.mu.Lock()
	defer h.mu.Unlock()
	writes := slices.DeleteFunc(readSharedWrites(path), func(old sharedWrite) bool {
		return old.At.Before(w.At.Add(-keepSharedWrites))
	})
	data, err := json.MarshalIndent(append(writes, w), "", "  ")
	if err == nil {
		_ = WriteAtomic(path, data)
	}
}
