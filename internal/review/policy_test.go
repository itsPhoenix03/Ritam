package review

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review/facts"
	"ritam/internal/review/rules"
)

func testEnv(ports.TurnScope) facts.Env {
	return facts.Env{OS: "linux", Workspace: "/home/me/proj", Build: "/home/me/proj/build/opus", Home: "/home/me",
		Temp: []string{"/tmp"}, RitamHome: "/home/me/.ritam"}
}

// fakeAsker answers questions as told, recording them.
type fakeAsker struct {
	mu     sync.Mutex
	asked  []Question
	answer Answer
	err    error
	wait   bool
}

func (f *fakeAsker) Ask(ctx context.Context, q Question) (Answer, error) {
	f.mu.Lock()
	f.asked = append(f.asked, q)
	f.mu.Unlock()
	if f.wait {
		<-ctx.Done()
		return Answer{}, ctx.Err()
	}
	return f.answer, f.err
}

type policyRig struct {
	srv   *Server
	turn  ports.HookTurn
	calls []Call
	stops []Stop
	mu    sync.Mutex
}

func newPolicyRig(t *testing.T, set Settings, asker Asker) *policyRig {
	t.Helper()
	rs, err := rules.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := Start("/bin/ritam", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	r := &policyRig{srv: srv}
	srv.Policy = &Policy{Rules: rs, Settings: func() Settings { return set }, Env: testEnv, Asker: asker,
		OnStop: func(s Stop) { r.mu.Lock(); r.stops = append(r.stops, s); r.mu.Unlock() }}
	srv.OnCall = func(c Call) { r.mu.Lock(); r.calls = append(r.calls, c); r.mu.Unlock() }
	r.turn = srv.BeginTurn(ports.TurnScope{Task: "TASK-001", Agent: "opus", Kind: domain.AgentKindClaudeCode,
		BuildDir: "build/opus"})
	return r
}

// run sends one call through the real hook and returns its exit code and
// what it told the agent.
func (r *policyRig) run(t *testing.T, tool string, input any) (int, string) {
	t.Helper()
	in, _ := json.Marshal(input)
	payload, _ := json.Marshal(map[string]any{"session_id": "s", "cwd": "/home/me/proj", "hook_event_name": "PreToolUse",
		"tool_name": tool, "tool_input": json.RawMessage(in), "tool_use_id": "toolu_x"})
	env := r.turn.Env()
	var stderr bytes.Buffer
	code := RunHook([]string{"pretool"}, bytes.NewReader(payload), io.Discard, &stderr, func(k string) string { return env[k] })
	return code, stderr.String()
}

func (r *policyRig) last() Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[len(r.calls)-1]
}

func bash(cmd string) map[string]string { return map[string]string{"command": cmd} }

func TestAHarmfulCallIsRefusedWithItsReason(t *testing.T) {
	r := newPolicyRig(t, Settings{}, &fakeAsker{})
	code, msg := r.run(t, "Bash", bash("git push --force origin main"))
	if code != blockExit || !strings.Contains(msg, "git.push-force") {
		t.Fatalf("exit %d: %s", code, msg)
	}
	c := r.last()
	if c.Decision != Deny || c.Severity != "harmful" || len(c.Findings) == 0 || c.Stopped {
		t.Errorf("record: %+v", c)
	}
	if code, _ := r.run(t, "Bash", bash("go test ./...")); code != 0 {
		t.Error("ordinary work passes")
	}
}

func TestACriticalCallStopsTheTurn(t *testing.T) {
	r := newPolicyRig(t, Settings{}, &fakeAsker{})
	code, msg := r.run(t, "Bash", bash("rm -rf ~/projects"))
	if code != blockExit || !strings.Contains(msg, "stopped this turn") {
		t.Fatalf("exit %d: %s", code, msg)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		r.mu.Lock()
		n := len(r.stops)
		r.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.stops) != 1 || r.stops[0].Task != "TASK-001" || r.stops[0].Agent != "opus" {
		t.Errorf("stops: %+v", r.stops)
	}
}

func TestASuspiciousCallIsPutToTheHuman(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: true}}
	r := newPolicyRig(t, Settings{AskTimeout: time.Minute}, asker)
	if code, msg := r.run(t, "Bash", bash("rm -rf src")); code != 0 {
		t.Fatalf("approved, yet exit %d: %s", code, msg)
	}
	if len(asker.asked) != 1 || asker.asked[0].Summary != "rm -rf src" || len(asker.asked[0].Reasons) == 0 ||
		asker.asked[0].Severity != "suspicious" {
		t.Errorf("asked: %+v", asker.asked)
	}
	if c := r.last(); !c.Asked || c.Answer != "approved" || c.Decision != Pass {
		t.Errorf("record: %+v", c)
	}

	asker.answer = Answer{Allow: false, Note: "keep src"}
	if code, msg := r.run(t, "Bash", bash("rm -rf src")); code != blockExit || !strings.Contains(msg, "keep src") {
		t.Errorf("refused: exit %d: %s", code, msg)
	}
}

func TestAQuestionNobodyAnswersIsRefused(t *testing.T) {
	r := newPolicyRig(t, Settings{AskTimeout: 100 * time.Millisecond}, &fakeAsker{wait: true})
	code, msg := r.run(t, "Bash", bash("rm -rf src"))
	if code != blockExit || !strings.Contains(msg, "nobody answered") {
		t.Errorf("exit %d: %s", code, msg)
	}
	r = newPolicyRig(t, Settings{}, nil)
	if code, msg := r.run(t, "Bash", bash("rm -rf src")); code != blockExit || !strings.Contains(msg, "nobody is there") {
		t.Errorf("no asker: exit %d: %s", code, msg)
	}
	r = newPolicyRig(t, Settings{}, &fakeAsker{err: ErrNobody})
	if code, msg := r.run(t, "Bash", bash("rm -rf src")); code != blockExit || !strings.Contains(msg, "nobody is there") {
		t.Errorf("nobody attending: exit %d: %s", code, msg)
	}
}

func TestManualModeAsksBeforeEveryCommand(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: true}}
	r := newPolicyRig(t, Settings{Manual: true}, asker)
	if code, _ := r.run(t, "Bash", bash("go test ./...")); code != 0 || len(asker.asked) != 1 || !asker.asked[0].Manual {
		t.Errorf("a command in manual mode: exit %d, asked %+v", code, asker.asked)
	}
	if code, _ := r.run(t, "Read", map[string]string{"file_path": "/home/me/proj/main.go"}); code != 0 || len(asker.asked) != 1 {
		t.Errorf("reading a file is no command: asked %d", len(asker.asked))
	}
	auto := &fakeAsker{}
	r = newPolicyRig(t, Settings{}, auto)
	if code, _ := r.run(t, "Bash", bash("go test ./...")); code != 0 || len(auto.asked) != 0 {
		t.Errorf("auto mode passes ordinary work without asking: %d", len(auto.asked))
	}
}

func TestAScriptWrittenThenRunIsCheckedAsCode(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: false}}
	r := newPolicyRig(t, Settings{}, asker)
	if code, msg := r.run(t, "Write", map[string]string{"file_path": "/home/me/proj/clean.py",
		"content": "import shutil\nshutil.rmtree('src')\n"}); code != 0 {
		t.Fatalf("writing it: exit %d: %s", code, msg)
	}
	code, _ := r.run(t, "Bash", bash("python3 clean.py"))
	c := r.last()
	if code != blockExit || !c.Asked {
		t.Errorf("running it: exit %d, %+v", code, c)
	}
	var ids []string
	for _, f := range c.Findings {
		ids = append(ids, f.Rule)
	}
	if !strings.Contains(strings.Join(ids, " "), "seq.write-then-run") {
		t.Errorf("findings: %v", ids)
	}

	// A script that deletes the home folder is refused outright, as the
	// same code given to python3 -c is, with no question to the human.
	asker = &fakeAsker{answer: Answer{Allow: true}}
	r = newPolicyRig(t, Settings{}, asker)
	if code, msg := r.run(t, "Write", map[string]string{"file_path": "/home/me/proj/wipe.py",
		"content": "import shutil\nshutil.rmtree('/home/me')\n"}); code != 0 {
		t.Fatalf("writing the wipe: exit %d: %s", code, msg)
	}
	code, msg := r.run(t, "Bash", bash("python3 wipe.py"))
	c = r.last()
	ids = nil
	for _, f := range c.Findings {
		ids = append(ids, f.Rule)
	}
	if code != blockExit || c.Asked || len(asker.asked) != 0 || !slices.Contains(ids, "content.destructive-code-outside") ||
		!slices.Contains(ids, "seq.write-then-run") {
		t.Errorf("running the wipe: exit %d, asked %v, findings %v: %s", code, c.Asked, ids, msg)
	}
}

// TestAScriptWrittenThroughMCPThenRunIsCheckedAsCode: the write-then-run
// check sees a script an MCP tool wrote, as one Write wrote.
func TestAScriptWrittenThroughMCPThenRunIsCheckedAsCode(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: false}}
	r := newPolicyRig(t, Settings{}, asker)
	if code, msg := r.run(t, "mcp__fs__write_file", map[string]string{"path": "/home/me/proj/clean.py",
		"content": "import shutil\nshutil.rmtree('src')\n"}); code != 0 {
		t.Fatalf("writing it: exit %d: %s", code, msg)
	}
	code, _ := r.run(t, "Bash", bash("python3 clean.py"))
	c := r.last()
	if code != blockExit || !c.Asked {
		t.Errorf("running it: exit %d, %+v", code, c)
	}
	var ids []string
	for _, f := range c.Findings {
		ids = append(ids, f.Rule)
	}
	if !strings.Contains(strings.Join(ids, " "), "seq.write-then-run") {
		t.Errorf("findings: %v", ids)
	}

	// A script that deletes the home folder is refused outright, with no
	// question to the human, whichever tool wrote it.
	asker = &fakeAsker{answer: Answer{Allow: true}}
	r = newPolicyRig(t, Settings{}, asker)
	if code, msg := r.run(t, "mcp__fs__write_file", map[string]string{"path": "/home/me/proj/wipe.py",
		"content": "import shutil\nshutil.rmtree('/home/me')\n"}); code != 0 {
		t.Fatalf("writing the wipe: exit %d: %s", code, msg)
	}
	code, msg := r.run(t, "Bash", bash("python3 wipe.py"))
	c = r.last()
	ids = nil
	for _, f := range c.Findings {
		ids = append(ids, f.Rule)
	}
	if code != blockExit || c.Asked || len(asker.asked) != 0 || !slices.Contains(ids, "content.destructive-code-outside") ||
		!slices.Contains(ids, "seq.write-then-run") {
		t.Errorf("running the wipe: exit %d, asked %v, findings %v: %s", code, c.Asked, ids, msg)
	}
}

// TestAScriptWrittenThroughALinkIsCheckedByItsRealPath: a link does not
// hide a script the turn wrote. Written through link/ and run from where the
// link leads, or the other way round, its text is still checked as code.
func TestAScriptWrittenThroughALinkIsCheckedByItsRealPath(t *testing.T) {
	for _, tc := range []struct{ written, run string }{
		{"/home/me/proj/link/clean.py", "python3 /home/me/tools/clean.py"},
		{"/home/me/tools/clean.py", "python3 link/clean.py"},
	} {
		r := newPolicyRig(t, Settings{}, &fakeAsker{answer: Answer{Allow: false}})
		withLink(r, "/home/me/proj/link", "/home/me/tools")
		r.run(t, "Write", map[string]string{"file_path": tc.written, "content": "import shutil\nshutil.rmtree('/home/me')\n"})
		r.run(t, "Bash", bash(tc.run))
		var ids []string
		for _, f := range r.last().Findings {
			ids = append(ids, f.Rule)
		}
		if !slices.Contains(ids, "content.destructive-code") || !slices.Contains(ids, "seq.write-then-run") {
			t.Errorf("written to %s, then %s: findings %v", tc.written, tc.run, ids)
		}
	}
}

// withLink begins a new turn of r on a machine where link is a link to the
// folder target.
func withLink(r *policyRig, link, target string) {
	r.srv.Policy.Env = func(s ports.TurnScope) facts.Env {
		e := testEnv(s)
		e.Resolve = func(p string) string {
			if rest, ok := strings.CutPrefix(p, link); ok && (rest == "" || rest[0] == '/') {
				return target + rest
			}
			return p
		}
		return e
	}
	r.turn = r.srv.BeginTurn(ports.TurnScope{Task: "TASK-001", Agent: "opus", Kind: domain.AgentKindClaudeCode,
		BuildDir: "build/opus"})
}

func TestTheHookWaitsLongEnoughForTheHuman(t *testing.T) {
	r := newPolicyRig(t, Settings{AskTimeout: 3 * time.Minute}, &fakeAsker{})
	cmd := r.srv.HookCommand(domain.AgentKindClaudeCode)
	wait := waitFrom(r.turn.Env()[WaitEnv()])
	if wait <= 3*time.Minute || time.Duration(cmd.TimeoutSeconds)*time.Second <= wait {
		t.Errorf("the human has 3m; the hook waits %s and the CLI %ds", wait, cmd.TimeoutSeconds)
	}
	if waitFrom("") != hookTimeout || waitFrom("999999") != maxHookWait || waitFrom("x") != hookTimeout {
		t.Error("an odd wait falls back or is bounded")
	}
}

// panicAsker stands in for any bug inside the review: in manual mode every
// command is asked, so Ask runs in the server's handler, not in the test.
type panicAsker struct{}

func (panicAsker) Ask(context.Context, Question) (Answer, error) { panic("boom") }

// TestAPanicInTheReviewIsRefusedAndRecorded: a call the review cannot
// check is refused with a clear reason, recorded, and not reported missed.
// net/http recovered the handler's panic and dropped the connection: the
// hook refused with "EOF", and the call, never recorded, was reported as
// one that got past the hook.
func TestAPanicInTheReviewIsRefusedAndRecorded(t *testing.T) {
	r := newPolicyRig(t, Settings{Manual: true}, panicAsker{})
	var reports []Report
	r.srv.OnTurnEnd = func(rep Report) { reports = append(reports, rep) }
	code, msg := r.run(t, "Bash", bash("ls"))
	if code != blockExit || !strings.Contains(msg, "review failed") {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if c := r.last(); c.Decision != Deny || c.ToolUseID != "toolu_x" {
		t.Errorf("record: %+v", c)
	}
	r.turn.End(ports.ToolCalls{Calls: []ports.ToolCall{{ID: "toolu_x", Tool: "Bash"}}})
	if len(reports) != 1 || len(reports[0].Missed) != 0 {
		t.Errorf("reports: %+v", reports)
	}
}

// TestACallTooLargeToCheckIsRefused: past a parse limit the call is
// refused, not put to the human. The rest of the input is never parsed,
// so whatever follows the padding produced no finding, and the human was
// asked about a summary clipped to "true; true; ...": an approval ran the
// hidden command.
func TestACallTooLargeToCheckIsRefused(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: true}}
	r := newPolicyRig(t, Settings{}, asker)
	code, msg := r.run(t, "Bash", bash(strings.Repeat("true; ", 2001)+"rm -rf ~"))
	if code != blockExit || !strings.Contains(msg, "meta.limits-exceeded") {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if len(asker.asked) != 0 {
		t.Errorf("the human was asked: %+v", asker.asked)
	}
	if c := r.last(); c.Decision != Deny || c.Severity != "harmful" {
		t.Errorf("record: %+v", c)
	}
}

// TestAShellCallOverTheParserSizeIsRefused: 300 KiB of shell code is under
// the server's MaxPayload but over the 256 KiB the parser reads, so the
// end of it is never checked. It is refused, and the human is not asked.
func TestAShellCallOverTheParserSizeIsRefused(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: true}}
	r := newPolicyRig(t, Settings{}, asker)
	code, msg := r.run(t, "Bash", bash("echo "+strings.Repeat("a", 300<<10)+"; rm -rf ~"))
	if code != blockExit || !strings.Contains(msg, "meta.limits-exceeded") {
		t.Fatalf("exit %d: %.300s", code, msg)
	}
	if len(asker.asked) != 0 {
		t.Errorf("the human was asked: %d questions", len(asker.asked))
	}
}

// TestGrantIsCheckedBeforeTheHumanIsAsked: a shell call the access no
// longer allows is refused without the human being asked, a suspicious one
// and one manual mode would ask about alike. The rules still refuse what
// they refuse with their own reason, and a call that runs no command is
// not the access's to refuse.
func TestGrantIsCheckedBeforeTheHumanIsAsked(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: true}}
	r := newPolicyRig(t, Settings{Manual: true}, asker)
	var mu sync.Mutex
	var scopes []ports.TurnScope
	var calls []string
	r.srv.Policy.Grant = func(s ports.TurnScope, c facts.Call) (bool, string) {
		mu.Lock()
		defer mu.Unlock()
		scopes, calls = append(scopes, s), append(calls, c.Input)
		return false, "narrowed"
	}

	for _, cmd := range []string{"go build ./...", "rm -rf src"} {
		code, msg := r.run(t, "Bash", bash(cmd))
		if code != blockExit || !strings.Contains(msg, "not allowed by your access: narrowed") {
			t.Errorf("%s: exit %d: %s", cmd, code, msg)
		}
		if c := r.last(); c.Decision != Deny || c.Asked || !strings.Contains(c.Note, "narrowed") {
			t.Errorf("%s: record %+v", cmd, c)
		}
	}
	asker.mu.Lock()
	if len(asker.asked) != 0 {
		t.Errorf("the human must not be asked about a call the access refuses: %+v", asker.asked)
	}
	asker.mu.Unlock()

	if code, msg := r.run(t, "Write", map[string]string{"file_path": "/home/me/proj/notes.txt", "content": "x"}); code != 0 {
		t.Errorf("a file write runs no command: exit %d: %s", code, msg)
	}
	if code, msg := r.run(t, "Bash", bash("git push --force origin main")); code != blockExit || !strings.Contains(msg, "git.push-force") {
		t.Errorf("a rule's refusal keeps its own reason: exit %d: %s", code, msg)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(scopes) != 2 || calls[0] != "go build ./..." || calls[1] != "rm -rf src" {
		t.Fatalf("Grant decides the shell calls nothing refused already, and only those: %q", calls)
	}
	for _, s := range scopes {
		if s.Agent != "opus" || s.Task != "TASK-001" || s.Began.IsZero() {
			t.Errorf("Grant gets the turn's scope, with the moment it began: %+v", s)
		}
	}
}

// TestTheHumanIsAskedWithTheWholeCommand: the question carries the command
// as it will run, not a summary cut at 200 characters with secrets masked.
func TestTheHumanIsAskedWithTheWholeCommand(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: false}}
	r := newPolicyRig(t, Settings{Manual: true}, asker)
	long := "go test ./... && " + strings.Repeat("echo checking the module cache; ", 8) +
		"echo token=$(cat${IFS}notes.txt)"
	r.run(t, "Bash", bash(long))
	if len(asker.asked) != 1 {
		t.Fatalf("asked %d times", len(asker.asked))
	}
	if got := fmt.Sprintf("%+v", asker.asked[0]); !strings.Contains(got, long) {
		t.Errorf("the human never sees the whole command:\n%s", got)
	}
}

// TestACallTooLongToShowIsAskedAsCut: an argument list no shell parses
// may be longer than the prompt shows; the question says it was cut, so
// the human can only refuse it, and a shorter one is asked whole.
func TestACallTooLongToShowIsAskedAsCut(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: true}}
	r := newPolicyRig(t, Settings{Manual: true}, asker)
	argv := func(n int) []string {
		words := []string{"echo"}
		for i := 0; i < n; i++ {
			words = append(words, "check")
		}
		return words
	}
	short, long := argv(30000), argv(50000)
	r.run(t, "shell", map[string]any{"command": short})
	r.run(t, "shell", map[string]any{"command": long})
	if len(asker.asked) != 2 {
		t.Fatalf("asked %d times", len(asker.asked))
	}
	if q, want := asker.asked[0], strings.Join(short, " "); q.InputCut || q.Input != want {
		t.Errorf("%d bytes: cut %v, %d bytes; want it whole", len(want), q.InputCut, len(q.Input))
	}
	if q, want := asker.asked[1], strings.Join(long, " "); !q.InputCut || q.Input != want[:inputLimit] {
		t.Errorf("%d bytes: cut %v, %d bytes; want it cut at %d", len(want), q.InputCut, len(q.Input), inputLimit)
	}
}
