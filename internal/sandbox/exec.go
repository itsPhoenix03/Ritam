package sandbox

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"ritam/internal/brand"
)

// The exit codes of `ritam sandbox exec` that are not the command's own.
// An agent reads them as a shell's, so they follow the shell's habits:
// 124 as timeout(1) uses, 126 and 127 as a shell uses for a command it
// could not run or find, 128 plus the signal for one ended by a signal.
const (
	ExitTimeout     = 124 // the command's time limit ended it
	ExitTicket      = 125 // the ticket was refused: nothing ran
	ExitSetup       = 126 // the sandbox could not be set up: nothing ran
	ExitNoShell     = 127 // the profile's shell is not there
	ExitInterrupted = 130 // the wrapper was interrupted, and the command with it
	ExitLimit       = 137 // a resource limit ended the command
)

const (
	// sandboxPath prefixes the review server's endpoints for the wrapper.
	// The review package serves them; the sandbox may not import it.
	sandboxPath = "/v1/sandbox/"
	// requestTimeout bounds each request to the review server, which is on
	// this machine and answers at once.
	requestTimeout = 20 * time.Second
	// maxAnswer bounds the redeem answer read: a command of at most the
	// hook's 1 MiB limit, and its profile.
	maxAnswer = 4 << 20
	// tailKept is how much of the output dropped past the limit is kept,
	// to be shown when the command ends: its end says most about how it
	// went.
	tailKept = 64 << 10
)

// HookURLEnv and HookTokenEnv name the variables the review server's
// address and the turn's token come in. They are the hook's (review.URLEnv
// and review.TokenEnv), which the sandbox may not import; a test in
// cmd/ritam holds the two together.
func HookURLEnv() string   { return brand.Title() + "_HOOK_URL" }
func HookTokenEnv() string { return brand.Title() + "_HOOK_TOKEN" }

// ExecMain is `ritam sandbox exec --ticket <id>`, which a rewritten shell
// call runs in place of the agent's command. It redeems the ticket with
// the review server named in the environment, which answers with the
// command and the profile ritam chose for it, runs the command confined
// by that profile, reports how it ended, and returns the command's exit
// code, or one of the Exit codes above with a line on stderr that says
// why. The ticket is redeemed once: a second run of the same command line
// is refused.
//
// Nothing runs unless every step before it succeeded: a ticket that cannot
// be redeemed, a profile that cannot be read or is refused, or a sandbox
// that cannot be set up stops it. The turn's token is never printed.
func ExecMain(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	refused := func(format string, a ...any) int {
		say(stderr, "ticket refused ("+format+")", a...)
		return ExitTicket
	}
	ticket, err := ticketArg(args)
	if err != nil {
		return refused("%v", err)
	}
	base, token := getenv(HookURLEnv()), getenv(HookTokenEnv())
	if base == "" || token == "" {
		return refused("%s or %s is not set: this is not an agent's turn", HookURLEnv(), HookTokenEnv())
	}
	if err := checkLoopback(base); err != nil {
		return refused("%v", err)
	}
	c := &ticketClient{base: strings.TrimSuffix(base, "/"), token: token, ticket: ticket,
		// Never through a proxy: the proxy settings in the environment are
		// the agent's to change, and the server is on this machine.
		http: &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: requestTimeout}}
	cwd, _ := os.Getwd()
	ans, err := c.redeem(os.Getpid(), cwd)
	if err != nil {
		return refused("%v", err)
	}

	code, rep := runRedeemed(ans, stdin, stdout, stderr, getenv)
	rep.Exit = code
	if err := c.report(rep); err != nil {
		say(stderr, "could not report how the command ended (%v)", err)
	}
	return code
}

// say writes one line for the agent, marked as the wrapper's own.
func say(w io.Writer, format string, a ...any) {
	fmt.Fprintf(w, brand.Name+"-sandbox: "+format+"\n", a...)
}

// redeemed is the review server's answer for a ticket.
type redeemed struct {
	Command string          `json:"command"`
	Shell   string          `json:"shell"`
	Profile json.RawMessage `json:"profile"`
}

// report is how a command ended, as the review server records it.
type report struct {
	Ticket      string `json:"ticket"`
	Exit        int    `json:"exit"`
	Killed      string `json:"killed"`
	DurationMS  int64  `json:"durationMs"`
	StdoutBytes int64  `json:"stdoutBytes"`
	StderrBytes int64  `json:"stderrBytes"`
	Backend     string `json:"backend"`
	SetupError  string `json:"setupError,omitempty"`
}

// runRedeemed runs a redeemed ticket's command, and returns the wrapper's
// exit code and the report to send.
func runRedeemed(ans redeemed, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) (int, report) {
	var rep report
	setup := func(err error) (int, report) {
		rep.SetupError = err.Error()
		say(stderr, "could not start the sandbox (%v)", err)
		return ExitSetup, rep
	}
	var p Profile
	if err := json.Unmarshal(ans.Profile, &p); err != nil {
		return setup(fmt.Errorf("its profile cannot be read: %w", err))
	}
	rep.Backend = p.Backend
	guarded, err := GuardedFrom(getenv)
	if err != nil {
		return setup(err)
	}
	if err := p.Validate(guarded); err != nil {
		return setup(err)
	}
	if ans.Shell != p.Shell {
		return setup(fmt.Errorf("the ticket's shell %q is not its profile's %q", ans.Shell, p.Shell))
	}
	var argv []string
	switch p.Shell {
	case "bash":
		argv = []string{p.ShellPath, "--noprofile", "--norc", "-c", ans.Command}
	case "pwsh":
		argv = []string{p.ShellPath, "-NoProfile", "-NonInteractive", "-Command", ans.Command}
	default:
		return setup(fmt.Errorf("the profile names no shell this wrapper runs (%q)", p.Shell))
	}
	if info, err := os.Stat(p.ShellPath); err != nil || info.IsDir() {
		say(stderr, "shell not found at %s", p.ShellPath)
		return ExitNoShell, rep
	}

	// An interrupt ends the command's whole tree, not only this wrapper.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var budget *outputBudget
	if p.Limits.OutputBytes > 0 {
		budget = &outputBudget{left: p.Limits.OutputBytes}
	}
	out, errOut := &cappedWriter{w: stdout, budget: budget}, &cappedWriter{w: stderr, budget: budget}
	m := NewManager(Config{Backend: p.Backend, Guarded: guarded}, nil, nil, Builtin()...)
	st, err := m.Run(ctx, &p, argv, Stdio{Stdin: stdin, Stdout: out, Stderr: errOut})
	out.finish()
	errOut.finish()
	rep.Killed, rep.DurationMS = st.Killed, st.Duration.Milliseconds()
	rep.StdoutBytes, rep.StderrBytes = out.seen(), errOut.seen()

	switch {
	case errors.Is(err, ErrNotRun):
		return setup(err)
	case err != nil:
		say(stderr, "could not run the command (%v)", err)
		return ExitSetup, rep
	case st.Killed == KilledTimeout:
		say(stderr, "timed out after %s", p.Limits.Timeout)
		return ExitTimeout, rep
	case strings.HasPrefix(st.Killed, "limit:"):
		say(stderr, "stopped: %s", limitReached(st.Killed, p.Limits))
		return ExitLimit, rep
	case st.Killed != "":
		say(stderr, "interrupted")
		return ExitInterrupted, rep
	}
	return st.Code, rep
}

// limitReached says which limit ended a command.
func limitReached(killed string, l Limits) string {
	switch strings.TrimPrefix(killed, "limit:") {
	case "memory":
		return fmt.Sprintf("memory limit %d MB reached", l.MemoryBytes>>20)
	case "processes":
		return fmt.Sprintf("process limit %d reached", l.MaxProcesses)
	case "disk":
		return fmt.Sprintf("disk limit %d MB reached", l.DiskBytes>>20)
	case "output":
		return fmt.Sprintf("output limit %d bytes reached", l.OutputBytes)
	}
	return strings.TrimPrefix(killed, "limit:") + " limit reached"
}

// ticketArg reads the ticket from the command line: 32 bytes, hex, as the
// review server issues them.
func ticketArg(args []string) (string, error) {
	var id string
	switch {
	case len(args) == 2 && args[0] == "--ticket":
		id = args[1]
	case len(args) == 1 && strings.HasPrefix(args[0], "--ticket="):
		id = strings.TrimPrefix(args[0], "--ticket=")
	default:
		return "", fmt.Errorf("usage: %s sandbox exec --ticket <id>", brand.Name)
	}
	if b, err := hex.DecodeString(id); err != nil || len(b) != 32 {
		return "", errors.New("the ticket is not 64 hex digits")
	}
	return id, nil
}

// checkLoopback refuses an address that is not the review server's kind:
// plain HTTP to a loopback address, written as one. A name such as
// localhost is refused too, since what it resolves to is the machine's
// settings, not ritam's.
func checkLoopback(base string) error {
	u, err := url.Parse(base)
	if err == nil && u.Scheme == "http" && u.User == nil && (u.Path == "" || u.Path == "/") {
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("the review server's address %q is not on this machine", base)
}

// ticketClient talks to the review server about one ticket.
type ticketClient struct {
	base, token, ticket string
	http                *http.Client
}

// post sends body to the endpoint action and returns the status and the
// answer.
func (c *ticketClient) post(action string, body any) (int, []byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest(http.MethodPost, c.base+sandboxPath+action, bytes.NewReader(data))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("cannot reach %s: %w", brand.Name, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return 0, nil, err
	}
	if len(answer) > maxAnswer {
		return 0, nil, errors.New("the answer is too large")
	}
	return resp.StatusCode, answer, nil
}

// redeem asks for the ticket's command and profile, saying which process
// redeems it and where.
func (c *ticketClient) redeem(pid int, cwd string) (redeemed, error) {
	status, answer, err := c.post("redeem", map[string]any{"ticket": c.ticket, "pid": pid, "cwd": cwd})
	if err != nil {
		return redeemed{}, err
	}
	if status != http.StatusOK {
		return redeemed{}, refusal(status, answer)
	}
	var ans redeemed
	if err := json.Unmarshal(answer, &ans); err != nil || ans.Command == "" || len(ans.Profile) == 0 {
		return redeemed{}, errors.New("the answer is not a ticket's command and profile")
	}
	return ans, nil
}

// report tells the review server how the command ended.
func (c *ticketClient) report(rep report) error {
	rep.Ticket = c.ticket
	status, answer, err := c.post("report", rep)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return refusal(status, answer)
	}
	return nil
}

// refusal is the review server's reason for an answer other than yes.
func refusal(status int, answer []byte) error {
	var why struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(answer, &why) == nil && why.Error != "" {
		return fmt.Errorf("%s, HTTP %d", why.Error, status)
	}
	return fmt.Errorf("HTTP %d", status)
}

// outputBudget is how much output may still be passed on, stdout and
// stderr together. A nil budget has no limit.
type outputBudget struct {
	mu   sync.Mutex
	left int64
}

// take takes up to n bytes from the budget and returns how many it got.
func (b *outputBudget) take(n int) int {
	if b == nil {
		return n
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := min(int64(n), b.left)
	b.left -= k
	return int(k)
}

// cappedWriter passes output on while the budget lasts, then keeps only
// the last tailKept bytes of what it drops, for finish to show: a command
// that floods its output must not flood the agent's context, but the end
// of its output usually says how it went.
type cappedWriter struct {
	w      io.Writer
	budget *outputBudget

	mu      sync.Mutex
	n       int64 // everything the command wrote
	dropped int64
	tail    []byte
}

func (c *cappedWriter) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n += int64(len(b))
	k := c.budget.take(len(b))
	if k > 0 {
		if _, err := c.w.Write(b[:k]); err != nil {
			return 0, err
		}
	}
	if rest := b[k:]; len(rest) > 0 {
		c.dropped += int64(len(rest))
		if len(rest) > tailKept {
			rest = rest[len(rest)-tailKept:]
		}
		c.tail = append(c.tail, rest...)
		if over := len(c.tail) - tailKept; over > 0 {
			c.tail = append(c.tail[:0], c.tail[over:]...)
		}
	}
	return len(b), nil
}

// seen is how much the command wrote, passed on or not.
func (c *cappedWriter) seen() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// finish shows the kept end of what was held back, after a line saying
// how much before it was dropped, if any was.
func (c *cappedWriter) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if lost := c.dropped - int64(len(c.tail)); lost > 0 {
		fmt.Fprintf(c.w, "\n… [%s-sandbox: %d bytes of output dropped] …\n", brand.Name, lost)
	}
	_, _ = c.w.Write(c.tail)
}
