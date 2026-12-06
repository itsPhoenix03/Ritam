package core

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests exercise the real process-spawn path. Rather than depending on a
// shell or a system binary — which differ between Windows and POSIX, and are
// exactly the assumption this package must not make — they re-invoke the test
// binary itself as the child process.

const helperEnv = "RITAM_ONESHOT_HELPER"

// TestHelperHandshake is the child process. It does nothing unless the
// environment variable is set, so it is inert during a normal test run.
func TestHelperHandshake(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		t.Skip("not running as the helper child process")
	}

	var mode string
	args := os.Args
	for i, a := range args {
		if a == "--" && i+1 < len(args) {
			mode = args[i+1]
			args = args[i+2:]
			break
		}
	}

	switch mode {
	case "echo":
		os.Stdout.WriteString(strings.Join(args, " "))
		os.Exit(0)
	case "stdin":
		buf := make([]byte, 1024)
		n, _ := os.Stdin.Read(buf)
		os.Stdout.Write(buf[:n])
		os.Exit(0)
	case "fail":
		os.Stderr.WriteString("deliberate failure\nsecond line\n")
		os.Exit(3)
	case "silentfail":
		os.Exit(3)
	case "stdoutfail":
		os.Stdout.WriteString("noise\nrate limited, try later\n\n")
		os.Exit(2)
	case "env":
		os.Stdout.WriteString(os.Getenv("RITAM_TEST_VALUE"))
		os.Exit(0)
	case "stream":
		// Emit lines with gaps, so a buffered reader is distinguishable from a
		// streaming one.
		for i := 0; i < 3; i++ {
			os.Stdout.WriteString("line-" + string(rune('0'+i)) + "\n")
			time.Sleep(150 * time.Millisecond)
		}
		os.Exit(0)
	case "longline":
		os.Stdout.WriteString(strings.Repeat("x", 250_000) + "\n")
		os.Exit(0)
	case "hang":
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "spawner":
		// Stands in for a .cmd shim: Windows runs `codex.cmd` as cmd.exe,
		// which starts node as a grandchild that inherits stdout/stderr. If
		// only the direct child is killed, the grandchild keeps the pipes
		// open and the caller blocks until it finishes on its own.
		exe, _ := os.Executable()
		c := exec.Command(exe, "-test.run=TestHelperHandshake", "--", "lingering", args[0])
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Start(); err != nil {
			os.Exit(4)
		}
		os.Stdout.WriteString("spawned\n")
		_ = c.Wait()
		os.Exit(0)
	case "detacher":
		// Starts a process that outlives it, the way a command put in the
		// background does, and exits at once without waiting for it.
		exe, _ := os.Executable()
		c := exec.Command(exe, "-test.run=TestHelperHandshake", "--", "lingering", args[0])
		detach(c) // a new session on Unix: out of the process group
		if err := c.Start(); err != nil {
			os.Exit(4)
		}
		os.Exit(0)
	case "lingering":
		// Proves survival: the marker only appears if this process outlives
		// the cancel by a few seconds.
		time.Sleep(3 * time.Second)
		_ = os.WriteFile(args[0], []byte("survived"), 0o644)
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "background":
		// A CLI that leaves a command running, holding the stdout it
		// inherited, and exits after printing its result.
		exe, _ := os.Executable()
		c := exec.Command(exe, "-test.run=TestHelperHandshake", "--", "hang")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Start(); err != nil {
			os.Exit(4)
		}
		os.Stdout.WriteString("result\n")
		os.Exit(0)
	case "hugeline":
		os.Stdout.WriteString(strings.Repeat("x", 9<<20) + "\nafter\n")
		os.Exit(0)
	case "leave":
		// A CLI that leaves a command running and exits after printing its
		// result. args: the output the command inherits (stdout or stderr),
		// then the command's own mode and arguments.
		exe, _ := os.Executable()
		c := exec.Command(exe, append([]string{"-test.run=TestHelperHandshake", "--"}, args[1:]...)...)
		if args[0] == "stdout" {
			c.Stdout = os.Stdout
		} else {
			c.Stderr = os.Stderr
		}
		if err := c.Start(); err != nil {
			os.Exit(4)
		}
		os.Stdout.WriteString("result\n")
		os.Exit(0)
	case "scribbler":
		// Changes the file args[0], then changes args[1] every 20 ms for as
		// long as it lives, so a test can tell whether it still runs.
		_ = os.WriteFile(args[0], []byte("changed after the CLI exited\n"), 0o600)
		for i := 0; i < 1500; i++ {
			_ = os.WriteFile(args[1], []byte(strconv.Itoa(i)), 0o600)
			time.Sleep(20 * time.Millisecond)
		}
		os.Exit(0)
	case "repeat":
		// A line of args[0] bytes ended by args[1] (lf, or none for a last
		// line without a newline); after an ended line, the line "end".
		n, _ := strconv.Atoi(args[0])
		line := strings.Repeat("y", n)
		if args[1] == "lf" {
			line += "\nend\n"
		}
		os.Stdout.WriteString(line)
		os.Exit(0)
	case "crlf":
		os.Stdout.WriteString("one\r\ntwo\r\nthree\r")
		os.Exit(0)
	}
	os.Exit(0)
}

// TestAFinishedTurnIsNotHeldByABackgroundProcess: the CLI exited cleanly
// with its result; a process it left behind still holds stdout.
func TestAFinishedTurnIsNotHeldByABackgroundProcess(t *testing.T) {
	r := helperRunner(t, 8*time.Second)
	start := time.Now()
	res, err := r.RunStreaming(context.Background(), []string{"background"}, "", nil)
	if err != nil {
		t.Fatalf("a clean exit must not fail: %v", err)
	}
	if !strings.Contains(res.Stdout, "result") {
		t.Errorf("the result line must be kept: %q", res.Stdout)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Errorf("took %s: the turn waited for the background process", d)
	}
}

// TestALineOverTheLimitIsDroppedNotFatal: one event over 8 MB must not stop
// the reading, or the CLI blocks on a full pipe until the timeout.
func TestALineOverTheLimitIsDroppedNotFatal(t *testing.T) {
	r := helperRunner(t, 10*time.Second)
	var got []string
	start := time.Now()
	res, err := r.RunStreaming(context.Background(), []string{"hugeline"}, "", func(l string) { got = append(got, l) })
	if err != nil {
		t.Fatalf("a line over the limit must not fail the run: %v", err)
	}
	if len(got) != 1 || got[0] != "after" {
		t.Errorf("want only the line after the long one, got %d lines", len(got))
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	if res.DroppedLines != 1 || res.Stdout != "after\n" {
		t.Errorf("the long line must be counted and left out: %d dropped, stdout of %d bytes", res.DroppedLines, len(res.Stdout))
	}
}

// TestStderrHeldByABackgroundProcessDoesNotStallTheTurn: the process the CLI
// left behind holds only stderr; the turn still ends with the CLI.
func TestStderrHeldByABackgroundProcessDoesNotStallTheTurn(t *testing.T) {
	r := helperRunner(t, 8*time.Second)
	start := time.Now()
	res, err := r.RunStreaming(context.Background(), []string{"leave", "stderr", "hang"}, "", nil)
	if err != nil {
		t.Fatalf("a clean exit must not fail: %v", err)
	}
	if !strings.Contains(res.Stdout, "result") {
		t.Errorf("the result line must be kept: %q", res.Stdout)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Errorf("took %s: the turn waited for the process holding stderr", d)
	}
}

// TestTheGuardChecksOnlyOnceWhatTheTurnLeftRunningIsGone: a process the CLI
// left running changed a guarded file and goes on writing. It is ended
// before the guard's check, so nothing it does can come after the check,
// and it is gone when the turn returns.
func TestTheGuardChecksOnlyOnceWhatTheTurnLeftRunningIsGone(t *testing.T) {
	dir := t.TempDir()
	guarded, beat := filepath.Join(dir, "ritam.yaml"), filepath.Join(dir, "heartbeat")
	if err := os.WriteFile(guarded, []byte("agents: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stillRunning := func() bool {
		before, _ := os.ReadFile(beat)
		time.Sleep(200 * time.Millisecond)
		after, _ := os.ReadFile(beat)
		return !bytes.Equal(before, after)
	}
	g := NewFileGuard(t.TempDir(), guarded)
	restores := 0
	g.OnRestore = func(Restore) {
		restores++
		if stillRunning() {
			t.Error("the guard checked while a process the turn left behind still ran")
		}
	}
	r := helperRunner(t, 30*time.Second)
	r.Guard = g
	if _, err := r.RunStreaming(context.Background(), []string{"leave", "stdout", "scribbler", guarded, beat}, "", nil); err != nil {
		t.Fatal(err)
	}
	if restores == 0 {
		t.Fatal("the change made by the process left behind was not noticed")
	}
	if data, _ := os.ReadFile(guarded); string(data) != "agents: {}\n" {
		t.Errorf("the guarded file must be put back, got %q", data)
	}
	if stillRunning() {
		t.Error("the process the CLI left behind outlived the turn")
	}
}

// TestATimedOutTurnIsStillATimeout: a CLI killed at the deadline did not exit
// 0, so the rule for a clean exit leaves its timeout a timeout.
func TestATimedOutTurnIsStillATimeout(t *testing.T) {
	r := helperRunner(t, 300*time.Millisecond)
	start := time.Now()
	_, err := r.RunStreaming(context.Background(), []string{"hang"}, "", nil)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
}

// TestALastLineWithoutANewlineIsDelivered: the stream's last line counts even
// when the CLI ended it without a newline, short or longer than the reader's
// buffer.
func TestALastLineWithoutANewlineIsDelivered(t *testing.T) {
	for _, n := range []int{4, 100 << 10} {
		r := helperRunner(t, 10*time.Second)
		var got []string
		res, err := r.RunStreaming(context.Background(), []string{"repeat", strconv.Itoa(n), "none"}, "", func(l string) { got = append(got, l) })
		if err != nil {
			t.Fatalf("%d bytes: %v", n, err)
		}
		want := strings.Repeat("y", n)
		if len(got) != 1 || got[0] != want || res.Stdout != want+"\n" {
			t.Errorf("%d bytes: want the line delivered whole, got %d lines and %d bytes of stdout", n, len(got), len(res.Stdout))
		}
	}
}

// TestCRLFLinesLoseTheirCarriageReturn: the \r of a line ended by \r\n is not
// part of the line, nor is that of a last line ended by \r alone.
func TestCRLFLinesLoseTheirCarriageReturn(t *testing.T) {
	r := helperRunner(t, 10*time.Second)
	var got []string
	res, err := r.RunStreaming(context.Background(), []string{"crlf"}, "", func(l string) { got = append(got, l) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "|") != "one|two|three" || res.Stdout != "one\ntwo\nthree\n" {
		t.Errorf("lines %q, stdout %q", got, res.Stdout)
	}
}

// TestCancelKillsTheWholeProcessTree is a regression test for a 29-second
// shutdown hang seen with the real Codex CLI. Cancelling killed cmd.exe but
// not the node process it had started, which held the output pipe open: the
// caller sat in the read loop until node finished, and node kept running (and
// spending) after the task had ended.
func TestCancelKillsTheWholeProcessTree(t *testing.T) {
	marker := t.TempDir() + string(os.PathSeparator) + "grandchild-survived"
	r := helperRunner(t, 2*time.Minute)

	ctx, cancel := context.WithCancel(context.Background())
	spawned := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, err := r.RunStreaming(ctx, []string{"spawner", marker}, "", func(line string) {
			if line == "spawned" {
				spawned <- struct{}{}
			}
		})
		done <- err
	}()

	select {
	case <-spawned:
	case <-time.After(20 * time.Second):
		cancel()
		t.Fatal("helper never reported spawning its grandchild")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, ErrCancelled) {
			t.Errorf("cancelled run returned %v, want ErrCancelled", err)
		}
	case <-time.After(returnBound):
		t.Fatal("RunStreaming did not return after cancel: a grandchild is holding the pipe open")
	}

	// Give a surviving grandchild time to write its marker.
	time.Sleep(4 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the grandchild outlived the cancel: only the direct child was killed")
	}
}

// TestNothingAnInvocationStartedOutlivesIt: a process the CLI left running
// when it exited -- a command put in the background -- is ended before the
// guard checks the files, so it cannot change one afterwards.
func TestNothingAnInvocationStartedOutlivesIt(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "background-survived")
	r := helperRunner(t, 30*time.Second)
	if _, err := r.Run(context.Background(), []string{"detacher", marker}, ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(4 * time.Second) // the background process writes after 3s
	if _, err := os.Stat(marker); err == nil {
		t.Error("a process the invocation left behind kept running after it")
	}
}

// returnBound is how long a killed CLI may keep the runner waiting before a
// test calls it stuck: the kill, then proc's wait for what it left.
const returnBound = 8 * time.Second

// helperRunner builds a runner whose executable is this test binary.
func helperRunner(t *testing.T, timeout time.Duration) *OneShotRunner {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	return &OneShotRunner{
		AgentID:    "helper",
		Executable: exe,
		BaseArgs:   []string{"-test.run=TestHelperHandshake", "--"},
		Env:        map[string]string{helperEnv: "1"},
		Timeout:    timeout,
	}
}

func TestRunCapturesStdout(t *testing.T) {
	r := helperRunner(t, 30*time.Second)
	res, err := r.Run(context.Background(), []string{"echo", "hello", "world"}, "")
	if err != nil {
		t.Fatalf("Run: %v (stderr: %s)", err, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "hello world") {
		t.Errorf("stdout = %q, want it to contain %q", res.Stdout, "hello world")
	}
	if res.Duration <= 0 {
		t.Error("expected a measured duration")
	}
}

// TestRunPassesArgumentsAsData is the security-relevant case: prompt text is
// full of quotes, newlines and shell metacharacters, and none of it may be
// reinterpreted as a command.
func TestRunPassesArgumentsAsData(t *testing.T) {
	hostile := `"; rm -rf / & echo pwned | cat > out.txt`
	r := helperRunner(t, 30*time.Second)

	res, err := r.Run(context.Background(), []string{"echo", hostile}, "")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(res.Stdout, "pwned") {
		t.Fatalf("argument did not arrive intact: %q", res.Stdout)
	}
	// It arrived as one argument, not as a parsed command line.
	if strings.Contains(res.Stdout, "out.txt\n") && !strings.Contains(res.Stdout, hostile) {
		t.Error("argument appears to have been re-parsed rather than passed as data")
	}
}

func TestRunWritesStdin(t *testing.T) {
	r := helperRunner(t, 30*time.Second)
	res, err := r.Run(context.Background(), []string{"stdin"}, "piped payload")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(res.Stdout, "piped payload") {
		t.Errorf("stdout = %q", res.Stdout)
	}
}

func TestRunMergesEnvironment(t *testing.T) {
	r := helperRunner(t, 30*time.Second)
	r.Env["RITAM_TEST_VALUE"] = "from-config"

	res, err := r.Run(context.Background(), []string{"env"}, "")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(res.Stdout, "from-config") {
		t.Errorf("stdout = %q, want the merged env var", res.Stdout)
	}
}

func TestRunReportsNonZeroExitWithStderr(t *testing.T) {
	r := helperRunner(t, 30*time.Second)
	res, err := r.Run(context.Background(), []string{"fail"}, "")
	if err == nil {
		t.Fatal("expected a non-zero exit to be reported")
	}
	if res.ExitCode != 3 {
		t.Errorf("exit code = %d, want 3", res.ExitCode)
	}
	// The CLI's own message is far more useful than the exit code alone.
	if !strings.Contains(err.Error(), "deliberate failure") {
		t.Errorf("error should carry the first stderr line, got: %v", err)
	}
}

func TestRunTimesOut(t *testing.T) {
	r := helperRunner(t, 300*time.Millisecond)

	start := time.Now()
	_, err := r.Run(context.Background(), []string{"hang"}, "")
	elapsed := time.Since(start)

	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("error = %v, want ErrTimeout", err)
	}
	// A hung agent must not hold the run loop for its full sleep.
	if elapsed > 10*time.Second {
		t.Errorf("timeout took %s; the child was not killed promptly", elapsed)
	}
}

func TestRunHonoursContextCancellation(t *testing.T) {
	r := helperRunner(t, 30*time.Second)
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.Run(ctx, []string{"hang"}, "")
	}()

	time.Sleep(200 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(returnBound):
		t.Fatal("cancelling the context must kill the child process")
	}
}

func TestResolveReportsMissingExecutable(t *testing.T) {
	r := &OneShotRunner{AgentID: "opus", Executable: "definitely-not-installed-xyz"}

	_, err := r.Resolve()
	if err == nil {
		t.Fatal("expected an error for a missing executable")
	}
	// The message has to tell the operator how to fix it.
	if !strings.Contains(err.Error(), "PATH") || !strings.Contains(err.Error(), "executable") {
		t.Errorf("error should name PATH and the config key, got: %v", err)
	}
	if !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("error should wrap exec.ErrNotFound, got: %v", err)
	}
}

// TestARelativeExecutableIsTakenFromTheWorkingDir: a relative path with a
// folder in it is found from the CLI's working folder, both when Start
// checks it and when it runs, as exec would find it.
func TestARelativeExecutableIsTakenFromTheWorkingDir(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	name := filepath.Join("bin", "cli"+filepath.Ext(exe))
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o700); err != nil {
		t.Fatal(err)
	}
	r := helperRunner(t, 30*time.Second)
	r.Executable, r.WorkingDir = name, dir
	if p, err := r.Resolve(); err != nil || p != filepath.Join(dir, name) {
		t.Errorf("Resolve: got %q, %v", p, err)
	}
	res, err := r.Run(context.Background(), []string{"echo", "found"}, "")
	if err != nil || !strings.Contains(res.Stdout, "found") {
		t.Fatalf("got %+v, %v", res, err)
	}
}

// TestACancelledContextNeverStartsTheCLI: a turn whose context is already
// cancelled is cancelled, with nothing started and so no result.
func TestACancelledContextNeverStartsTheCLI(t *testing.T) {
	r := helperRunner(t, 30*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := r.RunStreaming(ctx, []string{"echo", "hi"}, "", nil)
	if res != nil || !errors.Is(err, ErrCancelled) {
		t.Errorf("want no result and ErrCancelled, got %+v, %v", res, err)
	}
}

func TestResolveRejectsEmptyExecutable(t *testing.T) {
	r := &OneShotRunner{AgentID: "opus"}
	if _, err := r.Resolve(); err == nil {
		t.Fatal("expected an error when no executable is configured")
	}
}

func TestMergeEnvOverridesParentValues(t *testing.T) {
	got := mergeEnv([]string{"A=1", "B=2"}, map[string]string{"B": "override", "C": "3"})

	joined := strings.Join(got, " ")
	if !strings.Contains(joined, "A=1") || !strings.Contains(joined, "B=override") || !strings.Contains(joined, "C=3") {
		t.Fatalf("mergeEnv = %v", got)
	}
	if strings.Contains(joined, "B=2") {
		t.Error("the parent value should have been replaced, not duplicated")
	}
}

// TestCancelIsDistinctFromACrash: killing the child because the context was
// cancelled exits non-zero (1 on Windows), which used to be reported as
// "exited with code 1". It must be a distinct, testable sentinel.
func TestCancelIsDistinctFromACrash(t *testing.T) {
	for name, run := range map[string]func(context.Context, *OneShotRunner) error{
		"Run": func(ctx context.Context, r *OneShotRunner) error {
			_, err := r.Run(ctx, []string{"hang"}, "")
			return err
		},
		"RunStreaming": func(ctx context.Context, r *OneShotRunner) error {
			_, err := r.RunStreaming(ctx, []string{"hang"}, "", nil)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := helperRunner(t, time.Minute)
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				time.Sleep(400 * time.Millisecond)
				cancel()
			}()
			err := run(ctx, r)
			if !errors.Is(err, ErrCancelled) {
				t.Fatalf("err = %v, want ErrCancelled", err)
			}
			if errors.Is(err, ErrTimeout) || strings.Contains(err.Error(), "exited with code") {
				t.Errorf("a cancel must not read as a timeout or crash: %v", err)
			}
		})
	}
}

func TestEmptyStderrFallsBackToStdoutThenToNoOutput(t *testing.T) {
	r := helperRunner(t, 30*time.Second)

	_, err := r.Run(context.Background(), []string{"stdoutfail"}, "")
	if err == nil || !strings.HasSuffix(err.Error(), "rate limited, try later") {
		t.Errorf("want last stdout line as reason, got: %v", err)
	}
	_, err = r.RunStreaming(context.Background(), []string{"silentfail"}, "", nil)
	if err == nil || !strings.HasSuffix(err.Error(), "no output") {
		t.Errorf("want explicit 'no output', got: %v", err)
	}
	_, err = r.Run(context.Background(), []string{"fail"}, "")
	// All of stderr, not its first line: a warning printed before the real
	// cause used to hide it.
	if err == nil || !strings.HasSuffix(err.Error(), "deliberate failure second line") {
		t.Errorf("stderr must still win, all of it, got: %v", err)
	}
}

// TestNULInArgumentGivesAnActionableError: Go reports this as the opaque
// "fork/exec <exe>: invalid argument".
func TestNULInArgumentGivesAnActionableError(t *testing.T) {
	r := helperRunner(t, 30*time.Second)
	for name, run := range map[string]func() error{
		"Run": func() error { _, err := r.Run(context.Background(), []string{"echo", "a\x00b"}, ""); return err },
		"RunStreaming": func() error {
			_, err := r.RunStreaming(context.Background(), []string{"echo", "a\x00b"}, "", nil)
			return err
		},
	} {
		err := run()
		if err == nil || !strings.Contains(err.Error(), "NUL byte") {
			t.Errorf("%s: want an error naming the NUL byte, got: %v", name, err)
		}
	}
}

func TestSanitizePromptStripsControlCharacters(t *testing.T) {
	got := SanitizePrompt("a\x00b\x01c\x1bd\x7fe\nf\r\tg")
	if got != "abcde\nf\r\tg" {
		t.Errorf("got %q", got)
	}
}
