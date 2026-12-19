// Package bench measures how agents communicate: what each turn's prompt was
// made of, what the turns cost, and how many of them were needed. Stats
// reads recorded turns (`ritam stats`); Replay runs recorded tasks again
// through a real orchestrator, offline and free, so that a change to the
// prompts or the deliveries is judged by numbers rather than guessed at.
package bench

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// TaskRecord is one task's recorded turns and messages. Since is the
// filter's time: messages are counted from it, though older ones are kept
// for the turns that carried them.
type TaskRecord struct {
	Task     *domain.Task
	Turns    []*domain.Turn
	Messages []*domain.Message
	Since    time.Time
}

// Filter narrows what Load reads: one task, or the turns started since a
// time. The zero Filter reads everything.
type Filter struct {
	Task  domain.TaskID
	Since time.Time
}

// Load reads the tasks, turns and messages f selects from st. A task with no
// turn left after the filter is left out.
func Load(ctx context.Context, st ports.Storage, f Filter) ([]TaskRecord, error) {
	var tasks []*domain.Task
	if f.Task != "" {
		t, err := st.Tasks.Get(ctx, f.Task)
		if err != nil {
			return nil, fmt.Errorf("task %s: %w", f.Task, err)
		}
		tasks = []*domain.Task{t}
	} else {
		all, err := st.Tasks.List(ctx)
		if err != nil {
			return nil, err
		}
		tasks = all
	}
	var out []TaskRecord
	for _, t := range tasks {
		turns, err := st.Turns.ListByTask(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("turns of %s: %w", t.ID, err)
		}
		turns = slices.DeleteFunc(turns, func(tr *domain.Turn) bool { return tr.StartedAt.Before(f.Since) })
		if len(turns) == 0 {
			continue
		}
		msgs, err := st.Messages.ListByTask(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("messages of %s: %w", t.ID, err)
		}
		out = append(out, TaskRecord{Task: t, Turns: turns, Messages: msgs, Since: f.Since})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Task.ID < out[j].Task.ID })
	return out, nil
}

// Report is what `ritam stats` prints: per agent, per task, and the
// communication KPIs.
type Report struct {
	Agents []AgentStats `json:"agents"`
	Tasks  []TaskStats  `json:"tasks"`
	KPIs   KPIs         `json:"kpis"`
}

// AgentStats sums one agent's turns over the tasks read.
type AgentStats struct {
	Agent domain.AgentID `json:"agent"`
	Turns int            `json:"turns"`
	// WakeTurns are the turns started for a message that asked something of
	// the agent; WastedTurns are those of them it answered with nothing.
	WakeTurns   int `json:"wakeTurns"`
	WastedTurns int `json:"wastedTurns"`
	// PromptTurns are the turns whose prompt was reported; the prompt
	// figures are over those.
	PromptTurns       int            `json:"promptTurns"`
	MedianPromptBytes int            `json:"medianPromptBytes"`
	P90PromptBytes    int            `json:"p90PromptBytes"`
	MeanSectionBytes  map[string]int `json:"meanSectionBytes"`
	CacheReadTokens   int64          `json:"cacheReadTokens"`
	CacheWriteTokens  int64          `json:"cacheWriteTokens"`
	CostUSD           float64        `json:"costUSD"`
	// MaxContextTokens is the fullest the agent's context was at the end of
	// a turn; MaxContextFill is that as a share of the model's window, 0
	// when no window was reported.
	MaxContextTokens int64   `json:"maxContextTokens"`
	MaxContextFill   float64 `json:"maxContextFill"`
	// Acks are the pure acknowledgements the agent sent: recorded, they
	// woke nobody (communication.dropAcks).
	Acks int `json:"acks"`
}

// TaskStats sums one task's turns.
type TaskStats struct {
	Task    domain.TaskID `json:"task"`
	Title   string        `json:"title"`
	Turns   int           `json:"turns"`
	CostUSD float64       `json:"costUSD"`
	// WallSeconds runs from the first turn's start to the last turn's end.
	WallSeconds float64 `json:"wallSeconds"`
}

// KPIs are the communication measures the design sets targets for (K1 to
// K6); K7 and K8 need a live run and the context work.
type KPIs struct {
	Tasks int `json:"tasks"`
	Turns int `json:"turns"`
	// K1: the median prompt bytes of a resumed turn, 0 with none.
	MedianResumedPromptBytes int `json:"k1MedianResumedPromptBytes"`
	// K2: cache-read tokens per task, the mean of each task's sum.
	CacheReadTokensPerTask float64 `json:"k2CacheReadTokensPerTask"`
	// K3: turns per task.
	TurnsPerTask float64 `json:"k3TurnsPerTask"`
	// K4: turns an agent was woken for and answered with nothing.
	WastedTurns int     `json:"k4WastedTurns"`
	WastedShare float64 `json:"k4WastedShare"`
	// K5: the median time from a message being routed to the start of the
	// turn that carried it; LatencySamples is how many messages that is
	// over, and 0 leaves the median unknown.
	MedianLatencySeconds float64 `json:"k5MedianLatencySeconds"`
	LatencySamples       int     `json:"k5LatencySamples"`
	// K6: malformed replies per 100 turns: turns whose reply could not be
	// used, and messages delivered with protocol problems noted.
	MalformedPer100 float64 `json:"k6MalformedPer100"`
	// Acks are the pure acknowledgements recorded: messages that woke
	// nobody, each a turn or part of one saved.
	Acks int `json:"acks"`
	// MeanBatchSize is how many messages a turn that carried any was
	// handed, on average: more means fewer turns for the same messages.
	// 0 with no such turn.
	MeanBatchSize float64 `json:"meanBatchSize"`
}

// Summarize computes the report over records.
func Summarize(records []TaskRecord) Report {
	type acc struct {
		AgentStats
		prompts  []int
		sections map[string]int
	}
	agents := map[domain.AgentID]*acc{}
	var r Report
	var resumed []int
	var latencies []time.Duration
	var cacheRead int64
	malformed := 0
	acks := map[domain.AgentID]int{}
	var batches, batched int
	for _, rec := range records {
		ts := TaskStats{Task: rec.Task.ID, Title: rec.Task.Title}
		routed := map[domain.MessageID]time.Time{}
		for _, m := range rec.Messages {
			routed[m.ID] = m.Timestamp
			if m.Metadata[ports.ProtocolProblemsMetadataKey] != "" {
				malformed++
			}
			if m.Metadata[domain.MetaAck] == "true" && !m.Timestamp.Before(rec.Since) {
				acks[m.FromAgent]++
				r.KPIs.Acks++
			}
		}
		var first, last time.Time
		for _, t := range rec.Turns {
			a := agents[t.AgentID]
			if a == nil {
				a = &acc{AgentStats: AgentStats{Agent: t.AgentID}, sections: map[string]int{}}
				agents[t.AgentID] = a
			}
			a.Turns++
			if !t.Passive {
				a.WakeTurns++
				if t.ReplyKind == domain.ReplyNone {
					a.WastedTurns++
					r.KPIs.WastedTurns++
				}
			}
			if t.ReplyKind == domain.ReplyMalformed {
				malformed++
			}
			if t.PromptMode != "" {
				a.PromptTurns++
				a.prompts = append(a.prompts, t.PromptBytes)
				for s, n := range t.PromptSections {
					a.sections[s] += n
				}
				if t.PromptMode == ports.PromptTurn {
					resumed = append(resumed, t.PromptBytes)
				}
			}
			a.CacheReadTokens += t.CacheReadTokens
			a.CacheWriteTokens += t.CacheWriteTokens
			a.CostUSD += t.CostUSD
			if t.ContextTokens > a.MaxContextTokens {
				a.MaxContextTokens = t.ContextTokens
			}
			if t.ContextWindow > 0 {
				a.MaxContextFill = max(a.MaxContextFill, float64(t.ContextTokens)/float64(t.ContextWindow))
			}
			cacheRead += t.CacheReadTokens
			if len(t.Messages) > 0 {
				batches++
				batched += len(t.Messages)
			}
			for _, id := range t.Messages {
				if at, ok := routed[id]; ok && !t.StartedAt.Before(at) {
					latencies = append(latencies, t.StartedAt.Sub(at))
				}
			}
			ts.Turns++
			ts.CostUSD += t.CostUSD
			if first.IsZero() || t.StartedAt.Before(first) {
				first = t.StartedAt
			}
			end := t.StartedAt
			if t.EndedAt != nil {
				end = *t.EndedAt
			}
			if end.After(last) {
				last = end
			}
		}
		ts.WallSeconds = last.Sub(first).Seconds()
		r.Tasks = append(r.Tasks, ts)
		r.KPIs.Turns += ts.Turns
	}
	for _, a := range agents {
		a.MedianPromptBytes = Percentile(a.prompts, 50)
		a.P90PromptBytes = Percentile(a.prompts, 90)
		a.MeanSectionBytes = map[string]int{}
		a.Acks = acks[a.Agent]
		for s, n := range a.sections {
			a.MeanSectionBytes[s] = int(math.Round(float64(n) / float64(a.PromptTurns)))
		}
		r.Agents = append(r.Agents, a.AgentStats)
	}
	sort.Slice(r.Agents, func(i, j int) bool { return r.Agents[i].Agent < r.Agents[j].Agent })

	k := &r.KPIs
	k.Tasks = len(records)
	k.MedianResumedPromptBytes = Percentile(resumed, 50)
	if k.Tasks > 0 {
		k.CacheReadTokensPerTask = float64(cacheRead) / float64(k.Tasks)
		k.TurnsPerTask = float64(k.Turns) / float64(k.Tasks)
	}
	if k.Turns > 0 {
		k.WastedShare = float64(k.WastedTurns) / float64(k.Turns)
		k.MalformedPer100 = 100 * float64(malformed) / float64(k.Turns)
	}
	if batches > 0 {
		k.MeanBatchSize = float64(batched) / float64(batches)
	}
	k.LatencySamples = len(latencies)
	if len(latencies) > 0 {
		slices.Sort(latencies)
		k.MedianLatencySeconds = latencies[rank(len(latencies), 50)].Seconds()
	}
	return r
}

// Percentile is the nearest-rank percentile of values: the smallest value
// with at least p percent of them at or below it. It is 0 for no values.
func Percentile(values []int, p int) int {
	if len(values) == 0 {
		return 0
	}
	s := slices.Clone(values)
	slices.Sort(s)
	return s[rank(len(s), p)]
}

// rank is the index of the nearest-rank p-th percentile among n sorted
// values.
func rank(n, p int) int {
	i := (p*n + 99) / 100 // ceil(p/100 * n), the 1-based rank
	return min(max(i, 1), n) - 1
}

// SectionOrder is the order the prompt's sections are printed in: the order
// they are sent in, then any other names sorted.
func SectionOrder(names map[string]int) []string {
	known := []string{core.SectionOpening, core.SectionIdentity, core.SectionTask, core.SectionAddress,
		core.SectionKnowledge, core.SectionRecap, core.SectionBriefUpdate, core.SectionStateRefresh,
		core.SectionFYI, core.SectionIncoming, core.SectionFraming, core.SectionBoard, core.SectionRules,
		core.SectionWriteRules, core.SectionReplyFormat, core.SectionTypeGuide, core.SectionExample}
	var out, rest []string
	for _, s := range known {
		if _, ok := names[s]; ok {
			out = append(out, s)
		}
	}
	for s := range names {
		if !slices.Contains(known, s) {
			rest = append(rest, s)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// WriteText prints the report as tables.
func (r Report) WriteText(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENTS")
	fmt.Fprintln(tw, "agent\tturns\twake\twasted\tprompt median\tprompt p90\tcache read\tcache write\tcost\tmax context\tacks")
	all := map[string]int{}
	for _, a := range r.Agents {
		fill := "-"
		switch {
		case a.MaxContextFill > 0:
			fill = fmt.Sprintf("%d (%.0f%%)", a.MaxContextTokens, 100*a.MaxContextFill)
		case a.MaxContextTokens > 0:
			fill = fmt.Sprint(a.MaxContextTokens)
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%s\t%d\t%d\t$%.4f\t%s\t%d\n", a.Agent, a.Turns, a.WakeTurns, a.WastedTurns,
			bytesOrDash(a.PromptTurns, a.MedianPromptBytes), bytesOrDash(a.PromptTurns, a.P90PromptBytes),
			a.CacheReadTokens, a.CacheWriteTokens, a.CostUSD, fill, a.Acks)
		for s := range a.MeanSectionBytes {
			all[s] = 0
		}
	}
	if len(all) > 0 {
		fmt.Fprintln(tw)
		fmt.Fprintln(tw, "MEAN PROMPT BYTES PER TURN, BY SECTION")
		head := []string{"section"}
		for _, a := range r.Agents {
			head = append(head, string(a.Agent))
		}
		fmt.Fprintln(tw, strings.Join(head, "\t"))
		for _, s := range SectionOrder(all) {
			row := []string{s}
			for _, a := range r.Agents {
				row = append(row, bytesOrDash(a.PromptTurns, a.MeanSectionBytes[s]))
			}
			fmt.Fprintln(tw, strings.Join(row, "\t"))
		}
	}
	fmt.Fprintln(tw)
	fmt.Fprintln(tw, "TASKS")
	fmt.Fprintln(tw, "task\tturns\tcost\twall time\ttitle")
	for _, t := range r.Tasks {
		wall := (time.Duration(t.WallSeconds) * time.Second).String()
		fmt.Fprintf(tw, "%s\t%d\t$%.4f\t%s\t%s\n", t.Task, t.Turns, t.CostUSD, wall, t.Title)
	}
	k := r.KPIs
	fmt.Fprintln(tw)
	fmt.Fprintf(tw, "KPIS (%d tasks, %d turns)\n", k.Tasks, k.Turns)
	fmt.Fprintf(tw, "K1\tmedian prompt bytes per resumed turn\t%s\n", bytesOrDash(k.MedianResumedPromptBytes, k.MedianResumedPromptBytes))
	fmt.Fprintf(tw, "K2\tcache-read tokens per task\t%.0f\n", k.CacheReadTokensPerTask)
	fmt.Fprintf(tw, "K3\tturns per task\t%.1f\n", k.TurnsPerTask)
	fmt.Fprintf(tw, "K4\twasted turns (woken, then nothing to say)\t%d (%.1f%%)\n", k.WastedTurns, 100*k.WastedShare)
	latency := "-"
	if k.LatencySamples > 0 {
		latency = fmt.Sprintf("%.1fs", k.MedianLatencySeconds)
	}
	fmt.Fprintf(tw, "K5\tmedian latency, routed to turn start\t%s\n", latency)
	fmt.Fprintf(tw, "K6\tmalformed replies per 100 turns\t%.1f\n", k.MalformedPer100)
	fmt.Fprintf(tw, "acks\tpure acknowledgements (recorded, woke nobody)\t%d\n", k.Acks)
	batch := "-"
	if k.MeanBatchSize > 0 {
		batch = fmt.Sprintf("%.2f", k.MeanBatchSize)
	}
	fmt.Fprintf(tw, "batch\tmean messages per turn that carried any\t%s\n", batch)
	return tw.Flush()
}

// bytesOrDash prints n, or "-" when there was nothing to measure (count 0).
func bytesOrDash(count, n int) string {
	if count == 0 {
		return "-"
	}
	return fmt.Sprint(n)
}
