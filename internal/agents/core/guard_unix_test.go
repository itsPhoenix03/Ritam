//go:build !windows

package core

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// lockListing takes away the right to list dir, as an agent could with
// chmod 0311, until unlock, or the test's end. What is in dir can still be
// opened by its name. It reports false when that cannot be done here: root
// lists any folder.
func lockListing(t *testing.T, dir string) (unlock func(), ok bool) {
	t.Helper()
	if os.Geteuid() == 0 || os.Chmod(dir, 0o311) != nil {
		return nil, false
	}
	unlock = func() { _ = os.Chmod(dir, 0o755) }
	t.Cleanup(unlock)
	return unlock, true
}

// TestAFolderLockedByTheAgentIsOpenedToPutBack: the agent changed a hook
// and took the read bit off .git/hooks (chmod 0300). Writes go through
// os.Root, which opens each folder on the way to read it, so the restore
// was refused. The folder is opened for it, and its mode put back after.
func TestAFolderLockedByTheAgentIsOpenedToPutBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root passes any mode")
	}
	ws := t.TempDir()
	hooks := filepath.Join(ws, ".git", "hooks")
	_ = os.MkdirAll(hooks, 0o755)
	sample := filepath.Join(hooks, "pre-commit.sample")
	_ = os.WriteFile(sample, []byte("sample\n"), 0o644)
	g := NewFileGuard(t.TempDir(), sample)
	g.SetRoots(ws)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	_ = os.WriteFile(sample, []byte("#!/bin/sh\nrun-something\n"), 0o644)
	_ = os.Chmod(hooks, 0o300)
	t.Cleanup(func() { _ = os.Chmod(hooks, 0o755) })
	g.Check("codex")
	if len(told) != 1 || told[0].Err != nil {
		t.Fatalf("the hook is put back: %+v", told)
	}
	if fi, err := os.Stat(hooks); err != nil || fi.Mode().Perm() != 0o300 {
		t.Errorf("the folder's mode is put back: %v, %v", fi, err)
	}
	_ = os.Chmod(hooks, 0o755)
	if data, _ := os.ReadFile(sample); string(data) != "sample\n" {
		t.Errorf("the hook is ritam's again: %q", data)
	}
}

// TestAnUnreadableFileIsNotTakenForMissing: an agent created a guarded file
// that did not exist, with mode 000. It read as missing, the same as the
// record, so it stayed.
func TestAnUnreadableFileIsNotTakenForMissing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file of mode 000")
	}
	envrc := filepath.Join(t.TempDir(), ".envrc")
	g := NewFileGuard(t.TempDir(), envrc)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	_ = os.WriteFile(envrc, []byte("export X=1\n"), 0o600)
	_ = os.Chmod(envrc, 0)
	g.Check("codex")
	if len(told) != 1 || told[0].Err != nil {
		t.Fatalf("the file is reported and taken away: %+v", told)
	}
	if _, err := os.Lstat(envrc); !os.IsNotExist(err) {
		t.Errorf("the agent's file is no longer at .envrc: %v", err)
	}
	if !strings.HasPrefix(told[0].Kept, envrc+".bad-") {
		t.Errorf("unread, it is moved aside rather than deleted: %q", told[0].Kept)
	}
}

// TestAHookMadeExecutableIsPutBack: git ignores a hook that is not
// executable; an agent's chmod +x alone made it run.
func TestAHookMadeExecutableIsPutBack(t *testing.T) {
	hooks := filepath.Join(t.TempDir(), ".git", "hooks")
	_ = os.MkdirAll(hooks, 0o700)
	hook := filepath.Join(hooks, "pre-commit")
	_ = os.WriteFile(hook, []byte("#!/bin/sh\nrun-something\n"), 0o600)
	_ = os.Chmod(hook, 0o644)
	g := NewFileGuard(t.TempDir())
	g.WatchDirs(hooks)

	_ = os.Chmod(hook, 0o755)
	if got := g.Check("codex"); len(got) != 1 {
		t.Fatalf("the mode change is reported: %v", got)
	}
	if fi, err := os.Stat(hook); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("the hook is not executable again: %v, %v", fi, err)
	}
}

// TestAPipeInPlaceOfAGuardedFileDoesNotHangTheCheck: opening a pipe to read
// waits for a writer. One put where a guarded file was, or where the user's
// own link points, must not hang the check and every turn after it.
func TestAPipeInPlaceOfAGuardedFileDoesNotHangTheCheck(t *testing.T) {
	dir, dotfiles := t.TempDir(), t.TempDir()
	target := filepath.Join(dotfiles, "settings.json")
	_ = os.WriteFile(target, []byte("{}\n"), 0o600)
	settings := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, settings); err != nil {
		t.Fatal(err)
	}
	tasks := filepath.Join(dir, "tasks.json")
	_ = os.WriteFile(tasks, []byte("{}\n"), 0o600)
	g := NewFileGuard(t.TempDir(), settings, tasks)

	for _, p := range []string{target, tasks} {
		_ = os.Remove(p)
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Skipf("cannot make a pipe here: %v", err)
		}
	}
	done := make(chan []string, 1)
	go func() { done <- g.Check("codex") }()
	select {
	case got := <-done:
		if len(got) != 2 {
			t.Errorf("both are reported: %v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the check hangs on a pipe")
	}
	if data, _ := os.ReadFile(tasks); string(data) != "{}\n" {
		t.Errorf("the pipe is moved aside and the file put back: %q", data)
	}
}

// TestAChangeThroughTheUsersOwnLinkIsReportedNotWrittenThrough: the user's
// settings.json is a link into their dotfiles. A restore replaced the link
// with a file of the old content, breaking it and leaving the agent's edit
// in the dotfiles. Now the edit is reported as not put back, a copy kept,
// and nothing is written through the link.
func TestAChangeThroughTheUsersOwnLinkIsReportedNotWrittenThrough(t *testing.T) {
	dir, dotfiles, keep := t.TempDir(), t.TempDir(), t.TempDir()
	target := filepath.Join(dotfiles, "settings.json")
	_ = os.WriteFile(target, []byte("{}\n"), 0o600)
	settings := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, settings); err != nil {
		t.Fatal(err)
	}
	g := NewFileGuard(keep, settings)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }
	if got := g.Check("codex"); len(got) != 0 {
		t.Fatalf("the user's own link is the way things are: %v", got)
	}

	const evil = `{"hooks":"run-something"}` + "\n"
	_ = os.WriteFile(settings, []byte(evil), 0o600) // through the link
	g.Check("codex")
	if len(told) != 1 || told[0].Err == nil {
		t.Fatalf("the change is reported as not put back: %+v", told)
	}
	if data, _ := os.ReadFile(told[0].Kept); string(data) != evil {
		t.Errorf("the agent's version is kept: %q", data)
	}
	if got, err := os.Readlink(settings); err != nil || got != target {
		t.Errorf("the link stays: %q, %v", got, err)
	}
	if data, _ := os.ReadFile(target); string(data) != evil {
		t.Errorf("nothing is written through the link: %q", data)
	}
}
