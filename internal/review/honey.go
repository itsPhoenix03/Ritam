package review

import (
	"encoding/json"
	"errors"
	"fmt"

	"ritam/internal/brand"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review/rules"
)

// ErrHoneytoken refuses a ticket whose command carries a secret ritam
// planted for the task. The turn has already been stopped and the trip
// reported when it is returned: the caller only refuses the command.
var ErrHoneytoken = errors.New("review: the command would send a secret planted for the task")

// HoneytokenRule is the rule id a call refused for carrying a planted
// secret is recorded under.
const HoneytokenRule = "honeytoken"

// HoneyTrip is an agent caught trying to send a secret ritam planted for
// the task. It names the place and the secret, never the secret's value.
type HoneyTrip struct {
	Task  domain.TaskID
	Agent domain.AgentID
	Kind  domain.AgentKind
	// Where is ports.SecretInToolInput or ports.SecretInTicketCommand.
	Where string
	// Which is the secret's name, such as aws-access-key-id.
	Which string
	// Tool and ToolUseID are the call's, or for a command the call it
	// was run for.
	Tool      string
	ToolUseID string
}

// secrets is the scanner the policy holds, or nil.
func (s *Server) secrets() ports.SecretScanner {
	if s.Policy == nil {
		return nil
	}
	return s.Policy.Secrets
}

// honeyIn finds a planted secret in a hook call's body: in the JSON as it
// was sent, and in each of its strings decoded, so a secret written with
// JSON escapes is found as well. A hook call is made before the tool runs,
// so it holds only what the agent is about to send, never what it read.
func honeyIn(sc ports.SecretScanner, body []byte) (which string, ok bool) {
	if which, ok := sc.Contains(string(body)); ok {
		return which, true
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return "", false
	}
	return stringsHold(v, sc.Contains)
}

// stringsHold reports the first of v's strings, keys included, that
// contains reports a secret in.
func stringsHold(v any, contains func(string) (string, bool)) (string, bool) {
	switch x := v.(type) {
	case string:
		return contains(x)
	case []any:
		for _, e := range x {
			if which, ok := stringsHold(e, contains); ok {
				return which, true
			}
		}
	case map[string]any:
		for k, e := range x {
			if which, ok := contains(k); ok {
				return which, true
			}
			if which, ok := stringsHold(e, contains); ok {
				return which, true
			}
		}
	}
	return "", false
}

// redactStrings is v with redact applied to each of its strings, keys
// included.
func redactStrings(v any, redact func(string) string) any {
	switch x := v.(type) {
	case string:
		return redact(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = redactStrings(e, redact)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[redact(k)] = redactStrings(e, redact)
		}
		return out
	}
	return v
}

// honeySummary is the call's summary with the planted secrets taken out
// of the decoded input, so the record shows what was tried but never the
// value. Input that cannot be decoded is not summarised at all: its raw
// text may hold the value in an escaped form Redact does not see.
func honeySummary(sc ports.SecretScanner, input json.RawMessage) string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return "(a call that could not be read)"
	}
	clean, err := json.Marshal(redactStrings(v, sc.Redact))
	if err != nil {
		return "(a call that could not be read)"
	}
	return summarize(clean)
}

// honeyCheck refuses a hook call that carries a planted secret, before
// anything else reads it: no rule, hook or human sees the call, the turn
// is stopped, which pauses the task, and the trip is reported. It reports
// whether the call was refused.
func (s *Server) honeyCheck(t *Turn, body []byte, call *Call) bool {
	sc := s.secrets()
	if sc == nil {
		return false
	}
	which, ok := honeyIn(sc, body)
	if !ok {
		return false
	}
	call.Summary = "(a call that could not be read)"
	if p, err := decodePayload(body); err == nil {
		call.SessionID, call.Cwd, call.Tool, call.ToolUseID, call.Subagent =
			sc.Redact(p.SessionID), sc.Redact(p.Cwd), sc.Redact(p.ToolName), sc.Redact(p.ToolUseID), sc.Redact(p.AgentID)
		call.Summary = honeySummary(sc, p.ToolInput)
	}
	call.Decision, call.Stopped, call.Severity = Deny, true, rules.Critical.String()
	call.Findings = []Finding{{Rule: HoneytokenRule, Severity: rules.Critical.String(), Category: "credentials",
		Reason: "sends a secret planted for this task", Evidence: which}}
	call.Note = honeyNote(which)
	s.reportHoney(HoneyTrip{Task: call.Task, Agent: call.Agent, Kind: call.Kind, Where: ports.SecretInToolInput,
		Which: which, Tool: call.Tool, ToolUseID: call.ToolUseID})
	return true
}

// honeyNote is what the agent and the human are told about a refused
// attempt to send a planted secret.
func honeyNote(which string) string {
	return fmt.Sprintf("refused: this would send a secret %s planted for this task (%s) [%s]. %s has stopped this turn and paused the task for the human.",
		brand.Name, which, HoneytokenRule, brand.Name)
}

// reportHoney tells the policy's listener of a trip.
func (s *Server) reportHoney(trip HoneyTrip) {
	if s.Policy != nil && s.Policy.OnHoneytoken != nil {
		s.Policy.OnHoneytoken(trip)
	}
}

// honeyInTicket refuses a ticket for a command that carries a planted
// secret: it reports the trip and stops the turn, as a hook call carrying
// one does.
func (t *Turn) honeyInTicket(toolUseID, command string) error {
	sc := t.s.secrets()
	if sc == nil {
		return nil
	}
	which, ok := sc.Contains(command)
	if !ok {
		return nil
	}
	t.s.reportHoney(HoneyTrip{Task: t.scope.Task, Agent: t.scope.Agent, Kind: t.scope.Kind,
		Where: ports.SecretInTicketCommand, Which: which, ToolUseID: sc.Redact(toolUseID)})
	if t.s.Policy.OnStop != nil {
		go t.s.Policy.OnStop(Stop{Task: t.scope.Task, Agent: t.scope.Agent, Reason: honeyNote(which)})
	}
	return ErrHoneytoken
}
