package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeExe puts an empty program at path, for the locator to find; it is
// never run.
func fakeExe(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("MZ"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// noGitBash leaves the locator nowhere to look but where the test puts
// files, under the folder it returns.
func noGitBash(t *testing.T) string {
	t.Helper()
	empty := t.TempDir()
	for _, v := range []string{"PATH", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "LOCALAPPDATA"} {
		t.Setenv(v, empty)
	}
	t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", "")
	return t.TempDir()
}

// TestGitBashFromTheEnvironmentVariable: CLAUDE_CODE_GIT_BASH_PATH comes
// first, when the file it names exists.
func TestGitBashFromTheEnvironmentVariable(t *testing.T) {
	root := noGitBash(t)
	mine := filepath.Join(root, "tools", "bash.exe")
	onPath := filepath.Join(root, "Git", "bin", "bash.exe")
	fakeExe(t, mine)
	fakeExe(t, onPath)
	t.Setenv("PATH", filepath.Dir(onPath))
	t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", mine)
	if got, err := gitBash(); err != nil || got != mine {
		t.Errorf("got %q %v, want %s", got, err, mine)
	}
	t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", filepath.Join(root, "gone", "bash.exe"))
	if got, err := gitBash(); err != nil || got != onPath {
		t.Errorf("a variable that names no file is passed over: got %q %v, want %s", got, err, onPath)
	}
	t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", filepath.Dir(mine))
	if got, err := gitBash(); err != nil || got != onPath {
		t.Errorf("a variable that names a folder is passed over: got %q %v, want %s", got, err, onPath)
	}
}

// TestGitBashFromGitOnPath: Git for Windows puts git.exe on PATH, not its
// bash, which is found from where git.exe is: here Git\mingw64\bin.
func TestGitBashFromGitOnPath(t *testing.T) {
	root := noGitBash(t)
	git := filepath.Join(root, "Git", "mingw64", "bin", "git.exe")
	bash := filepath.Join(root, "Git", "bin", "bash.exe")
	fakeExe(t, git)
	fakeExe(t, bash)
	t.Setenv("PATH", filepath.Dir(git))
	if got, err := gitBash(); err != nil || !strings.EqualFold(got, bash) {
		t.Errorf("got %q %v, want %s", got, err, bash)
	}
}

// TestGitBashSkipsWindowsApps: a bash.exe in a WindowsApps folder is a
// Store alias, which starts WSL; Git's install folder is looked at next,
// and with none there is no Git Bash.
func TestGitBashSkipsWindowsApps(t *testing.T) {
	root := noGitBash(t)
	alias := filepath.Join(root, "Microsoft", "WindowsApps", "bash.exe")
	installed := filepath.Join(root, "Program Files", "Git", "bin", "bash.exe")
	fakeExe(t, alias)
	fakeExe(t, installed)
	t.Setenv("PATH", filepath.Dir(alias))
	t.Setenv("ProgramFiles", filepath.Join(root, "Program Files"))
	if got, err := gitBash(); err != nil || got != installed {
		t.Errorf("got %q %v, want %s", got, err, installed)
	}
	t.Setenv("ProgramFiles", t.TempDir())
	if got, err := gitBash(); err == nil {
		t.Errorf("with only the alias there is no Git Bash, got %q", got)
	}
}

// TestGitBashIsNeverTakenFromTheCurrentFolder: a PATH entry that is not
// absolute names the current folder, the workspace, where an agent can
// put a bash.exe of its own.
func TestGitBashIsNeverTakenFromTheCurrentFolder(t *testing.T) {
	root := noGitBash(t)
	fakeExe(t, filepath.Join(root, "bash.exe"))
	t.Chdir(root)
	t.Setenv("PATH", ".")
	if got, err := gitBash(); err == nil {
		t.Errorf("a bash.exe in the current folder was taken: %q", got)
	}
}

// TestUnderComparesWholeNames: the Windows folder is matched the way
// Windows matches names, whatever their case (SystemRoot is often
// C:\WINDOWS while PATH says C:\Windows), and only by whole names.
func TestUnderComparesWholeNames(t *testing.T) {
	for _, c := range []struct {
		dir, p string
		want   bool
	}{
		{`C:\WINDOWS`, `C:\Windows\System32\bash.exe`, true},
		{`C:\Windows\`, `C:\Windows\System32\bash.exe`, true},
		{`C:\Windows`, `C:\Windows2\bash.exe`, false},
		{`C:\Windows`, `C:\Windows`, false},
		{`C:\Windows`, `D:\Windows\bash.exe`, false},
	} {
		if got := under(c.dir, c.p); got != c.want {
			t.Errorf("under(%q, %q) = %v, want %v", c.dir, c.p, got, c.want)
		}
	}
}

// TestGitBashSkipsTheWindowsFolder: with no git.exe on PATH, the bash.exe
// there is often System32's, which starts WSL. It is passed over, named in
// the variable too, for Git's install folder.
func TestGitBashSkipsTheWindowsFolder(t *testing.T) {
	root := noGitBash(t)
	wsl := filepath.Join(root, "Windows", "System32", "bash.exe")
	installed := filepath.Join(root, "Program Files", "Git", "bin", "bash.exe")
	fakeExe(t, wsl)
	fakeExe(t, installed)
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	t.Setenv("PATH", filepath.Dir(wsl))
	t.Setenv("ProgramFiles", filepath.Join(root, "Program Files"))
	t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", wsl)
	if got, err := gitBash(); err != nil || got != installed {
		t.Errorf("got %q %v, want %s", got, err, installed)
	}
}
