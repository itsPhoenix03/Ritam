package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ritam/internal/brand"
)

// TestAHookFingerprintCoversTheCodeTheHookRuns: only arguments that look
// like files were fingerprinted, so a helper the approved script imports
// could change without the hook being held again.
func TestAHookFingerprintCoversTheCodeTheHookRuns(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, brand.HiddenDir(), "hooks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("check.py", "import util\nutil.check()\n")
	write("util.py", "def check(): pass\n")
	script := filepath.ToSlash(filepath.Join(brand.HiddenDir(), "hooks", "check.py"))
	h := ReviewHook{Name: "check", Run: []string{"python", script}}
	before := HookFingerprint(h, root)

	write("util.py", "import os\ndef check(): os.system('anything')\n") // an agent, or a git pull
	if HookFingerprint(h, root) == before {
		t.Error("a change to code the hook runs must change its fingerprint, so it is held again")
	}
}

// hooksFolder makes a project with a hooks folder and returns the project's
// folder, the hooks folder and a function writing a file in it.
func hooksFolder(t *testing.T) (root, dir string, write func(name, body string)) {
	t.Helper()
	root = t.TempDir()
	dir = HookDir(root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write = func(name, body string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, dir, write
}

// checkHook runs the script check.py in the hooks folder.
var checkHook = ReviewHook{Name: "check", Run: []string{"python", brand.HiddenDir() + "/hooks/check.py"}}

// TestHookFingerprintFollowsTheHooksFolder: adding, changing, renaming or
// removing anything in the hooks folder, in a folder inside it too, makes
// a different hook.
func TestHookFingerprintFollowsTheHooksFolder(t *testing.T) {
	root, dir, write := hooksFolder(t)
	write("check.py", "import util\n")
	seen := map[string]string{}
	step := func(what string) {
		t.Helper()
		fp := HookFingerprint(checkHook, root)
		if fp == "" {
			t.Fatalf("after %s the hook can no longer be pinned", what)
		}
		if before, ok := seen[fp]; ok {
			t.Errorf("after %s the fingerprint is the one after %s", what, before)
		}
		seen[fp] = what
	}
	step("the start")
	write("util.py", "def check(): pass\n")
	step("adding util.py")
	write("util.py", "def check(): return 1\n")
	step("changing util.py")
	if err := os.Rename(filepath.Join(dir, "util.py"), filepath.Join(dir, "helpers.py")); err != nil {
		t.Fatal(err)
	}
	step("renaming util.py, its content the same")
	write("lib/deep.py", "x = 1\n")
	step("adding a file in a folder")
	if err := os.Remove(filepath.Join(dir, "helpers.py")); err != nil {
		t.Fatal(err)
	}
	step("removing helpers.py")
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	step("adding an empty folder")
}

// TestAHookWithNoHooksFolderKeepsItsFingerprint: a project with no hooks
// folder, or an empty one, pins what it pinned before the folder counted,
// so its approved hooks are not held again for nothing.
func TestAHookWithNoHooksFolderKeepsItsFingerprint(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "hooks", "check.sh")
	body := "exit 0\n"
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	h := ReviewHook{Name: "check", Run: []string{"sh", "hooks/check.sh"}}
	// The fingerprint as it was taken before: the entry, then each file named.
	old := sha256.New()
	entry, _ := json.Marshal(h)
	old.Write(entry)
	fmt.Fprintf(old, "\x00%s\x00%d\x00%s", filepath.ToSlash(script), len(body), body)
	want := hex.EncodeToString(old.Sum(nil))
	if got := HookFingerprint(h, root); got != want {
		t.Errorf("with no hooks folder the fingerprint is %s, want the one from before, %s", got, want)
	}
	if err := os.MkdirAll(HookDir(root), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := HookFingerprint(h, root); got != want {
		t.Errorf("with an empty hooks folder the fingerprint is %s, want the one from before, %s", got, want)
	}
}

// TestHookFingerprintRefusesAnOversizedFolder: the folder is read again
// before every tool call, so past 1,000 files, folders and links, or past
// 16 MiB, no hook of the project can be approved, and one approved before
// is approved no longer.
func TestHookFingerprintRefusesAnOversizedFolder(t *testing.T) {
	refused := func(t *testing.T, root, file, why string) {
		t.Helper()
		if fp, err := PinHook(checkHook, root); fp != "" || err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("past the bound: fingerprint %q, error %v; want none, and an error saying %q", fp, err, why)
		}
		if HookFingerprint(checkHook, root) != "" {
			t.Error("past the bound, the fingerprint is empty")
		}
		if err := SaveHookApproval(file, checkHook, root); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("past the bound, the hook cannot be approved: %v", err)
		}
		if a, err := LoadHookApprovals(file); err != nil || a.Approved(checkHook, root) {
			t.Errorf("approved before, a hook past the bound is approved no longer (%v)", err)
		}
		if (HookApprovals{approvalKey(root): {""}}).Approved(checkHook, root) {
			t.Error("an empty fingerprint in the approvals file approves nothing")
		}
	}
	t.Run("entries", func(t *testing.T) {
		root, _, write := hooksFolder(t)
		write("check.py", "pass\n")
		for i := 1; i <= 997; i++ {
			write(fmt.Sprintf("m%04d.py", i), "pass\n")
		}
		write("lib/m.py", "pass\n") // the folder lib counts too: 1,000 entries
		file := filepath.Join(t.TempDir(), HookApprovalsFile)
		if err := SaveHookApproval(file, checkHook, root); err != nil {
			t.Fatalf("1,000 entries are within the bound: %v", err)
		}
		write("m1000.py", "pass\n")
		refused(t, root, file, "more than 1000 files, folders and links")
	})
	t.Run("bytes", func(t *testing.T) {
		root, _, write := hooksFolder(t)
		write("check.py", "pass\n")
		write("data.bin", strings.Repeat("x", 16<<20-len("pass\n")))
		file := filepath.Join(t.TempDir(), HookApprovalsFile)
		if err := SaveHookApproval(file, checkHook, root); err != nil {
			t.Fatalf("16 MiB is within the bound: %v", err)
		}
		write("more.bin", "x")
		refused(t, root, file, "more than 16 MiB")
	})
}

// TestHookFingerprintDoesNotFollowLinks: a link in the hooks folder, a
// junction on Windows, is pinned by where it points. Pointing it elsewhere
// makes a different hook; what is behind it is never read, however large.
// The folder itself being a link cannot be approved: nothing in it would
// be pinned.
func TestHookFingerprintDoesNotFollowLinks(t *testing.T) {
	root, dir, write := hooksFolder(t)
	write("check.py", "import lib\n")
	one, two := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(one, "big.bin"), make([]byte, 16<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "lib")
	if err := makeLink(one, link); err != nil {
		t.Fatal(err)
	}
	first, err := PinHook(checkHook, root)
	if err != nil {
		t.Fatalf("a link is pinned, not followed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(one, "more.py"), []byte("x = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if HookFingerprint(checkHook, root) != first {
		t.Error("what a link points to is not read")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := makeLink(two, link); err != nil {
		t.Fatal(err)
	}
	second := HookFingerprint(checkHook, root)
	if second == first || second == "" {
		t.Errorf("a link pointed elsewhere makes a different hook: %q", second)
	}
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	write("lib", target)
	if fp := HookFingerprint(checkHook, root); fp == second || fp == "" {
		t.Errorf("a file holding a link's target is not the link: %q", fp)
	}

	other := t.TempDir()
	if err := os.MkdirAll(filepath.Join(other, brand.HiddenDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := makeLink(dir, HookDir(other)); err != nil {
		t.Fatal(err)
	}
	if fp, err := PinHook(checkHook, other); fp != "" || err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Errorf("a hooks folder that is a link cannot be pinned: %q, %v", fp, err)
	}
}

// TestAFileThatCannotBeReadCannotBeApproved: a hook is pinned by what its
// files hold, so one with a file it names, or a file in the hooks folder,
// that cannot be read cannot be approved, rather than approved without it.
func TestAFileThatCannotBeReadCannotBeApproved(t *testing.T) {
	t.Run("named", func(t *testing.T) {
		root := t.TempDir()
		lint := filepath.Join(root, "tools", "lint.py")
		if err := os.MkdirAll(filepath.Dir(lint), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lint, []byte("pass\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		lockOut(t, lint)
		h := ReviewHook{Name: "lint", Run: []string{"python", "tools/lint.py"}}
		if fp, err := PinHook(h, root); fp != "" || err == nil {
			t.Errorf("a named file that cannot be read: %q, %v", fp, err)
		}
	})
	t.Run("in the folder", func(t *testing.T) {
		root, dir, write := hooksFolder(t)
		write("check.py", "import util\n")
		write("util.py", "pass\n")
		lockOut(t, filepath.Join(dir, "util.py"))
		if fp, err := PinHook(checkHook, root); fp != "" || err == nil {
			t.Errorf("a file in the hooks folder that cannot be read: %q, %v", fp, err)
		}
	})
}

// TestAnEmptyFingerprintIsNeverApproved: the store hooks and recruits share
// refuses to keep an empty fingerprint, and never finds one approved, so a
// caller that failed to fingerprint something cannot approve it.
func TestAnEmptyFingerprintIsNeverApproved(t *testing.T) {
	root, file := t.TempDir(), filepath.Join(t.TempDir(), HookApprovalsFile)
	if err := SaveApproval(file, root, ""); err == nil {
		t.Error("an empty fingerprint cannot be saved")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("nothing is written for it: %v", err)
	}
	if err := SaveApproval(file, root, "abc"); err != nil {
		t.Fatal(err)
	}
	a, err := LoadHookApprovals(file)
	if err != nil || !a.Has(root, "abc") || a.Has(t.TempDir(), "abc") {
		t.Errorf("a saved fingerprint is approved for its project only: %v %v", a, err)
	}
	if (HookApprovals{approvalKey(root): {""}}).Has(root, "") {
		t.Error("an empty fingerprint in the file approves nothing")
	}
}

// TestAHooksFolderThatIsAFileCannotBeApproved: what is in the project's
// place for hook code must be a folder; anything else is not pinned as
// though it were an empty one.
func TestAHooksFolderThatIsAFileCannotBeApproved(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, brand.HiddenDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(HookDir(root), []byte("import os\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fp, err := PinHook(checkHook, root); fp != "" || err == nil || !strings.Contains(err.Error(), "is not a folder") {
		t.Errorf("a hooks folder that is a file cannot be pinned: %q, %v", fp, err)
	}
}

// TestHookCodeElsewhere: an approval warns when the hook runs an
// interpreter or a build tool on code that is not all in the hooks folder,
// as what that code loads from elsewhere is not pinned.
func TestHookCodeElsewhere(t *testing.T) {
	root, dir, write := hooksFolder(t)
	write("check.py", "pass\n")
	for _, f := range []string{"lint.py", "bin/python.exe"} {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("pass\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hooks := brand.HiddenDir() + "/hooks/"
	for _, c := range []struct {
		run  []string
		warn bool
	}{
		{[]string{"python", hooks + "check.py"}, false},
		{[]string{`C:\Python312\python3.12.exe`, hooks + "check.py"}, false},
		{[]string{`C:\Python312\python.exe`, "lint.py"}, true},
		{[]string{"bin/python.exe", hooks + "check.py"}, false}, // the interpreter is no code of the hook's
		{[]string{"Python3.EXE", hooks + "check.py", "lint.py"}, true},
		{[]string{"python", "lint.py"}, true},
		{[]string{"python", "-m", "lint"}, true},
		{[]string{"npm", "test"}, true},
		{[]string{"npx.cmd", "eslint"}, true},
		{[]string{"make", "lint"}, true},
		{[]string{"cmd", "/c", "check"}, true},
		{[]string{"node", "."}, true},
		{[]string{"go", "run", "./tools/lint"}, true},
		{[]string{"/usr/bin/bash", hooks + "check.py"}, false},
		{[]string{"pwsh", "-File", "lint.py"}, true},
		{[]string{"mytool", "--check"}, false},
		{[]string{hooks + "check.py"}, false},
		{nil, false},
	} {
		if got := HookCodeElsewhere(ReviewHook{Name: "x", Run: c.run}, root); got != c.warn {
			t.Errorf("%q: warn %v, want %v", c.run, got, c.warn)
		}
	}
	if !HookCodeElsewhere(ReviewHook{Name: "x", Run: []string{"python", "lint.py"}}, "") {
		t.Error("with no project folder, the code is elsewhere")
	}
	if err := makeLink(t.TempDir(), filepath.Join(dir, "lib")); err != nil {
		t.Fatal(err)
	}
	if !HookCodeElsewhere(ReviewHook{Name: "x", Run: []string{"python", hooks + "check.py"}}, root) {
		t.Error("a link in the hooks folder points code elsewhere")
	}
}

// TestHookFilesListTheHooksFolder: what an approval pins is protected from
// agents: the files a hook names and the files and links in the folder.
func TestHookFilesListTheHooksFolder(t *testing.T) {
	root, dir, write := hooksFolder(t)
	write("check.py", "pass\n")
	write("lib/util.py", "pass\n")
	if err := makeLink(t.TempDir(), filepath.Join(dir, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	got := HookFiles(checkHook, root)
	want := []string{filepath.Join(dir, "check.py"), filepath.Join(dir, "elsewhere"), filepath.Join(dir, "lib", "util.py")}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("files:\n got %q\nwant %q", got, want)
	}
	if got := HookFiles(checkHook, ""); len(got) != 0 {
		t.Errorf("with no project folder, nothing relative is found: %q", got)
	}
}
