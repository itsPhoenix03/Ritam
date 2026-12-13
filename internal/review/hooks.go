package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"ritam/internal/domain"
	"ritam/internal/proc"
	"ritam/internal/review/facts"
	"ritam/internal/review/rules"
)

// Hook is a program of the human's own that the review runs on tool calls
// (review.hooks in the settings). It gets the call on stdin and can refuse
// it or put it to the human; it can never approve a call ritam's rules
// refused, nor skip a question ritam would ask.
//
// It answers with its exit code: 2 refuses the call, its stderr the reason;
// 0 has no objection, unless its stdout says otherwise in JSON:
// {"decision": "deny"|"ask", "reason": "..."}, or Claude Code's own form
// {"hookSpecificOutput": {"permissionDecision": "deny"|"ask", ...}}. An
// "allow" is ignored, as is a rewritten tool input. Any other exit, a crash
// or a timeout is a failure: the call is refused unless the hook says
// onFailure: ignore.
type Hook struct {
	Name string
	Run  []string
	// Wants says whether the hook is for a call: its tool's name and kind,
	// and the CLI making it. Nil: every call.
	Wants func(tool string, kind facts.ToolKind, cli domain.AgentKind) bool
	// Native: the hook gets the CLI's own payload rather than ritam's.
	Native  bool
	Timeout time.Duration
	// Block: a failing hook refuses the call.
	Block bool
	// Dir is where it runs (the workspace).
	Dir string
	// Check, when set, runs before the hook: an error refuses the call, and
	// the hook does not run (a project's hook changed since the human
	// approved it, or a Claude Code hook whose shell is missing).
	Check func() error
}

// hookPayload is what a hook with ritam's input reads on stdin: the call
// and what ritam found in it.
type hookPayload struct {
	Event     string          `json:"event"`
	Task      string          `json:"task"`
	Agent     string          `json:"agent"`
	CLI       string          `json:"cli"`
	Tool      string          `json:"tool"`
	Kind      string          `json:"kind"`
	ToolInput json.RawMessage `json:"tool_input"`
	Cwd       string          `json:"cwd"`
	Summary   string          `json:"summary"`
	Severity  string          `json:"severity"`
	Rules     []string        `json:"rules"`
	Commands  []hookCommand   `json:"commands"`
	Paths     []hookPathFact  `json:"paths"`
}

type hookCommand struct {
	Program string   `json:"program"`
	Args    []string `json:"args"`
	Raw     string   `json:"raw"`
	// Via names the script the command is a line of, when the call runs
	// one (npm run build); "" for the call's own.
	Via string `json:"via,omitempty"`
}

type hookPathFact struct {
	Path string `json:"path"`
	// Real is where a link or a junction leads the path, when elsewhere.
	Real string `json:"real,omitempty"`
	// Pattern is the whole wildcard pattern of a glob, whose path is only
	// the folder it starts in, so a hook can tell which files it reaches.
	Pattern string `json:"pattern,omitempty"`
	Access  string `json:"access"`
	Zone    string `json:"zone"`
	// Via names the script the path is in, as a command's does.
	Via string `json:"via,omitempty"`
}

// hookResult is one hook's answer.
type hookResult struct {
	name   string
	deny   bool
	ask    bool
	reason string
	// failed: the hook crashed, gave no answer in time or exited with
	// neither 0 nor 2, which is said in why. It refused the call only if it
	// blocks when it fails.
	failed bool
	why    string
}

// maxHookOutput is the most of each of a hook's outputs kept.
const maxHookOutput = 64 << 10

// runHooks runs the hooks that want the call, all at once, and returns
// their objections.
func runHooks(ctx context.Context, hooks []Hook, t *Turn, call *Call, fc *facts.Call, raw []byte, d decision) []hookResult {
	var want []Hook
	for _, h := range hooks {
		if h.Wants == nil || h.Wants(call.Tool, fc.Kind, t.scope.Kind) {
			want = append(want, h)
		}
	}
	if len(want) == 0 {
		return nil
	}
	ours := hookPayload{Event: preTool, Task: string(t.scope.Task), Agent: string(t.scope.Agent), CLI: string(t.scope.Kind),
		Tool: call.Tool, Kind: string(fc.Kind), Cwd: call.Cwd, Summary: call.Summary, Severity: d.severity.String()}
	var p payload
	if json.Unmarshal(raw, &p) == nil {
		ours.ToolInput = p.ToolInput
	}
	for _, f := range d.findings {
		ours.Rules = append(ours.Rules, f.Rule.ID)
	}
	for _, c := range fc.Commands {
		hc := hookCommand{Program: c.Program, Raw: c.Raw, Via: c.Via}
		for _, a := range c.Args {
			hc.Args = append(hc.Args, a.Value)
		}
		ours.Commands = append(ours.Commands, hc)
	}
	for _, pa := range fc.Paths {
		ours.Paths = append(ours.Paths, hookPathFact{Path: pa.Path, Real: pa.Real, Pattern: pa.Pattern,
			Access: string(pa.Access), Zone: string(pa.Zone), Via: pa.Via})
	}
	oursJSON, _ := json.Marshal(ours)

	results := make([]hookResult, len(want))
	var wg sync.WaitGroup
	for i, h := range want {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h.Check != nil {
				if err := h.Check(); err != nil {
					results[i] = hookResult{name: h.Name, deny: true, reason: err.Error()}
					return
				}
			}
			in := oursJSON
			if h.Native {
				in = raw
			}
			results[i] = runUserHook(ctx, h, in)
		}()
	}
	wg.Wait()
	var out []hookResult
	for _, r := range results {
		if r.deny || r.ask || r.failed {
			out = append(out, r)
		}
	}
	return out
}

// runUserHook runs one hook and reads its answer.
func runUserHook(ctx context.Context, h Hook, input []byte) hookResult {
	res := hookResult{name: h.Name}
	fail := func(why string) hookResult {
		res.failed, res.why = true, why
		if h.Block {
			res.deny, res.reason = true, "it failed ("+why+"), and a failing hook refuses the call"
		}
		return res
	}
	if len(h.Run) == 0 {
		return fail("it has no command to run")
	}
	timeout := h.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	// Through proc, so the timeout ends the hook and whatever it started,
	// and nothing it left running outlives the decision.
	out, err := proc.Run(ctx, proc.Command{Name: h.Run[0], Args: h.Run[1:], Dir: h.Dir,
		Stdin: bytes.NewReader(input), Timeout: timeout, MaxOutput: maxHookOutput})
	stderr := ""
	if out != nil {
		stderr = out.Stderr
	}
	var exit *proc.ExitError
	switch {
	case errors.Is(err, proc.ErrTimeout), errors.Is(err, proc.ErrCancelled):
		return fail(fmt.Sprintf("no answer within %s", timeout))
	case errors.As(err, &exit) && exit.Code == blockExit:
		res.deny, res.reason = true, firstLine(stderr, "refused")
		return res
	case err != nil:
		return fail(firstLine(stderr, err.Error()))
	}
	decision, reason := hookDecision([]byte(out.Stdout))
	switch decision {
	case "deny", "block":
		res.deny, res.reason = true, firstLine(reason, "refused")
	case "ask":
		res.ask, res.reason = true, firstLine(reason, "it asks for your approval")
	}
	return res
}

// hookDecision reads a decision from a hook's stdout, in ritam's form or
// Claude Code's; "" when it says nothing (or only allows).
func hookDecision(out []byte) (string, string) {
	var v struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
		Continue *bool  `json:"continue"`
		Stop     string `json:"stopReason"`
		Specific struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if len(bytes.TrimSpace(out)) == 0 || json.Unmarshal(out, &v) != nil {
		return "", ""
	}
	switch d := strings.ToLower(v.Specific.Decision); d {
	case "deny", "ask":
		return d, v.Specific.Reason
	}
	switch d := strings.ToLower(v.Decision); d {
	case "deny", "block", "ask":
		return d, v.Reason
	}
	if v.Continue != nil && !*v.Continue {
		return "deny", v.Stop
	}
	return "", ""
}

func firstLine(s, fallback string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if s == "" {
		return fallback
	}
	return clip(s, 300)
}

// applyHooks folds the hooks' objections into the decision: a refusal
// refuses the call, a question puts a passed call to the human. A hook that
// failed is recorded in the call whether or not it objected, for the human
// to hear of: one that does not block when it fails says nothing then, and
// a safety hook that always fails would otherwise pass every call unseen.
func applyHooks(d *decision, results []hookResult, call *Call) (refusal string, asks []string) {
	for _, r := range results {
		if r.failed {
			call.HooksFailed = append(call.HooksFailed, HookFailure{Hook: r.name, Reason: r.why, Refused: r.deny})
		}
		if !r.deny && !r.ask {
			continue
		}
		sev := "harmful"
		if !r.deny {
			sev = "suspicious"
		}
		call.Findings = append(call.Findings, Finding{Rule: "hook." + r.name, Severity: sev, Category: "custom",
			Reason: r.reason})
		if r.deny && refusal == "" {
			refusal = fmt.Sprintf("refused by your hook %s: %s", r.name, r.reason)
		}
		if r.ask {
			asks = append(asks, fmt.Sprintf("your hook %s: %s", r.name, r.reason))
		}
	}
	switch {
	case refusal != "":
		d.decision = Deny
		if d.severity < rules.Harmful {
			d.severity = rules.Harmful
		}
	case len(asks) > 0 && d.decision == Pass:
		d.decision = Ask
		if d.severity < rules.Suspicious {
			d.severity = rules.Suspicious
		}
	}
	return refusal, asks
}
