package sandbox

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/brand"
)

// fakeReview is the review server's side of the wrapper, enough for its
// tests: tickets issued by hand, redeemed once, reported once.
type fakeReview struct {
	srv   *httptest.Server
	token string

	mu      sync.Mutex
	tickets map[string]*fakeTicket
	reports []report
}

type fakeTicket struct {
	command, shell string
	profile        []byte
	redeemed       bool
}

func newFakeReview(t *testing.T) *fakeReview {
	t.Helper()
	f := &fakeReview{token: randomHex(t), tickets: map[string]*fakeTicket{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func randomHex(t *testing.T) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func (f *fakeReview) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	var req struct {
		Ticket string `json:"ticket"`
	}
	body := new(bytes.Buffer)
	_, _ = body.ReadFrom(r.Body)
	_ = json.Unmarshal(body.Bytes(), &req)
	f.mu.Lock()
	defer f.mu.Unlock()
	tk := f.tickets[req.Ticket]
	switch {
	case tk == nil:
		w.WriteHeader(http.StatusNotFound)
	case r.URL.Path == sandboxPath+"redeem" && tk.redeemed:
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"the ticket was used already"}`))
	case r.URL.Path == sandboxPath+"redeem":
		tk.redeemed = true
		_ = json.NewEncoder(w).Encode(map[string]any{"command": tk.command, "shell": tk.shell,
			"profile": json.RawMessage(tk.profile)})
	case r.URL.Path == sandboxPath+"report":
		var rep report
		_ = json.Unmarshal(body.Bytes(), &rep)
		f.reports = append(f.reports, rep)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// issue makes a ticket for command under p, which may be raw JSON.
func (f *fakeReview) issue(t *testing.T, command, shell string, p any) string {
	t.Helper()
	profile, ok := p.([]byte)
	if !ok {
		var err error
		if profile, err = json.Marshal(p); err != nil {
			t.Fatal(err)
		}
	}
	id := randomHex(t)
	f.mu.Lock()
	f.tickets[id] = &fakeTicket{command: command, shell: shell, profile: profile}
	f.mu.Unlock()
	return id
}

func (f *fakeReview) reported() []report {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]report(nil), f.reports...)
}

// env is what the CLI gives the wrapper: the hook's address and token, and
// pl's homes in place of the real ones.
func (f *fakeReview) env(pl place) map[string]string {
	return map[string]string{HookURLEnv(): f.srv.URL, HookTokenEnv(): f.token,
		"HOME": pl.guarded.UserHome, "USERPROFILE": pl.guarded.UserHome, brand.HomeEnv(): pl.guarded.AppHome}
}

// execProfile is pl's profile with this test binary as its bash.
func execProfile(t *testing.T, pl place) *Profile {
	t.Helper()
	p := pl.profile()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	p.ShellPath = exe
	return p
}

func runExec(env map[string]string, stdin string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := ExecMain(args, strings.NewReader(stdin), &out, &errOut, func(k string) string { return env[k] })
	return code, out.String(), errOut.String()
}

// TestExecMainRunsWithNoneBackend: a ticket's command runs once, with its
// output passed on and its end reported; the same command line again is
// refused and runs nothing. The command gets only its profile's
// environment, so not the turn's token.
func TestExecMainRunsWithNoneBackend(t *testing.T) {
	pl := newPlace(t)
	f := newFakeReview(t)
	env := f.env(pl)
	id := f.issue(t, "echo hi", "bash", execProfile(t, pl))

	code, out, errOut := runExec(env, "", "--ticket", id)
	if code != 0 || out != "hi\n" || errOut != "" {
		t.Fatalf("ran: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	reps := f.reported()
	if len(reps) != 1 || reps[0].Ticket != id || reps[0].Exit != 0 || reps[0].Backend != BackendNone ||
		reps[0].StdoutBytes != 3 || reps[0].Killed != "" || reps[0].SetupError != "" {
		t.Errorf("reported: %+v", reps)
	}
	code, out, errOut = runExec(env, "", "--ticket="+id)
	if code != ExitTicket || out != "" || !strings.HasPrefix(errOut, brand.Name+"-sandbox: ticket refused (the ticket was used already") {
		t.Errorf("a second run: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if len(f.reported()) != 1 {
		t.Error("a refused ticket reported a run")
	}

	id = f.issue(t, "environ", "bash", execProfile(t, pl))
	if code, out, _ := runExec(env, "", "--ticket", id); code != 0 || strings.Contains(out, f.token) {
		t.Errorf("the command saw the turn's token: code %d\n%s", code, out)
	}
	id = f.issue(t, "stdin", "bash", execProfile(t, pl))
	if code, out, _ := runExec(env, "fed in", "--ticket", id); code != 0 || out != "fed in" {
		t.Errorf("stdin is the command's: code %d, %q", code, out)
	}
}

// TestExecMainExitCodes: each way a run can end has its code and one line
// saying why, and none of them prints the turn's token.
func TestExecMainExitCodes(t *testing.T) {
	pl := newPlace(t)
	f := newFakeReview(t)
	good := f.env(pl)
	with := func(k, v string) map[string]string {
		env := map[string]string{}
		for key, val := range good {
			env[key] = val
		}
		env[k] = v
		return env
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	profile := func(edit func(p *Profile)) *Profile {
		p := execProfile(t, pl)
		edit(p)
		return p
	}

	for _, tc := range []struct {
		name   string
		env    map[string]string
		args   func() []string
		want   int
		says   string
		report string // the setup error reported, "" for none
	}{
		{"no ticket", good, func() []string { return nil }, ExitTicket, "ticket refused (usage", ""},
		{"a ticket that is not hex", good, func() []string { return []string{"--ticket", "../etc"} }, ExitTicket, "64 hex digits", ""},
		{"a ticket too short", good, func() []string { return []string{"--ticket", "abcd"} }, ExitTicket, "64 hex digits", ""},
		{"no address", with(HookURLEnv(), ""), func() []string { return []string{"--ticket", randomHex(t)} }, ExitTicket, "is not set", ""},
		{"no token", with(HookTokenEnv(), ""), func() []string { return []string{"--ticket", randomHex(t)} }, ExitTicket, "is not set", ""},
		{"an address elsewhere", with(HookURLEnv(), "http://192.0.2.1:80"), func() []string { return []string{"--ticket", randomHex(t)} }, ExitTicket, "not on this machine", ""},
		{"an address by name", with(HookURLEnv(), "http://localhost:1"), func() []string { return []string{"--ticket", randomHex(t)} }, ExitTicket, "not on this machine", ""},
		{"an address over TLS", with(HookURLEnv(), "https://127.0.0.1:1"), func() []string { return []string{"--ticket", randomHex(t)} }, ExitTicket, "not on this machine", ""},
		{"ritam is gone", with(HookURLEnv(), gone.URL), func() []string { return []string{"--ticket", randomHex(t)} }, ExitTicket, "cannot reach", ""},
		{"another token", with(HookTokenEnv(), randomHex(t)), func() []string {
			return []string{"--ticket", f.issue(t, "echo hi", "bash", execProfile(t, pl))}
		}, ExitTicket, "HTTP 403", ""},
		{"an unknown ticket", good, func() []string { return []string{"--ticket", randomHex(t)} }, ExitTicket, "HTTP 404", ""},
		{"a profile that is not one", good, func() []string {
			return []string{"--ticket", f.issue(t, "echo hi", "bash", []byte(`[1]`))}
		}, ExitSetup, "could not start the sandbox (its profile cannot be read", "profile cannot be read"},
		{"a profile refused", good, func() []string {
			return []string{"--ticket", f.issue(t, "echo hi", "bash", profile(func(p *Profile) { p.WriteRoots = append(p.WriteRoots, pl.guarded.UserHome) }))}
		}, ExitSetup, "user's home", "user's home"},
		{"a shell other than the profile's", good, func() []string {
			return []string{"--ticket", f.issue(t, "echo hi", "pwsh", execProfile(t, pl))}
		}, ExitSetup, "not its profile's", "not its profile's"},
		{"a shell exec does not run", good, func() []string {
			return []string{"--ticket", f.issue(t, "echo hi", "cmd", profile(func(p *Profile) { p.Shell = "cmd" }))}
		}, ExitSetup, "no shell this wrapper runs", "no shell"},
		{"a backend not built", good, func() []string {
			return []string{"--ticket", f.issue(t, "echo hi", "bash", profile(func(p *Profile) { p.Backend = BackendAppContainer }))}
		}, ExitSetup, "not built into", "not built into"},
		{"no shell there", good, func() []string {
			return []string{"--ticket", f.issue(t, "echo hi", "bash", profile(func(p *Profile) { p.ShellPath = filepath.Join(pl.base, "none.exe") }))}
		}, ExitNoShell, "shell not found at " + filepath.Join(pl.base, "none.exe"), ""},
		{"the command's own code", good, func() []string {
			return []string{"--ticket", f.issue(t, "exit 7", "bash", execProfile(t, pl))}
		}, 7, "", ""},
		{"a timeout", good, func() []string {
			return []string{"--ticket", f.issue(t, "hang", "bash", profile(func(p *Profile) { p.Limits.Timeout = 300 * time.Millisecond }))}
		}, ExitTimeout, "timed out after 300ms", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(f.reported())
			args := tc.args()
			code, _, errOut := runExec(tc.env, "", args...)
			if code != tc.want {
				t.Errorf("code %d, want %d (stderr %q)", code, tc.want, errOut)
			}
			if tc.says == "" && errOut != "" || tc.says != "" && (!strings.HasPrefix(errOut, brand.Name+"-sandbox: ") ||
				!strings.Contains(errOut, tc.says)) {
				t.Errorf("stderr %q, want a line saying %q", errOut, tc.says)
			}
			if strings.Contains(errOut, f.token) {
				t.Errorf("the token was printed: %q", errOut)
			}
			reps := f.reported()[before:]
			switch {
			case tc.want == ExitTicket && len(reps) != 0:
				t.Errorf("a refused ticket reported a run: %+v", reps)
			case tc.want != ExitTicket && (len(reps) != 1 || reps[0].Exit != tc.want):
				t.Errorf("one report with the exit code: %+v", reps)
			case tc.report == "" && len(reps) == 1 && reps[0].SetupError != "":
				t.Errorf("a setup error for a command that ran: %+v", reps[0])
			case tc.report != "" && !strings.Contains(reps[0].SetupError, tc.report):
				t.Errorf("the setup error reported: %q, want %q", reps[0].SetupError, tc.report)
			}
		})
	}
	if reps := f.reported(); reps[len(reps)-1].Killed != KilledTimeout {
		t.Errorf("a timeout is reported as one: %+v", reps[len(reps)-1])
	}
}

// TestExecMainCapsTheOutput: past the profile's output limit the output
// stops, and the end of what was held back is shown after a line saying
// how much before it was dropped. Every byte is counted in the report.
func TestExecMainCapsTheOutput(t *testing.T) {
	pl := newPlace(t)
	f := newFakeReview(t)
	p := execProfile(t, pl)
	p.Limits.OutputBytes = 10
	id := f.issue(t, "repeat 20000 abcdefghij", "bash", p)
	code, out, _ := runExec(f.env(pl), "", "--ticket", id)
	lost := 200000 - 10 - tailKept
	want := "abcdefghij" + "\n… [" + brand.Name + "-sandbox: " + itoa(lost) + " bytes of output dropped] …\n" +
		strings.Repeat("abcdefghij", 20000)[200000-tailKept:]
	if code != 0 || out != want {
		t.Errorf("code %d, output of %d bytes starting %.80q", code, len(out), out)
	}
	if reps := f.reported(); len(reps) != 1 || reps[0].StdoutBytes != 200000 {
		t.Errorf("reported: %+v", reps)
	}

	p.Limits.OutputBytes = 4
	id = f.issue(t, "printf 0123456789", "bash", p)
	if code, out, _ := runExec(f.env(pl), "", "--ticket", id); code != 0 || out != "0123456789" {
		t.Errorf("a short overflow is all shown, with nothing to say was dropped: %d %q", code, out)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
