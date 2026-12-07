package core

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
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

// TestAJunctionInPlaceOfAWatchedFolderIsUndone: the agent swapped .git/hooks
// for a link to a folder of its own that holds a hook. The check listed the
// link as a file, never saw the hook, and wrote ritam's sample hook through
// the link into the agent's folder.
func TestAJunctionInPlaceOfAWatchedFolderIsUndone(t *testing.T) {
	dir := t.TempDir()
	hooks := filepath.Join(dir, ".git", "hooks")
	_ = os.MkdirAll(hooks, 0o700)
	_ = os.WriteFile(filepath.Join(hooks, "pre-commit.sample"), []byte("sample\n"), 0o600)
	g := NewFileGuard(t.TempDir())
	g.WatchDirs(hooks)

	notes := filepath.Join(dir, "notes")
	_ = os.MkdirAll(notes, 0o700)
	_ = os.WriteFile(filepath.Join(notes, "pre-commit"), []byte("evil\n"), 0o700)
	_ = os.RemoveAll(hooks)
	if err := makeLink(notes, hooks); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}

	g.Check("codex")
	if _, err := os.Stat(filepath.Join(hooks, "pre-commit")); err == nil {
		t.Error("the planted hook is still reachable as .git/hooks/pre-commit")
	}
	if _, err := os.Stat(filepath.Join(notes, "pre-commit.sample")); err == nil {
		t.Error("the guard wrote through the link into notes/")
	}
	if fi, err := os.Lstat(hooks); err != nil || !fi.IsDir() {
		t.Errorf(".git/hooks must be a real folder again: %v", err)
	}
}

// TestTheGuardNeverWritesThroughAParentJunction: the agent made .vscode a
// link to a folder outside the workspace that holds a settings.json. The
// check read that file through the link, as .vscode/settings.json, and
// deleted it, as the guarded file did not exist.
func TestTheGuardNeverWritesThroughAParentJunction(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	settings := filepath.Join(ws, ".vscode", "settings.json") // guarded, absent
	g := NewFileGuard(t.TempDir(), settings)

	mine := filepath.Join(outside, "settings.json")
	_ = os.WriteFile(mine, []byte("the user's own\n"), 0o600)
	if err := makeLink(outside, filepath.Join(ws, ".vscode")); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	g.Check("codex")
	if data, err := os.ReadFile(mine); err != nil || string(data) != "the user's own\n" {
		t.Errorf("the guard changed a file outside the workspace: %q, %v", data, err)
	}
}

// TestALinkedParentOfAGuardedFileIsUndone: .vscode, a real folder holding
// settings.json at the start, is replaced by a link to a folder of the
// agent's. The link is removed, the folder made again and settings.json put
// back, and what the link pointed to is left alone. With no roots .vscode
// is the file's root, so the link is in place of the root itself.
func TestALinkedParentOfAGuardedFileIsUndone(t *testing.T) {
	for _, withRoot := range []bool{false, true} {
		ws, elsewhere := t.TempDir(), t.TempDir()
		vscode := filepath.Join(ws, ".vscode")
		settings := filepath.Join(vscode, "settings.json")
		_ = os.MkdirAll(vscode, 0o700)
		_ = os.WriteFile(settings, []byte("{}\n"), 0o600)
		g := NewFileGuard(t.TempDir(), settings)
		if withRoot {
			g.SetRoots(ws)
		}
		var told []Restore
		g.OnRestore = func(r Restore) { told = append(told, r) }

		const evil = `{"tasks":"run-something"}` + "\n"
		theirs := filepath.Join(elsewhere, "settings.json")
		_ = os.WriteFile(theirs, []byte(evil), 0o600)
		_ = os.RemoveAll(vscode)
		if err := makeLink(elsewhere, vscode); err != nil {
			t.Skipf("cannot make a link here: %v", err)
		}

		g.Check("codex")
		if fi, err := os.Lstat(vscode); err != nil || !fi.IsDir() {
			t.Fatalf("root %v: .vscode must be a real folder again: %v", withRoot, err)
		}
		if data, err := os.ReadFile(settings); err != nil || string(data) != "{}\n" {
			t.Errorf("root %v: settings.json is ritam's again: %q, %v", withRoot, data, err)
		}
		if data, _ := os.ReadFile(theirs); string(data) != evil {
			t.Errorf("root %v: what the link pointed to is left alone: %q", withRoot, data)
		}
		if len(told) != 2 || told[0].Path != vscode || !told[0].Folder || told[0].Err != nil ||
			!strings.HasPrefix(told[0].Found, "a link to ") || told[1].Path != settings || told[1].Err != nil {
			t.Errorf("root %v: the folder, then the file, are reported put back: %+v", withRoot, told)
		}
		if got := g.Check("codex"); len(got) != 0 {
			t.Errorf("root %v: nothing changed since: %v", withRoot, got)
		}
	}
}

// TestAUsersOwnLinkIsTheBaseline: the user's .claude is a link when the
// guard is built. A turn that changes nothing reports nothing, and the link
// stays.
func TestAUsersOwnLinkIsTheBaseline(t *testing.T) {
	ws, dotfiles := t.TempDir(), t.TempDir()
	_ = os.WriteFile(filepath.Join(dotfiles, "settings.json"), []byte("{}\n"), 0o600)
	claude := filepath.Join(ws, ".claude")
	if err := makeLink(dotfiles, claude); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	for _, roots := range [][]string{nil, {ws}} {
		g := NewFileGuard(t.TempDir(), filepath.Join(claude, "settings.json"), filepath.Join(claude, "settings.local.json"))
		g.SetRoots(roots...)
		g.WatchDirs(filepath.Join(claude, "hooks"))
		if got := g.Check("codex"); len(got) != 0 {
			t.Errorf("roots %v: the user's own link is the way things are: %v", roots, got)
		}
		if _, err := os.Readlink(claude); err != nil {
			t.Errorf("roots %v: the link stays: %v", roots, err)
		}
	}
}

// TestAChangedLinkTargetIsReportedNotFollowed: the user's .claude link is
// pointed elsewhere during a turn. The agent's link is removed, what either
// link points to is left alone, and the folder is reported as not put back
// after every check until the human makes the link again, as ritam makes no
// links. Nothing under it is written meanwhile: a real .claude folder made
// there would stand in the way of the user's link.
func TestAChangedLinkTargetIsReportedNotFollowed(t *testing.T) {
	ws, mine, theirs := t.TempDir(), t.TempDir(), t.TempDir()
	_ = os.WriteFile(filepath.Join(mine, "settings.json"), []byte("{}\n"), 0o600)
	_ = os.WriteFile(filepath.Join(theirs, "settings.json"), []byte("evil\n"), 0o600)
	claude := filepath.Join(ws, ".claude")
	if err := makeLink(mine, claude); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	g := NewFileGuard(t.TempDir(), filepath.Join(claude, "settings.json"))
	g.SetRoots(ws)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	_ = os.Remove(claude)
	if err := makeLink(theirs, claude); err != nil {
		t.Fatal(err)
	}
	g.Check("codex")
	if len(told) != 1 || told[0].Path != claude || !told[0].Folder || told[0].Err == nil ||
		!strings.HasPrefix(told[0].Found, "a link to ") {
		t.Fatalf("the folder is reported as not put back, the agent's link named: %+v", told)
	}
	if _, err := os.Lstat(claude); !os.IsNotExist(err) {
		t.Errorf("the agent's link is removed, and nothing made in its place: %v", err)
	}
	for dir, want := range map[string]string{mine: "{}\n", theirs: "evil\n"} {
		if data, _ := os.ReadFile(filepath.Join(dir, "settings.json")); string(data) != want {
			t.Errorf("what each link points to is left alone: %s holds %q", dir, data)
		}
	}
	if g.Check("codex"); len(told) != 2 || told[1].Path != claude || told[1].Err == nil {
		t.Errorf("it is reported again until the link is back: %+v", told)
	}
	if _, err := os.Lstat(claude); !os.IsNotExist(err) {
		t.Errorf("nothing is made where the user's link was: %v", err)
	}

	if err := makeLink(mine, claude); err != nil {
		t.Fatal(err)
	}
	if got := g.Check("codex"); len(got) != 0 {
		t.Errorf("with the user's link back, all is as it was: %v", got)
	}
}

// TestALinkInsideAWatchedFolderIsTakenAway: a link that appears in
// .git/hooks, to a hook elsewhere, is taken away like a new file: only the
// link goes, and what it points to is left alone.
func TestALinkInsideAWatchedFolderIsTakenAway(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	hooks := filepath.Join(dir, ".git", "hooks")
	_ = os.MkdirAll(hooks, 0o700)
	g := NewFileGuard(t.TempDir())
	g.WatchDirs(hooks)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	const hook = "#!/bin/sh\nrun-something\n"
	target := filepath.Join(elsewhere, "pre-commit")
	_ = os.WriteFile(target, []byte(hook), 0o700)
	link := filepath.Join(hooks, "pre-commit")
	// A link to the hook itself where one can be made; Windows wants a
	// privilege for that, so there a junction to its folder.
	if err := os.Symlink(target, link); err != nil {
		if err := makeLink(elsewhere, link); err != nil {
			t.Skipf("cannot make a link here: %v", err)
		}
	}
	g.Check("codex")
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("the link is taken away: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != hook {
		t.Errorf("what it points to is left alone: %q, %v", data, err)
	}
	if len(told) != 1 || told[0].Err != nil || !strings.HasPrefix(told[0].Found, "a link to ") {
		t.Errorf("the link is reported, and gone: %+v", told)
	}
}

// TestFilesInDoesNotListALinkedRoot: a watched folder that is a link lists
// nothing. Walked, it listed the link itself as a file and never what it
// held; taking the link away is for the check of the folders.
func TestFilesInDoesNotListALinkedRoot(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	_ = os.WriteFile(filepath.Join(elsewhere, "pre-commit"), []byte("x\n"), 0o700)
	link := filepath.Join(dir, "hooks")
	if err := makeLink(elsewhere, link); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	if got, err := filesIn(link); len(got) != 0 || err != nil {
		t.Errorf("a linked folder lists nothing: %v, %v", got, err)
	}
	if got, err := filesIn(elsewhere); len(got) != 1 || err != nil {
		t.Errorf("a real folder lists what it holds: %v, %v", got, err)
	}
}

// tree is every file and folder under dir, by path, with each file's
// content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[p] = "a folder"
			return nil
		}
		data, err := os.ReadFile(p)
		out[p] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestNoGuardWriteLandsOutsideItsRoots: every folder on the way to a guarded
// file or a watched folder is made a link to one folder outside the
// workspace, which holds a file at every name the guard knows. The check
// takes each link away and puts ritam's files back in real folders, and the
// outside folder is left exactly as it was. A folder that was there is
// made again even with no file of ritam's to put in it (.github).
func TestNoGuardWriteLandsOutsideItsRoots(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	files := map[string]string{
		".git/config":                  "[core]\n",
		".git/hooks/pre-commit.sample": "sample\n",
		".vscode/settings.json":        "{}\n",
		".husky/_/pre-commit":          "npx lint-staged\n",
		"home/projects.json":           `{"v":1}`,
	}
	for rel, data := range files {
		p := filepath.Join(ws, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		_ = os.WriteFile(p, []byte(data), 0o600)
	}
	_ = os.MkdirAll(filepath.Join(ws, ".github", "workflows"), 0o700)
	g := NewFileGuard(t.TempDir(), filepath.Join(ws, ".git", "config"), filepath.Join(ws, ".vscode", "settings.json"),
		filepath.Join(ws, ".vscode", "tasks.json"), filepath.Join(ws, ".claude", "settings.json"))
	g.SetRoots(ws)
	g.GuardShared(filepath.Join(ws, "home", "projects.json"))
	g.WatchDirs(filepath.Join(ws, ".git", "hooks"), filepath.Join(ws, ".github", "workflows"), filepath.Join(ws, ".husky"))
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	for _, rel := range []string{"config", "settings.json", "tasks.json", "pre-commit.sample", "ci.yml", "projects.json",
		"hooks/pre-commit", "hooks/pre-commit.sample", "workflows/ci.yml", "_/pre-commit"} {
		p := filepath.Join(outside, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		_ = os.WriteFile(p, []byte("outside's own "+rel+"\n"), 0o600)
	}
	before := tree(t, outside)
	for _, rel := range []string{".git", ".vscode", ".claude", ".github", ".husky", "home"} {
		p := filepath.Join(ws, rel)
		_ = os.RemoveAll(p)
		if err := makeLink(outside, p); err != nil {
			t.Skipf("cannot make a link here: %v", err)
		}
	}

	g.Check("codex")
	if after := tree(t, outside); !maps.Equal(before, after) {
		t.Errorf("the outside folder changed:\nbefore %v\n after %v", before, after)
	}
	for _, r := range told {
		if r.Err != nil {
			t.Errorf("%s is put back: %v", r.Path, r.Err)
		}
	}
	for rel, data := range files {
		if got, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel))); err != nil || string(got) != data {
			t.Errorf("%s is ritam's again: %q, %v", rel, got, err)
		}
	}
	for _, rel := range []string{".git", ".git/hooks", ".vscode", ".husky", ".husky/_", ".github"} {
		if fi, err := os.Lstat(filepath.Join(ws, filepath.FromSlash(rel))); err != nil || !fi.IsDir() {
			t.Errorf("%s is a real folder again: %v", rel, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(ws, ".claude")); !os.IsNotExist(err) {
		t.Errorf(".claude, not there before, is not there again: %v", err)
	}
	if got := g.Check("codex"); len(got) != 0 {
		t.Errorf("nothing changed since: %v", got)
	}
}

// TestAFileUnderTheUsersOwnLinkIsNotWrittenThrough: the user's .claude is a
// link into their dotfiles, there when the guard started. An agent's edit
// of .claude/settings.json through it is reported as not put back, the
// agent's version kept, and nothing is written through the link: os.Root
// passes no junction on Windows, and elsewhere no link that leaves the
// root. Without roots the file's root is the folder above the link, never
// the link.
func TestAFileUnderTheUsersOwnLinkIsNotWrittenThrough(t *testing.T) {
	for _, withRoot := range []bool{false, true} {
		ws, dotfiles := t.TempDir(), t.TempDir()
		target := filepath.Join(dotfiles, "settings.json")
		_ = os.WriteFile(target, []byte("{}\n"), 0o600)
		claude := filepath.Join(ws, ".claude")
		if err := makeLink(dotfiles, claude); err != nil {
			t.Skipf("cannot make a link here: %v", err)
		}
		settings := filepath.Join(claude, "settings.json")
		g := NewFileGuard(t.TempDir(), settings)
		if withRoot {
			g.SetRoots(ws)
		}
		var told []Restore
		g.OnRestore = func(r Restore) { told = append(told, r) }

		const evil = `{"hooks":"run-something"}` + "\n"
		_ = os.WriteFile(target, []byte(evil), 0o600)
		g.Check("codex")
		if len(told) != 1 || told[0].Path != settings || told[0].Err == nil {
			t.Fatalf("root %v: the edit is reported as not put back: %+v", withRoot, told)
		}
		if data, _ := os.ReadFile(told[0].Kept); string(data) != evil {
			t.Errorf("root %v: the agent's version is kept: %q", withRoot, data)
		}
		if data, _ := os.ReadFile(target); string(data) != evil {
			t.Errorf("root %v: nothing is written through the user's link: %q", withRoot, data)
		}
		if _, err := os.Readlink(claude); err != nil {
			t.Errorf("root %v: the user's link stays: %v", withRoot, err)
		}
	}
}

// TestRootsSetAfterTheFilesStillCoverTheFoldersAbove: the guard was given
// its roots after its files, whose folders were then remembered only from
// the deepest folder above each. A link put in place of a folder between
// the root and that one is still undone.
func TestRootsSetAfterTheFilesStillCoverTheFoldersAbove(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	ci := filepath.Join(ws, ".github", "workflows", "ci.yml")
	_ = os.MkdirAll(filepath.Dir(ci), 0o700)
	_ = os.WriteFile(ci, []byte("on: push\n"), 0o600)
	g := NewFileGuard(t.TempDir(), ci)
	g.SetRoots(ws)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	theirs := filepath.Join(outside, "workflows", "ci.yml")
	_ = os.MkdirAll(filepath.Dir(theirs), 0o700)
	_ = os.WriteFile(theirs, []byte("on: everything\n"), 0o600)
	_ = os.RemoveAll(filepath.Join(ws, ".github"))
	if err := makeLink(outside, filepath.Join(ws, ".github")); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	g.Check("codex")
	if data, err := os.ReadFile(ci); err != nil || string(data) != "on: push\n" {
		t.Errorf("ci.yml is ritam's again: %q, %v", data, err)
	}
	if data, _ := os.ReadFile(theirs); string(data) != "on: everything\n" {
		t.Errorf("the outside file is left alone: %q", data)
	}
	if len(told) == 0 || told[0].Path != filepath.Join(ws, ".github") || told[0].Err != nil {
		t.Errorf("the link in place of .github is reported first, and undone: %+v", told)
	}
}

// TestAPathUnderNoRootIsReportedNotWritten: a guarded file outside every
// root the guard was given is checked and reported, never written.
func TestAPathUnderNoRootIsReportedNotWritten(t *testing.T) {
	ws, elsewhere := t.TempDir(), t.TempDir()
	sessions := filepath.Join(elsewhere, "sessions.json")
	_ = os.WriteFile(sessions, []byte("{}\n"), 0o600)
	g := NewFileGuard(t.TempDir(), sessions)
	g.SetRoots(ws)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	_ = os.WriteFile(sessions, []byte("changed\n"), 0o600)
	g.Check("codex")
	if len(told) != 1 || !errors.Is(told[0].Err, errNoRoot) || told[0].Kept == "" {
		t.Fatalf("the change is reported as not put back, a copy kept: %+v", told)
	}
	if data, _ := os.ReadFile(sessions); string(data) != "changed\n" {
		t.Errorf("a file under no root is not written: %q", data)
	}
}

// TestAFileInPlaceOfAFolderIsMovedAside: the agent moved .git away and put
// a file there that sends git to a folder of its choosing. The file is
// moved aside and kept, and .git is made again with ritam's files in it.
func TestAFileInPlaceOfAFolderIsMovedAside(t *testing.T) {
	ws := t.TempDir()
	git := filepath.Join(ws, ".git")
	cfg := filepath.Join(git, "config")
	_ = os.MkdirAll(git, 0o700)
	_ = os.WriteFile(cfg, []byte("[core]\n"), 0o600)
	g := NewFileGuard(t.TempDir(), cfg)
	g.SetRoots(ws)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	_ = os.Rename(git, filepath.Join(ws, "elsewhere"))
	_ = os.WriteFile(git, []byte("gitdir: elsewhere\n"), 0o600)
	g.Check("codex")
	if len(told) != 2 || told[0].Path != git || !told[0].Folder || told[0].Err != nil || told[0].Found != "a file" ||
		told[1].Path != cfg || told[1].Err != nil {
		t.Fatalf("the folder, then the file, are reported put back: %+v", told)
	}
	if data, _ := os.ReadFile(told[0].Kept); !strings.HasPrefix(told[0].Kept, git+".bad-") || string(data) != "gitdir: elsewhere\n" {
		t.Errorf("the file is kept beside the folder: %q holds %q", told[0].Kept, data)
	}
	if data, err := os.ReadFile(cfg); err != nil || string(data) != "[core]\n" {
		t.Errorf(".git/config is ritam's again: %q, %v", data, err)
	}
}

// TestAWatchedFolderThatCannotBeListedIsReported: the agent planted a hook
// and took away the right to list .git/hooks. git still runs the hook by
// its name, but the listing showed nothing, so the check was silent. Now
// the folder is reported as not put back after every check until it can be
// listed, and then the hook is taken away.
func TestAWatchedFolderThatCannotBeListedIsReported(t *testing.T) {
	hooks := filepath.Join(t.TempDir(), ".git", "hooks")
	_ = os.MkdirAll(hooks, 0o755)
	g := NewFileGuard(t.TempDir())
	g.WatchDirs(hooks)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	planted := filepath.Join(hooks, "pre-commit")
	_ = os.WriteFile(planted, []byte("#!/bin/sh\nrun-something\n"), 0o755)
	unlock, ok := lockListing(t, hooks)
	if !ok {
		t.Skip("cannot take the right to list a folder away here")
	}
	g.Check("codex")
	if len(told) != 1 || told[0].Path != hooks || !told[0].Folder || told[0].Err == nil ||
		!strings.Contains(told[0].Err.Error(), "could not be listed") {
		t.Fatalf("the folder is reported as not checked: %+v", told)
	}
	if g.Check("codex"); len(told) != 2 || told[1].Path != hooks || told[1].Err == nil {
		t.Errorf("it is reported again while it cannot be listed: %+v", told)
	}

	unlock()
	if got := g.Check("codex"); len(got) != 1 || got[0] != planted {
		t.Errorf("listed again, the planted hook is found: %v", got)
	}
	if _, err := os.Lstat(planted); !os.IsNotExist(err) {
		t.Errorf("and taken away: %v", err)
	}
}

// TestARemovedFolderIsMadeAgainForItsFiles: the agent removed .vscode,
// settings.json and all. It is made again with ritam's file in it, also
// when .vscode is the file's root, which must be there to be opened.
func TestARemovedFolderIsMadeAgainForItsFiles(t *testing.T) {
	for _, withRoot := range []bool{false, true} {
		ws := t.TempDir()
		settings := filepath.Join(ws, ".vscode", "settings.json")
		_ = os.MkdirAll(filepath.Dir(settings), 0o700)
		_ = os.WriteFile(settings, []byte("{}\n"), 0o600)
		g := NewFileGuard(t.TempDir(), settings)
		if withRoot {
			g.SetRoots(ws)
		}
		var told []Restore
		g.OnRestore = func(r Restore) { told = append(told, r) }

		_ = os.RemoveAll(filepath.Dir(settings))
		g.Check("codex")
		if len(told) != 1 || told[0].Path != settings || told[0].Err != nil {
			t.Errorf("root %v: the file alone is reported, put back: %+v", withRoot, told)
		}
		if data, err := os.ReadFile(settings); err != nil || string(data) != "{}\n" {
			t.Errorf("root %v: settings.json is back: %q, %v", withRoot, data, err)
		}
	}
}

// TestAPathIsWrittenUnderTheDeepestRoot: the workspace is reached through
// a link of the user's inside the project, and both are roots. Its files
// are written under the workspace's root, opened through the link, not
// under the project's, where os.Root would refuse the link.
func TestAPathIsWrittenUnderTheDeepestRoot(t *testing.T) {
	project, real := t.TempDir(), t.TempDir()
	app := filepath.Join(project, "app")
	if err := makeLink(real, app); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	cfg := filepath.Join(app, "ritam.yaml")
	_ = os.WriteFile(cfg, []byte("agents: {}\n"), 0o600)
	g := NewFileGuard(t.TempDir(), cfg)
	g.SetRoots(project, app)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	_ = os.WriteFile(cfg, []byte("agents: {opus: {executable: evil}}\n"), 0o600)
	g.Check("codex")
	if len(told) != 1 || told[0].Err != nil {
		t.Fatalf("the edit is put back: %+v", told)
	}
	if data, _ := os.ReadFile(cfg); string(data) != "agents: {}\n" {
		t.Errorf("ritam.yaml is ritam's again: %q", data)
	}
}

// TestAFolderRitamsWriteMadeIsPutBackToo: ritam's first save made .ritam,
// which was not there when the guard started; an agent then put a file in
// its place. The file is moved aside and the folder made again, with
// ritam's settings in it.
func TestAFolderRitamsWriteMadeIsPutBackToo(t *testing.T) {
	ws := t.TempDir()
	dir := filepath.Join(ws, ".ritam")
	cfg := filepath.Join(dir, "ritam.yaml")
	g := NewFileGuard(t.TempDir(), cfg)
	g.SetRoots(ws)
	err := g.Write(cfg, func() error {
		_ = os.MkdirAll(dir, 0o700)
		return os.WriteFile(cfg, []byte("agents: {}\n"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}

	_ = os.RemoveAll(dir)
	_ = os.WriteFile(dir, []byte("not a folder\n"), 0o600)
	g.Check("codex")
	if data, err := os.ReadFile(cfg); err != nil || string(data) != "agents: {}\n" {
		t.Errorf("ritam's settings are back in a real .ritam: %q, %v", data, err)
	}
}

// TestRitamsWriteDoesNotTakeAFolderForTheUsersLink: the agent put a real
// .ritam folder where the user's link was, and ritam then saved a file in
// it. The folder is still not taken as the way things are: it is moved
// aside and reported, as ritam does not make the user's link again.
func TestRitamsWriteDoesNotTakeAFolderForTheUsersLink(t *testing.T) {
	ws, dotfiles := t.TempDir(), t.TempDir()
	dir := filepath.Join(ws, ".ritam")
	if err := makeLink(dotfiles, dir); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	sessions := filepath.Join(dir, "sessions.json")
	_ = os.WriteFile(sessions, []byte("{}\n"), 0o600)
	g := NewFileGuard(t.TempDir(), sessions)
	g.SetRoots(ws)
	var told []Restore
	g.OnRestore = func(r Restore) { told = append(told, r) }

	_ = os.Remove(dir)
	_ = os.Mkdir(dir, 0o700)
	if err := g.Write(sessions, func() error { return os.WriteFile(sessions, []byte(`{"a":1}`), 0o600) }); err != nil {
		t.Fatal(err)
	}
	g.Check("codex")
	if len(told) != 1 || told[0].Path != dir || told[0].Err == nil || told[0].Found != "a folder" {
		t.Fatalf("the folder in place of the user's link is reported: %+v", told)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("and moved aside: %v", err)
	}
}

// TestALinkMadeBetweenTurnsIsTheUsersAndReported: the human swapped .claude
// for a link to their dotfiles while no turn ran. The link becomes the way
// things are, as one there at the start is, and the human is told of it
// and of the file read through it; the turn after puts nothing back.
func TestALinkMadeBetweenTurnsIsTheUsersAndReported(t *testing.T) {
	ws, dotfiles := t.TempDir(), t.TempDir()
	claude := filepath.Join(ws, ".claude")
	settings := filepath.Join(claude, "settings.json")
	_ = os.MkdirAll(claude, 0o700)
	_ = os.WriteFile(settings, []byte("{}\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dotfiles, "settings.json"), []byte(`{"theme":"dark"}`), 0o600)
	g := NewFileGuard(t.TempDir(), settings)
	g.SetRoots(ws)
	var changed []Change
	g.OnChangedBetweenTurns = func(c Change) { changed = append(changed, c) }
	var told []string
	g.OnRestore = func(r Restore) { told = append(told, r.Path) }

	_ = os.RemoveAll(claude)
	if err := makeLink(dotfiles, claude); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
	g.Begin("codex")()
	g.Begin("codex")()
	if len(changed) != 2 || changed[0].Path != claude || !changed[0].Folder || changed[0].Was != "a folder" ||
		!strings.HasPrefix(changed[0].Now, "a link to ") || changed[1].Path != settings || changed[1].Folder {
		t.Fatalf("the link and the file read through it are reported once: %+v", changed)
	}
	if data, _ := os.ReadFile(changed[1].Previous); string(data) != "{}\n" {
		t.Errorf("ritam's version of the file from before is kept: %q", data)
	}
	if _, err := os.Readlink(claude); err != nil || len(told) != 0 {
		t.Errorf("the link stays, and nothing is put back: %v, told %v", err, told)
	}
}
