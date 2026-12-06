//go:build windows

package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"ritam/internal/config"
	"ritam/internal/logging"
)

// TestAModelNameNeverReachesAShimAsSyntax: an npm-installed CLI is a .cmd
// shim, which cmd.exe re-reads, quotes and & included. A model name that
// closed the quote ran a command, and "& rem" even made the check pass. The
// review's probe, kept as a test through CheckModel.
func TestAModelNameNeverReachesAShimAsSyntax(t *testing.T) {
	dir := t.TempDir()
	shim := filepath.Join(dir, "fakecodex.cmd")
	if err := os.WriteFile(shim, []byte("@echo off\r\nexit /b 1\r\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "pwned.txt")
	cfg := config.Default()
	cfg.TUI.UseMockAgents = false
	cfg.Providers["codex"] = config.ProviderConfig{Executable: shim}
	cfg.Runtime.ScratchDir = filepath.Join(dir, "scratch")
	tm := &Team{cfg: cfg, ws: config.Workspace{Root: dir, Writable: true}, log: logging.NewDiscard()}
	if _, err := tm.CheckModel(context.Background(), "codex", `gpt" & echo pwned>`+marker+` & rem "`); err == nil {
		t.Error("a model name with shell syntax must be refused")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the model name ran a command through the shim")
	}
}
