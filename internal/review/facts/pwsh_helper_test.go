package facts

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests start this test binary as a fake PowerShell helper, set to
// misbehave in one way, so that what ritam does about a helper that hangs,
// crashes or answers wrongly is tested without PowerShell.
const fakePS = "RITAM_TEST_FAKE_POWERSHELL"

// TestMain runs the fake helper when the test binary is started as one,
// and otherwise the tests, ending the real helper they shared.
func TestMain(m *testing.M) {
	if mode := os.Getenv(fakePS); mode != "" {
		fakePowerShell(mode)
		os.Exit(0)
	}
	code := m.Run()
	if realPS.h != nil {
		realPS.h.Close()
	}
	os.Exit(code)
}

// fakePowerShell speaks the helper's protocol as mode says:
//
//	ok        answer each request with the reply in fakePS_REPLY
//	echo      answer with one command whose text is the script received
//	hang      say it is ready, then never answer
//	crash     exit at the first request
//	error     answer with an error
//	malformed answer with a command that has no head
//	unknown   answer with a field the protocol does not have
//	garbage   answer with a line that is not JSON
//	wrongid   answer as if to another request
//	twice     answer each request twice
//	slow      answer after 150 ms
//	slowstart say it is ready after 3 s
//	deadstart exit before saying it is ready
//
// With fakePS_COUNT naming a file, the starts are counted there, and only
// the first start behaves as mode; later ones behave as ok.
func fakePowerShell(mode string) {
	if f := os.Getenv(fakePS + "_COUNT"); f != "" {
		data, _ := os.ReadFile(f)
		n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		n++
		_ = os.WriteFile(f, []byte(strconv.Itoa(n)), 0o600)
		if n > 1 {
			mode = "ok"
		}
	}
	switch mode {
	case "deadstart":
		os.Exit(2)
	case "slowstart":
		time.Sleep(3 * time.Second)
	}
	reply := os.Getenv(fakePS + "_REPLY")
	if reply == "" {
		reply = `"commands":[],"errors":[],"cut":false`
	}
	fmt.Println(`{"ready":true,"version":"fake"}`)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var req struct {
			ID     uint64 `json:"id"`
			Script string `json:"script"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			fmt.Printf(`{"id":0,"error":%q}`+"\n", err.Error())
			continue
		}
		switch mode {
		case "echo":
			text, _ := json.Marshal(req.Script)
			fmt.Printf(`{"id":%d,"commands":[{"text":%s,"name":"echo","head":{"kind":"string","text":"echo",`+
				`"value":"echo","quote":"BareWord"},"args":[],"redirects":[]}],"errors":[],"cut":false}`+"\n", req.ID, text)
		case "hang":
			time.Sleep(time.Hour)
		case "crash":
			os.Exit(3)
		case "error":
			fmt.Printf(`{"id":%d,"error":"it broke"}`+"\n", req.ID)
		case "malformed":
			fmt.Printf(`{"id":%d,"commands":[{"name":"x","args":[]}],"errors":[],"cut":false}`+"\n", req.ID)
		case "unknown":
			fmt.Printf(`{"id":%d,"commands":[],"errors":[],"cut":false,"extra":1}`+"\n", req.ID)
		case "garbage":
			fmt.Println("Preparing modules for first use.")
		case "wrongid":
			fmt.Printf(`{"id":%d,%s}`+"\n", req.ID+1, reply)
		case "twice":
			fmt.Printf(`{"id":%d,%s}`+"\n", req.ID, reply)
			fmt.Printf(`{"id":%d,%s}`+"\n", req.ID, reply)
		case "slow":
			time.Sleep(150 * time.Millisecond)
			fmt.Printf(`{"id":%d,%s}`+"\n", req.ID, reply)
		default:
			fmt.Printf(`{"id":%d,%s}`+"\n", req.ID, reply)
		}
	}
}

// fakeHelper is a helper running this test binary as fakePowerShell in
// mode, answering reply; starts counts its starts.
func fakeHelper(t *testing.T, mode, reply string) (h *PowerShellHelper, starts func() int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	count := filepath.Join(t.TempDir(), "starts")
	env := append(os.Environ(), fakePS+"="+mode, fakePS+"_COUNT="+count, fakePS+"_REPLY="+reply)
	h = newHelper(exe, nil, env)
	t.Cleanup(h.Close)
	return h, func() int {
		data, _ := os.ReadFile(count)
		n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		return n
	}
}

// ready waits for h to be ready, failing the test if it is not.
func ready(t *testing.T, h *PowerShellHelper) {
	t.Helper()
	if _, err := h.Ready(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatalf("the helper is not ready: %v", err)
	}
}

// realPS is the one real helper the tests share: PowerShell takes about a
// second to start.
var realPS struct {
	once    sync.Once
	h       *PowerShellHelper
	exe     string
	version string
	start   time.Duration
	err     error
}

// realHelper is the real helper, ready; the test is skipped on a machine
// with no PowerShell.
func realHelper(t *testing.T) *PowerShellHelper {
	t.Helper()
	realPS.once.Do(func() {
		realPS.exe = FindPowerShell()
		if realPS.exe == "" {
			return
		}
		realPS.h = NewPowerShellHelper(realPS.exe)
		t0 := time.Now()
		realPS.version, realPS.err = realPS.h.Ready(time.Now().Add(60 * time.Second))
		realPS.start = time.Since(t0)
	})
	if realPS.exe == "" {
		t.Skip("no PowerShell on this machine")
	}
	if realPS.err != nil {
		t.Fatalf("PowerShell at %s did not start the helper: %v", realPS.exe, realPS.err)
	}
	return realPS.h
}

// stubPS is a parser that records the texts it is given and answers with
// reply, or with an empty reading.
type stubPS struct {
	mu    sync.Mutex
	asked []string
	reply func(string) (*PSReading, error)
}

func (s *stubPS) ParsePowerShell(src string, _ time.Time) (*PSReading, error) {
	s.mu.Lock()
	s.asked = append(s.asked, src)
	s.mu.Unlock()
	if s.reply == nil {
		return &PSReading{Commands: []PSCommand{}, Errors: []string{}}, nil
	}
	return s.reply(src)
}

func (s *stubPS) texts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.asked...)
}

// withPS is windowsEnv reading PowerShell a second time with ps.
func withPS(ps PowerShellParser) Env {
	e := windowsEnv()
	e.PowerShell = ps
	return e
}

// hasNote reports whether one of c's notes contains s.
func hasNote(c *Call, s string) bool {
	for _, n := range c.Meta.Notes {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// TestTheRequestLineHoldsOnlyPrintableASCII: whatever the text holds --
// newlines, NUL, quotes, backslashes, characters past U+FFFF, bytes that
// are not UTF-8 -- the request is one line of printable ASCII, which
// decodes to the text (bad bytes as U+FFFD), so the helper reads exactly
// one request and no code page changes it.
func TestTheRequestLineHoldsOnlyPrintableASCII(t *testing.T) {
	for _, text := range []string{
		"a\nb", "a\r\nb", "x\x00y", "\x00", `"}` + "\n" + `{"id":7,"script":"x"}`, `C:\new\table`, `\u0041\\`,
		"é—😀", "tab\there", "bad \xff\xfe bytes", strings.Repeat("long ", 13000), "\u2028\u2029\x7f",
	} {
		line := requestLine(42, text)
		if line[len(line)-1] != '\n' {
			t.Errorf("%q: no newline at its end", text)
		}
		for _, c := range line[:len(line)-1] {
			if c < 0x20 || c > 0x7e {
				t.Errorf("%q: the line holds byte %#x", text, c)
				break
			}
		}
		var req struct {
			ID     uint64 `json:"id"`
			Script string `json:"script"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		var want strings.Builder
		for _, r := range text {
			want.WriteRune(r)
		}
		if req.ID != 42 || req.Script != want.String() {
			t.Errorf("%q: decodes to %d %q", text, req.ID, req.Script)
		}
	}
}

// TestTheHelperGetsTheTextWhole: through a real process and its pipes, the
// text reaches the helper exactly as it was given.
func TestTheHelperGetsTheTextWhole(t *testing.T) {
	h, _ := fakeHelper(t, "echo", "")
	ready(t, h)
	for _, text := range []string{"Get-Item a\nRemove-Item b", "x\x00y\r\n", `"}` + "\n" + `{"id":1,"script":"z"}`,
		`C:\new\x \u0041`, "é—😀", strings.Repeat("a", MaxPowerShellText)} {
		r, err := h.ParsePowerShell(text, time.Now().Add(10*time.Second))
		if err != nil {
			t.Fatalf("%.40q: %v", text, err)
		}
		if len(r.Commands) != 1 || r.Commands[0].Text != text {
			t.Errorf("%.40q arrived as %+v", text, r.Commands)
		}
	}
	// One byte more is not sent: ritam's parser reads it alone.
	if _, err := h.ParsePowerShell(strings.Repeat("a", MaxPowerShellText+1), time.Now().Add(10*time.Second)); err != errHelperTooLong {
		t.Errorf("a text over the bound: %v", err)
	}
}

// TestTheHelperIsStartedToParseOnly: the helper runs without a profile or
// a prompt, its script is given on the command line, never read from its
// input, and the script only parses.
func TestTheHelperIsStartedToParseOnly(t *testing.T) {
	args := PowerShellArgs()
	joined := strings.Join(args, " ")
	for _, want := range []string{"-NoProfile", "-NonInteractive", "-EncodedCommand"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %s: %v", want, args)
		}
	}
	for _, a := range args {
		if strings.EqualFold(a, "-Command") || strings.EqualFold(a, "-c") || a == "-" || strings.EqualFold(a, "-File") {
			t.Errorf("the script must not come from the input or a file: %v", args)
		}
	}
	// Windows takes a command line of 32,767 characters; PowerShell's path
	// is well within the room left.
	if n := len(joined); n > 30000 {
		t.Errorf("the command line is %d characters", n)
	}
	script := compactScript(psHelperScript)
	if args[len(args)-1] != encodeScript(script) {
		t.Error("the last argument is not the embedded script")
	}
	low := strings.ToLower(psHelperScript)
	if !strings.Contains(psHelperScript, "[System.Management.Automation.Language.Parser]::ParseInput(") {
		t.Error("the script does not parse with PowerShell's parser")
	}
	for _, bad := range []string{"invoke-expression", "iex ", "invoke-command", "start-process", "]::create(",
		"addscript", ".invoke(", "newscriptblock", "start-job", "add-type", "import-module"} {
		if strings.Contains(low, bad) {
			t.Errorf("the script holds %q, which could run code", bad)
		}
	}
	for _, line := range strings.Split(script, "\n") {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			t.Errorf("a comment or blank line is sent: %q", line)
		}
	}
}
