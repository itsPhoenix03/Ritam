package proc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests run this test binary again as the program: with helperEnv set
// to a mode, TestMain runs that mode instead of the tests. No shell or
// system program is assumed, since those differ between Windows and POSIX.
const helperEnv = "RITAM_PROC_HELPER"

func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		helper(mode, os.Args[1:])
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func helper(mode string, args []string) {
	switch mode {
	case "argv":
		// Exactly what arrived, for a test to compare with what it sent.
		out, _ := json.Marshal(args)
		_, _ = os.Stdout.Write(out)
	case "echo":
		_, _ = os.Stdout.WriteString(strings.Join(args, " "))
	case "stdin":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "touch":
		_ = os.WriteFile(args[0], nil, 0o600)
	case "pwd":
		wd, _ := os.Getwd()
		_, _ = os.Stdout.WriteString(wd)
	case "env":
		_, _ = os.Stdout.WriteString(os.Getenv(args[0]))
	case "fail":
		_, _ = os.Stderr.WriteString("deliberate failure\n")
		os.Exit(3)
	case "hang":
		time.Sleep(30 * time.Second)
	case "both":
		// args[0] lines of args[1] bytes, on stdout and on stderr.
		n, _ := strconv.Atoi(args[0])
		size, _ := strconv.Atoi(args[1])
		line := strings.Repeat("z", size) + "\n"
		for range n {
			_, _ = os.Stdout.WriteString(line)
			_, _ = os.Stderr.WriteString(line)
		}
	case "repeat":
		// A line of args[0] bytes ended by args[1] (lf, or none for a last
		// line without a newline); after an ended line, the line "end".
		n, _ := strconv.Atoi(args[0])
		line := strings.Repeat("y", n)
		if args[1] == "lf" {
			line += "\nend\n"
		}
		_, _ = os.Stdout.WriteString(line)
	case "spawner":
		// Starts a process that inherits stdout and stderr, as cmd.exe
		// starts the node of an npm CLI, says so, and waits for it.
		c := helperChild("lingering", args[0])
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Start(); err != nil {
			os.Exit(4)
		}
		_, _ = os.Stdout.WriteString("spawned\n")
		_ = c.Wait()
	case "lingering":
		// The marker appears only if this process outlives its run by a few
		// seconds.
		time.Sleep(3 * time.Second)
		_ = os.WriteFile(args[0], []byte("survived"), 0o600)
		time.Sleep(30 * time.Second)
	}
}

// helperChild is this test binary, unstarted, in mode with args.
func helperChild(mode string, args ...string) *exec.Cmd {
	exe, _ := os.Executable()
	c := exec.Command(exe, args...)
	c.Env = helperEnvFor(mode)
	return c
}

func helperEnvFor(mode string) []string {
	return append(os.Environ(), helperEnv+"="+mode)
}

// helperCommand runs this test binary in mode with args.
func helperCommand(t *testing.T, mode string, timeout time.Duration, args ...string) Command {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	return Command{Name: exe, Args: args, Env: helperEnvFor(mode), Timeout: timeout}
}

func TestRunGivesWhatTheProgramWrote(t *testing.T) {
	// A Timeout of 0 sets no limit.
	res, err := Run(context.Background(), helperCommand(t, "echo", 0, "hello", "world"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != "hello world\n" || res.ExitCode != 0 || !res.Exited || res.Duration <= 0 {
		t.Errorf("result: %+v", res)
	}
}

// TestArgumentsArriveUnchanged: each argument reaches the program as it was
// sent, whatever a shell or cmd.exe would make of it.
func TestArgumentsArriveUnchanged(t *testing.T) {
	args := []string{`"; rm -rf / & echo pwned | cat > out.txt`, "%PATH%", "!x!", `a\"b`, `trailing\`, "", "two words", "^&|<>()"}
	res, err := Run(context.Background(), helperCommand(t, "argv", 30*time.Second, args...))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("%v: %q", err, res.Stdout)
	}
	if strings.Join(got, "\x01") != strings.Join(args, "\x01") || len(got) != len(args) {
		t.Errorf("sent %q, got %q", args, got)
	}
}

func TestStdinReachesTheProgram(t *testing.T) {
	c := helperCommand(t, "stdin", 30*time.Second)
	c.Stdin = strings.NewReader("piped payload")
	res, err := Run(context.Background(), c)
	if err != nil || res.Stdout != "piped payload\n" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestANonZeroExitIsAnExitError(t *testing.T) {
	res, err := Run(context.Background(), helperCommand(t, "fail", 30*time.Second))
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 3 {
		t.Fatalf("want an exit with code 3, got %v", err)
	}
	if res == nil || res.ExitCode != 3 || !res.Exited || !strings.Contains(res.Stderr, "deliberate failure") {
		t.Errorf("result: %+v", res)
	}
}

func TestATimeoutKillsTheProgram(t *testing.T) {
	start := time.Now()
	res, err := Run(context.Background(), helperCommand(t, "hang", 300*time.Millisecond))
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
	if res == nil || res.Exited {
		t.Errorf("a program killed at its timeout did not exit by itself: %+v", res)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestACancelIsNeitherATimeoutNorAnExit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	res, err := Run(ctx, helperCommand(t, "hang", time.Minute))
	var exit *ExitError
	if !errors.Is(err, ErrCancelled) || errors.Is(err, ErrTimeout) || errors.As(err, &exit) {
		t.Fatalf("want ErrCancelled only, got %v", err)
	}
	if res == nil || res.Exited {
		t.Errorf("a cancelled program did not exit by itself: %+v", res)
	}
}

func TestAProgramThatCannotBeFoundHasNoResult(t *testing.T) {
	res, err := Run(context.Background(), Command{Name: "definitely-not-installed-xyz"})
	if res != nil || !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("want no result and exec.ErrNotFound, got %+v, %v", res, err)
	}
}

// TestARelativePathIsTakenFromDir: a program named by a relative path with
// a folder in it is found from the folder it runs in, as exec finds it, and
// runs there; a bare name is still looked up on PATH.
func TestARelativePathIsTakenFromDir(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	root := t.TempDir()
	dir := filepath.Join(root, "work")
	name := "helper"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	copyFile(t, exe, filepath.Join(dir, "bin", name))
	runsIn := func(what string, c Command, want string) {
		t.Helper()
		c.Env, c.Timeout = helperEnvFor("pwd"), 30*time.Second
		res, err := Run(context.Background(), c)
		if err != nil {
			t.Fatalf("%s: %v (%+v)", what, err, res)
		}
		got, err1 := os.Stat(strings.TrimSuffix(res.Stdout, "\n"))
		wanted, err2 := os.Stat(want)
		if err1 != nil || err2 != nil || !os.SameFile(got, wanted) {
			t.Errorf("%s: ran in %q, want %s", what, res.Stdout, want)
		}
	}
	runsIn("a relative path", Command{Name: filepath.Join("bin", name), Dir: dir}, dir)
	elsewhere := t.TempDir()
	runsIn("an absolute path", Command{Name: filepath.Join(dir, "bin", name), Dir: elsewhere}, elsewhere)
	t.Setenv("PATH", filepath.Join(dir, "bin"))
	runsIn("a bare name", Command{Name: "helper", Dir: elsewhere}, elsewhere)
	// A relative Dir is taken from this process's folder once, not again
	// from Dir itself when the program starts there.
	t.Chdir(root)
	runsIn("a relative path in a relative folder", Command{Name: filepath.Join("bin", name), Dir: "work"}, dir)
}

// TestACancelledContextStartsNothing: a run whose context is already
// cancelled never starts the program.
func TestACancelledContextStartsNothing(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "it ran")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := Run(ctx, helperCommand(t, "touch", 30*time.Second, marker))
	if res != nil || !errors.Is(err, ErrCancelled) {
		t.Errorf("want no result and ErrCancelled, got %+v, %v", res, err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the program ran")
	}
}

// TestMaxOutputKeepsTheStart: each output keeps its first MaxOutput bytes,
// cut in the middle of a line if need be, and OnLine still gets every line.
func TestMaxOutputKeepsTheStart(t *testing.T) {
	c := helperCommand(t, "both", 30*time.Second, "100", "99")
	c.MaxOutput = 1050
	lines := 0
	c.OnLine = func(string) { lines++ }
	res, err := Run(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat(strings.Repeat("z", 99)+"\n", 100)[:1050]
	if res.Stdout != want || res.Stderr != want {
		t.Errorf("kept %d bytes of stdout and %d of stderr, want the first 1050 of each", len(res.Stdout), len(res.Stderr))
	}
	if lines != 100 {
		t.Errorf("OnLine got %d lines, want 100", lines)
	}
}

// TestACancelEndsTheWholeTreeAtOnce: a cancel kills the program and what it
// started together, through the tree, so Run returns at once instead of
// after the grace a process left holding the output would get.
func TestACancelEndsTheWholeTreeAtOnce(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "grandchild-survived")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := helperCommand(t, "spawner", 2*time.Minute, marker)
	spawned := make(chan struct{}, 1)
	c.OnLine = func(line string) {
		if line == "spawned" {
			spawned <- struct{}{}
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, c)
		done <- err
	}()
	select {
	case <-spawned:
	case <-time.After(20 * time.Second):
		t.Fatal("the helper never reported starting its child")
	}
	cancel()
	start := time.Now()
	select {
	case err := <-done:
		if !errors.Is(err, ErrCancelled) {
			t.Errorf("a cancelled run returned %v, want ErrCancelled", err)
		}
		if d := time.Since(start); d >= drainGrace {
			t.Errorf("returned %s after the cancel: the child was not killed with the program", d)
		}
	case <-time.After(killWait + 5*time.Second):
		t.Fatal("Run did not return after the cancel")
	}
}

// TestACleanExitAfterTheDeadlineIsNotATimeout: a program that exited 0 by
// itself finished, even when the clock ran out while its output was being
// drained; one that had not exited 0 by then timed out. A clean exit also
// wins over a cancel.
func TestACleanExitAfterTheDeadlineIsNotATimeout(t *testing.T) {
	exited := func(mode string) *os.ProcessState {
		c := helperChild(mode)
		_ = c.Run()
		if c.ProcessState == nil {
			t.Fatalf("the helper did not run in mode %s", mode)
		}
		return c.ProcessState
	}
	ok, failed := exited("echo"), exited("fail")
	if !ok.Success() || failed.Success() {
		t.Fatalf("helper exits: echo %v, fail %v", ok, failed)
	}

	parent := context.Background()
	expired, stop := context.WithDeadline(parent, time.Now().Add(-time.Second))
	defer stop()
	if err := classify(parent, expired, ok, exec.ErrWaitDelay, time.Minute); err != nil {
		t.Errorf("a program that exited 0 by itself finished: %v", err)
	}
	if err := classify(parent, expired, failed, &exec.ExitError{ProcessState: failed}, time.Minute); !errors.Is(err, ErrTimeout) {
		t.Errorf("a program that had not exited 0 by the deadline timed out, got %v", err)
	}
	cancelled, cancel := context.WithCancel(parent)
	cancel()
	if err := classify(cancelled, cancelled, ok, nil, time.Minute); err != nil {
		t.Errorf("a clean exit wins over a cancel: %v", err)
	}
	if err := classify(cancelled, cancelled, failed, &exec.ExitError{ProcessState: failed}, time.Minute); !errors.Is(err, ErrCancelled) {
		t.Errorf("a cancelled program that did not exit 0 was cancelled, got %v", err)
	}
	var exit *ExitError
	if err := classify(parent, parent, failed, &exec.ExitError{ProcessState: failed}, time.Minute); !errors.As(err, &exit) || exit.Code != 3 {
		t.Errorf("a program that exited 3 by itself is an exit with code 3, got %v", err)
	}
}

// TestTheLineLimitIsTodays: the longest line kept is one byte under maxLine:
// the newline counts towards the limit, as it did with the scanner the
// reader replaced, whose 8 MB buffer had to hold it.
func TestTheLineLimitIsTodays(t *testing.T) {
	for _, tc := range []struct{ n, lines, dropped int }{
		{maxLine - 1, 2, 0},
		{maxLine, 1, 1},
	} {
		c := helperCommand(t, "repeat", 20*time.Second, strconv.Itoa(tc.n), "lf")
		var got []string
		c.OnLine = func(l string) { got = append(got, l) }
		res, err := Run(context.Background(), c)
		if err != nil {
			t.Fatalf("%d bytes: %v", tc.n, err)
		}
		if len(got) != tc.lines || got[len(got)-1] != "end" || res.DroppedLines != tc.dropped {
			t.Errorf("a line of %d bytes: %d lines, %d dropped; want %d and %d", tc.n, len(got), res.DroppedLines, tc.lines, tc.dropped)
		} else if tc.lines == 2 && len(got[0]) != tc.n {
			t.Errorf("the kept line has %d bytes, want %d", len(got[0]), tc.n)
		}
	}
}

// TestAStoppedReaderKeepsAndDeliversNothingMore: once Run has given up on a
// pipe that a process beyond its reach still holds, what comes through the
// pipe later is neither kept nor handed to onLine.
func TestAStoppedReaderKeepsAndDeliversNothingMore(t *testing.T) {
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	stdout := readLines(outR, func(l string) { mu.Lock(); got = append(got, l); mu.Unlock() }, 0)
	stderr := readAll(errR, 0)
	_, _ = outW.WriteString("before\n")
	_, _ = errW.WriteString("before\n")
	read := func(o *outputReader) string { o.mu.Lock(); defer o.mu.Unlock(); return o.text.String() }
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if read(stdout) != "" && read(stderr) != "" {
			break
		}
	}
	outText, _, _ := stdout.stop()
	errText, _, _ := stderr.stop()
	if outText != "before\n" || errText != "before\n" {
		t.Fatalf("before the stop: stdout %q, stderr %q", outText, errText)
	}

	_, _ = outW.WriteString("after\n")
	_, _ = errW.WriteString("after\n")
	_ = outW.Close()
	_ = errW.Close()
	<-stdout.done
	<-stderr.done
	if read(stdout) != "before\n" || read(stderr) != "before\n" {
		t.Errorf("kept after the stop: stdout %q, stderr %q", read(stdout), read(stderr))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Errorf("onLine was called after the stop: %q", got)
	}
}

// TestCmdLineQuotesEveryArgument: in the command line for cmd.exe, each
// argument is in double quotes, so & | < > ^ ( ) and spaces stay text, and
// a trailing backslash is doubled so it does not escape the closing quote.
func TestCmdLineQuotesEveryArgument(t *testing.T) {
	got, err := cmdLine(`C:\Windows\System32\cmd.exe`, `C:\x\fake.cmd`,
		[]string{"a&b", "c|d", "<e>", "^f", "(g)", "h i", `j\`, ""})
	if err != nil {
		t.Fatal(err)
	}
	want := `"C:\Windows\System32\cmd.exe" /d /v:off /s /c ""C:\x\fake.cmd" "a&b" "c|d" "<e>" "^f" "(g)" "h i" "j\\" """`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// TestCmdLineRefusesUnsafeArguments: what cmd.exe acts on even inside double
// quotes, or what ends the quoting or the line, is refused, in an argument
// or in the batch file's own path, and the error says where.
func TestCmdLineRefusesUnsafeArguments(t *testing.T) {
	for _, c := range []byte{'"', '%', '!', '\r', '\n', 0} {
		_, err := cmdLine(`C:\cmd.exe`, `C:\x\fake.cmd`, []string{"fine", "bad" + string(c) + "arg"})
		var ue *UnsafeArgError
		if !errors.Is(err, ErrUnsafeArg) || !errors.As(err, &ue) || ue.Index != 1 || ue.Char != c {
			t.Errorf("%q in argument 1: got %v", c, err)
		}
		_, err = cmdLine(`C:\cmd.exe`, `C:\x`+string(c)+`\fake.cmd`, []string{"fine"})
		if !errors.As(err, &ue) || ue.Index != -1 || ue.Char != c {
			t.Errorf("%q in the batch file's path: got %v", c, err)
		}
	}
	if _, err := cmdLine(`C:\cmd.exe`, `C:\x\fake.cmd`, []string{"a&b|c<d>e^f(g)h i"}); err != nil {
		t.Errorf("what quoting keeps from cmd.exe is not refused: %v", err)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestPassedOnOutputArrivesUnchanged: given writers, the program's output
// goes to them byte for byte, with no newline added and no line taken
// apart, and none of it is kept in the Result.
func TestPassedOnOutputArrivesUnchanged(t *testing.T) {
	c := helperCommand(t, "both", 30*time.Second, "3", "5")
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	lines := 0
	c.OnLine = func(string) { lines++ }
	res, err := Run(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("zzzzz\n", 3)
	if out.String() != want || errOut.String() != want {
		t.Errorf("passed on: stdout %q, stderr %q; want %q each", out.String(), errOut.String(), want)
	}
	if res.Stdout != "" || res.Stderr != "" || lines != 0 {
		t.Errorf("output passed on is not kept or split into lines: %+v, %d lines", res, lines)
	}

	c = helperCommand(t, "echo", 30*time.Second, "no", "newline")
	out.Reset()
	c.Stdout = &out
	if _, err := Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if out.String() != "no newline" {
		t.Errorf("a last line without a newline gets none added: %q", out.String())
	}
}

// failingWriter refuses every write.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("the reader went away") }

// TestAWriterThatFailsDoesNotBlockTheProgram: once the writer fails, the
// pipe is still drained, so the program runs to its end, and the failure
// is said.
func TestAWriterThatFailsDoesNotBlockTheProgram(t *testing.T) {
	c := helperCommand(t, "both", 30*time.Second, "2000", "200")
	c.Stdout = failingWriter{}
	res, err := Run(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "the reader went away") {
		t.Errorf("the failed write is the run's error: %v", err)
	}
	if res == nil || !res.Exited || res.ExitCode != 0 {
		t.Errorf("the program wrote all it had and exited: %+v", res)
	}
}

// TestKillEndsAStartedRun: a started program can be ended without a
// context, and Wait then says it was cancelled, every time it is asked.
func TestKillEndsAStartedRun(t *testing.T) {
	r, err := Start(context.Background(), helperCommand(t, "hang", time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if r.Pid() <= 0 {
		t.Errorf("a started program has a process id: %d", r.Pid())
	}
	time.Sleep(200 * time.Millisecond)
	begin := time.Now()
	r.Kill()
	res, err := r.Wait()
	if !errors.Is(err, ErrCancelled) || res == nil || res.Exited {
		t.Errorf("a killed program was cancelled and did not exit by itself: %+v, %v", res, err)
	}
	if d := time.Since(begin); d > 5*time.Second {
		t.Errorf("took %s to end", d)
	}
	again, err2 := r.Wait()
	if again != res || err2 != err {
		t.Errorf("a second Wait gives the first answer: %+v %v", again, err2)
	}
}

// TestBeforeStartAddsToTheCommand: a confinement's first step is given the
// command before it starts and may add to it.
func TestBeforeStartAddsToTheCommand(t *testing.T) {
	c := helperCommand(t, "env", 30*time.Second, "RITAM_PROC_CONFINED")
	c.Confine = &Confinement{BeforeStart: func(cmd *exec.Cmd) error {
		cmd.Env = append(cmd.Env, "RITAM_PROC_CONFINED=yes")
		return nil
	}}
	res, err := Run(context.Background(), c)
	if err != nil || res.Stdout != "yes\n" {
		t.Errorf("the program runs as BeforeStart left it: %+v, %v", res, err)
	}
}

// TestAFailedBeforeStartStartsNothing: a program that could not be
// confined never runs.
func TestAFailedBeforeStartStartsNothing(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "it ran")
	c := helperCommand(t, "touch", 30*time.Second, marker)
	c.Confine = &Confinement{BeforeStart: func(*exec.Cmd) error { return errors.New("no token") }}
	res, err := Run(context.Background(), c)
	if res != nil || err == nil || !strings.Contains(err.Error(), "no token") {
		t.Errorf("want no result and the reason, got %+v, %v", res, err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the program ran")
	}
}

// TestInJobIsRefusedWhereThereAreNoJobObjects: a run that asks for a job's
// limits is refused, never started without them.
func TestInJobIsRefusedWhereThereAreNoJobObjects(t *testing.T) {
	if hasJobObjects {
		t.Skip("this platform has job objects")
	}
	marker := filepath.Join(t.TempDir(), "it ran")
	c := helperCommand(t, "touch", 30*time.Second, marker)
	c.Confine = &Confinement{InJob: func(uintptr) error { return nil }}
	if res, err := Run(context.Background(), c); res != nil || !errors.Is(err, ErrNoJobObjects) {
		t.Errorf("want no result and ErrNoJobObjects, got %+v, %v", res, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the program ran")
	}
}
