package main

import (
	"bytes"
	"context"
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
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review"
	"ritam/internal/sandbox"
)

// TestSandboxStatusListsEveryBackend: none is available everywhere, and
// windows-lowil on Windows with what it claims; the backends of other
// systems say which system they are for, the ones not built yet say so,
// and the line for builders says why nothing serves them.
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
		want = append(want, "windows-lowil          available\n",
			"claims:   write-confine, registry-confine, persistence-confine, process-tree, limits, ui-confine, env-scrub\n",
			"windows-lowil does not enforce network-off",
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
	for _, args := range [][]string{{"sandbox"}, {"sandbox", "bogus"}, {"sandbox", "status", "extra"},
		{"sandbox", "cleanup", "extra"}} {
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

// sandboxRecord writes a record of the folders a sandbox of task made in
// ws, each of which it makes, as a sandbox that was never released leaves
// it.
func sandboxRecord(t *testing.T, ws, task string) []string {
	t.Helper()
	dir := filepath.Join(ws, brand.HiddenDir(), "sbx", task, "opus")
	made := []string{filepath.Join(dir, "tmp"), filepath.Join(dir, "home")}
	var entries []map[string]string
	for _, m := range made {
		if err := os.MkdirAll(m, 0o700); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, map[string]string{"path": m, "by": "a1"})
	}
	rec, err := json.Marshal(map[string]any{"v": 1, "task": task, "agent": "opus", "workspace": ws, "made": entries})
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(ws, brand.HiddenDir(), "sandbox", "labels-"+task+"-opus.json")
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, rec, 0o600); err != nil {
		t.Fatal(err)
	}
	return made
}

// TestSandboxCleanup: what sandboxes left is undone: the folders of a
// task that is over are removed, those of a task that is not, or that the
// project does not know, are kept, and the output says why. A record that
// cannot be read is left alone and makes the command fail. While ritam
// runs, nothing is done.
func TestSandboxCleanup(t *testing.T) {
	inProject(t)
	cfg, _, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := config.ResolveWorkspace(cfg.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := runCommand([]string{"sandbox", "cleanup"}, &out); err != nil ||
		!strings.Contains(out.String(), "nothing to clean up in "+ws.Root) {
		t.Errorf("nothing left: %v\n%s", err, out.String())
	}

	db, err := openDatabase(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for id, state := range map[domain.TaskID]domain.TaskState{"TASK-001": domain.TaskCompleted, "TASK-002": domain.TaskImplementing} {
		if err := db.Storage().Tasks.Create(ctx, &domain.Task{ID: id, Title: string(id), State: state}); err != nil {
			t.Fatal(err)
		}
	}
	over := sandboxRecord(t, ws.Root, "TASK-001")
	running := sandboxRecord(t, ws.Root, "TASK-002")
	unknown := sandboxRecord(t, ws.Root, "TASK-009")
	if _, err := runCommand([]string{"sandbox", "cleanup"}, &out); err == nil || !strings.Contains(err.Error(), "quit it first") {
		t.Errorf("while ritam runs: %v", err)
	}
	_ = db.Close()
	for _, d := range append(append(over, running...), unknown...) {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("nothing is done while ritam runs: %v", err)
		}
	}

	out.Reset()
	if _, err := runCommand([]string{"sandbox", "cleanup", "-task", "TASK-001"}, &out); err != nil {
		t.Fatalf("cleanup of one task: %v\n%s", err, out.String())
	}
	got := out.String()
	if !strings.Contains(got, "TASK-001/opus: 0 labels put back, 2 folders removed") || strings.Contains(got, "TASK-002") {
		t.Errorf("one task:\n%s", got)
	}
	for _, d := range over {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("%s is removed: %v", d, err)
		}
	}

	bad := filepath.Join(ws.Root, brand.HiddenDir(), "sandbox", "labels-TASK-003-opus.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if _, err := runCommand([]string{"sandbox", "cleanup"}, &out); err == nil || !strings.Contains(out.String(), "cannot be read") {
		t.Errorf("a record that cannot be read: %v\n%s", err, out.String())
	}
	got = out.String()
	for _, want := range []string{
		"kept " + running[0] + " (the task is not over)",
		"kept " + unknown[1] + " (the task is not in this project's database)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the output must hold %q:\n%s", want, got)
		}
	}
	for _, d := range append(append(running, unknown...), bad) {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("%s is kept: %v", d, err)
		}
	}
}

// TestConfigCheckSaysWhatTheSandboxCannotDo: on Windows, where the
// low-integrity backend is the one there is, config check says it leaves
// reads and the network open; elsewhere, or with another backend named,
// it says nothing.
func TestConfigCheckSaysWhatTheSandboxCannotDo(t *testing.T) {
	for _, tc := range []struct {
		goos, backend string
		note          bool
	}{
		{"windows", "auto", true}, {"windows", "windows-lowil", true}, {"windows", "none", false},
		{"windows", "windows-appcontainer", false}, {"linux", "auto", false}, {"darwin", "auto", false},
	} {
		notes := sandboxNotes(tc.goos, config.SandboxConfig{Backend: tc.backend})
		if got := len(notes) == 1 && strings.Contains(notes[0], "windows-lowil cannot stop network access or reads"); got != tc.note {
			t.Errorf("%s with %s: %q", tc.goos, tc.backend, notes)
		}
	}
	inProject(t)
	var out bytes.Buffer
	if _, err := runCommand([]string{"config", "check"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := strings.Contains(out.String(), "note: windows-lowil cannot"); got != (runtime.GOOS == "windows") {
		t.Errorf("config check on %s:\n%s", runtime.GOOS, out.String())
	}
}
