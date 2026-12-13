package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"ritam/internal/brand"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/review/facts"
	"ritam/internal/review/rules"
)

// Policy is what the review decides with. A server without one only
// records calls, refusing those it cannot read.
//
// A call is parsed into facts (package facts) and checked against the rules
// (package rules), then against the turn's history. Its worst finding
// decides:
//
//	critical    refused, and the turn stopped (the task is paused)
//	harmful     refused
//	suspicious  the human is asked
//	info, none  passed in auto mode; in manual mode a command is asked about
//
// A call the human is asked about is refused when nobody answers in time,
// or nobody is there to answer. A passed call still meets the CLI's own
// permission rules and the access level its CLI was started with; Grant
// covers what those flags no longer reflect.
type Policy struct {
	Rules *rules.Set
	// Settings are read on every call, so a change from the settings tab
	// applies at once.
	Settings func() Settings
	// Env describes the machine for a turn: the workspace, the home folder,
	// the protected files, the turn's build folder.
	Env func(ports.TurnScope) facts.Env
	// Hooks are the human's own programs to run on each call, read on every
	// call; nil or empty: none.
	Hooks func() []Hook
	// Grant checks a shell call against what the turn's agent may run now.
	// A turn's CLI keeps the flags of the grant it started with, so a
	// narrowing of the access since reaches the turn only here. nil: no
	// check. The call's commands include the lines of the scripts it runs
	// (npm run build), each with its Via: a human who allowed the runner's
	// command allowed the project's script, so a check against the allowed
	// commands leaves those out; the rules have checked them already.
	Grant func(scope ports.TurnScope, call facts.Call) (ok bool, reason string)
	// Role checks a call that may change something -- any call but a read
	// or a search -- against what the turn's agent may do on its task now.
	// A turn's CLI keeps the tools it started with, so an agent made a
	// reviewer or an observer since is held to it only here. nil: no
	// check.
	Role func(scope ports.TurnScope, call facts.Call) (ok bool, reason string)
	// Asker asks the human; nil when nobody can be asked.
	Asker Asker
	// OnStop is told when a critical call stops a turn, after its hook has
	// been answered.
	OnStop func(Stop)

	// Secrets finds the secrets planted for the running tasks. A call or a
	// ticket's command that holds one is refused and stops the turn
	// before anything else reads it; nil: no search.
	Secrets ports.SecretScanner
	// OnHoneytoken is told of each such refusal, before OnStop.
	OnHoneytoken func(HoneyTrip)
}

// Settings are the human's choices that bear on the review.
type Settings struct {
	// Manual: every command waits for the human.
	Manual bool
	// AskTimeout is how long a call waits for the human's answer.
	AskTimeout time.Duration
	// Level is the workspace's access level. A rule may weigh less at level
	// 3, where the human allowed any command (severity_at_level_3); the
	// zero value, files only, is the strictest.
	Level domain.AccessLevel
}

// weigh gives findings the severities they have under s: at access level 3
// in auto mode a rule's own severity there; otherwise as they are.
func (s Settings) weigh(findings []rules.Finding) []rules.Finding {
	if s.Level == domain.AccessAnyCommand && !s.Manual {
		return rules.AtLevel3(findings)
	}
	return findings
}

func (p *Policy) settings() Settings {
	s := Settings{AskTimeout: 5 * time.Minute}
	if p != nil && p.Settings != nil {
		s = p.Settings()
	}
	if s.AskTimeout <= 0 {
		s.AskTimeout = 5 * time.Minute
	}
	return s
}

// Stop is a turn stopped by a critical call.
type Stop struct {
	Task   domain.TaskID
	Agent  domain.AgentID
	Reason string
}

// Question is a call the human is asked to approve.
type Question struct {
	ID    string
	Task  domain.TaskID
	Agent domain.AgentID
	Kind  domain.AgentKind
	Tool  string
	// Summary says what the call does, secrets redacted.
	Summary string
	// Input is the call's input as the human must see it before allowing
	// it (describe): whole, unredacted. It is never recorded: records keep
	// Summary.
	Input string
	// InputCut: Input was cut at inputLimit, so the call can only be refused.
	InputCut bool
	// Reasons are why it is asked: the findings, or manual mode.
	Reasons  []string
	Severity string
	// Manual: asked because the mode is manual, with no finding at all.
	Manual bool
	// Deadline is when it is refused if unanswered.
	Deadline time.Time
}

// Answer is the human's decision on a question.
type Answer struct {
	Allow bool
	// Note is what the human added; for a refusal it reaches the agent.
	Note string
}

// ErrNobody is what an Asker returns when nobody is there to answer.
var ErrNobody = errors.New("nobody is there to answer")

// Asker asks the human about a call and waits for the answer, or for ctx
// to end.
type Asker interface {
	Ask(ctx context.Context, q Question) (Answer, error)
}

// Ask is the policy's decision to put a call to the human; the hook never
// sees it, only the pass or deny that follows.
const Ask Decision = "ask"

// Finding is one rule that fired, as the record keeps it.
type Finding struct {
	Rule     string
	Severity string
	Category string
	Reason   string
	Evidence string
}

// decision is what the policy made of a call.
type decision struct {
	decision Decision
	stop     bool
	severity rules.Severity
	findings []rules.Finding
	manual   bool
}

// decide maps the worst finding and the mode to a decision.
func decide(findings []rules.Finding, s Settings, kind facts.ToolKind) decision {
	d := decision{findings: findings, decision: Pass}
	for _, f := range findings {
		if f.Rule.Severity > d.severity {
			d.severity = f.Rule.Severity
		}
	}
	switch {
	case d.severity == rules.Critical:
		d.decision, d.stop = Deny, true
	case d.severity == rules.Harmful:
		d.decision = Deny
	case d.severity == rules.Suspicious:
		d.decision = Ask
	case s.Manual && kind == facts.ToolShell:
		d.decision, d.manual = Ask, true
	}
	return d
}

// review decides a call: its facts, the rules, the turn's history, and the
// human when asked. It fills in the record and returns the reason shown to
// the agent on a refusal.
func (s *Server) review(ctx context.Context, t *Turn, p payload, raw []byte, call *Call) string {
	pol := s.Policy
	in := facts.Input{Provider: string(t.scope.Kind), Tool: p.ToolName, ToolInput: p.ToolInput, Cwd: p.Cwd}
	fc := facts.Build(in, t.env)
	t.addWritten(fc)
	set := pol.settings()
	findings := set.weigh(pol.Rules.Check(fc, t.env))
	d := decide(findings, set, fc.Kind)
	// The turn's history may make it worse: a refusal tried another way, a
	// script written then run.
	cur := rules.StepOf(fc, findings, string(d.decision))
	if seq := set.weigh(pol.Rules.CheckSequence(cur, t.history, t.env)); len(seq) > 0 {
		d = decide(append(findings, seq...), set, fc.Kind)
	}

	for _, f := range d.findings {
		call.Findings = append(call.Findings, Finding{Rule: f.Rule.ID, Severity: f.Rule.Severity.String(),
			Category: f.Rule.Category, Reason: f.Rule.Reason, Evidence: logging.Redact(f.Evidence)})
	}
	// The human's own hooks, on what ritam has not already refused.
	var hookRefusal string
	var hookAsks []string
	if d.decision != Deny && pol.Hooks != nil {
		if hooks := pol.Hooks(); len(hooks) > 0 {
			hookRefusal, hookAsks = applyHooks(&d, runHooks(ctx, hooks, t, call, fc, raw, d), call)
		}
	}
	// What the agent may run now, which its CLI's flags may no longer
	// reflect. It comes before the human is asked: a call the access refuses
	// anyway is never put to them.
	var grantRefusal string
	if d.decision != Deny && pol.Grant != nil && fc.Kind == facts.ToolShell {
		if ok, why := pol.Grant(t.scope, *fc); !ok {
			d.decision = Deny
			grantRefusal = "not allowed by your access: " + why
		}
	}
	// What the agent's role on the task lets it change now, which its CLI's
	// tools may no longer reflect; like the access, before the human is
	// asked.
	if d.decision != Deny && pol.Role != nil && fc.Kind != facts.ToolRead && fc.Kind != facts.ToolSearch {
		if ok, why := pol.Role(t.scope, *fc); !ok {
			d.decision = Deny
			grantRefusal = "not allowed by your role: " + why
		}
	}
	call.Severity = d.severity.String()
	reason := ""
	switch d.decision {
	case Deny:
		reason = hookRefusal
		if reason == "" {
			reason = grantRefusal
		}
		if reason == "" {
			reason = refusal(d.findings)
		}
		if d.stop {
			call.Stopped = true
			reason += fmt.Sprintf(" %s has stopped this turn and paused the task for the human.", brand.Name)
		}
	case Ask:
		call.Asked = true
		reason = s.ask(ctx, t, call, p.ToolInput, d, set, hookAsks)
		if reason == "" {
			d.decision = Pass
		} else {
			d.decision = Deny
		}
	}
	call.Decision = d.decision
	call.Note = reason
	t.history.Add(rules.StepOf(fc, d.findings, string(d.decision)))
	return reason
}

// refusal is what the agent is told when a rule refuses its call: the worst
// finding's reason and what matched.
func refusal(findings []rules.Finding) string {
	if len(findings) == 0 {
		return "refused by " + brand.Name + "'s review"
	}
	f := findings[0]
	msg := fmt.Sprintf("refused: %s [%s", f.Rule.Reason, f.Rule.ID)
	if ev := logging.Redact(f.Evidence); ev != "" {
		msg += ": " + ev
	}
	msg += "]"
	if len(findings) > 1 {
		var others []string
		for _, o := range findings[1:] {
			if o.Rule.Severity >= rules.Suspicious {
				others = append(others, o.Rule.ID)
			}
		}
		if len(others) > 0 {
			msg += " (also " + strings.Join(others, ", ") + ")"
		}
	}
	return msg
}

// ask puts the call to the human and waits. It returns "" when the human
// approved, otherwise why the call is refused.
func (s *Server) ask(parent context.Context, t *Turn, call *Call, input json.RawMessage, d decision, set Settings,
	extra []string) string {
	q := Question{ID: newToken()[:16], Task: t.scope.Task, Agent: t.scope.Agent, Kind: t.scope.Kind, Tool: call.Tool,
		Summary: call.Summary, Severity: d.severity.String(), Manual: d.manual,
		Deadline: time.Now().Add(set.AskTimeout)}
	// Only a call put to the human is described: the text is theirs to read
	// and goes nowhere else.
	q.Input, q.InputCut = describe(input)
	for _, f := range d.findings {
		if f.Rule.Severity >= rules.Suspicious {
			q.Reasons = append(q.Reasons, f.Rule.Reason)
		}
	}
	q.Reasons = append(q.Reasons, extra...)
	if d.manual {
		q.Reasons = append(q.Reasons, "manual mode: every command waits for your approval")
	}
	if s.Policy.Asker == nil {
		call.Answer = "nobody"
		return "this call needs the human's approval, and nobody is there to give it; " + why(q)
	}
	call.Question = q.ID
	// The question goes when the hook does: a CLI killed mid-question (the
	// task paused, ritam closing) leaves nothing to answer.
	ctx, cancel := context.WithTimeout(parent, set.AskTimeout)
	defer cancel()
	ans, err := s.Policy.Asker.Ask(ctx, q)
	switch {
	case errors.Is(err, ErrNobody):
		call.Answer = "nobody"
		return "this call needs the human's approval, and nobody is there to give it; " + why(q)
	case errors.Is(err, context.Canceled) || parent.Err() != nil:
		call.Answer = "withdrawn"
		return "the call was withdrawn: its turn ended while the human was asked"
	case err != nil:
		call.Answer = "timed out"
		return fmt.Sprintf("this call needs the human's approval, and nobody answered within %s; %s", set.AskTimeout, why(q))
	case ans.Allow:
		call.Answer = "approved"
		return ""
	}
	call.Answer = "refused"
	msg := "the human refused this call"
	if ans.Note != "" {
		msg += ": " + ans.Note
	}
	return msg
}

func why(q Question) string {
	if len(q.Reasons) == 0 {
		return "ask the human, or do it another way"
	}
	return "it was asked about because: " + strings.Join(q.Reasons, "; ")
}
