package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"ritam/internal/domain"
	"ritam/internal/logging"
)

// Call is one tool call as the hook reported it.
type Call struct {
	Task  domain.TaskID
	Agent domain.AgentID
	Kind  domain.AgentKind
	// SessionID is the CLI's session (Claude) or thread (Codex).
	SessionID string
	// Cwd is the folder the CLI says the call runs in.
	Cwd string
	// Tool is the CLI's name for the tool: Bash, Write, apply_patch, ...
	Tool string
	// ToolUseID is the CLI's id for the call.
	ToolUseID string
	// Subagent is the CLI's id for the subagent that made the call; empty
	// when the agent made it itself.
	Subagent string
	// Summary says what the call does in one line: the command, the file or
	// the address, with secrets redacted.
	Summary string
	// Decision is what the server answered.
	Decision Decision
	// Note says why a call was refused.
	Note string
	// Severity is the worst finding's, "none" when no rule fired; empty
	// when the call was not reviewed (no policy, or unreadable).
	Severity string
	// Findings are the rules that fired.
	Findings []Finding
	// Asked: the human was asked; Answer is what came of it: approved,
	// refused, timed out, withdrawn, nobody. Question is the question's id.
	Asked    bool
	Answer   string
	Question string
	// Stopped: a critical call stopped the turn.
	Stopped bool
	// HooksFailed are the human's hooks that failed on the call.
	HooksFailed []HookFailure
}

// HookFailure is one of the human's hooks failing on a call: it crashed,
// gave no answer in time or exited with neither 0 nor 2.
type HookFailure struct {
	Hook   string
	Reason string
	// Refused: the hook refuses calls when it fails, so it refused this
	// one. Otherwise its failure was no objection.
	Refused bool
}

// payload is what both CLIs send their pre-tool hook on stdin. Claude Code
// and Codex use the same names for these fields; each sends more (Codex a
// turn_id and model, Claude a transcript path and effort), kept out of the
// record.
type payload struct {
	SessionID     string          `json:"session_id"`
	Cwd           string          `json:"cwd"`
	HookEventName string          `json:"hook_event_name"`
	ToolName      string          `json:"tool_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
	ToolUseID     string          `json:"tool_use_id"`
	AgentID       string          `json:"agent_id"`
}

var errNoTool = errors.New("the call names no tool")

// decodePayload reads a hook payload. A payload that is not JSON, or names no
// tool, cannot be checked.
func decodePayload(data []byte) (payload, error) {
	var p payload
	if err := json.Unmarshal(data, &p); err != nil {
		return p, err
	}
	if strings.TrimSpace(p.ToolName) == "" {
		return p, errNoTool
	}
	return p, nil
}

// summaryKeys are the tool_input fields that say what a call does, in the
// order they are looked for: the command of the shell tools (Codex's
// exec_command calls it cmd), the file of the file tools, the folder and
// pattern of the search tools, the address of the web tools, and what a
// subagent is asked.
var summaryKeys = []string{"command", "cmd", "file_path", "notebook_path", "pattern", "path", "url", "query",
	"description", "prompt"}

// summaryLimit is the most of a summary kept, in characters.
const summaryLimit = 200

// summarize says in one line what a call does, for the record. Secrets are
// redacted, and a long command is cut short.
func summarize(input json.RawMessage) string {
	var fields map[string]any
	_ = json.Unmarshal(input, &fields)
	text := ""
	for _, k := range summaryKeys {
		if s, ok := fields[k].(string); ok && strings.TrimSpace(s) != "" {
			text = s
			break
		}
		// Codex can pass a command as an argv list.
		if list, ok := fields[k].([]any); ok && len(list) > 0 {
			parts := make([]string, 0, len(list))
			for _, v := range list {
				if s, ok := v.(string); ok {
					parts = append(parts, s)
				}
			}
			text = strings.Join(parts, " ")
			break
		}
	}
	if text == "" && len(input) > 0 {
		text = string(input)
	}
	if files := patchFiles(text); files != "" {
		text = files
	}
	return clip(logging.Redact(strings.Join(strings.Fields(text), " ")), summaryLimit)
}

// patchFiles lists the files an apply_patch patch adds, updates or deletes,
// which say more than its first line does; "" if text is no patch.
func patchFiles(text string) string {
	if !strings.Contains(text, "*** Begin Patch") {
		return ""
	}
	var files []string
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		for _, op := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: "} {
			if f, ok := strings.CutPrefix(line, op); ok {
				files = append(files, strings.ToLower(strings.Fields(op)[1])+" "+f)
			}
		}
	}
	if len(files) == 0 {
		return ""
	}
	return "patch: " + strings.Join(files, ", ")
}

// clip cuts s to at most n characters, marking the cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-3]) + "..."
}

// inputLimit is the most of a call's input shown to the human, in bytes. It
// matches the parser's limit on shell code (facts: maxInput), so a call the
// rules could read in full can also be shown in full.
const inputLimit = 256 << 10

// describe is a call's input as the human must see it before allowing it:
// the command as it will run, or the whole input as indented JSON. Nothing
// is collapsed, clipped or redacted, because what is hidden here would run
// unseen. cut reports that the input was longer than inputLimit, so the
// human cannot have seen all of it.
//
// The command is the one the review read: command, or cmd when command is
// missing or null. A command that is empty, or neither a string nor a list,
// is shown as the whole input instead, so the text is never empty.
func describe(input json.RawMessage) (text string, cut bool) {
	trimmed := bytes.TrimSpace(input)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "(no input)", false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(trimmed, &fields) == nil {
		raw := bytes.TrimSpace(fields["command"])
		if len(raw) == 0 || string(raw) == "null" {
			raw = bytes.TrimSpace(fields["cmd"])
		}
		if text = commandText(raw); text != "" {
			return cutInput(text)
		}
	}
	var indented bytes.Buffer
	if json.Indent(&indented, trimmed, "", "  ") == nil {
		return cutInput(indented.String())
	}
	return cutInput(string(input))
}

// commandText is a command field as it will run: a string unchanged, a list
// of words joined by single spaces (argvWord). Anything else is "".
func commandText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return ""
	}
	words := make([]string, len(list))
	for i, w := range list {
		words[i] = argvWord(w)
	}
	return strings.Join(words, " ")
}

// argvWord writes one word of an argument list so that where it starts and
// ends shows: quoted when it is empty or holds a space, a tab, a line break
// or a quote. A word that is not a string is shown as its JSON: the review
// reads only the strings of a list, so the human must see the rest as sent.
func argvWord(raw json.RawMessage) string {
	var v any
	_ = json.Unmarshal(raw, &v)
	s, ok := v.(string)
	if !ok {
		// raw came out of a decoded list, so it is valid JSON and compacts.
		var compact bytes.Buffer
		_ = json.Compact(&compact, raw)
		return compact.String()
	}
	if s == "" || strings.ContainsAny(s, " \t\r\n\"'") {
		return strconv.Quote(s)
	}
	return s
}

// cutInput cuts text to inputLimit bytes, at the start of a rune when one
// is near: it backs off no more than one rune's length, so bytes that are
// not UTF-8 are cut at the limit.
func cutInput(text string) (string, bool) {
	if len(text) <= inputLimit {
		return text, false
	}
	for i := inputLimit; i > inputLimit-utf8.UTFMax; i-- {
		if utf8.RuneStart(text[i]) {
			return text[:i], true
		}
	}
	return text[:inputLimit], true
}
