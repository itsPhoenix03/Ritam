package review

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"ritam/internal/brand"
	"ritam/internal/logging"
)

// A rewritten shell call does not run the agent's command itself: it runs
// `ritam sandbox exec --ticket <id>`, which redeems the ticket here for the
// command and the sandbox profile ritam chose for it, runs it, and reports
// how it ended. The ticket is what binds the command to its profile: the
// wrapper's command line carries only the ticket, so nothing the agent
// writes on it can change what runs or how it is confined.

// Ticket binds one rewritten tool call to the profile ritam chose for it.
// Issued by the review server when it rewrites a call, redeemed once by
// `ritam sandbox exec`, and dead once its turn ends. It belongs to the
// turn that issued it, whose token every request about it must carry.
type Ticket struct {
	// ID is 32 random bytes, hex: what the wrapper's command line carries.
	ID        string
	ToolUseID string
	// Command is the agent's command, exactly as reviewed; Summary is it
	// in one line for the record, secrets redacted and cut short.
	Command string
	Summary string
	// Shell is "bash" or "pwsh".
	Shell string
	// Profile is the sandbox profile, JSON the review does not read.
	Profile  json.RawMessage
	IssuedAt time.Time

	// Redeemed is set once the wrapper redeemed the ticket, by the process
	// Pid in the folder Cwd, as it said.
	Redeemed bool
	Pid      int
	Cwd      string
	// Report is how the command ended, as the wrapper reported it.
	Report *ExecReport
}

// ExecReport is how a sandboxed command ended, as `ritam sandbox exec`
// reports it.
type ExecReport struct {
	Exit int `json:"exit"`
	// Killed is "" when the command ended by itself, else why it was
	// ended: "timeout", "cancel", or "limit:" and the limit.
	Killed      string `json:"killed"`
	DurationMS  int64  `json:"durationMs"`
	StdoutBytes int64  `json:"stdoutBytes"`
	StderrBytes int64  `json:"stderrBytes"`
	Backend     string `json:"backend"`
	// SetupError says why the sandbox could not be set up, so the command
	// never ran; "" when it ran.
	SetupError string `json:"setupError,omitempty"`
}

const (
	// sandboxPath prefixes the endpoints of `ritam sandbox exec`.
	sandboxPath = "/v1/sandbox/"
	// endedTurnsKept is how many ended turns with tickets the server
	// remembers, so a ticket redeemed after its turn is told so (410)
	// rather than taken for a stranger's (403).
	endedTurnsKept = 64
	// reportFieldLimit bounds the words a report carries into the record.
	reportFieldLimit = 200
)

var errTurnEnded = errors.New("review: the turn has ended")

// Issue makes a ticket for one rewritten call: command run by shell under
// profile. The profile must be JSON; the review passes it on unread. A
// turn that has ended issues none. A command that carries a secret planted
// for the task gets none either: the error is ErrHoneytoken, and the turn
// has been stopped.
func (t *Turn) Issue(toolUseID, command, shell string, profile json.RawMessage) (*Ticket, error) {
	if err := t.honeyInTicket(toolUseID, command); err != nil {
		return nil, err
	}
	if shell != "bash" && shell != "pwsh" {
		return nil, fmt.Errorf("review: a ticket's shell is bash or pwsh, not %q", shell)
	}
	if !json.Valid(profile) {
		return nil, errors.New("review: a ticket's profile must be JSON")
	}
	tk := &Ticket{ID: newToken(), ToolUseID: toolUseID, Command: command,
		Summary: clip(logging.Redact(strings.Join(strings.Fields(command), " ")), summaryLimit),
		Shell:   shell, Profile: append(json.RawMessage(nil), profile...), IssuedAt: time.Now()}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return nil, errTurnEnded
	}
	if t.tickets == nil {
		t.tickets = map[string]*Ticket{}
	}
	t.tickets[tk.ID] = tk
	c := *tk
	return &c, nil
}

// ticketFor returns the turn's ticket id, or nil. Every id is compared in
// full, in constant time, so how long the answer takes says nothing about
// how much of a guess was right. The caller holds t.mu.
func (t *Turn) ticketFor(id string) *Ticket {
	var found *Ticket
	for key, tk := range t.tickets {
		if subtle.ConstantTimeCompare([]byte(key), []byte(id)) == 1 {
			found = tk
		}
	}
	return found
}

// rememberEnded keeps t, which has ended, among the turns whose tickets
// are told they are dead, if it issued any.
func (s *Server) rememberEnded(t *Turn) {
	t.mu.Lock()
	issued := len(t.tickets) > 0
	t.mu.Unlock()
	if !issued {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = append(s.ended, t)
	if n := len(s.ended) - endedTurnsKept; n > 0 {
		s.ended = append([]*Turn(nil), s.ended[n:]...)
	}
}

// sandboxTurnFor returns the turn whose token is token, running or among
// the ended ones remembered, or nil. Every token is compared in full, in
// constant time, whatever matches: the hook's map lookup is not, and a
// sandbox request should not teach a guesser a token byte by byte.
func (s *Server) sandboxTurnFor(token string) *Turn {
	if token == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var found *Turn
	for key, t := range s.turns {
		if subtle.ConstantTimeCompare([]byte(key), []byte(token)) == 1 {
			found = t
		}
	}
	for _, t := range s.ended {
		if subtle.ConstantTimeCompare([]byte(t.token), []byte(token)) == 1 {
			found = t
		}
	}
	return found
}

// handleSandbox answers `ritam sandbox exec`: redeem a ticket, or report
// how its command ended. The checks are the hook's: POST, the server named
// as the host, a turn's token, and the same size limit.
func (s *Server) handleSandbox(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSandboxError(w, http.StatusMethodNotAllowed, "the wrapper must POST")
		return
	}
	if r.Host != s.host {
		writeSandboxError(w, http.StatusForbidden, "the request does not name the review server")
		return
	}
	action := strings.TrimPrefix(r.URL.Path, sandboxPath)
	if action != "redeem" && action != "report" {
		writeSandboxError(w, http.StatusNotFound, fmt.Sprintf("no sandbox endpoint %q", action))
		return
	}
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	turn := s.sandboxTurnFor(token)
	if turn == nil {
		writeSandboxError(w, http.StatusForbidden, "the request comes from no agent turn "+brand.Name+" ran")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxPayload+1))
	switch {
	case err != nil:
		writeSandboxError(w, http.StatusBadRequest, "the request could not be read")
		return
	case len(body) > MaxPayload:
		writeSandboxError(w, http.StatusRequestEntityTooLarge, "the request is too large")
		return
	}
	if action == "redeem" {
		s.redeem(w, turn, body)
	} else {
		s.report(w, turn, body)
	}
}

// redeemAnswer is what the wrapper gets for a ticket.
type redeemAnswer struct {
	Command string          `json:"command"`
	Shell   string          `json:"shell"`
	Profile json.RawMessage `json:"profile"`
}

// redeem hands out a ticket's command and profile, once, while its turn
// runs. The ticket is marked redeemed before the answer is sent, under the
// lock End takes too, so a second wrapper is refused and none gets a
// ticket its turn has given up.
func (s *Server) redeem(w http.ResponseWriter, t *Turn, body []byte) {
	var req struct {
		Ticket string `json:"ticket"`
		Pid    int    `json:"pid"`
		Cwd    string `json:"cwd"`
	}
	if json.Unmarshal(body, &req) != nil || req.Ticket == "" {
		writeSandboxError(w, http.StatusBadRequest, "the request names no ticket")
		return
	}
	t.mu.Lock()
	tk := t.ticketFor(req.Ticket)
	switch {
	case tk == nil:
		t.mu.Unlock()
		writeSandboxError(w, http.StatusNotFound, "no such ticket")
		return
	case t.ended:
		t.mu.Unlock()
		writeSandboxError(w, http.StatusGone, "the ticket's turn is over")
		return
	case tk.Redeemed:
		t.mu.Unlock()
		writeSandboxError(w, http.StatusConflict, "the ticket was used already")
		return
	}
	tk.Redeemed, tk.Pid, tk.Cwd = true, req.Pid, clip(req.Cwd, reportFieldLimit)
	answer := redeemAnswer{Command: tk.Command, Shell: tk.Shell, Profile: tk.Profile}
	t.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(answer)
}

// report records how a redeemed ticket's command ended, once, and tells
// OnSandboxReport. A report is taken after the turn ended too: the command
// may finish just as its turn does.
func (s *Server) report(w http.ResponseWriter, t *Turn, body []byte) {
	var req struct {
		Ticket string `json:"ticket"`
		ExecReport
	}
	if json.Unmarshal(body, &req) != nil || req.Ticket == "" {
		writeSandboxError(w, http.StatusBadRequest, "the request names no ticket")
		return
	}
	rep := req.ExecReport
	rep.Killed = clip(rep.Killed, reportFieldLimit)
	rep.Backend = clip(rep.Backend, reportFieldLimit)
	rep.SetupError = clip(logging.Redact(rep.SetupError), reportFieldLimit)

	t.mu.Lock()
	tk := t.ticketFor(req.Ticket)
	switch {
	case tk == nil:
		t.mu.Unlock()
		writeSandboxError(w, http.StatusNotFound, "no such ticket")
		return
	case !tk.Redeemed:
		t.mu.Unlock()
		writeSandboxError(w, http.StatusConflict, "the ticket was never redeemed")
		return
	case tk.Report != nil:
		t.mu.Unlock()
		writeSandboxError(w, http.StatusConflict, "the ticket's command was reported already")
		return
	}
	tk.Report = &rep
	c := *tk
	scope := t.scope
	t.mu.Unlock()

	if s.OnSandboxReport != nil {
		s.OnSandboxReport(scope, c)
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeSandboxError(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
}
