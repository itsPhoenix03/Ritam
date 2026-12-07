package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAnImportedHookNeverRunsUnderWSLsBash: System32's bash.exe starts WSL,
// where ~ and the script's path mean something else, so the hook failed
// there and, failing, objected to nothing.
func TestAnImportedHookNeverRunsUnderWSLsBash(t *testing.T) {
	root := t.TempDir()
	sys32 := filepath.Join(root, "Windows", "System32")
	gitCmd, gitBin := filepath.Join(root, "Git", "cmd"), filepath.Join(root, "Git", "bin")
	for _, d := range []string{sys32, gitCmd, gitBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(sys32, "bash.exe"), filepath.Join(gitCmd, "git.exe"), filepath.Join(gitBin, "bash.exe")} {
		if err := os.WriteFile(f, []byte("MZ"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", "")
	t.Setenv("PATH", sys32+string(os.PathListSeparator)+gitCmd)
	run := shellLine("~/.claude/guard.sh")
	if want := filepath.Join(gitBin, "bash.exe"); len(run) == 0 || !strings.EqualFold(run[0], want) {
		t.Errorf("the hook runs as %v, want Git Bash %s", run, want)
	}
}

// TestAnImportedHookWithNoGitBashRefusesItsCalls: a hook that cannot run as
// Claude Code runs it must not quietly pass every call, as it did when cmd
// was handed a bash command line.
func TestAnImportedHookWithNoGitBashRefusesItsCalls(t *testing.T) {
	empty := t.TempDir()
	for _, v := range []string{"PATH", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "LOCALAPPDATA"} {
		t.Setenv(v, empty)
	}
	t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", "")
	group := map[string]any{"matcher": "Bash",
		"hooks": []any{map[string]any{"type": "command", "command": "~/.claude/guard.sh"}}}
	hooks, names := preToolHooks(group, 0, t.TempDir())
	if len(hooks) != 1 {
		t.Fatalf("hooks: %+v", hooks)
	}
	if hooks[0].Check == nil || hooks[0].Check() == nil {
		t.Fatalf("with no Git Bash the hook cannot run as Claude Code runs it; its calls must be refused, not run as %v",
			hooks[0].Run)
	}
	if why := hooks[0].Check().Error(); !strings.Contains(why, "Git Bash") || !strings.Contains(why, "CLAUDE_CODE_GIT_BASH_PATH") {
		t.Errorf("the reason names Git Bash and how to give it: %q", why)
	}
	if len(names) != 1 || !strings.Contains(names[0], "needs Git Bash, so the calls it wants are refused") {
		t.Errorf("the settings tab says so: %v", names)
	}

	// A hook in the exec form names its program: it needs no shell.
	group["hooks"] = []any{map[string]any{"type": "command", "command": `C:\tools\guard.exe`, "args": []any{"--strict"}}}
	if hooks, _ := preToolHooks(group, 0, t.TempDir()); len(hooks) != 1 || hooks[0].Check != nil ||
		strings.Join(hooks[0].Run, " ") != `C:\tools\guard.exe --strict` {
		t.Errorf("the exec form runs its program: %+v", hooks)
	}
}
