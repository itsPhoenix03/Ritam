package core

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// makeLink makes link point at the folder target: a junction on Windows,
// which needs no special privilege, a symbolic link elsewhere.
func makeLink(target, link string) error {
	if runtime.GOOS == "windows" {
		out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, out)
		}
		return nil
	}
	return os.Symlink(target, link)
}

// TestALinkInPlaceOfAGuardedFileIsRemovedNotFollowed: the agent swapped
// .git/config for a link to a folder elsewhere. Only the link goes: what it
// pointed to is left as it was, and ritam's file is back.
func TestALinkInPlaceOfAGuardedFileIsRemovedNotFollowed(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	cfg := filepath.Join(dir, ".git", "config")
	_ = os.MkdirAll(filepath.Dir(cfg), 0o700)
	_ = os.WriteFile(cfg, []byte("[core]\n"), 0o600)
	g := NewFileGuard(t.TempDir(), cfg)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	mine := filepath.Join(elsewhere, "config")
	_ = os.WriteFile(mine, []byte("not ritam's\n"), 0o600)
	_ = os.Remove(cfg)
	if err := makeLink(elsewhere, cfg); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	g.Check("codex")
	if len(told) != 1 || told[0].Err != nil || !strings.HasPrefix(told[0].Found, "a link to ") {
		t.Fatalf("the link is reported as found, and the file is back: %+v", told)
	}
	if data, err := os.ReadFile(cfg); err != nil || string(data) != "[core]\n" {
		t.Errorf(".git/config is ritam's file again: %q, %v", data, err)
	}
	if data, err := os.ReadFile(mine); err != nil || string(data) != "not ritam's\n" {
		t.Errorf("what the link pointed to is left alone: %q, %v", data, err)
	}
}

// TestAUsersOwnLinkIsLeftAloneAndARepointedOneReported: a guarded path that
// is a link when the guard starts is the user's own. A turn that leaves it
// reports nothing; one that points it elsewhere has the new link removed and
// is reported as not put back, as links are not made again, until the human
// does.
func TestAUsersOwnLinkIsLeftAloneAndARepointedOneReported(t *testing.T) {
	dir, shared, other := t.TempDir(), t.TempDir(), t.TempDir()
	link := filepath.Join(dir, "skills")
	if err := makeLink(shared, link); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	g := NewFileGuard(t.TempDir(), link)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }
	if got := g.Check("codex"); len(got) != 0 {
		t.Fatalf("the user's own link is the way things are: %v", got)
	}

	_ = os.Remove(link)
	if err := makeLink(other, link); err != nil {
		t.Fatal(err)
	}
	g.Check("codex")
	if len(told) != 1 || told[0].Err == nil || !strings.HasPrefix(told[0].Found, "a link to ") {
		t.Fatalf("the new link is reported, and the old one as not put back: %+v", told)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("the agent's link is removed: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("what it pointed to stays: %v", err)
	}
	if g.Check("codex"); len(told) != 2 || told[1].Err == nil {
		t.Errorf("it is reported again until the link is back: %+v", told)
	}
}
