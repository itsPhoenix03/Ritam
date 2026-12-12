package sandbox

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// shellArgv is the command line ritam gives bash for command, with this
// test binary standing in for bash (see TestMain).
func shellArgv(t *testing.T, command string) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	return []string{exe, "--noprofile", "--norc", "-c", command}
}

// runNone runs command under the none backend with p, through a manager.
func runNone(t *testing.T, m *Manager, p *Profile, command string) (ExitStatus, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	st, err := m.Run(context.Background(), p, shellArgv(t, command), Stdio{Stdout: &out, Stderr: &errOut})
	if err != nil {
		t.Fatalf("%s: %v", command, err)
	}
	return st, out.String(), errOut.String()
}

// TestNoneBackendRunsAndScrubs: the command runs in its working folder
// with exactly the profile's environment, nothing of ritam's (the hook's
// token above all), its output passed on as it was written and its exit
// code kept.
func TestNoneBackendRunsAndScrubs(t *testing.T) {
	pl := newPlace(t)
	t.Setenv("RITAM_HOOK_TOKEN", "the-turns-secret-token")
	t.Setenv("RITAM_SANDBOX_TEST_PARENT", "ritams-own")
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, None())
	p := pl.profile()
	p.Env = []string{"ONLY=this"}

	_, out, _ := runNone(t, m, p, "environ")
	if !strings.Contains(out, "ONLY=this") {
		t.Errorf("the profile's environment reaches the command:\n%s", out)
	}
	if strings.Contains(out, "the-turns-secret-token") || strings.Contains(out, "ritams-own") {
		t.Errorf("ritam's own environment reached the command:\n%s", out)
	}

	p.Env = nil
	_, out, _ = runNone(t, m, p, "environ")
	if strings.Contains(out, "the-turns-secret-token") || strings.Contains(out, "ritams-own") {
		t.Errorf("a profile with no environment gave the command ritam's:\n%s", out)
	}

	_, out, _ = runNone(t, m, p, "pwd")
	got, err1 := os.Stat(strings.TrimSpace(out))
	want, err2 := os.Stat(p.WorkDir)
	if err1 != nil || err2 != nil || !os.SameFile(got, want) {
		t.Errorf("ran in %q, want %s", out, p.WorkDir)
	}

	st, out, errOut := runNone(t, m, p, "printf no newline")
	if out != "no newline" || errOut != "" || st.Code != 0 || st.Killed != "" {
		t.Errorf("output passed on unchanged: %q %q %+v", out, errOut, st)
	}
	st, _, errOut = runNone(t, m, p, "stderr went wrong")
	if errOut != "went wrong" {
		t.Errorf("stderr passed on: %q", errOut)
	}
	if st, _, _ = runNone(t, m, p, "exit 3"); st.Code != 3 || st.Killed != "" || st.Duration <= 0 {
		t.Errorf("an exit of 3 is the command's own: %+v", st)
	}
}

// TestNoneBackendStdin: the command reads what it is given.
func TestNoneBackendStdin(t *testing.T) {
	pl := newPlace(t)
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, None())
	var out bytes.Buffer
	_, err := m.Run(context.Background(), pl.profile(), shellArgv(t, "stdin"),
		Stdio{Stdin: strings.NewReader("piped"), Stdout: &out})
	if err != nil || out.String() != "piped" {
		t.Errorf("stdin reaches the command: %q, %v", out.String(), err)
	}
}

// TestNoneBackendTimeoutAndKill: the profile's timeout ends the tree and
// says so; so does a kill, with its reason.
func TestNoneBackendTimeoutAndKill(t *testing.T) {
	pl := newPlace(t)
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, None())
	p := pl.profile()
	p.Limits.Timeout = 300 * time.Millisecond
	begin := time.Now()
	st, _, _ := runNone(t, m, p, "hang")
	if st.Killed != KilledTimeout || time.Since(begin) > 10*time.Second {
		t.Errorf("the timeout ended it: %+v after %s", st, time.Since(begin))
	}

	proc, err := None().Start(context.Background(), pl.profile(), shellArgv(t, "hang"), Stdio{})
	if err != nil {
		t.Fatal(err)
	}
	if proc.Pid() <= 0 {
		t.Errorf("a started command has a process id: %d", proc.Pid())
	}
	_ = proc.Kill("limit:memory")
	_ = proc.Kill("cancel")
	if st, err := proc.Wait(); err != nil || st.Killed != "limit:memory" {
		t.Errorf("the first kill's reason is kept: %+v, %v", st, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	proc, err = None().Start(ctx, pl.profile(), shellArgv(t, "hang"), Stdio{})
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(200*time.Millisecond, cancel)
	if st, err := proc.Wait(); err != nil || st.Killed != KilledCancel {
		t.Errorf("a cancelled context is a cancel: %+v, %v", st, err)
	}
}

// TestNoneBackendClaims: a scrubbed environment everywhere; the process
// tree only where a job object keeps every process in it.
func TestNoneBackendClaims(t *testing.T) {
	claims := None().Claims()
	if !slices.Contains(claims, CapEnvScrub) || slices.Contains(claims, CapWriteConfine) {
		t.Errorf("claims %v", claims)
	}
	if slices.Contains(claims, CapProcessTree) != (runtime.GOOS == "windows") {
		t.Errorf("the process tree is claimed on Windows only: %v", claims)
	}
	if ok, why := None().Available(context.Background()); !ok {
		t.Errorf("none is always available: %s", why)
	}
}

// TestNonePrivateFolders: the temp and home folders are made on first use
// and removed at release; one that was already there is kept, and
// something that is not a folder in their place is refused.
func TestNonePrivateFolders(t *testing.T) {
	pl := newPlace(t)
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, None())
	p := pl.profile()
	if err := os.MkdirAll(p.HomeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runNone(t, m, p, "touch "+filepath.Join(p.TempDir, "scratch"))
	if _, err := os.Stat(filepath.Join(p.TempDir, "scratch")); err != nil {
		t.Fatalf("the temp folder was made for the command: %v", err)
	}
	if err := m.Release(context.Background(), p.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.TempDir); !os.IsNotExist(err) {
		t.Errorf("the temp folder made for the task is removed at release: %v", err)
	}
	if _, err := os.Stat(p.HomeDir); err != nil {
		t.Errorf("a home folder that was already there is kept: %v", err)
	}

	if err := os.WriteFile(p.TempDir, []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(context.Background(), p, shellArgv(t, "echo x"), Stdio{}); err == nil ||
		!strings.Contains(err.Error(), "not a folder") {
		t.Errorf("a file in the temp folder's place is refused: %v", err)
	}
}
