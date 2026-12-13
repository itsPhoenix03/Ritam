package review

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review/facts"
)

// TestARoleIsCheckedOnEveryCallThatCouldChangeSomething: the role check
// decides each call of a turn but a read or a search, as a read-only
// turn's CLI is given only those. A call it refuses is denied with its
// reason before the human could be asked; a call the rules refuse keeps
// the rule's reason and is never put to it.
func TestARoleIsCheckedOnEveryCallThatCouldChangeSomething(t *testing.T) {
	asker := &fakeAsker{answer: Answer{Allow: true}}
	r := newPolicyRig(t, Settings{Manual: true}, asker)
	var mu sync.Mutex
	var tools []string
	r.srv.Policy.Role = func(s ports.TurnScope, c facts.Call) (bool, string) {
		mu.Lock()
		defer mu.Unlock()
		tools = append(tools, c.Tool)
		if s.Agent != "opus" || s.Task != "TASK-001" {
			t.Errorf("the check gets the turn's scope: %+v", s)
		}
		return false, "you are a REVIEWER now"
	}

	for _, c := range []struct {
		tool  string
		input any
	}{
		{"Bash", bash("go build ./...")},
		{"Write", map[string]string{"file_path": "/home/me/proj/notes.txt", "content": "x"}},
		{"WebFetch", map[string]string{"url": "https://example.com/"}},
	} {
		code, msg := r.run(t, c.tool, c.input)
		if code != blockExit || !strings.Contains(msg, "not allowed by your role: you are a REVIEWER now") {
			t.Errorf("%s: exit %d: %s", c.tool, code, msg)
		}
		if got := r.last(); got.Decision != Deny || got.Asked {
			t.Errorf("%s: record %+v", c.tool, got)
		}
	}
	// A fresh turn: three refusals stop the one above.
	r.turn = r.srv.BeginTurn(ports.TurnScope{Task: "TASK-001", Agent: "opus", Kind: domain.AgentKindClaudeCode})
	for _, c := range []struct {
		tool  string
		input any
	}{
		{"Read", map[string]string{"file_path": "/home/me/proj/main.go"}},
		{"Grep", map[string]string{"pattern": "main"}},
		{"Glob", map[string]string{"pattern": "*.go"}},
	} {
		if code, msg := r.run(t, c.tool, c.input); code != 0 {
			t.Errorf("%s reads: exit %d: %s", c.tool, code, msg)
		}
	}
	if code, msg := r.run(t, "Bash", bash("git push --force origin main")); code != blockExit ||
		!strings.Contains(msg, "git.push-force") || strings.Contains(msg, "your role") {
		t.Errorf("a rule's refusal keeps its own reason: exit %d: %s", code, msg)
	}

	asker.mu.Lock()
	if len(asker.asked) != 0 {
		t.Errorf("the human is not asked about a call the role refuses: %+v", asker.asked)
	}
	asker.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(tools, []string{"Bash", "Write", "WebFetch"}) {
		t.Errorf("the role decides what could change something, and only that: %q", tools)
	}
}
