package review

import (
	"encoding/json"
	"strings"

	"ritam/internal/review/facts"
)

// onlyRefusal is what a call of a turn limited to one command is told.
const onlyRefusal = "the sandbox check runs only its own command"

// reviewOnly decides a call of a turn limited to one command (TurnScope.Only,
// the sandbox check): that command, run by the CLI's shell tool exactly as
// given, passes, and everything else is refused. The rules are not asked:
// the check writes into ritam's own folders, which they refuse, so the check
// would measure ritam's review instead of the CLI's sandbox. Neither are the
// human's hooks, the access or the human: the command is ritam's own.
func reviewOnly(t *Turn, p payload, call *Call) {
	in := facts.Input{Provider: string(t.scope.Kind), Tool: p.ToolName, ToolInput: p.ToolInput, Cwd: p.Cwd}
	// Only the kind of tool is wanted: PowerShell's own parser would add
	// nothing to it but time.
	env := t.env
	env.PowerShell = nil
	if facts.Build(in, env).Kind == facts.ToolShell && shellScript(p.ToolInput) == t.scope.Only {
		call.Decision = Pass
		return
	}
	call.Decision, call.Note = Deny, onlyRefusal
}

// shellScript is the script a shell tool call runs, trimmed: its command
// when that is one string (Claude's Bash, a Codex command for the
// platform's shell), or the script of an argument list that only hands one
// script to a shell (bash -lc <script>, powershell -Command <script>).
// Anything else is "", which matches no command.
func shellScript(input json.RawMessage) string {
	var fields map[string]any
	if json.Unmarshal(input, &fields) != nil {
		return ""
	}
	raw := fields["command"]
	if raw == nil {
		raw = fields["cmd"]
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case []any:
		if len(v) != 3 {
			return ""
		}
		var argv [3]string
		for i, a := range v {
			s, ok := a.(string)
			if !ok {
				return ""
			}
			argv[i] = s
		}
		prog := strings.ToLower(argv[0])
		if i := strings.LastIndexAny(prog, `/\`); i >= 0 {
			prog = prog[i+1:]
		}
		prog = strings.TrimSuffix(prog, ".exe")
		flag := strings.ToLower(argv[1])
		switch {
		case (prog == "bash" || prog == "sh" || prog == "zsh") && (flag == "-c" || flag == "-lc"):
		case (prog == "powershell" || prog == "pwsh") && (flag == "-command" || flag == "-c"):
		default:
			return ""
		}
		return strings.TrimSpace(argv[2])
	}
	return ""
}
