// Package fsutil holds the two file habits ritam's small shared files need:
// a lock that holds across processes, and a write that survives a power cut.
//
// A sync.Mutex only orders the goroutines of one process, while the app
// home is shared by every ritam on the machine. A rename without fsync can
// leave an empty file behind after a power cut on most file systems: the
// rename reaches the disk before the data does.
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Lock takes an exclusive lock on the file at path (created if needed) and
// returns the function that releases it. Another process holding it is
// waited for, up to wait, so a crowd of instances queues rather than fails;
// past that it is an error rather than an endless hang. The OS drops the
// lock when its holder dies, so a crash never leaves it stuck.
func Lock(path string, wait time.Duration) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	deadline := time.Now().Add(wait)
	pause := time.Millisecond
	for {
		err := tryLock(f)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("lock %s: still held by another process after %s: %w", path, wait, err)
		}
		time.Sleep(pause)
		if pause < 20*time.Millisecond {
			pause *= 2
		}
	}
}

// WriteAtomic replaces the file at path with data: a uniquely named
// temporary file beside it, flushed to disk, renamed over the old one, and
// the folder flushed too where the platform allows. A crash at any point
// leaves either the old file or the new one, never an empty one, and two
// writers never share a temporary file. The file is readable by its owner
// only. On Windows a reader of the old file is waited for a moment (see
// RetryInUse).
func WriteAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	SyncDir(dir)
	return nil
}

// SetAside renames a file ritam cannot read to <path>.bad-<time>, so it
// is kept for a human to look at, and returns the new name. On Windows a
// reader of the file is waited for a moment (see RetryInUse).
func SetAside(path string) (string, error) {
	bad := AsideName(path)
	if err := rename(path, bad); err != nil {
		return "", err
	}
	return bad, nil
}

// RetryInUse runs op, which renames, replaces or removes a file, and runs
// it again for up to a second while Windows refuses because another
// process has the file open. Unlike other systems, Windows will neither
// replace nor move a file someone is reading, and readers such as another
// ritam, the file guard, an indexer or a virus scanner looking at a new
// file let go within milliseconds. Past the second, op's own error is
// returned. Elsewhere op runs once.
func RetryInUse(op func() error) error {
	deadline := time.Now().Add(time.Second)
	pause := 5 * time.Millisecond
	for {
		err := op()
		if !inUse(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(pause)
		pause = min(2*pause, 100*time.Millisecond)
	}
}

// rename is os.Rename, waiting a moment for a reader (see RetryInUse).
func rename(from, to string) error {
	return RetryInUse(func() error { return os.Rename(from, to) })
}

// AsideName is the name SetAside gives what it moves aside from path now:
// <path>.bad-<time>.
func AsideName(path string) string {
	return path + ".bad-" + time.Now().Format("20060102-150405.000")
}
