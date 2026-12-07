package app

import (
	"cmp"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// hookShellName names the shell Claude Code runs hook commands with here,
// for the settings tab.
const hookShellName = "Git Bash"

// errNoGitBash says why a Claude Code hook's command cannot run here.
var errNoGitBash = errors.New("it needs Git Bash, which Claude Code runs hooks with: " +
	"install Git for Windows or set CLAUDE_CODE_GIT_BASH_PATH")

// gitBash finds the Git Bash that Claude Code runs hook commands with on
// Windows. It looks, in order, at CLAUDE_CODE_GIT_BASH_PATH when that file
// exists, at the bash of the Git for Windows whose git.exe is on PATH, at
// a bash.exe on PATH, then in Git's install folders. The bash.exe under
// the Windows folder starts WSL, where ~ and a script's path mean
// something else, and one in a WindowsApps folder is a Store alias:
// neither is ever taken. Nor is a path that is not absolute, such as one
// from a PATH entry that names the current folder, which exec.LookPath
// skips too: a bash.exe in the workspace is never run.
func gitBash() (string, error) {
	if p := os.Getenv("CLAUDE_CODE_GIT_BASH_PATH"); isGitBash(p) {
		return p, nil
	}
	if git, err := exec.LookPath("git"); err == nil {
		// git.exe is in Git\cmd, Git\bin or Git\mingw64\bin: Git's own
		// folder, which holds bin\bash.exe, is at most two above.
		dir := filepath.Dir(git)
		for range 3 {
			if p := filepath.Join(dir, "bin", "bash.exe"); isGitBash(p) {
				return p, nil
			}
			dir = filepath.Dir(dir)
		}
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if p := filepath.Join(dir, "bash.exe"); isGitBash(p) {
			return p, nil
		}
	}
	var installs []string
	for _, v := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
		if base := os.Getenv(v); base != "" {
			installs = append(installs, filepath.Join(base, "Git"))
		}
	}
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		installs = append(installs, filepath.Join(base, "Programs", "Git"))
	}
	for _, dir := range installs {
		if p := filepath.Join(dir, "bin", "bash.exe"); isGitBash(p) {
			return p, nil
		}
	}
	return "", errNoGitBash
}

// isGitBash reports whether p is a file that may be Git Bash: an absolute
// path, not under the Windows folder and not in a WindowsApps folder.
func isGitBash(p string) bool {
	if p == "" || !filepath.IsAbs(p) {
		return false
	}
	p = filepath.Clean(p)
	if win := cmp.Or(os.Getenv("SystemRoot"), os.Getenv("windir")); win != "" && under(filepath.Clean(win), p) {
		return false
	}
	for _, part := range strings.Split(p, string(filepath.Separator)) {
		if strings.EqualFold(part, "WindowsApps") {
			return false
		}
	}
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// under reports whether p is inside dir, both clean, compared the way
// Windows compares names.
func under(dir, p string) bool {
	dir = strings.TrimSuffix(dir, string(filepath.Separator))
	return len(p) > len(dir) && strings.EqualFold(p[:len(dir)], dir) && p[len(dir)] == filepath.Separator
}
