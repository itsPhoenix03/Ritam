package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"ritam/internal/brand"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review"
	"ritam/internal/sandbox"
)

// TestSandboxStatusListsEveryBackend: none is available everywhere, the
// backends of other systems say which system they are for, the ones not
// built yet say so, and the line for builders says why nothing serves them.
func TestSandboxStatusListsEveryBackend(t *testing.T) {
	home, _ := inProject(t)
	writeGlobal(t, home, "sandbox:\n  requireNetworkIsolation: true\n")
	var out bytes.Buffer
	if ok, err := runCommand([]string{"sandbox", "status"}, &out); !ok || err != nil {
		t.Fatalf("sandbox status: %v %v", ok, err)
	}
	got := out.String()
	want := []string{
		"settings: backend auto, requireVerified true, network off",
		"none                   available\n",
		"verified: nothing yet",
		"a builder's commands need: write-confine, process-tree, env-scrub, network-off",
		"no backend serves them: ",
		"none does not enforce write-confine",
	}
	switch runtime.GOOS {
	case "windows":
		want = append(want, "windows-lowil          not available: not built yet",
			"windows-appcontainer   not available: not built yet",
			"linux-bwrap            not available: only for linux")
	case "linux":
		want = append(want, "linux-bwrap            not available: not built yet",
			"windows-lowil          not available: only for windows")
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("the output must hold %q:\n%s", w, got)
		}
	}
	if strings.Index(got, "windows-appcontainer") > strings.Index(got, "none ") {
		t.Errorf("the strongest is listed first:\n%s", got)
	}
}

// TestSandboxStatusRefusesWhatItDoesNotKnow: an unknown sandbox command, or
// a settings mistake in the sandbox section, is an error.
func TestSandboxStatusRefusesWhatItDoesNotKnow(t *testing.T) {
	home, _ := inProject(t)
	var out bytes.Buffer
	for _, args := range [][]string{{"sandbox"}, {"sandbox", "bogus"}, {"sandbox", "status", "extra"}} {
		if ok, err := runCommand(args, &out); !ok || err == nil {
			t.Errorf("%v: want an error, got %v %v", args, ok, err)
		}
	}
	writeGlobal(t, home, "sandbox:\n  backend: docker\n")
	if _, err := runCommand([]string{"sandbox", "status"}, &out); err == nil || !strings.Contains(err.Error(), "sandbox.backend") {
		t.Errorf("want the settings error, got %v", err)
	}
}

// TestTheWrapperReadsTheHooksVariables: the wrapper finds the review
// server where the hook does. The sandbox may not import the review, so
// each names the variables itself.
func TestTheWrapperReadsTheHooksVariables(t *testing.T) {
	if sandbox.HookURLEnv() != review.URLEnv() || sandbox.HookTokenEnv() != review.TokenEnv() {
		t.Errorf("the wrapper reads %s and %s, the hook %s and %s",
			sandbox.HookURLEnv(), sandbox.HookTokenEnv(), review.URLEnv(), review.TokenEnv())
	}
}

// TestSandboxExecRunsAHandIssuedTicket: ritam run as `sandbox exec` with a
// ticket the review server issued runs the command in the none backend,
// prints what it printed and exits 0, and the server hears how it ended.
// The same command line again exits 125 and runs nothing.
func TestSandboxExecRunsAHandIssuedTicket(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	base := t.TempDir()
	if real, err := filepath.EvalSymlinks(base); err == nil {
		base = real
	}
	home, ws := filepath.Join(base, "home"), filepath.Join(base, "ws")
	build, sbx := filepath.Join(ws, "build", "opus"), filepath.Join(ws, ".ritam", "sbx", "TASK-001", "opus")
	if err := os.MkdirAll(build, 0o700); err != nil {
		t.Fatal(err)
	}

	srv, err := review.Start(exe, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	var mu sync.Mutex
	var reports []review.Ticket
	srv.OnSandboxReport = func(_ ports.TurnScope, tk review.Ticket) {
		mu.Lock()
		reports = append(reports, tk)
		mu.Unlock()
	}
	turn := srv.BeginTurn(ports.TurnScope{Task: "TASK-001", Agent: "opus", Kind: domain.AgentKindClaudeCode})
	profile, err := json.Marshal(sandbox.Profile{
		Version: sandbox.ProfileVersion, Purpose: sandbox.PurposeAgentCommand, Backend: sandbox.BackendNone,
		TaskID: "TASK-001", AgentID: "opus", WorkDir: ws, WriteRoots: []string{build, sbx}, ReadRoots: []string{ws},
		TempDir: filepath.Join(sbx, "tmp"), HomeDir: filepath.Join(sbx, "home"), Network: sandbox.NetworkOff,
		Shell: "bash", ShellPath: exe,
	})
	if err != nil {
		t.Fatal(err)
	}
	tk, err := turn.(*review.Turn).Issue("toolu_1", "echo hi", "bash", profile)
	if err != nil {
		t.Fatal(err)
	}

	// The CLI's environment, with the turn's variables, and homes of the
	// test's own so nothing looks at the real ones.
	env := append(os.Environ(), "USERPROFILE="+home, "HOME="+home, brand.HomeEnv()+"="+filepath.Join(base, "apphome"))
	for _, old := range brand.FormerNames {
		env = append(env, brand.HomeEnvFor(old)+"="+filepath.Join(base, "apphome-"+old))
	}
	for k, v := range turn.Env() {
		env = append(env, k+"="+v)
	}
	run := func() (int, string, string) {
		var out, errOut bytes.Buffer
		cmd := exec.Command(exe, "sandbox", "exec", "--ticket", tk.ID)
		cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = env, ws, &out, &errOut
		err := cmd.Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
	}

	code, out, errOut := run()
	if code != 0 || strings.TrimRight(out, "\r\n") != "hi" || errOut != "" {
		t.Fatalf("ran: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	mu.Lock()
	got := append([]review.Ticket(nil), reports...)
	mu.Unlock()
	if len(got) != 1 || got[0].Report == nil || got[0].Report.Exit != 0 || got[0].Report.Backend != "none" ||
		got[0].ToolUseID != "toolu_1" {
		t.Errorf("reported: %+v", got)
	}
	code, out, errOut = run()
	if code != sandbox.ExitTicket || out != "" || !strings.Contains(errOut, "ticket refused") {
		t.Errorf("a second run: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}
