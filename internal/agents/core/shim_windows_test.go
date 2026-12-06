//go:build windows

package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ritam/internal/proc"
)

// TestAShimDoesNotLetCmdReadTheArguments: a .cmd wrapper around the helper.
func TestAShimDoesNotLetCmdReadTheArguments(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	shim := filepath.Join(dir, "fakecli.cmd")
	line := "@\"" + exe + "\" -test.run=TestHelperHandshake -- echo %*\r\n"
	if err := os.WriteFile(shim, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &OneShotRunner{AgentID: "helper", Executable: shim, WorkingDir: dir,
		Env: map[string]string{helperEnv: "1"}, Timeout: 30 * time.Second}
	arg := "x&echo.>injected.txt"
	res, err := r.RunStreaming(context.Background(), []string{arg}, "", nil)
	if _, statErr := os.Stat(filepath.Join(dir, "injected.txt")); statErr == nil {
		t.Fatal("cmd.exe ran a command taken from an argument")
	}
	if err == nil && !strings.Contains(res.Stdout, arg) {
		t.Errorf("the argument must arrive whole or be refused, got %q", res.Stdout)
	}
}

// TestAnArgumentCmdWouldRewriteIsRefusedWithAWayOut: through a batch file
// that npm did not write, an argument holding a % is refused before
// anything runs, and the error says how to do without cmd.exe. Resolve
// names the batch file the configuration names, not cmd.exe.
func TestAnArgumentCmdWouldRewriteIsRefusedWithAWayOut(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	shim := filepath.Join(dir, "fakecli.cmd")
	line := "@\"" + exe + "\" -test.run=TestHelperHandshake -- echo %*\r\n"
	if err := os.WriteFile(shim, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &OneShotRunner{AgentID: "helper", Executable: shim, WorkingDir: dir,
		Env: map[string]string{helperEnv: "1"}, Timeout: 30 * time.Second}
	if p, err := r.Resolve(); err != nil || p != shim {
		t.Errorf("Resolve: got %q, %v; want the shim", p, err)
	}
	res, err := r.RunStreaming(context.Background(), []string{"100%"}, "", nil)
	if res != nil || !errors.Is(err, proc.ErrUnsafeArg) {
		t.Fatalf("want the argument refused, got %+v, %v", res, err)
	}
	for _, want := range []string{"cmd.exe", "argument 0", "agents.helper.executable"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error should name %q: %v", want, err)
		}
	}
}
