package facts

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"ritam/internal/proc"
)

// PowerShell's own parser, run in a helper process. Windows PowerShell 5.1
// and PowerShell 7 both have [System.Management.Automation.Language.Parser]
// ::ParseInput, which builds the syntax tree PowerShell itself would run.
// The helper is started once, kept running, and given one piece of text at
// a time; what it reports is a second reading of the text, which can only
// add to ritam's own (see psRead).
//
// The helper only parses. Its script is fixed and embedded, and is given on
// its command line (-EncodedCommand), never on its standard input: a
// PowerShell started with -Command - runs the lines it reads, so a helper
// that failed would leave the next request to run as code. Started this
// way it ends when its script ends, and whatever is left on its input is
// never read. The text arrives as a JSON string, in printable ASCII, one
// request per line, so no newline, NUL or code page can split or change it.

//go:embed pwsh_parse.ps1
var psHelperScript string

// PowerShellWait is the most one tool call's review waits for PowerShell's
// own parser, all its texts together. A text it has no time left for is
// read by ritam's parser alone.
const PowerShellWait = 200 * time.Millisecond

// MaxPowerShellText is the longest text handed to the helper. A longer one
// is read by ritam's parser alone: the helper would take longer than a
// call may wait, and would be ended for it.
const MaxPowerShellText = 64 << 10

// PowerShellParser reads PowerShell text with PowerShell's own parser.
type PowerShellParser interface {
	// ParsePowerShell reads script, waiting until deadline at most.
	ParsePowerShell(script string, deadline time.Time) (*PSReading, error)
}

// PSReading is what PowerShell's parser found in one piece of text: every
// command in its syntax tree, those inside script blocks, functions and
// $(...) included, in the order they are written.
type PSReading struct {
	Commands []PSCommand `json:"commands"`
	// Errors are the parse errors, "ErrorId: message"; PowerShell runs no
	// text that has one.
	Errors []string `json:"errors"`
	// Cut says the reply stopped at its bounds; the commands it holds are
	// still right.
	Cut bool `json:"cut"`
}

// PSCommand is one CommandAst, or one expression statement whose output is
// redirected to a file (Expr).
type PSCommand struct {
	// Text is the command as written, cut as an element's is.
	Text string `json:"text"`
	Cut  bool   `json:"cut"`
	// Name is GetCommandName(): the command's name when it is a constant,
	// "" when it is only known at run time.
	Name string `json:"name"`
	// Op is the invocation operator, "&" or ".", or "".
	Op string `json:"op"`
	// Head is the element naming the command; nil for an expression.
	Head *PSElement  `json:"head"`
	Args []PSElement `json:"args"`
	Expr bool        `json:"expr"`
	// Redirects are its redirections to files (2>&1 and the like are not).
	Redirects []PSRedirect `json:"redirects"`
	// From and To name the commands before and after it in its pipeline, ""
	// for an expression or none; Piped says something comes before it.
	From  string `json:"from"`
	To    string `json:"to"`
	Piped bool   `json:"piped"`
}

// PSElement is one element of a command as PowerShell's parser sees it.
type PSElement struct {
	// Kind is string (a constant: bare, quoted or a here-string),
	// expandable ("..." with variables or $(...) in it), constant (a
	// number), variable, array (a, b), block ({ ... }), param (-Name, with
	// its argument when written -Name:value or -Name: value) or other (any
	// other expression).
	Kind string `json:"kind"`
	// Text is the element as written; for a parameter, the parameter alone.
	Text string `json:"text"`
	// Value is a string constant's value, escapes and quotes removed.
	Value string `json:"value"`
	// Quote is a string's kind: BareWord, SingleQuoted, DoubleQuoted, ...
	Quote    string      `json:"quote"`
	Param    string      `json:"param"`
	Arg      *PSElement  `json:"arg"`
	Glued    bool        `json:"glued"`
	Items    []PSElement `json:"items"`
	Splatted bool        `json:"splatted"`
	// Cut says Text was cut at the helper's bound.
	Cut bool `json:"cut"`
}

// PSRedirect is one redirection of output to a file.
type PSRedirect struct {
	Append bool      `json:"append"`
	Target PSElement `json:"target"`
}

// The kinds of PSElement.
const (
	psString     = "string"
	psExpandable = "expandable"
	psConstant   = "constant"
	psVariable   = "variable"
	psArray      = "array"
	psBlock      = "block"
	psParam      = "param"
	psOther      = "other"
)

// valid checks a reply's shape: what the rest of the parser relies on.
func (r *PSReading) valid() error {
	if r.Commands == nil || r.Errors == nil {
		return errors.New("a reply with no commands or errors")
	}
	for _, c := range r.Commands {
		switch {
		case c.Expr && (c.Head != nil || len(c.Args) > 0 || c.Op != "" || len(c.Redirects) == 0):
			return errors.New("an expression with a command's parts, or with no redirection")
		case !c.Expr && c.Head == nil:
			return errors.New("a command with no head")
		case c.Op != "" && c.Op != "&" && c.Op != ".":
			return fmt.Errorf("an invocation operator %q", c.Op)
		}
		if c.Head != nil {
			if err := c.Head.valid(0); err != nil {
				return err
			}
		}
		for i := range c.Args {
			if err := c.Args[i].valid(0); err != nil {
				return err
			}
		}
		for i := range c.Redirects {
			if err := c.Redirects[i].Target.valid(0); err != nil {
				return err
			}
		}
	}
	return nil
}

// maxElementDepth bounds how deeply elements nest in a reply (a parameter's
// argument, an array's items); PowerShell's grammar nests them a level or
// two.
const maxElementDepth = 16

func (e *PSElement) valid(depth int) error {
	if depth > maxElementDepth {
		return errors.New("elements nested too deeply")
	}
	switch e.Kind {
	case psString, psExpandable, psConstant, psVariable, psBlock, psOther:
	case psArray:
		if len(e.Items) == 0 {
			return errors.New("an array with no items")
		}
		for i := range e.Items {
			if err := e.Items[i].valid(depth + 1); err != nil {
				return err
			}
		}
	case psParam:
		if e.Param == "" {
			return errors.New("a parameter with no name")
		}
		if e.Arg != nil {
			return e.Arg.valid(depth + 1)
		}
	default:
		return fmt.Errorf("an element of kind %q", e.Kind)
	}
	return nil
}

// Why a call to the helper got no reading. Each leaves the text to ritam's
// own parser; those marked so also end the helper, which is started again
// on the next call.
var (
	errHelperNoTime   = errors.New("the call had no time left for it")
	errHelperBusy     = errors.New("another call kept it busy past this one's time")
	errHelperStarting = errors.New("it is still starting")
	errHelperTooLong  = fmt.Errorf("the text is over %d KiB", MaxPowerShellText>>10)
	errHelperWaiting  = errors.New("it failed to start a moment ago and is not tried again yet")
	// ErrHelperClosed is a call after Close.
	ErrHelperClosed = errors.New("it is closed")
	// Ending the helper:
	errHelperTimeout = errors.New("it did not answer in time")
	errHelperExited  = errors.New("it exited")
)

// helperRetry is how long a helper that exited before it was ready is left
// before another is started: one that cannot start (PowerShell locked
// down, the script refused) would otherwise cost a PowerShell start on
// every call.
const helperRetry = 10 * time.Second

// PowerShellHelper runs PowerShell's own parser in one long-lived process,
// started through internal/proc, so it is in a job object that ends it
// with ritam. It reads one text at a time. A call that times out, gets an
// error or a malformed reply, or finds the helper gone, gets no reading,
// and the helper is ended and started again on the next call. It is safe
// for use by several goroutines.
type PowerShellHelper struct {
	program string
	args    []string
	// env is the helper's environment; nil inherits ritam's.
	env   []string
	retry time.Duration

	// turn is held by the call being read: one at a time.
	turn chan struct{}

	mu        sync.Mutex
	cur       *helperProc
	next      uint64
	notBefore time.Time
	closed    bool
}

// helperProc is one run of the helper.
type helperProc struct {
	run   *proc.Running
	stdin *os.File
	// ready is closed when the helper says it is ready, dead when it has
	// exited; replies are the lines it wrote after it was ready.
	ready, dead chan struct{}
	replies     chan string
	version     string
	// stderr is what it wrote there, once it has exited.
	stderr string
}

// NewPowerShellHelper makes the helper for the PowerShell at exe (see
// FindPowerShell). Nothing starts until Start or the first call.
func NewPowerShellHelper(exe string) *PowerShellHelper {
	return newHelper(exe, PowerShellArgs(), nil)
}

func newHelper(program string, args, env []string) *PowerShellHelper {
	return &PowerShellHelper{program: program, args: args, env: env, retry: helperRetry,
		turn: make(chan struct{}, 1)}
}

// PowerShellArgs are the helper's arguments: no profile, no prompt, no
// banner, and the embedded script, encoded as -EncodedCommand takes it.
func PowerShellArgs() []string {
	return []string{"-NoProfile", "-NonInteractive", "-NoLogo", "-OutputFormat", "Text",
		"-EncodedCommand", encodeScript(compactScript(psHelperScript))}
}

// compactScript drops the script's comment lines, blank lines and
// indentation, which PowerShell does not need, so the command line stays
// well under Windows' 32,767 characters. The script has no here-string,
// whose lines this would change.
func compactScript(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// encodeScript is base64 of the script's UTF-16LE, as -EncodedCommand
// takes it.
func encodeScript(s string) string {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// FindPowerShell names the PowerShell the helper runs on: pwsh when it is
// on the PATH, else Windows PowerShell's powershell.exe on Windows; "" when
// neither is there. One reached through a batch file or an npm shim is
// passed over: it would not be PowerShell itself that is started.
func FindPowerShell() string {
	names := []string{"pwsh"}
	if runtime.GOOS == "windows" {
		names = append(names, "powershell.exe")
	}
	for _, n := range names {
		if t, err := proc.Resolve(n); err == nil && t.Shim == "" && len(t.Prefix) == 0 {
			return t.Path
		}
	}
	return ""
}

// Start starts the helper if none is running, without waiting for it: it
// takes about a second, which the first call should not wait for.
func (h *PowerShellHelper) Start() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.running()
	return err
}

// Ready waits until the helper is ready, or deadline, starting it if none
// is running, and says which PowerShell version it runs.
func (h *PowerShellHelper) Ready(deadline time.Time) (string, error) {
	h.mu.Lock()
	p, err := h.running()
	h.mu.Unlock()
	if err != nil {
		return "", err
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-p.ready:
		return p.version, nil
	case <-p.dead:
		h.drop(p)
		return "", p.exitError()
	case <-timer.C:
		return "", errHelperStarting
	}
}

// Close ends the helper and waits, briefly, for it to exit. Later calls
// get no reading.
func (h *PowerShellHelper) Close() {
	h.mu.Lock()
	h.closed = true
	p := h.cur
	h.cur = nil
	h.mu.Unlock()
	if p != nil {
		p.end()
		select {
		case <-p.dead:
		case <-time.After(5 * time.Second):
		}
	}
}

// running returns the helper running now, starting one if there is none
// or the last has exited. Called with h.mu held.
func (h *PowerShellHelper) running() (*helperProc, error) {
	if h.closed {
		return nil, ErrHelperClosed
	}
	if p := h.cur; p != nil {
		select {
		case <-p.dead:
			h.forget(p)
		default:
			return p, nil
		}
	}
	if time.Now().Before(h.notBefore) {
		return nil, errHelperWaiting
	}
	p, err := h.start()
	if err != nil {
		h.notBefore = time.Now().Add(h.retry)
		return nil, err
	}
	h.cur = p
	return p, nil
}

// forget clears p as the helper, if it is, and holds off the next start
// when p exited before it was ready. Called with h.mu held.
func (h *PowerShellHelper) forget(p *helperProc) {
	if h.cur != p {
		return
	}
	h.cur = nil
	select {
	case <-p.ready:
	default:
		h.notBefore = time.Now().Add(h.retry)
	}
}

// drop ends p and clears it as the helper, so the next call starts another.
func (h *PowerShellHelper) drop(p *helperProc) {
	h.mu.Lock()
	h.forget(p)
	h.mu.Unlock()
	p.end()
}

// start starts a helper.
func (h *PowerShellHelper) start() (*helperProc, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("a pipe for the PowerShell helper: %w", err)
	}
	p := &helperProc{stdin: w, ready: make(chan struct{}), dead: make(chan struct{}), replies: make(chan string, 4)}
	run, err := proc.Start(context.Background(), proc.Command{Name: h.program, Args: h.args, Env: h.env,
		Stdin: r, OnLine: p.line, MaxOutput: 4 << 10})
	// The helper has its own copy of the read end; ours would keep its
	// input open after the write end closes.
	_ = r.Close()
	if err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("starting the PowerShell helper: %w", err)
	}
	p.run = run
	go func() {
		res, _ := run.Wait()
		if res != nil {
			p.stderr = strings.TrimSpace(res.Stderr)
		}
		_ = w.Close()
		close(p.dead)
	}()
	return p, nil
}

// line takes one line the helper wrote. Before it is ready only the line
// saying so counts: anything else is PowerShell's own, not a reply. After,
// every line is a reply, and one more than a call waits for is a fault the
// next reply's id shows.
func (p *helperProc) line(s string) {
	select {
	case <-p.ready:
		select {
		case p.replies <- s:
		default:
		}
	default:
		var r struct {
			Ready   bool   `json:"ready"`
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(s), &r) == nil && r.Ready {
			p.version = r.Version
			close(p.ready)
		}
	}
}

// end kills the helper; its exit closes dead.
func (p *helperProc) end() {
	p.run.Kill()
	_ = p.stdin.Close()
}

// exitError says why the helper exited, with what it wrote on stderr.
func (p *helperProc) exitError() error {
	if p.stderr == "" {
		return errHelperExited
	}
	msg := p.stderr
	if len(msg) > 200 {
		msg = msg[:200] + "..."
	}
	return fmt.Errorf("%w: %s", errHelperExited, msg)
}

// ParsePowerShell implements PowerShellParser.
func (h *PowerShellHelper) ParsePowerShell(script string, deadline time.Time) (*PSReading, error) {
	if len(script) > MaxPowerShellText {
		return nil, errHelperTooLong
	}
	if !time.Now().Before(deadline) {
		return nil, errHelperNoTime
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case h.turn <- struct{}{}:
	case <-timer.C:
		return nil, errHelperBusy
	}
	defer func() { <-h.turn }()

	h.mu.Lock()
	p, err := h.running()
	h.next++
	id := h.next
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case <-p.ready:
	case <-p.dead:
		h.drop(p)
		return nil, p.exitError()
	case <-timer.C:
		// Left to start: the next call may find it ready.
		return nil, errHelperStarting
	}
	// A line left over from an earlier call is a fault of the helper's.
	select {
	case extra := <-p.replies:
		h.drop(p)
		return nil, fmt.Errorf("it wrote a line nobody asked for: %.80q", extra)
	default:
	}
	written := make(chan error, 1)
	go func() {
		_, err := p.stdin.Write(requestLine(id, script))
		written <- err
	}()
	for {
		select {
		case err := <-written:
			if err != nil {
				h.drop(p)
				return nil, fmt.Errorf("writing to it: %w", err)
			}
			written = nil
		case line := <-p.replies:
			r, err := decodeReply(line, id)
			if err != nil {
				h.drop(p)
				return nil, err
			}
			return r, nil
		case <-p.dead:
			h.drop(p)
			return nil, p.exitError()
		case <-timer.C:
			h.drop(p)
			return nil, errHelperTimeout
		}
	}
}

// requestLine is one request: {"id":N,"script":"..."} and a newline, with
// the script as a JSON string in printable ASCII. A quote and a backslash
// are escaped with a backslash, every other character outside space to
// tilde as \uXXXX (two, a surrogate pair, above U+FFFF), so the line holds
// no newline, carriage return or NUL, and reads the same in any code page.
// Bytes that are not UTF-8 are read as U+FFFD, as Go reads them.
func requestLine(id uint64, script string) []byte {
	var b bytes.Buffer
	b.Grow(len(script) + 32)
	b.WriteString(`{"id":`)
	b.WriteString(strconv.FormatUint(id, 10))
	b.WriteString(`,"script":"`)
	for _, r := range script {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteByte(byte(r))
		case r >= 0x20 && r <= 0x7e:
			b.WriteByte(byte(r))
		default:
			if r == utf8.RuneError {
				r = '\uFFFD'
			}
			for _, u := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&b, `\u%04x`, u)
			}
		}
	}
	b.WriteString("\"}\n")
	return b.Bytes()
}

// decodeReply reads the reply to request id: a reading, or the helper's
// error. Anything else -- another id, a field it never writes, a shape the
// parser cannot use, text after the object -- is malformed.
func decodeReply(line string, id uint64) (*PSReading, error) {
	var r struct {
		ID    uint64 `json:"id"`
		Error string `json:"error"`
		PSReading
	}
	dec := json.NewDecoder(strings.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("a malformed reply: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("a malformed reply: text after its object")
	}
	if r.ID != id {
		return nil, fmt.Errorf("a reply to request %d, not %d", r.ID, id)
	}
	if r.Error != "" {
		return nil, fmt.Errorf("it failed to read the text: %.200s", r.Error)
	}
	if err := r.PSReading.valid(); err != nil {
		return nil, fmt.Errorf("a malformed reply: %w", err)
	}
	return &r.PSReading, nil
}

// NoPowerShell is the parser when review.powershell.parser asks for
// PowerShell's and none is installed: every call gets ErrNoPowerShell, so
// ritam's own reading is used alone, and the review says why once, when it
// starts, rather than on every call.
type NoPowerShell struct{}

// ErrNoPowerShell is NoPowerShell's answer.
var ErrNoPowerShell = errors.New("no PowerShell is installed")

// ParsePowerShell implements PowerShellParser.
func (NoPowerShell) ParsePowerShell(string, time.Time) (*PSReading, error) {
	return nil, ErrNoPowerShell
}
