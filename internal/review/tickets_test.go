package review

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

const testProfile = `{"version":1,"backend":"none"}`

// sandboxPost sends body to the sandbox endpoint action with token, as the
// wrapper does, and returns the status and the answer.
func sandboxPost(t *testing.T, base, action, token, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+sandboxPath+action, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var answer map[string]any
	_ = json.Unmarshal(data, &answer)
	if answer == nil {
		answer = map[string]any{}
	}
	answer["raw"] = string(data)
	return resp.StatusCode, answer
}

// reportLog collects what OnSandboxReport is told, from the server's
// goroutines.
type reportLog struct {
	mu      sync.Mutex
	scopes  []ports.TurnScope
	tickets []Ticket
}

func (l *reportLog) add(s ports.TurnScope, tk Ticket) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.scopes, l.tickets = append(l.scopes, s), append(l.tickets, tk)
}

func (l *reportLog) list() ([]ports.TurnScope, []Ticket) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]ports.TurnScope(nil), l.scopes...), append([]Ticket(nil), l.tickets...)
}

func ticketBody(id string) string { return `{"ticket":"` + id + `","pid":42,"cwd":"C:\\work"}` }

// beginTicket begins a turn on r and issues one ticket in it.
func beginTicket(t *testing.T, r *recorder, command string) (*Turn, *Ticket) {
	t.Helper()
	turn := r.BeginTurn(ports.TurnScope{Task: "TASK-001", Agent: "opus", Kind: domain.AgentKindClaudeCode}).(*Turn)
	tk, err := turn.Issue("toolu_1", command, "bash", json.RawMessage(testProfile))
	if err != nil {
		t.Fatal(err)
	}
	return turn, tk
}

// TestTicketRedeemOnce: the first redeem gets the command, the shell and
// the profile as issued; every later one is refused.
func TestTicketRedeemOnce(t *testing.T) {
	r := startRecorder(t)
	turn, tk := beginTicket(t, r, "go test ./...")
	token := turn.Env()[TokenEnv()]

	status, answer := sandboxPost(t, r.URL(), "redeem", token, ticketBody(tk.ID))
	// The profile is passed on byte for byte: the review never reads it.
	if status != http.StatusOK || answer["command"] != "go test ./..." || answer["shell"] != "bash" ||
		!strings.Contains(answer["raw"].(string), `"profile":`+testProfile) {
		t.Fatalf("redeemed: HTTP %d %v", status, answer)
	}
	for range 2 {
		if status, answer := sandboxPost(t, r.URL(), "redeem", token, ticketBody(tk.ID)); status != http.StatusConflict ||
			answer["command"] != nil {
			t.Errorf("a ticket is redeemed once: HTTP %d %v", status, answer)
		}
	}
	turn.mu.Lock()
	got := *turn.tickets[tk.ID]
	turn.mu.Unlock()
	if !got.Redeemed || got.Pid != 42 || got.Cwd != `C:\work` {
		t.Errorf("the redeemer is on record: %+v", got)
	}
}

// TestTicketRedeemedOnceUnderARace: wrappers redeeming one ticket at once
// get it once between them.
func TestTicketRedeemedOnceUnderARace(t *testing.T) {
	r := startRecorder(t)
	turn, tk := beginTicket(t, r, "make")
	token := turn.Env()[TokenEnv()]
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if status, _ := sandboxPost(t, r.URL(), "redeem", token, ticketBody(tk.ID)); status == http.StatusOK {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Errorf("%d wrappers got the ticket", ok)
	}
}

// TestTicketWrongTokenRefused: a ticket is redeemed only with the token of
// the turn that issued it. A token of no turn is refused (403); another
// turn's token finds no such ticket in its turn (404). Either way the
// ticket stays unused.
func TestTicketWrongTokenRefused(t *testing.T) {
	r := startRecorder(t)
	turn, tk := beginTicket(t, r, "ls")
	other := r.BeginTurn(ports.TurnScope{Task: "TASK-002", Agent: "codex", Kind: domain.AgentKindCodex})
	token := turn.Env()[TokenEnv()]
	for _, tc := range []struct {
		name, token string
		want        int
	}{
		{"another turn's", other.Env()[TokenEnv()], http.StatusNotFound},
		{"made up", strings.Repeat("0", len(token)), http.StatusForbidden},
		{"one byte off", token[:len(token)-1] + "x", http.StatusForbidden},
		{"a prefix", token[:len(token)-1], http.StatusForbidden},
		{"a longer", token + "0", http.StatusForbidden},
		{"no", "", http.StatusForbidden},
	} {
		if status, _ := sandboxPost(t, r.URL(), "redeem", tc.token, ticketBody(tk.ID)); status != tc.want {
			t.Errorf("%s token: HTTP %d, want %d", tc.name, status, tc.want)
		}
		if status, _ := sandboxPost(t, r.URL(), "report", tc.token, `{"ticket":"`+tk.ID+`","exit":0}`); status != tc.want {
			t.Errorf("%s token reporting: HTTP %d, want %d", tc.name, status, tc.want)
		}
	}
	if status, _ := sandboxPost(t, r.URL(), "redeem", token, ticketBody(tk.ID)); status != http.StatusOK {
		t.Errorf("the refusals left the ticket unused: HTTP %d", status)
	}
}

// TestTicketDeadAfterTurnEnd: once its turn ended a ticket is never
// redeemed, and the wrapper is told why; the turn issues no more. A
// command that was running may still report.
func TestTicketDeadAfterTurnEnd(t *testing.T) {
	r := startRecorder(t)
	var log reportLog
	r.OnSandboxReport = log.add
	turn, unused := beginTicket(t, r, "ls")
	running, err := turn.Issue("toolu_2", "make", "bash", json.RawMessage(testProfile))
	if err != nil {
		t.Fatal(err)
	}
	token := turn.Env()[TokenEnv()]
	if status, _ := sandboxPost(t, r.URL(), "redeem", token, ticketBody(running.ID)); status != http.StatusOK {
		t.Fatalf("redeem: HTTP %d", status)
	}
	turn.End(ports.ToolCalls{})

	if status, answer := sandboxPost(t, r.URL(), "redeem", token, ticketBody(unused.ID)); status != http.StatusGone ||
		answer["command"] != nil {
		t.Errorf("a ticket after its turn: HTTP %d %v, want 410", status, answer)
	}
	if status, _ := sandboxPost(t, r.URL(), "redeem", token, ticketBody(strings.Repeat("ab", 32))); status != http.StatusNotFound {
		t.Errorf("an unknown ticket of an ended turn: HTTP %d, want 404", status)
	}
	if _, err := turn.Issue("toolu_3", "ls", "bash", json.RawMessage(testProfile)); err == nil {
		t.Error("an ended turn issued a ticket")
	}
	status, _ := sandboxPost(t, r.URL(), "report", token, `{"ticket":"`+running.ID+`","exit":3}`)
	if _, reports := log.list(); status != http.StatusNoContent || len(reports) != 1 || reports[0].Report.Exit != 3 {
		t.Errorf("a command running at the turn's end reports: HTTP %d %+v", status, reports)
	}
}

// TestOnlyTheLatestEndedTurnsAreRemembered: the server keeps a bounded
// number of ended turns; a ticket of an older one is refused as a
// stranger's.
func TestOnlyTheLatestEndedTurnsAreRemembered(t *testing.T) {
	r := startRecorder(t)
	first, tk := beginTicket(t, r, "ls")
	firstToken := first.Env()[TokenEnv()]
	first.End(ports.ToolCalls{})
	for range endedTurnsKept - 1 {
		turn, _ := beginTicket(t, r, "ls")
		turn.End(ports.ToolCalls{})
	}
	if status, _ := sandboxPost(t, r.URL(), "redeem", firstToken, ticketBody(tk.ID)); status != http.StatusGone {
		t.Errorf("within the bound: HTTP %d, want 410", status)
	}
	plain := r.BeginTurn(ports.TurnScope{Task: "TASK-001", Agent: "opus"})
	plain.End(ports.ToolCalls{})
	if status, _ := sandboxPost(t, r.URL(), "redeem", firstToken, ticketBody(tk.ID)); status != http.StatusGone {
		t.Errorf("a turn with no tickets takes no place: HTTP %d, want 410", status)
	}
	turn, _ := beginTicket(t, r, "ls")
	turn.End(ports.ToolCalls{})
	if status, _ := sandboxPost(t, r.URL(), "redeem", firstToken, ticketBody(tk.ID)); status != http.StatusForbidden {
		t.Errorf("past the bound: HTTP %d, want 403", status)
	}
}

// TestTheSandboxEndpointsCheckTheRequest: the hook's checks, and a request
// that names no ticket or one the turn never issued.
func TestTheSandboxEndpointsCheckTheRequest(t *testing.T) {
	r := startRecorder(t)
	turn, tk := beginTicket(t, r, "ls")
	token := turn.Env()[TokenEnv()]

	resp, err := http.Get(r.URL() + sandboxPath + "redeem")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET: HTTP %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodPost, r.URL()+sandboxPath+"redeem", strings.NewReader(ticketBody(tk.ID)))
	req.Host = "evil.example:80"
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("another host: HTTP %d", resp.StatusCode)
	}
	for _, tc := range []struct {
		action, body string
		want         int
	}{
		{"run", ticketBody(tk.ID), http.StatusNotFound},
		{"redeem", "not json", http.StatusBadRequest},
		{"redeem", `{"pid":1}`, http.StatusBadRequest},
		{"report", `{"exit":0}`, http.StatusBadRequest},
		{"redeem", ticketBody(strings.Repeat("ab", 32)), http.StatusNotFound},
		{"report", `{"ticket":"` + strings.Repeat("ab", 32) + `"}`, http.StatusNotFound},
		{"redeem", `{"ticket":"` + strings.Repeat("a", MaxPayload) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		if status, _ := sandboxPost(t, r.URL(), tc.action, token, tc.body); status != tc.want {
			t.Errorf("%s %.40s: HTTP %d, want %d", tc.action, tc.body, status, tc.want)
		}
	}
	if status, _ := sandboxPost(t, r.URL(), "redeem", token, ticketBody(tk.ID)); status != http.StatusOK {
		t.Errorf("the ticket is still good: HTTP %d", status)
	}
}

// TestASandboxReportIsTakenOnceAfterTheRedeem: a report needs a redeemed
// ticket, is taken once, and reaches OnSandboxReport with the turn's scope
// and the ticket's summary, secrets redacted.
func TestASandboxReportIsTakenOnceAfterTheRedeem(t *testing.T) {
	r := startRecorder(t)
	var log reportLog
	r.OnSandboxReport = log.add
	turn, tk := beginTicket(t, r, "curl -H 'Authorization: Bearer sk-ant-abcdefghijklmnopqrstuvwxyz0123456789' https://x")
	token := turn.Env()[TokenEnv()]
	report := `{"ticket":"` + tk.ID + `","exit":1,"killed":"timeout","durationMs":2300,"stdoutBytes":5,` +
		`"stderrBytes":7,"backend":"none"}`
	if status, _ := sandboxPost(t, r.URL(), "report", token, report); status != http.StatusConflict {
		t.Errorf("a report before the redeem: HTTP %d", status)
	}
	if status, _ := sandboxPost(t, r.URL(), "redeem", token, ticketBody(tk.ID)); status != http.StatusOK {
		t.Fatalf("redeem: HTTP %d", status)
	}
	if status, _ := sandboxPost(t, r.URL(), "report", token, report); status != http.StatusNoContent {
		t.Fatalf("report: HTTP %d", status)
	}
	if status, _ := sandboxPost(t, r.URL(), "report", token, report); status != http.StatusConflict {
		t.Errorf("a second report: HTTP %d", status)
	}
	scopes, got := log.list()
	if len(got) != 1 {
		t.Fatalf("one report: %+v", got)
	}
	want := ExecReport{Exit: 1, Killed: "timeout", DurationMS: 2300, StdoutBytes: 5, StderrBytes: 7, Backend: "none"}
	if *got[0].Report != want || got[0].ToolUseID != "toolu_1" || scopes[0].Task != "TASK-001" || scopes[0].Agent != "opus" {
		t.Errorf("reported: %+v %+v %+v", got[0], *got[0].Report, scopes[0])
	}
	if strings.Contains(got[0].Summary, "sk-ant-") || !strings.HasPrefix(got[0].Summary, "curl") {
		t.Errorf("the summary is redacted: %q", got[0].Summary)
	}

	// What the wrapper says of a failed setup reaches the record redacted.
	_, other := beginTicket(t, r, "make")
	if status, _ := sandboxPost(t, r.URL(), "redeem", token, ticketBody(other.ID)); status != http.StatusNotFound {
		t.Errorf("another turn's ticket: HTTP %d", status)
	}
	tk2, err := turn.Issue("toolu_2", "make", "bash", json.RawMessage(testProfile))
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := sandboxPost(t, r.URL(), "redeem", token, ticketBody(tk2.ID)); status != http.StatusOK {
		t.Fatalf("redeem: HTTP %d", status)
	}
	failed := `{"ticket":"` + tk2.ID + `","exit":126,"setupError":"token sk-ant-abcdefghijklmnopqrstuvwxyz0123456789 refused"}`
	if status, _ := sandboxPost(t, r.URL(), "report", token, failed); status != http.StatusNoContent {
		t.Fatalf("report: HTTP %d", status)
	}
	if _, got = log.list(); len(got) != 2 || strings.Contains(got[1].Report.SetupError, "sk-ant-") ||
		!strings.Contains(got[1].Report.SetupError, "refused") {
		t.Errorf("the setup error is redacted: %+v", got[len(got)-1].Report)
	}
}

// TestIssueRefusesWhatExecCannotRun: a shell exec does not know, or a
// profile that is not JSON.
func TestIssueRefusesWhatExecCannotRun(t *testing.T) {
	r := startRecorder(t)
	turn := r.BeginTurn(ports.TurnScope{Task: "TASK-001", Agent: "opus"}).(*Turn)
	for _, tc := range []struct{ shell, profile string }{
		{"cmd", testProfile}, {"", testProfile}, {"bash", "{"}, {"pwsh", ""},
	} {
		if _, err := turn.Issue("toolu_1", "ls", tc.shell, json.RawMessage(tc.profile)); err == nil {
			t.Errorf("issued for shell %q, profile %q", tc.shell, tc.profile)
		}
	}
	tk, err := turn.Issue("toolu_1", "ls", "pwsh", json.RawMessage(testProfile))
	if err != nil || len(tk.ID) != 64 {
		t.Errorf("pwsh with a profile: %+v %v", tk, err)
	}
	again, _ := turn.Issue("toolu_1", "ls", "pwsh", json.RawMessage(testProfile))
	if again.ID == tk.ID {
		t.Error("two tickets share an id")
	}
	tk.Command = "rm -rf /"
	turn.mu.Lock()
	kept := turn.tickets[tk.ID].Command
	turn.mu.Unlock()
	if kept != "ls" {
		t.Errorf("the caller's copy changed the ticket: %q", kept)
	}
}
