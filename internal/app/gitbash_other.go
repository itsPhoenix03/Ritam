//go:build !windows

package app

import (
	"errors"
	"os/exec"
)

// hookShellName names the shell Claude Code runs hook commands with here,
// for the settings tab.
const hookShellName = "bash or sh"

// errNoGitBash says why a Claude Code hook's command cannot run here.
var errNoGitBash = errors.New("it needs bash or sh, which Claude Code runs hooks with, and neither is on PATH")

// gitBash finds the shell that Claude Code runs hook commands with: off
// Windows there is no Git Bash to look for, only bash, else sh, on PATH.
func gitBash() (string, error) {
	for _, sh := range []string{"bash", "sh"} {
		if p, err := exec.LookPath(sh); err == nil {
			return p, nil
		}
	}
	return "", errNoGitBash
}
