//go:build windows

package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ritam/internal/config"
	"ritam/internal/domain"
)

// TestRunnerRunsABatchFileSafely: a verification command that is a batch
// file in the workspace runs through cmd.exe with its arguments kept as
// text, and one with an argument cmd.exe would rewrite is refused before
// anything runs: an error, never retried and never a pass.
func TestRunnerRunsABatchFileSafely(t *testing.T) {
	h := newHarness(t)
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	if err := os.MkdirAll(filepath.Join(h.root, "tools"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.root, "tools", "check.cmd"), []byte("@\""+exe+"\" "+helperArg+" %*\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(h.base, "ran")
	h.add(config.VerifyCommand{Name: "check", Run: []string{`tools\check.cmd`, "out=a&b|c <d> ^e", "exit=3"}},
		config.VerifyCommand{Name: "percent", Run: []string{`tools\check.cmd`, "write=" + ran + "=yes", "out=50%"}, Retries: 2})
	r := h.runner()

	run := h.run(r, "check", 1)
	if run.Status != domain.VerificationFailed || run.ExitCode != 3 || !strings.Contains(logOf(t, run), "a&b|c <d> ^e") {
		t.Errorf("the batch file ran, its arguments unchanged: %+v\n%s", run, logOf(t, run))
	}
	run = h.run(r, "percent", 2)
	if run.Status != domain.VerificationError || run.Attempts != 1 || !strings.Contains(run.Reason, "could not be started") {
		t.Errorf("an argument with %% is refused: %+v", run)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the batch file ran")
	}
	h.released(2)
}
