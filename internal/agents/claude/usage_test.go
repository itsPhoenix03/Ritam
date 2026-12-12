package claude

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// The adapter reports a turn's usage after its messages, and says so: the
// orchestrator keeps a place for the report of a turn it sees end first only
// for an adapter that does, and from that agent's first turn of a run on.
var _ ports.UsageReporter = (*ClaudeCodeAdapter)(nil)

// realResult is a result envelope captured from Claude Code 2.1.284 (a resumed
// haiku turn), trimmed of fields the adapter does not read. Its top-level
// usage is this turn's; modelUsage is the session's running total -- and so
// is total_cost_usd, which equals modelUsage's costUSD (98 output tokens over
// the session, against this turn's 7).
const realResult = `{"type":"result","subtype":"success","is_error":false,"result":"PELICAN",` +
	`"session_id":"ae44fe92-a261-4a5a-837f-9a08f426eeff","total_cost_usd":0.00356672,` +
	`"usage":{"input_tokens":2,"cache_creation_input_tokens":52,"cache_read_input_tokens":30461,"output_tokens":7},` +
	`"modelUsage":{"claude-haiku-5-5":{"inputTokens":6,"outputTokens":98,"cacheReadInputTokens":77172,"costUSD":0.00356672}}}`

func TestUsageIsReadFromTheResultEnvelope(t *testing.T) {
	u := parseUsage("{\"type\":\"system\"}\n" + realResult + "\n")
	if u == nil {
		t.Fatal("no usage found")
	}
	if u.CostUSD != 0.00356672 {
		t.Errorf("cost = %v", u.CostUSD)
	}
	// 2 fresh + 52 written to the cache; the 30,461 cache reads are the
	// resumed session's history and are deliberately not counted.
	if u.InputTokens != 54 || u.OutputTokens != 7 || u.CacheReadTokens != 30461 {
		t.Errorf("tokens = %d in / %d out / %d cache reads, want 54 / 7 / 30461",
			u.InputTokens, u.OutputTokens, u.CacheReadTokens)
	}
}

// TestAResumedSessionIsChargedOnlyForItsOwnTurn: the running totals Claude
// reported over the twelve turns of opus's session in a real run (TASK-002).
// Summing them charged $10.39 for a session that cost $1.30, and paused the
// task on a budget it had not spent.
func TestAResumedSessionIsChargedOnlyForItsOwnTurn(t *testing.T) {
	reported := []float64{0.1190972, 0.3142324, 0.522754, 0.6767346, 0.7421926, 0.7914694,
		1.0180404, 1.1669086, 1.2192672, 1.2489126, 1.270744, 1.303606}
	var sess core.Session
	total := 0.0
	for _, r := range reported {
		total += sess.CostSince(r)
	}
	if math.Abs(total-1.303606) > 1e-9 {
		t.Errorf("twelve turns charged $%.4f, want the session's $1.3036", total)
	}
}

func TestATurnKilledBeforeItsResultReportsNoUsage(t *testing.T) {
	if u := parseUsage(`{"type":"stream_event"}` + "\n"); u != nil {
		t.Errorf("no result envelope means no usage, got %+v", u)
	}
}

// meteredStream is a turn of two model calls, as the stream reports them
// with partial messages on, then its result. The second call's delta brings
// its final input; the first's brings only its output. The turn ran two
// models, whose context windows differ.
const meteredStream = `{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":3,"cache_creation_input_tokens":4000,"cache_read_input_tokens":20000,"output_tokens":1}}}}
{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":300}}}
{"type":"assistant","message":{"usage":{"input_tokens":3,"cache_creation_input_tokens":4000,"cache_read_input_tokens":20000,"output_tokens":300}}}
{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":5,"cache_creation_input_tokens":600,"cache_read_input_tokens":24000,"output_tokens":1}}}}
{"type":"stream_event","event":{"type":"message_delta","usage":{"input_tokens":5,"cache_creation_input_tokens":650,"cache_read_input_tokens":24000,"output_tokens":90}}}
{"type":"result","subtype":"success","is_error":false,"result":"@@ORCH type=ANSWER to=human\nok","total_cost_usd":0.05,"usage":{"input_tokens":8,"cache_creation_input_tokens":4650,"cache_read_input_tokens":44000,"output_tokens":390},"modelUsage":{"claude-opus-5":{"contextWindow":1000000},"claude-haiku-5-5":{"contextWindow":200000}}}
`

// TestUsageLastCallContext: how full the context is comes from the turn's
// last model call -- its input, cache writes and cache reads -- not from the
// turn's totals, which add up every call's re-reading of the session. The
// cache writes are broken out, and the context window is the largest the
// turn's models report.
func TestUsageLastCallContext(t *testing.T) {
	u := parseUsage(meteredStream)
	if u == nil {
		t.Fatal("no usage found")
	}
	if u.ContextTokens != 5+650+24000 {
		t.Errorf("context = %d, want the last call's 24655", u.ContextTokens)
	}
	if u.CacheWriteTokens != 4650 || u.InputTokens != 8+4650 || u.CacheReadTokens != 44000 || u.OutputTokens != 390 {
		t.Errorf("the turn's totals: %+v", u)
	}
	if u.ContextWindow != 1000000 {
		t.Errorf("context window = %d, want the largest reported, 1000000", u.ContextWindow)
	}

	// Killed before its result: the last call is the one cut off.
	if p := partialUsage(killedStream); p == nil || p.ContextTokens != 40+0+3606 || p.CacheWriteTokens != 2957 ||
		p.ContextWindow != 0 {
		t.Errorf("a killed turn's context: %+v", p)
	}

	// With no partial messages, the last assistant message says it.
	plain := `{"type":"assistant","message":{"usage":{"input_tokens":2,"cache_creation_input_tokens":10,"cache_read_input_tokens":100,"output_tokens":5}}}
{"type":"assistant","message":{"usage":{"input_tokens":3,"cache_creation_input_tokens":20,"cache_read_input_tokens":200,"output_tokens":5}}}
{"type":"result","subtype":"success","is_error":false,"result":"x","usage":{"input_tokens":5,"cache_creation_input_tokens":30,"cache_read_input_tokens":300,"output_tokens":10}}
`
	if p := parseUsage(plain); p == nil || p.ContextTokens != 223 || p.ContextWindow != 0 {
		t.Errorf("the last assistant message's input: %+v", p)
	}

	// A result alone says nothing of the context, and nothing is made up.
	if p := parseUsage(realResult); p == nil || p.ContextTokens != 0 || p.ContextWindow != 0 || p.CacheWriteTokens != 52 {
		t.Errorf("a bare result: %+v", p)
	}
}

// nextUsage reads a's outbound until its usage report.
func nextUsage(t *testing.T, a *ClaudeCodeAdapter) *ports.Usage {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case o := <-a.Outbound():
			if o.Usage != nil {
				return o.Usage
			}
		case <-deadline:
			t.Fatal("no usage report")
		}
	}
}

// TestTheUsageReportCarriesThePromptItsTurnSent: each turn's usage report
// says what its prompt was made of, and its total is what the CLI read on
// stdin: the full brief for a new session, the standing brief once it is
// resumed.
func TestTheUsageReportCarriesThePromptItsTurnSent(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "metered")
	var modes []string
	for _, content := range []string{"Go on.", "And then?"} {
		if err := a.SendMessage(context.Background(), testTask(), msg(content)); err != nil {
			t.Fatal(err)
		}
		u := nextUsage(t, a)
		if u.Prompt == nil {
			t.Fatal("the usage report has no prompt stats")
		}
		sum := 0
		for _, n := range u.Prompt.Sections {
			sum += n
		}
		if sum != u.Prompt.Total {
			t.Errorf("the sections add up to %d, the prompt is %d", sum, u.Prompt.Total)
		}
		modes = append(modes, u.Prompt.Mode)
		if u.ContextTokens != 24655 || u.ContextWindow != 1000000 || u.CacheWriteTokens != 4650 {
			t.Errorf("the turn's context and cache writes: %+v", u)
		}
		want := fmt.Sprintf("stdin:%d", u.Prompt.Total)
		if got := strings.Count(readFile(cliLog), want); got == 0 {
			t.Errorf("the CLI read other than %d bytes:\n%s", u.Prompt.Total, readFile(cliLog))
		}
	}
	if modes[0] != ports.PromptBrief || modes[1] != ports.PromptTurn {
		t.Errorf("modes = %v, want a brief then a resumed turn", modes)
	}
}

// TestARebuiltSessionsPromptIsCountedAsRebuilt: the full brief that replaces
// a session the CLI lost is told apart from one that opens a new session.
func TestARebuiltSessionsPromptIsCountedAsRebuilt(t *testing.T) {
	reg, _ := core.OpenSessionRegistry("")
	tk := sessionTask(time.Now())
	_ = reg.Save(core.NewSession(core.SessionKeyFor(tk, "opus"), domain.AgentKindClaudeCode,
		"11111111-1111-4111-8111-111111111111", "", ""))
	t.Setenv(fakeMissingEnv, "11111111-1111-4111-8111-111111111111")
	a, _ := sessionAdapter(t, reg, "")
	if err := a.SendMessage(context.Background(), tk, msg("follow-up")); err != nil {
		t.Fatal(err)
	}
	if u := nextUsage(t, a); u.Prompt == nil || u.Prompt.Mode != ports.PromptRebuilt {
		t.Errorf("the rebuilt session's prompt: %+v", u.Prompt)
	}
}
