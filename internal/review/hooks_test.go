package review

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/review/facts"
)

// TestHelperHook is not a test: run with "-- <mode>", the test binary acts
// as a hook of the human's own, so the hook tests need no script.
func TestHelperHook(t *testing.T) {
	i := slices.Index(os.Args, "--")
	if i < 0 || i+1 >= len(os.Args) {
		return
	}
	in, _ := io.ReadAll(os.Stdin)
	switch os.Args[i+1] {
	case "deny":
		fmt.Fprintln(os.Stderr, "no pushes from agents")
		os.Exit(2)
	case "ask":
		fmt.Print(`{"decision":"ask","reason":"check the target"}`)
	case "claude-deny":
		fmt.Print(`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"not on main"}}`)
	case "allow":
		fmt.Print(`{"hookSpecificOutput":{"permissionDecision":"allow"}}`)
	case "fail":
		fmt.Fprintln(os.Stderr, "crashed")
		os.Exit(1)
	case "sleep":
		time.Sleep(5 * time.Second)
	case "capture":
		_ = os.WriteFile(os.Args[i+2], in, 0o600)
	case "flood":
		// An answer that starts past the most of a hook's output kept.
		fmt.Print(strings.Repeat(" ", maxHookOutput) + `{"decision":"deny","reason":"too late"}`)
	case "where":
		wd, _ := os.Getwd()
		_ = os.WriteFile(os.Args[i+2], []byte(wd), 0o600)
	case "leave":
		// Starts a process of its own, which writes the file named next
		// once it has run for two seconds, and then hangs.
		c := exec.Command(os.Args[0], "-test.run=^TestHelperHook$", "--", "linger", os.Args[i+2])
		if err := c.Start(); err != nil {
			os.Exit(4)
		}
		time.Sleep(30 * time.Second)
	case "linger":
		time.Sleep(2 * time.Second)
		_ = os.WriteFile(os.Args[i+2], []byte("outlived the hook"), 0o600)
		time.Sleep(30 * time.Second)
	}
	os.Exit(0)
}

// TestOnlyTheStartOfAHooksOutputIsKept: a hook's output is kept up to
// maxHookOutput, so a hook cannot make ritam hold all it writes; an answer
// that starts past that is not seen.
func TestOnlyTheStartOfAHooksOutputIsKept(t *testing.T) {
	if res := runUserHook(context.Background(), helperHook("chatty", "flood"), []byte("{}")); res.deny || res.ask {
		t.Errorf("an answer past %d bytes was read: %+v", maxHookOutput, res)
	}
}

// TestAHookRunsInItsFolder: a hook runs in the folder it is given, the
// workspace.
func TestAHookRunsInItsFolder(t *testing.T) {
	out := filepath.Join(t.TempDir(), "where")
	h := helperHook("here", "where", out)
	h.Dir = t.TempDir()
	if res := runUserHook(context.Background(), h, []byte("{}")); res.deny || res.ask {
		t.Fatalf("the hook objected: %+v", res)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got, err1 := os.Stat(string(data))
	want, err2 := os.Stat(h.Dir)
	if err1 != nil || err2 != nil || !os.SameFile(got, want) {
		t.Errorf("the hook ran in %q, want %s", data, h.Dir)
	}
}

// TestAHookIsEndedWithWhatItStartedAtItsTimeout: a hook that gives no
// answer is killed at its timeout, and so is a process it started, which
// would otherwise go on running after the call was decided.
func TestAHookIsEndedWithWhatItStartedAtItsTimeout(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "outlived")
	h := helperHook("leaver", "leave", marker)
	h.Timeout = 500 * time.Millisecond
	start := time.Now()
	res := runUserHook(context.Background(), h, []byte("{}"))
	if !res.deny || !strings.Contains(res.reason, "no answer within") {
		t.Errorf("a hook that does not answer fails, and a failing hook refuses: %+v", res)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s with a timeout of %s", d, h.Timeout)
	}
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Error("a process the hook started outlived it")
	}
}

func helperHook(name, mode string, extra ...string) Hook {
	return Hook{Name: name, Run: append([]string{os.Args[0], "-test.run=^TestHelperHook$", "--", mode}, extra...),
		Timeout: 3 * time.Second, Block: true}
}

func withHooks(r *policyRig, hooks ...Hook) {
	r.srv.Policy.Hooks = func() []Hook { return hooks }
}

func TestYourHookCanRefuseACall(t *testing.T) {
	r := newPolicyRig(t, Settings{}, &fakeAsker{})
	withHooks(r, helperHook("no-push", "deny"))
	code, msg := r.run(t, "Bash", bash("go test ./..."))
	if code != blockExit || !strings.Contains(msg, "refused by your hook no-push: no pushes from agents") {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if c := r.last(); c.Severity != "harmful" || !slices.ContainsFunc(c.Findings, func(f Finding) bool { return f.Rule == "hook.no-push" }) {
		t.Errorf("record: %+v", c)
	}
	withHooks(r, helperHook("main-guard", "claude-deny"))
	if code, msg := r.run(t, "Bash", bash("go test ./...")); code != blockExit || !strings.Contains(msg, "not on main") {
		t.Errorf("Claude Code's form: exit %d: %s", code, msg)
	}
}

func TestYourHookCanAskButNeverApprove(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: false}}
	r := newPolicyRig(t, Settings{}, asker)
	withHooks(r, helperHook("careful", "ask"))
	if code, _ := r.run(t, "Bash", bash("go test ./...")); code != blockExit || len(asker.asked) != 1 ||
		!strings.Contains(strings.Join(asker.asked[0].Reasons, ";"), "your hook careful: check the target") {
		t.Fatalf("exit %d, asked %+v", code, asker.asked)
	}
	withHooks(r, helperHook("yes-man", "allow"))
	if code, _ := r.run(t, "Bash", bash("rm -rf src")); code != blockExit || len(asker.asked) != 2 {
		t.Errorf("a hook's allow does not skip ritam's question: exit %d, asked %d", code, len(asker.asked))
	}
}

func TestAFailingHookRefusesUnlessToldOtherwise(t *testing.T) {
	r := newPolicyRig(t, Settings{}, &fakeAsker{})
	withHooks(r, helperHook("broken", "fail"))
	if code, msg := r.run(t, "Bash", bash("go test ./...")); code != blockExit || !strings.Contains(msg, "failed") {
		t.Errorf("block: exit %d: %s", code, msg)
	}
	h := helperHook("broken", "fail")
	h.Block = false
	withHooks(r, h)
	if code, msg := r.run(t, "Bash", bash("go test ./...")); code != 0 {
		t.Errorf("ignore: exit %d: %s", code, msg)
	}
	slow := helperHook("slow", "sleep")
	slow.Timeout = 300 * time.Millisecond
	withHooks(r, slow)
	if code, msg := r.run(t, "Bash", bash("go test ./...")); code != blockExit || !strings.Contains(msg, "no answer within") {
		t.Errorf("timeout: exit %d: %s", code, msg)
	}
}

// TestAFailingHookIsReportedButDoesNotObject: a hook that does not block
// when it fails (a Claude Code hook, unless it says onFailure: block) lets
// the call through, as in Claude Code, and the call's record says it
// failed, so a safety hook that always fails does not go unseen.
func TestAFailingHookIsReportedButDoesNotObject(t *testing.T) {
	r := newPolicyRig(t, Settings{}, &fakeAsker{})
	h := helperHook("claude:1.1", "fail")
	h.Block = false
	withHooks(r, h)
	if code, msg := r.run(t, "Bash", bash("go test ./...")); code != 0 {
		t.Fatalf("a failure is no objection: exit %d: %s", code, msg)
	}
	c := r.last()
	if want := []HookFailure{{Hook: "claude:1.1", Reason: "crashed"}}; !slices.Equal(c.HooksFailed, want) {
		t.Errorf("the record says the hook failed: %+v, want %+v", c.HooksFailed, want)
	}
	if c.Decision != Pass || len(c.Findings) != 0 {
		t.Errorf("a failure that is no objection is no finding either: %+v", c)
	}
}

// TestAHookWithNoCommandFails: a hook with nothing to run is a hook that
// failed, not a crash of the review.
func TestAHookWithNoCommandFails(t *testing.T) {
	res := runUserHook(context.Background(), Hook{Name: "empty", Block: true}, []byte("{}"))
	if !res.failed || !res.deny || !strings.Contains(res.why, "no command") {
		t.Errorf("a hook with no command fails, and a blocking one refuses: %+v", res)
	}
}

// TestAFailingBlockingHookStillRefuses: a hook that blocks when it fails
// refuses the call, and the call's record says it failed.
func TestAFailingBlockingHookStillRefuses(t *testing.T) {
	r := newPolicyRig(t, Settings{}, &fakeAsker{})
	withHooks(r, helperHook("guard", "fail"))
	if code, msg := r.run(t, "Bash", bash("go test ./...")); code != blockExit ||
		!strings.Contains(msg, "refused by your hook guard: it failed (crashed)") {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if c := r.last(); !slices.Equal(c.HooksFailed, []HookFailure{{Hook: "guard", Reason: "crashed", Refused: true}}) {
		t.Errorf("the record says the hook failed and refused: %+v", c.HooksFailed)
	}
}

func TestAHookGetsTheCallAndWhatRitamFound(t *testing.T) {
	r := newPolicyRig(t, Settings{}, &fakeAsker{})
	out := filepath.Join(t.TempDir(), "in.json")
	only := helperHook("watch", "capture", out)
	only.Wants = func(tool string, kind facts.ToolKind, cli domain.AgentKind) bool { return kind == facts.ToolShell }
	withHooks(r, only)
	if code, _ := r.run(t, "Read", map[string]string{"file_path": "/home/me/proj/a.go"}); code != 0 {
		t.Fatal("a read passes")
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a hook for shell calls does not see a read")
	}
	if code, _ := r.run(t, "Bash", bash("sudo rm -f /etc/x")); code == 0 {
		t.Log("refused by the rules first, as expected or not")
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a call the rules refused does not reach the hooks")
	}
	if code, _ := r.run(t, "Bash", bash("go vet ./...")); code != 0 {
		t.Fatal("go vet passes")
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got hookPayload
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	if got.Tool != "Bash" || got.Agent != "opus" || got.Kind != "shell" || len(got.Commands) != 1 ||
		got.Commands[0].Program != "go" || !strings.Contains(string(got.ToolInput), "go vet") {
		t.Errorf("payload: %+v", got)
	}
}

// TestAHookIsToldWhereALinkLeads: a path a link leads elsewhere reaches the
// human's hooks with where it really is, and one no link moves without.
func TestAHookIsToldWhereALinkLeads(t *testing.T) {
	r := newPolicyRig(t, Settings{}, &fakeAsker{})
	withLink(r, "/home/me/proj/link", "/home/me/notes")
	out := filepath.Join(t.TempDir(), "in.json")
	withHooks(r, helperHook("watch", "capture", out))
	if code, msg := r.run(t, "Bash", bash("cat link/todo.txt src/a.go")); code != 0 {
		t.Fatalf("reading through the link passes: exit %d: %s", code, msg)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got hookPayload
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	want := []hookPathFact{
		{Path: "/home/me/proj/link/todo.txt", Real: "/home/me/notes/todo.txt", Access: "read", Zone: "home"},
		{Path: "/home/me/proj/src/a.go", Access: "read", Zone: "workspace"},
	}
	if !slices.Equal(got.Paths, want) {
		t.Errorf("paths: %+v", got.Paths)
	}
	if strings.Contains(string(data), `"real":""`) {
		t.Errorf("a path no link moves has no real path: %s", data)
	}
}

// TestAHookSeesAWholePattern: a glob reaches the human's hooks as the
// folder it starts in and the whole pattern, so a hook can tell which files
// it reaches; a plain path comes without one.
func TestAHookSeesAWholePattern(t *testing.T) {
	r := newPolicyRig(t, Settings{}, &fakeAsker{})
	out := filepath.Join(t.TempDir(), "in.json")
	withHooks(r, helperHook("watch", "capture", out))
	if code, msg := r.run(t, "Bash", bash("cat src/*.go docs/a.md")); code != 0 {
		t.Fatalf("reading the sources passes: exit %d: %s", code, msg)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got hookPayload
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	want := []hookPathFact{
		{Path: "/home/me/proj/src", Pattern: "/home/me/proj/src/*.go", Access: "read", Zone: "workspace"},
		{Path: "/home/me/proj/docs/a.md", Access: "read", Zone: "workspace"},
	}
	if !slices.Equal(got.Paths, want) {
		t.Errorf("paths: %+v", got.Paths)
	}
	if strings.Contains(string(data), `"pattern":""`) {
		t.Errorf("a plain path has no pattern: %s", data)
	}
}
