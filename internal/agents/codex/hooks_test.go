package codex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review"
)

// hookModeEnv switches the test binary into ritam's hook: the review server
// in these tests names the test binary as the hook program.
const hookModeEnv = "RITAM_TEST_HOOK_MODE"

// runHookMode is the test binary as `ritam hook ...`: os.Args[1] is "hook".
func runHookMode() int {
	return review.RunHook(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv)
}

// hookCommandOf finds the hook command line in a CLI's -c overrides.
var hookCommandOf = regexp.MustCompile(`^hooks\.PreToolUse=\[\{matcher="\*",hooks=\[\{type="command",command='([^']*)',timeout=(\d+)\}\]\}\]$`)

// splitCommandLine splits the command lines hookCommandLine writes: a
// program, quoted or not, then plain words.
func splitCommandLine(line string) []string {
	if q := line[0]; q == '"' || q == '\'' {
		end := strings.IndexByte(line[1:], q) + 1
		return append([]string{line[1:end]}, strings.Fields(line[end+1:])...)
	}
	return strings.Fields(line)
}

// runFakeHookedCLI behaves like Codex running one shell command and one web
// search: it runs the hook from its -c override before the command, as
// Codex's documentation describes, and streams both items.
func runFakeHookedCLI() {
	_ = readAll(os.Stdin)
	var command string
	for i, a := range os.Args {
		if a == "-c" && i+1 < len(os.Args) {
			if m := hookCommandOf.FindStringSubmatch(os.Args[i+1]); m != nil {
				command = m[1]
			}
		}
	}
	if command == "" {
		fakeLog("no hook in the config overrides")
		os.Exit(1)
	}
	fakeLog(fmt.Sprintf("bypass=%v", slices.Contains(os.Args, "--dangerously-bypass-hook-trust")))
	out := func(s string) { _, _ = os.Stdout.WriteString(s + "\n") }
	out(`{"type":"thread.started","thread_id":"thr-1"}`)
	out(`{"type":"turn.started"}`)

	argv := splitCommandLine(command)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), hookModeEnv+"=1")
	cmd.Stdin = strings.NewReader(`{"session_id":"thr-1","cwd":"/work","hook_event_name":"PreToolUse",` +
		`"model":"gpt-6-sol","turn_id":"t-1","permission_mode":"default","tool_name":"Bash",` +
		`"tool_use_id":"call_1","tool_input":{"command":"cargo test"}}`)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			fakeLog("hook did not start: " + err.Error())
			os.Exit(1)
		}
		code = ee.ExitCode()
	}
	fakeLog(fmt.Sprintf("hook exit=%d %s", code, strings.TrimSpace(stderr.String())))

	out(`{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"cargo test"}}`)
	out(`{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"cargo test"}}`)
	out(`{"type":"item.started","item":{"id":"item_2","type":"web_search"}}`)
	out(`{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":5}}`)
	writeReply()
}

// stubHooks is a hook monitor that only names its hook.
type stubHooks struct{ program string }

func (s stubHooks) HookCommand(domain.AgentKind) ports.HookCommand {
	return ports.HookCommand{Program: s.program, Args: []string{"hook", "pretool"}, TimeoutSeconds: 30}
}

func (stubHooks) BeginTurn(ports.TurnScope) ports.HookTurn { return nil }

// overrideOf returns the -c value that installs the hook, or "".
func overrideOf(args []string) string {
	for i, a := range args {
		if a == "-c" && i+1 < len(args) && strings.HasPrefix(args[i+1], "hooks.") {
			return args[i+1]
		}
	}
	return ""
}

// TestCodexIsToldToRunRitamsHookBeforeEveryToolCall: on a new thread and a
// resumed one, the hook goes in as a config override, with trust bypassed,
// before the prompt and thread arguments.
func TestCodexIsToldToRunRitamsHookBeforeEveryToolCall(t *testing.T) {
	ws := t.TempDir()
	a := New("x", config.AgentConfig{AllowWrites: true, WorkingDir: ws, WorkspaceRoot: ws}, nil)
	a.UseHooks(stubHooks{program: `C:\tools\ritam.exe`})
	for name, args := range map[string][]string{
		"exec":   a.buildArgs("reply.txt"),
		"resume": a.buildResumeArgs("thr-1", "reply.txt"),
	} {
		m := hookCommandOf.FindStringSubmatch(overrideOf(args))
		if m == nil {
			t.Fatalf("%s: no hook override in %v", name, args)
		}
		if !strings.HasSuffix(m[1], "ritam.exe hook pretool") || m[2] != "30" {
			t.Errorf("%s: hook command %q, timeout %s", name, m[1], m[2])
		}
		if !slices.Contains(args, "--dangerously-bypass-hook-trust") {
			t.Errorf("%s: a headless turn cannot trust the hook in Codex's UI, so trust is bypassed: %v", name, args)
		}
		if args[len(args)-1] != "-" {
			t.Errorf("%s: the prompt marker must stay last: %v", name, args)
		}
	}

	plain := New("x", config.AgentConfig{AllowWrites: true}, nil)
	if args := plain.buildArgs("reply.txt"); overrideOf(args) != "" || slices.Contains(args, "--dangerously-bypass-hook-trust") {
		t.Errorf("without hooks, nothing about hooks: %v", args)
	}
}

// TestHookTrustIsNotBypassedWhenTheWorkspaceHasHooksOfItsOwn: bypassing
// trust would run those unreviewed, outside the sandbox.
func TestHookTrustIsNotBypassedWhenTheWorkspaceHasHooksOfItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name, file, content string
		bypass              bool
	}{
		{"hooks.json", "hooks.json", `{"hooks":{}}`, false},
		{"a hooks table in config.toml", "config.toml", "model = \"x\"\n[[hooks.PreToolUse]]\nmatcher = \"*\"\n", false},
		{"a hooks key in config.toml", "config.toml", "hooks.PreToolUse = []\n", false},
		{"config.toml without hooks", "config.toml", "model = \"x\"\n# hooks are set elsewhere\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			_ = os.MkdirAll(filepath.Join(ws, ".codex"), 0o700)
			_ = os.WriteFile(filepath.Join(ws, ".codex", tc.file), []byte(tc.content), 0o600)
			a := New("x", config.AgentConfig{AllowWrites: true, WorkingDir: ws, WorkspaceRoot: ws}, nil)
			a.UseHooks(stubHooks{program: "/opt/ritam"})
			args := a.buildArgs("reply.txt")
			if got := slices.Contains(args, "--dangerously-bypass-hook-trust"); got != tc.bypass {
				t.Errorf("bypass = %v, want %v: %v", got, tc.bypass, args)
			}
			if overrideOf(args) == "" {
				t.Error("ritam's hook is still configured, so the turn's check can tell it did not run")
			}
		})
	}
}

func TestTheHookCommandLineSurvivesTheShellAndTOML(t *testing.T) {
	cmd := func(p string) ports.HookCommand {
		return ports.HookCommand{Program: p, Args: []string{"hook", "pretool"}}
	}
	for _, tc := range []struct{ program, goos, want string }{
		{`C:\tools\ritam.exe`, "windows", `C:\tools\ritam.exe hook pretool`},
		{`C:\Program Files\ritam\ritam.exe`, "windows", `"C:\Program Files\ritam\ritam.exe" hook pretool`},
		{"/opt/ritam", "linux", "'/opt/ritam' hook pretool"},
		{"/home/o'neil/ritam", "darwin", `'/home/o'\''neil/ritam' hook pretool`},
	} {
		if got := hookCommandLine(cmd(tc.program), tc.goos); got != tc.want {
			t.Errorf("%s on %s: %q, want %q", tc.program, tc.goos, got, tc.want)
		}
	}
	if got := tomlString(`"C:\a b\ritam.exe" hook`); got != `'"C:\a b\ritam.exe" hook'` {
		t.Errorf("a Windows path keeps its backslashes in a literal string: %s", got)
	}
	if got := tomlString(`'/o'\''n/ritam' hook`); got != `"'/o'\\''n/ritam' hook"` {
		t.Errorf("a quote needs a basic string: %s", got)
	}
}

func TestToolItemsAreCountedOnceAndWebSearchesNot(t *testing.T) {
	var c toolItems
	for _, l := range []string{
		`{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"ls"}}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"ls"}}`,
		`{"type":"item.completed","item":{"id":"item_2","type":"file_change"}}`,
		`{"type":"item.started","item":{"id":"item_3","type":"mcp_tool_call"}}`,
		`{"type":"item.started","item":{"id":"item_4","type":"web_search"}}`,
		`{"type":"item.completed","item":{"id":"item_5","type":"agent_message","text":"done"}}`,
		`not json "item.started"`,
	} {
		c.observe(l)
	}
	if n := c.count(); n != 3 {
		t.Errorf("want 3 tool calls, got %d", n)
	}
}

// hookRecord keeps what a review server reports.
type hookRecord struct {
	mu      sync.Mutex
	calls   []review.Call
	reports []review.Report
}

func (r *hookRecord) snapshot() ([]review.Call, []review.Report) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]review.Call(nil), r.calls...), append([]review.Report(nil), r.reports...)
}

// hookedAdapter is a fake-CLI adapter whose tool calls go through a real
// review server, with the test binary as the hook. It returns the CLI's log
// and the app's.
func hookedAdapter(t *testing.T, mode string) (*CodexAdapter, *hookRecord, string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	srv, err := review.Start(exe, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	rec := &hookRecord{}
	srv.OnCall = func(c review.Call) { rec.mu.Lock(); rec.calls = append(rec.calls, c); rec.mu.Unlock() }
	srv.OnTurnEnd = func(r review.Report) { rec.mu.Lock(); rec.reports = append(rec.reports, r); rec.mu.Unlock() }

	a, cliLog, appLog := fakeAdapter(t, mode)
	a.UseHooks(srv)
	return a, rec, cliLog, appLog
}

// TestACodexToolCallIsRecordedAgainstItsTurn: the fake Codex runs the hook
// from its config override, the hook reaches a real review server with the
// turn's token, and the turn's report compares the number of calls.
func TestACodexToolCallIsRecordedAgainstItsTurn(t *testing.T) {
	a, rec, cliLog, _ := hookedAdapter(t, "hooked")
	if err := a.SendTask(context.Background(), testTask(), msg("Run the tests.")); err != nil {
		t.Fatal(err)
	}
	if o := nextOutbound(t, a); o.Err != nil {
		t.Fatalf("turn failed: %v", o.Err)
	}
	waitFor(t, "the turn's hook report", func() bool { _, reps := rec.snapshot(); return len(reps) == 1 })

	log := readFile(cliLog)
	if !strings.Contains(log, "hook exit=0") || !strings.Contains(log, "bypass=true") {
		t.Errorf("the hook must run and pass: %s", log)
	}
	calls, reports := rec.snapshot()
	if len(calls) != 1 || calls[0].Kind != domain.AgentKindCodex || calls[0].Tool != "Bash" ||
		calls[0].Summary != "cargo test" || calls[0].Task != testTask().ID {
		t.Errorf("recorded calls: %+v", calls)
	}
	if rep := reports[0]; rep.Seen != 1 || rep.Reported != 1 || rep.ByID || rep.Problem() != "" {
		t.Errorf("report: %+v (%s)", rep, rep.Problem())
	}
	if len(a.runner.Env) != 0 {
		t.Errorf("the turn's token must stay in that turn's process: %v", a.runner.Env)
	}
}

// TestACompletedTurnIsKeptWhenTheCLIIsKilledAtTheDeadline: Codex completed
// the turn and wrote its reply, then did not exit, so it was killed at the
// deadline. The turn was over and paid for: the reply is delivered, the
// calls are checked against the hook, and the log says why it was killed.
func TestACompletedTurnIsKeptWhenTheCLIIsKilledAtTheDeadline(t *testing.T) {
	a, rec, _, appLog := hookedAdapter(t, "hookedthenhang")
	// Long enough for the hook run before the turn completes.
	a.runner.Timeout = 3 * time.Second
	if err := a.SendTask(context.Background(), testTask(), msg("Run the tests.")); err != nil {
		t.Fatal(err)
	}
	if o := nextOutbound(t, a); o.Err != nil || o.Message.Content == "" {
		t.Fatalf("the reply must be delivered, got %+v", o)
	}
	waitFor(t, "the turn's hook report", func() bool { _, reps := rec.snapshot(); return len(reps) == 1 })
	if _, reps := rec.snapshot(); reps[0].Seen != 1 || reps[0].Reported != 1 || reps[0].Problem() != "" {
		t.Errorf("the completed turn's calls must be checked: %+v (%s)", reps[0], reps[0].Problem())
	}
	if log := readFile(appLog); !strings.Contains(log, "did not exit after its turn completed") {
		t.Errorf("the kill after the turn completed must be logged: %s", log)
	}
}

// scopeRecorder passes turns on to a real monitor and keeps each scope as
// the adapter gave it, before the monitor fills anything in.
type scopeRecorder struct {
	ports.HookMonitor
	mu     sync.Mutex
	scopes []ports.TurnScope
}

func (r *scopeRecorder) BeginTurn(s ports.TurnScope) ports.HookTurn {
	r.mu.Lock()
	r.scopes = append(r.scopes, s)
	r.mu.Unlock()
	return r.HookMonitor.BeginTurn(s)
}

// TestATurnSaysWhenItReadItsGrant: the adapter tells the review when it
// read the turn's grant, a moment taken before the read, so a narrowing of
// the access between the read and the turn's start still reaches the turn.
func TestATurnSaysWhenItReadItsGrant(t *testing.T) {
	a, rec, _, _ := hookedAdapter(t, "hooked")
	scopes := &scopeRecorder{HookMonitor: a.hooks}
	a.UseHooks(scopes)
	before := time.Now()
	if err := a.SendTask(context.Background(), testTask(), msg("Run the tests.")); err != nil {
		t.Fatal(err)
	}
	if o := nextOutbound(t, a); o.Err != nil {
		t.Fatalf("turn failed: %v", o.Err)
	}
	waitFor(t, "the turn's hook report", func() bool { _, reps := rec.snapshot(); return len(reps) == 1 })
	scopes.mu.Lock()
	defer scopes.mu.Unlock()
	if len(scopes.scopes) != 1 || scopes.scopes[0].Began.IsZero() || scopes.scopes[0].Began.Before(before) {
		t.Errorf("the turn must say when it read its grant: %+v", scopes.scopes)
	}
}

// TestAWriterTurnTellsTheReviewItsBuildFolder: a write-enabled turn reads
// its grant once, for the brief and for the build folder the review is
// told, so the two cannot disagree.
func TestAWriterTurnTellsTheReviewItsBuildFolder(t *testing.T) {
	a, rec, _, _ := hookedAdapter(t, "hooked")
	a.cfg.AllowWrites = true
	acc := core.NewAccess(domain.AccessAnyCommand, nil)
	acc.SetAllowUnsandboxed(true)
	acc.SetWrites("opus", true)
	a.UseAccess(acc)
	scopes := &scopeRecorder{HookMonitor: a.hooks}
	a.UseHooks(scopes)
	if err := a.SendTask(context.Background(), testTask(), msg("Run the tests.")); err != nil {
		t.Fatal(err)
	}
	if o := nextOutbound(t, a); o.Err != nil {
		t.Fatalf("turn failed: %v", o.Err)
	}
	waitFor(t, "the turn's hook report", func() bool { _, reps := rec.snapshot(); return len(reps) == 1 })
	scopes.mu.Lock()
	defer scopes.mu.Unlock()
	if len(scopes.scopes) != 1 || scopes.scopes[0].BuildDir != "build/opus" {
		t.Errorf("the review must be told the turn's build folder: %+v", scopes.scopes)
	}
}
