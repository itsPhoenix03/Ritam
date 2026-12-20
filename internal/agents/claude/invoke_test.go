package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// fakeModeEnv switches the test binary into a fake `claude` CLI. The adapter
// is pointed at the test binary as its executable, so these tests exercise the
// real spawn/stdin/kill path without the real CLI, a network or any cost.
const (
	fakeModeEnv = "RITAM_FAKE_CLAUDE_MODE"
	fakeLogEnv  = "RITAM_FAKE_CLAUDE_LOG"
)

const fakeReply = `{"type":"result","subtype":"success","is_error":false,` +
	`"result":"@@ORCH type=ANSWER to=human\nok"}` + "\n"

func TestMain(m *testing.M) {
	// Checked first: the fake CLI runs the hook with its own environment,
	// fake mode included.
	if os.Getenv(hookModeEnv) == "1" {
		os.Exit(runHookMode())
	}
	if os.Getenv(sleepHelperEnv) == "1" {
		time.Sleep(2 * time.Minute)
		os.Exit(0)
	}
	if mode := os.Getenv(fakeModeEnv); mode != "" {
		runFakeCLI(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeLog(line string) {
	f, err := os.OpenFile(os.Getenv(fakeLogEnv), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
}

func runFakeCLI(mode string) {
	switch mode {
	case "reply":
		fakeLog("stdin:" + readAll(os.Stdin))
		_, _ = os.Stdout.WriteString(fakeReply)
	case "slow":
		fakeLog("start:" + firstLineOf(readAll(os.Stdin)))
		time.Sleep(400 * time.Millisecond)
		fakeLog("end")
		_, _ = os.Stdout.WriteString(fakeReply)
	case "hang":
		fakeLog("start")
		time.Sleep(2 * time.Minute)
	case "fail":
		os.Exit(3)
	case "session":
		runFakeSessionCLI()
	case "lanewrite":
		runFakeLaneWriteCLI()
	case "hooked", "hookskips":
		runFakeHookedCLI(mode == "hookskips")
		_, _ = os.Stdout.WriteString(fakeReply)
	case "hookedthenhang":
		// A CLI that does not exit after its result: something it started,
		// or the CLI itself, keeps it running until the deadline.
		runFakeHookedCLI(false)
		_, _ = os.Stdout.WriteString(fakeReply)
		time.Sleep(2 * time.Minute)
	case "toolsthenhang":
		// A turn still working at the deadline: it announced calls, which
		// no hook saw, and printed no result.
		_ = readAll(os.Stdin)
		for _, c := range fakeCalls {
			_, _ = os.Stdout.WriteString(toolUseLine(c.id, c.tool, c.input))
		}
		time.Sleep(2 * time.Minute)
	case "hugeresult", "hugethenfail":
		// A result event too long to keep, then a clean exit or a failed
		// one: the whole reply was on the line that is dropped.
		_ = readAll(os.Stdin)
		_, _ = os.Stdout.WriteString(`{"type":"result","subtype":"success","is_error":false,"result":"` +
			strings.Repeat("x", 9<<20) + `"}` + "\n")
		if mode == "hugethenfail" {
			os.Exit(1)
		}
	case "costly":
		runFakeCostlyCLI()
	case "killedmidway":
		// A turn that dies after streaming some calls, before any result.
		_ = readAll(os.Stdin)
		_, _ = os.Stdout.WriteString(killedStream)
		os.Exit(1)
	case "streamthenhang":
		// A turn still working when it is stopped: it has streamed some
		// calls and would go on for minutes.
		_ = readAll(os.Stdin)
		_, _ = os.Stdout.WriteString(killedStream)
		fakeLog("streamed")
		time.Sleep(2 * time.Minute)
	case "overbudget":
		// What the real CLI does when --max-budget-usd stops a turn: an
		// error result that still carries the cost, and a non-zero exit.
		_ = readAll(os.Stdin)
		fakeLog("args:" + strings.Join(os.Args[1:], " "))
		_, _ = os.Stdout.WriteString(`{"type":"result","subtype":"error_max_budget_usd","is_error":true,` +
			`"total_cost_usd":0.45,"usage":{"input_tokens":10,"output_tokens":5}}` + "\n")
		os.Exit(1)
	case "silent":
		_ = readAll(os.Stdin)
		_, _ = os.Stdout.WriteString(`{"type":"result","subtype":"success","is_error":false,"result":""}` + "\n")
	case "noreply":
		_ = readAll(os.Stdin)
		_, _ = os.Stdout.WriteString(`{"type":"result","subtype":"success","is_error":false,"result":"NO_REPLY\n"}` + "\n")
	case "metered":
		// A turn that says how many bytes it read, then streams two model
		// calls before its result.
		fakeLog(fmt.Sprintf("stdin:%d", len(readAll(os.Stdin))))
		_, _ = os.Stdout.WriteString(meteredStream)
	case "warnthenoverloaded":
		// A harmless warning on stderr, the real cause in the result event.
		_ = readAll(os.Stdin)
		_, _ = os.Stderr.WriteString("Warning: the settings file has an unknown key \"theme\"\n")
		_, _ = os.Stdout.WriteString(`{"type":"result","subtype":"success","is_error":true,` +
			`"result":"API Error: 529 {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}"}` + "\n")
		os.Exit(1)
	}
}

// TestAStderrWarningBeforeTheRealCauseNoLongerHidesIt: the runner's error
// was the first stderr line, and only it was read, so a harmless warning hid
// the "529 overloaded" the result event spelled out; the turn was then
// unclassified and the task went to FAILED.
func TestAStderrWarningBeforeTheRealCauseNoLongerHidesIt(t *testing.T) {
	a, _, _ := fakeAdapter(t, "warnthenoverloaded")
	if err := a.SendMessage(context.Background(), testTask(), msg("Go on.")); err != nil {
		t.Fatal(err)
	}
	select {
	case o := <-a.Outbound():
		f := domain.FailureOf(o.Err)
		if f == nil || f.Kind != domain.FailureOverloaded || !f.Retryable {
			t.Fatalf("want a retryable overloaded failure, got %+v", f)
		}
		if !strings.Contains(f.Detail, "529") {
			t.Errorf("the detail should quote the result event, got %q", f.Detail)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no outbound")
	}
}

// TestADroppedLineIsNamedWhenTheReplyIsMissing: the result event was longer
// than a stream line may be and was dropped, so the turn has no reply. The
// failure says so, whether the CLI then exited cleanly or not, rather than
// only that the output was empty, and the log counts the dropped line.
func TestADroppedLineIsNamedWhenTheReplyIsMissing(t *testing.T) {
	for _, mode := range []string{"hugeresult", "hugethenfail"} {
		t.Run(mode, func(t *testing.T) {
			a, _, appLog := fakeAdapter(t, mode)
			if err := a.SendMessage(context.Background(), testTask(), msg("Go on.")); err != nil {
				t.Fatal(err)
			}
			f := domain.FailureOf(nextOutbound(t, a).Err)
			if f == nil || !strings.Contains(f.Detail, droppedLineNote) {
				t.Fatalf("the failure must say a line was dropped, got %+v", f)
			}
			if log := readFile(appLog); !strings.Contains(log, "stream lines over 8 MB were dropped") || !strings.Contains(log, "lines=1") {
				t.Errorf("the dropped line must be logged: %s", log)
			}
		})
	}
}

// TestSayingNothingIsNotAFailure: an agent told no reply is needed may end
// its turn with nothing to say; that is not a failed agent.
func TestSayingNothingIsNotAFailure(t *testing.T) {
	a, _, _ := fakeAdapter(t, "silent")
	if err := a.SendMessage(context.Background(), testTask(), msg("No reply needed.")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the turn to finish", func() bool { return a.Status() == domain.AgentStateIdle })
	select {
	case o := <-a.Outbound():
		if o.Err != nil {
			t.Fatalf("an empty reply must not be a failure: %v", o.Err)
		}
	case <-time.After(300 * time.Millisecond):
	}
}

// TestANoReplyAnswerIsTakenAsSayingNothing: the brief offers NO_REPLY to an
// agent with nothing to add. It goes the way an empty reply does: no message,
// and no "replied without a header" failure costing a retry.
func TestANoReplyAnswerIsTakenAsSayingNothing(t *testing.T) {
	a, _, _ := fakeAdapter(t, "noreply")
	if err := a.SendMessage(context.Background(), testTask(), msg("Thanks.")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the turn to finish", func() bool { return a.Status() == domain.AgentStateIdle })
	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case o := <-a.Outbound():
			if !o.IsUsageOnly() {
				t.Fatalf("NO_REPLY must produce no message and no failure, got %+v", o)
			}
		case <-deadline:
			return
		}
	}
}

// runFakeCostlyCLI answers like the real CLI does on a resumed session: the
// usage is this run's own, but total_cost_usd is the session's running total
// ($0.25 per call so far).
func runFakeCostlyCLI() {
	_ = readAll(os.Stdin)
	fakeLog("call")
	calls := strings.Count(readFile(os.Getenv(fakeLogEnv)), "call")
	_, _ = os.Stdout.WriteString(fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,`+
		`"result":"@@ORCH type=ANSWER to=human\nok","total_cost_usd":%.2f,`+
		`"usage":{"input_tokens":10,"cache_creation_input_tokens":0,"cache_read_input_tokens":500,"output_tokens":5}}`+"\n",
		0.25*float64(calls)))
}

// fakeMissingEnv names a session id the fake CLI pretends not to have, the way
// the real one answers a --resume for a conversation that no longer exists.
const fakeMissingEnv = "RITAM_FAKE_CLAUDE_MISSING"

// runFakeSessionCLI records how it was called -- session flags, working
// directory, which kind of prompt it got -- and answers like the real CLI,
// including the session_id in the result envelope.
func runFakeSessionCLI() {
	args := os.Args[1:]
	id := ""
	for i, a := range args {
		if (a == "--session-id" || a == "--resume") && i+1 < len(args) {
			id = args[i+1]
		}
	}
	stdin := readAll(os.Stdin)
	kind := "other"
	switch {
	case strings.Contains(stdin, "YOUR AGENT ID"):
		kind = "full"
	case strings.Contains(stdin, "continues your session"):
		kind = "turn"
	}
	cwd, _ := os.Getwd()
	fakeLog(fmt.Sprintf("call args=[%s] prompt=%s recap=%v cwd=%s",
		strings.Join(args, " "), kind, strings.Contains(stdin, "CONVERSATION SO FAR"), cwd))

	if missing := os.Getenv(fakeMissingEnv); missing != "" && id == missing && containsArg(args, "--resume") {
		_, _ = os.Stderr.WriteString("No conversation found with session ID: " + id + "\n")
		os.Exit(1)
	}
	_, _ = os.Stdout.WriteString(`{"type":"result","subtype":"success","is_error":false,` +
		`"session_id":"` + id + `","result":"@@ORCH type=ANSWER to=human\nok"}` + "\n")
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func readAll(f *os.File) string {
	var out []byte
	buf := make([]byte, 4096)
	for {
		n, err := f.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			return string(out)
		}
	}
}

func firstLineOf(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// fakeAdapter starts an adapter whose CLI is the test binary in the given mode.
func fakeAdapter(t *testing.T, mode string) (*ClaudeCodeAdapter, string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	dir := t.TempDir()
	cliLog := filepath.Join(dir, "cli.log")
	appLog := filepath.Join(dir, "app.log")
	t.Setenv(fakeModeEnv, mode)
	t.Setenv(fakeLogEnv, cliLog)

	lg, err := logging.New(logging.Options{Level: "debug", File: appLog})
	if err != nil {
		t.Fatal(err)
	}
	a := New("opus", config.AgentConfig{Executable: exe, ResponseTimeout: time.Minute}, lg)
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = a.Stop(context.Background()); _ = lg.Close() })
	return a, cliLog, appLog
}

func readFile(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func msg(content string) domain.Message {
	return domain.Message{TaskID: "TASK-001", FromAgent: "human", ToAgent: "opus",
		Type: domain.MsgTaskAssignment, Content: content}
}

// nextOutbound returns the next message or failure, skipping usage reports
// (usage has its own tests).
func nextOutbound(t *testing.T, a *ClaudeCodeAdapter) ports.Outbound {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case o := <-a.Outbound():
			if o.IsUsageOnly() {
				continue
			}
			return o
		case <-deadline:
			t.Fatal("no outbound within 10s")
			return ports.Outbound{}
		}
	}
}

// TestPromptTravelsOnStdinAndNULIsStripped: a NUL in a task title used to make
// process start fail with "invalid argument" because the prompt was an argv
// entry.
func TestPromptTravelsOnStdinAndNULIsStripped(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "reply")
	task := testTask()
	task.Title = "Fix\x00 the bug"

	if err := a.SendTask(context.Background(), task, msg("Start\x00.")); err != nil {
		t.Fatal(err)
	}
	if o := nextOutbound(t, a); o.Err != nil {
		t.Fatalf("invocation failed: %v", o.Err)
	}

	got := readFile(cliLog)
	if !strings.Contains(got, "Fix the bug") || strings.ContainsRune(got, 0) {
		t.Errorf("prompt on stdin should contain the sanitised title, got: %q", got)
	}
}

func TestRenderPromptStripsControlCharacters(t *testing.T) {
	task := testTask()
	task.Title = "a\x00b\x1bc"
	p := renderPrompt(task, msg("x\ty\r\nz"), "")
	if strings.ContainsAny(p, "\x00\x1b") {
		t.Error("control characters must be removed from the prompt")
	}
	if !strings.Contains(p, "x\ty\r\nz") {
		t.Error("newline, carriage return and tab must survive")
	}
}

// TestCancelledInvocationIsNotAFailure: a cancelled call used to be published
// as "exited with code 1" and would mark the agent AGENT_ERROR.
func TestCancelledInvocationIsNotAFailure(t *testing.T) {
	a, cliLog, appLog := fakeAdapter(t, "hang")
	ctx, cancel := context.WithCancel(context.Background())

	if err := a.SendMessage(ctx, nil, msg("go")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "child to start", func() bool { return strings.Contains(readFile(cliLog), "start") })
	cancel()

	waitFor(t, "agent to go idle", func() bool { return a.Status() == domain.AgentStateIdle })
	select {
	case o := <-a.Outbound():
		t.Fatalf("a cancel must not publish an outbound, got %+v", o)
	case <-time.After(300 * time.Millisecond):
	}
	if strings.Contains(readFile(appLog), "level=ERROR") {
		t.Errorf("a cancel must not be logged as an error:\n%s", readFile(appLog))
	}
}

// TestInvocationsAreSerialised: two messages must not run two CLI processes at
// once, and the second waits for the first.
func TestInvocationsAreSerialised(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "slow")

	_ = a.SendMessage(context.Background(), nil, msg("first"))
	_ = a.SendMessage(context.Background(), nil, msg("second"))
	if a.Status() != domain.AgentStateWorking {
		t.Errorf("status = %s, want WORKING", a.Status())
	}

	nextOutbound(t, a)
	// After the first reply the agent must still be busy with the second.
	if a.Status() != domain.AgentStateWorking {
		t.Errorf("status = %s between queued calls, want WORKING", a.Status())
	}
	nextOutbound(t, a)
	waitFor(t, "idle after the queue drains", func() bool { return a.Status() == domain.AgentStateIdle })

	lines := strings.Split(strings.TrimSpace(readFile(cliLog)), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "start") || lines[1] != "end" ||
		!strings.HasPrefix(lines[2], "start") || lines[3] != "end" {
		t.Errorf("calls overlapped or were reordered: %v", lines)
	}
}

func TestStopKillsRunningCallAndDropsQueue(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "hang")

	for i := 0; i < 3; i++ {
		if err := a.SendMessage(context.Background(), nil, msg("go")); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "first child", func() bool { return strings.Contains(readFile(cliLog), "start") })

	done := make(chan struct{})
	go func() { _ = a.Stop(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return promptly")
	}
	if n := strings.Count(readFile(cliLog), "start"); n != 1 {
		t.Errorf("%d children were started, want 1: queued calls must be dropped", n)
	}
	if err := a.SendMessage(context.Background(), nil, msg("late")); err == nil {
		t.Error("a stopped adapter must refuse new messages")
	}
}

// TestLateFailureIsLoggedByTheAdapter: nobody drains Outbound here, as when the
// orchestrator's run loop has already exited.
func TestLateFailureIsLoggedByTheAdapter(t *testing.T) {
	a, _, appLog := fakeAdapter(t, "fail")

	if err := a.SendMessage(context.Background(), nil, msg("go")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "an ERROR log line", func() bool {
		s := readFile(appLog)
		return strings.Contains(s, "level=ERROR") && strings.Contains(s, "invocation failed")
	})
	s := readFile(appLog)
	if !strings.Contains(s, "agentId=opus") || !strings.Contains(s, "no output") {
		t.Errorf("log should name the agent and a non-empty reason:\n%s", s)
	}
	if n := strings.Count(s, "invocation failed"); n != 1 {
		t.Errorf("failure logged %d times, want once", n)
	}
}

// TestATurnIsChargedOnlyItsOwnCostAndReportedAfterItsReply: the CLI reports
// the session's running cost, so the second turn must be charged $0.25, not
// $0.50. And the usage comes after the reply: a turn that crosses the budget
// pauses the task, and its reply -- already paid for -- must arrive first.
func TestATurnIsChargedOnlyItsOwnCostAndReportedAfterItsReply(t *testing.T) {
	a, _, _ := fakeAdapter(t, "costly")
	task := testTask()
	for turn := 1; turn <= 2; turn++ {
		if err := a.SendMessage(context.Background(), task, msg(fmt.Sprintf("turn %d", turn))); err != nil {
			t.Fatal(err)
		}
		var got []ports.Outbound
		deadline := time.After(10 * time.Second)
		for len(got) < 2 {
			select {
			case o := <-a.Outbound():
				got = append(got, o)
			case <-deadline:
				t.Fatalf("turn %d: only %d outbound(s)", turn, len(got))
			}
		}
		if got[0].IsUsageOnly() || got[0].Message.Type != domain.MsgAnswer {
			t.Fatalf("turn %d: the reply must come before the usage, got %+v first", turn, got[0])
		}
		u := got[1].Usage
		if u == nil {
			t.Fatalf("turn %d: no usage after the reply", turn)
		}
		if diff := u.CostUSD - 0.25; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("turn %d charged $%.2f, want its own $0.25", turn, u.CostUSD)
		}
		if u.CacheReadTokens != 500 || u.InputTokens != 10 {
			t.Errorf("turn %d tokens: %+v", turn, *u)
		}
	}
}

// TestATurnStopsAtWhatIsLeftOfTheBudgetAndPausesNotFails: each turn may
// spend only what is left of the task's budget; a turn the CLI stops there
// reports what it spent, and is reported as a budget stop (which pauses the
// task), never as the agent failing.
func TestATurnStopsAtWhatIsLeftOfTheBudgetAndPausesNotFails(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "overbudget")
	tk := testTask()
	tk.Limits.MaxCostUSD, tk.CostUSD = 1, 0.6
	if err := a.SendMessage(context.Background(), tk, msg("Go on.")); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for got := false; !got; {
		select {
		case o := <-a.Outbound():
			if o.Err != nil && !errors.Is(o.Err, domain.FailureBudgetStop) {
				t.Fatalf("reaching the spending limit must not fail the agent: %v", o.Err)
			}
			if o.Err != nil && got {
				t.Error("the budget stop must come before the usage, as the turn's messages do")
			}
			if o.Usage != nil {
				if o.Usage.CostUSD != 0.45 {
					t.Errorf("the turn's cost must still be reported: %+v", o.Usage)
				}
				got = true
			}
		case <-deadline:
			t.Fatal("no usage reported")
		}
	}
	if log := readFile(cliLog); !strings.Contains(log, "--max-budget-usd 0.4000") {
		t.Errorf("the turn must be capped at what is left of the budget: %s", log)
	}
}
