package claude

import (
	"encoding/json"
	"strings"

	"ritam/internal/ports"
)

// parseUsage reads what a turn cost from the final result envelope, which
// Claude Code ends every stream-json run with: total_cost_usd plus token
// counts. It returns nil when there is no such envelope (a turn killed before
// it finished).
//
// Input tokens include those written to the prompt cache but not those read
// from it: a resumed session re-reads its whole history from the cache every
// turn, and counting that would make a token budget measure session length
// rather than work. Cache reads are reported separately; the cost figure
// already prices them.
//
// The token counts are this run's own, but total_cost_usd is the session's
// running total: the caller converts it (core.Session.CostSince).
//
// The envelope's counts add up every model call of the turn, and every call
// re-reads the session, so they cannot say how full the context is. That is
// the last call's input, read from the stream (lastCallContext). The context
// window is the largest one modelUsage reports for the turn's models, 0 when
// it reports none.
func parseUsage(stdout string) *ports.Usage {
	lines := strings.Split(stdout, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(l, "{") || !strings.Contains(l, `"result"`) {
			continue
		}
		var env struct {
			Type    string  `json:"type"`
			CostUSD float64 `json:"total_cost_usd"`
			Usage   struct {
				Input       int64 `json:"input_tokens"`
				CacheCreate int64 `json:"cache_creation_input_tokens"`
				CacheRead   int64 `json:"cache_read_input_tokens"`
				Output      int64 `json:"output_tokens"`
			} `json:"usage"`
			ModelUsage map[string]struct {
				ContextWindow int64 `json:"contextWindow"`
			} `json:"modelUsage"`
		}
		if json.Unmarshal([]byte(l), &env) != nil || env.Type != "result" {
			continue
		}
		u := &ports.Usage{
			InputTokens:      env.Usage.Input + env.Usage.CacheCreate,
			OutputTokens:     env.Usage.Output,
			CacheReadTokens:  env.Usage.CacheRead,
			CacheWriteTokens: env.Usage.CacheCreate,
			CostUSD:          env.CostUSD,
			ContextTokens:    lastCallContext(stdout),
		}
		for _, m := range env.ModelUsage {
			u.ContextWindow = max(u.ContextWindow, m.ContextWindow)
		}
		return u
	}
	return nil
}

// streamUsage is the usage block of a stream event.
type streamUsage struct {
	Input       int64 `json:"input_tokens"`
	CacheCreate int64 `json:"cache_creation_input_tokens"`
	CacheRead   int64 `json:"cache_read_input_tokens"`
	Output      int64 `json:"output_tokens"`
}

// context is how much of the context the call read: its whole input.
func (u streamUsage) context() int64 { return u.Input + u.CacheCreate + u.CacheRead }

// streamCalls are the model calls the stream reported, in order, each with
// its usage as last reported. message_start opens a call with its input, and
// message_delta brings the call's usage so far, output included. A call cut
// off midway has what it had reported.
func streamCalls(stdout string) []streamUsage {
	var calls []streamUsage
	for _, l := range strings.Split(stdout, "\n") {
		l = strings.TrimSpace(l)
		if !strings.Contains(l, `"message_start"`) && !strings.Contains(l, `"message_delta"`) {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Event struct {
				Type    string `json:"type"`
				Message struct {
					Usage streamUsage `json:"usage"`
				} `json:"message"`
				Usage *streamUsage `json:"usage"`
			} `json:"event"`
		}
		if json.Unmarshal([]byte(l), &ev) != nil || ev.Type != "stream_event" {
			continue
		}
		switch {
		case ev.Event.Type == "message_start":
			calls = append(calls, ev.Event.Message.Usage)
		case ev.Event.Type == "message_delta" && ev.Event.Usage != nil && len(calls) > 0:
			u, last := *ev.Event.Usage, &calls[len(calls)-1]
			last.Output = u.Output
			// A delta may carry the output alone; the input is then the start's.
			if u.Input+u.CacheCreate+u.CacheRead > 0 {
				last.Input, last.CacheCreate, last.CacheRead = u.Input, u.CacheCreate, u.CacheRead
			}
		}
	}
	return calls
}

// lastCallContext is the input of the turn's last model call: how full the
// session's context was when the turn ended. It is read from the partial
// message events, or from the last assistant message when the stream has
// none of those; 0 when it has neither.
func lastCallContext(stdout string) int64 {
	if calls := streamCalls(stdout); len(calls) > 0 {
		return calls[len(calls)-1].context()
	}
	lines := strings.Split(stdout, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if !strings.Contains(l, `"assistant"`) {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Message struct {
				Usage streamUsage `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(l), &ev) == nil && ev.Type == "assistant" {
			return ev.Message.Usage.context()
		}
	}
	return 0
}

// partialUsage is what a turn killed before it finished (a timeout, a
// cancel) had used, from the stream, when there is no result envelope: the
// tokens of every model call the stream reported (streamCalls). The stream
// carries no cost, so the turn's cost stays unknown; its tokens still count
// against the token budgets. nil when the stream reported no call.
func partialUsage(stdout string) *ports.Usage {
	calls := streamCalls(stdout)
	if len(calls) == 0 {
		return nil
	}
	out := &ports.Usage{ContextTokens: calls[len(calls)-1].context()}
	for _, c := range calls {
		out.InputTokens += c.Input + c.CacheCreate
		out.OutputTokens += c.Output
		out.CacheReadTokens += c.CacheRead
		out.CacheWriteTokens += c.CacheCreate
	}
	return out
}
