package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/review"
	"ritam/internal/review/facts"
)

// The human's own Claude Code hooks (review.cliHooks). ritam starts Claude
// Code with --setting-sources "", which keeps the user's settings, hooks
// included, out of the agents' turns. With the switch on, the hooks in the
// user's settings file come back:
//
//	on      every event's hooks run natively in the CLI, except the pre-tool
//	        hooks: the review runs those itself, with the CLI's own payload,
//	        and takes their deny and ask but never their allow or a
//	        rewritten input, which would get a call past ritam's review.
//	native  every hook runs natively in the CLI, after ritam's own pre-tool
//	        hook; a pre-tool hook's allow or rewrite then gets past ritam.
//
// The review runs a pre-tool hook's command line as Claude Code does: with
// Git Bash on Windows, never the bash.exe that starts WSL, and with bash or
// sh elsewhere. Without that shell the hook cannot run, so the calls it
// wants are refused rather than passed. As in Claude Code, a hook that
// fails at run time is no objection unless it says onFailure: block; the
// human is told of it all the same. That Claude Code runs hooks with Git
// Bash on Windows is what its documentation says; it was not checked here,
// which would take a live turn.
//
// Codex's hooks are not brought back yet: they live in TOML (or a separate
// hooks.json), and Codex could not be run here to test how they merge.

// cliHooks is what review.cliHooks brings back of the human's hooks.
type cliHooks struct {
	// native are the hooks to run in the CLI, by event.
	native map[string][]any
	// review are the pre-tool hooks the review runs itself.
	review []review.Hook
	// names list what came back, for the settings tab.
	names []string
	// err says why the user's settings could not be read.
	err error
}

// claudeSettingsFile is the user's Claude Code settings file.
func claudeSettingsFile() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "settings.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "settings.json")
}

// loadCLIHooks reads the user's Claude Code hooks for the given mode.
func loadCLIHooks(mode, file, dir string) cliHooks {
	var out cliHooks
	if mode == "" || mode == "off" || file == "" {
		return out
	}
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return out
	}
	if err != nil {
		out.err = err
		return out
	}
	var s struct {
		Hooks map[string][]any `json:"hooks"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		out.err = fmt.Errorf("%s: %w", file, err)
		return out
	}
	out.native = map[string][]any{}
	for event, groups := range s.Hooks {
		if event == "PreToolUse" && mode == "on" {
			for i, g := range groups {
				hs, names := preToolHooks(g, i, dir)
				out.review = append(out.review, hs...)
				out.names = append(out.names, names...)
			}
			continue
		}
		out.native[event] = groups
		out.names = append(out.names, fmt.Sprintf("%s (%d, in the CLI)", event, len(groups)))
	}
	return out
}

// preToolHooks turns one PreToolUse group of Claude Code's settings into
// hooks the review runs: its matcher becomes the tool filter, each command
// a hook with the CLI's own payload. Hooks of other types (prompt) cannot
// be run outside the CLI and are left out.
func preToolHooks(group any, i int, dir string) ([]review.Hook, []string) {
	g, ok := group.(map[string]any)
	if !ok {
		return nil, nil
	}
	matcher, _ := g["matcher"].(string)
	var re *regexp.Regexp
	if matcher != "" && matcher != "*" {
		re, _ = regexp.Compile("^(?:" + matcher + ")$")
	}
	list, _ := g["hooks"].([]any)
	var hooks []review.Hook
	var names []string
	for j, item := range list {
		h, ok := item.(map[string]any)
		if !ok || h["type"] != "command" {
			continue
		}
		command, _ := h["command"].(string)
		if strings.TrimSpace(command) == "" {
			continue
		}
		run := shellLine(command)
		var cannot error
		if args, ok := h["args"].([]any); ok {
			// The exec form names a program and its arguments: no shell.
			run = []string{command}
			for _, a := range args {
				if s, ok := a.(string); ok {
					run = append(run, s)
				}
			}
		} else if run == nil {
			_, cannot = gitBash()
		}
		timeout := config.MaxHookTimeout
		if secs, ok := h["timeout"].(float64); ok && secs > 0 && time.Duration(secs)*time.Second < timeout {
			timeout = time.Duration(secs) * time.Second
		}
		name := fmt.Sprintf("claude:%d.%d", i+1, j+1)
		how := "PreToolUse, by the review"
		if cannot != nil {
			how += "; it needs " + hookShellName + ", so the calls it wants are refused"
		}
		names = append(names, fmt.Sprintf("%s %s (%s)", name, clipText(command, 60), how))
		matchRe := re
		hook := review.Hook{Name: name, Run: run, Native: true, Timeout: timeout, Dir: dir,
			// Claude Code treats a hook that fails as no objection.
			Block: h["onFailure"] == "block",
			Wants: func(tool string, _ facts.ToolKind, cli domain.AgentKind) bool {
				return cli == domain.AgentKindClaudeCode && (matchRe == nil || matchRe.MatchString(tool))
			}}
		if cannot != nil {
			// A hook that cannot run as Claude Code runs it would fail on
			// every call, and a failing hook is no objection: the human's
			// safety hook would pass everything. Its calls are refused.
			hook.Check = func() error { return cannot }
		}
		hooks = append(hooks, hook)
	}
	return hooks, names
}

// shellLine is how a hook's command line runs, the way Claude Code runs
// it: with Git Bash on Windows (see gitBash), else with bash or sh. nil
// when there is no such shell: cmd, the only one left on Windows, cannot
// run a bash command line.
func shellLine(command string) []string {
	sh, err := gitBash()
	if err != nil {
		return nil
	}
	return []string{sh, "-c", command}
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-3]) + "..."
	}
	return s
}
