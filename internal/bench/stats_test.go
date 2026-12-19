package bench

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

func ended(s int) *time.Time { e := at(s); return &e }

// statsRecords are two made-up tasks: opus's turns carry prompts of known
// sizes, one of codex's turns is woken for nothing, one is passive and says
// nothing, one is malformed, a message carries a protocol problem, and
// opus's last turn failed before it reported a prompt.
func statsRecords() []TaskRecord {
	task1 := &domain.Task{ID: "TASK-001", Title: "First"}
	task2 := &domain.Task{ID: "TASK-002", Title: "Second"}
	prompt := func(mode string, total int, sections map[string]int) func(*domain.Turn) {
		return func(t *domain.Turn) { t.PromptMode, t.PromptBytes, t.PromptSections = mode, total, sections }
	}
	turn := func(task domain.TaskID, agent domain.AgentID, start, end int, kind domain.ReplyKind, opts ...func(*domain.Turn)) *domain.Turn {
		t := &domain.Turn{TaskID: task, AgentID: agent, StartedAt: at(start), EndedAt: ended(end), ReplyKind: kind}
		for _, o := range opts {
			o(t)
		}
		return t
	}
	return []TaskRecord{
		{
			Task: task1,
			Messages: []*domain.Message{
				{ID: "MSG-1", Timestamp: at(0)},
				{ID: "MSG-2", Timestamp: at(10), Metadata: map[string]string{ports.ProtocolProblemsMetadataKey: "unknown key"}},
				{ID: "MSG-3", Timestamp: at(20)},
			},
			Turns: []*domain.Turn{
				turn("TASK-001", "opus", 2, 9, domain.ReplyMessage, prompt(ports.PromptBrief, 500,
					map[string]int{"rules": 300, "incoming": 200}), func(t *domain.Turn) {
					t.Messages = []domain.MessageID{"MSG-1"}
					t.CostUSD, t.CacheReadTokens, t.CacheWriteTokens = 0.5, 1000, 200
					t.ContextTokens, t.ContextWindow = 50000, 200000
				}),
				turn("TASK-001", "codex", 14, 19, domain.ReplyNone, func(t *domain.Turn) {
					t.Messages = []domain.MessageID{"MSG-2"}
				}),
				turn("TASK-001", "opus", 26, 30, domain.ReplyMessage, prompt(ports.PromptTurn, 1000,
					map[string]int{"rules": 600, "incoming": 400}), func(t *domain.Turn) {
					t.Messages = []domain.MessageID{"MSG-3"}
					t.CacheReadTokens = 3000
					t.ContextTokens, t.ContextWindow = 80000, 200000
				}),
			},
		},
		{
			Task: task2,
			Turns: []*domain.Turn{
				turn("TASK-002", "opus", 100, 160, domain.ReplyMessage, prompt(ports.PromptTurn, 3000,
					map[string]int{"rules": 2400, "incoming": 600})),
				turn("TASK-002", "codex", 110, 120, domain.ReplyNone, func(t *domain.Turn) { t.Passive = true }),
				turn("TASK-002", "codex", 130, 140, domain.ReplyMalformed),
				turn("TASK-002", "opus", 170, 200, domain.ReplyMessage, prompt(ports.PromptTurn, 2000, map[string]int{"rules": 2000})),
				turn("TASK-002", "opus", 205, 210, domain.ReplyFailed),
			},
		},
	}
}

// TestStatsSummarize: the per-agent, per-task and KPI figures over the
// made-up records.
func TestStatsSummarize(t *testing.T) {
	r := Summarize(statsRecords())
	if len(r.Agents) != 2 || r.Agents[0].Agent != "codex" || r.Agents[1].Agent != "opus" {
		t.Fatalf("agents = %+v", r.Agents)
	}
	codex, opus := r.Agents[0], r.Agents[1]
	if codex.Turns != 3 || codex.WakeTurns != 2 || codex.WastedTurns != 1 || codex.PromptTurns != 0 {
		t.Errorf("codex = %+v: 3 turns, 2 woken, 1 wasted (the passive one is not)", codex)
	}
	if opus.Turns != 5 || opus.WakeTurns != 5 || opus.WastedTurns != 0 || opus.PromptTurns != 4 {
		t.Errorf("opus = %+v", opus)
	}
	// Prompts 500, 1000, 2000, 3000: the nearest-rank median is 1000, p90
	// 3000.
	if opus.MedianPromptBytes != 1000 || opus.P90PromptBytes != 3000 {
		t.Errorf("opus median %d p90 %d, want 1000 and 3000", opus.MedianPromptBytes, opus.P90PromptBytes)
	}
	// Over the four turns that reported a prompt, not all five: rules
	// (300+600+2400+2000)/4 = 1325, incoming (200+400+600)/4 = 300.
	if opus.MeanSectionBytes["rules"] != 1325 || opus.MeanSectionBytes["incoming"] != 300 {
		t.Errorf("opus sections = %v", opus.MeanSectionBytes)
	}
	if opus.CacheReadTokens != 4000 || opus.CacheWriteTokens != 200 || opus.CostUSD != 0.5 {
		t.Errorf("opus spend = %+v", opus)
	}
	if opus.MaxContextTokens != 80000 || opus.MaxContextFill != 0.4 {
		t.Errorf("opus context %d (%v), want 80000 (0.4)", opus.MaxContextTokens, opus.MaxContextFill)
	}

	if len(r.Tasks) != 2 || r.Tasks[0].Turns != 3 || r.Tasks[0].WallSeconds != 28 ||
		r.Tasks[1].Turns != 5 || r.Tasks[1].WallSeconds != 110 || r.Tasks[0].CostUSD != 0.5 {
		t.Errorf("tasks = %+v", r.Tasks)
	}

	k := r.KPIs
	if k.Tasks != 2 || k.Turns != 8 || k.TurnsPerTask != 4 {
		t.Errorf("K3: %+v", k)
	}
	// The resumed turns are 1000, 3000 and 2000: the median is 2000. The
	// brief, 500, is not one of them.
	if k.MedianResumedPromptBytes != 2000 {
		t.Errorf("K1 = %d, want 2000", k.MedianResumedPromptBytes)
	}
	if k.CacheReadTokensPerTask != 2000 {
		t.Errorf("K2 = %v, want 4000 over 2 tasks", k.CacheReadTokensPerTask)
	}
	if k.WastedTurns != 1 || k.WastedShare != 0.125 {
		t.Errorf("K4 = %d (%v), want 1 of 8", k.WastedTurns, k.WastedShare)
	}
	// Latencies 2s, 4s and 6s: the median is 4s.
	if k.LatencySamples != 3 || k.MedianLatencySeconds != 4 {
		t.Errorf("K5 = %vs over %d", k.MedianLatencySeconds, k.LatencySamples)
	}
	// One malformed turn and one protocol problem in 8 turns.
	if k.MalformedPer100 != 25 {
		t.Errorf("K6 = %v, want 25", k.MalformedPer100)
	}
}

// TestPercentileIsNearestRank: the smallest value with at least p percent
// at or below it, whatever order the values come in.
func TestPercentileIsNearestRank(t *testing.T) {
	ten := []int{10, 9, 8, 7, 6, 5, 4, 3, 2, 1}
	for _, c := range []struct {
		values []int
		p      int
		want   int
	}{
		{nil, 50, 0},
		{[]int{7}, 50, 7},
		{[]int{7}, 90, 7},
		{[]int{1, 2}, 50, 1},
		{[]int{3, 1, 2}, 50, 2},
		{ten, 50, 5},
		{ten, 90, 9},
		{ten, 91, 10},
		{ten, 100, 10},
	} {
		if got := Percentile(c.values, c.p); got != c.want {
			t.Errorf("Percentile(%v, %d) = %d, want %d", c.values, c.p, got, c.want)
		}
	}
	if ten[0] != 10 {
		t.Error("Percentile sorted its caller's slice")
	}
}

// TestStatsTextNamesEveryFigure: the printed report has each table and
// each KPI, and prints a dash where there was nothing to measure.
func TestStatsTextNamesEveryFigure(t *testing.T) {
	var b bytes.Buffer
	if err := Summarize(statsRecords()).WriteText(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"AGENTS", "MEAN PROMPT BYTES PER TURN, BY SECTION", "TASKS",
		"KPIS (2 tasks, 8 turns)", "K1", "K2", "K3", "K4", "K5", "K6", "80000 (40%)", "TASK-002",
		"1 (12.5%)", "4.0s", "25.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	var codexLine string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "codex ") {
			codexLine = l
			break
		}
	}
	if f := strings.Fields(codexLine); len(f) < 6 || f[4] != "-" || f[5] != "-" {
		t.Errorf("codex reported no prompt; its prompt columns are dashes: %q", codexLine)
	}
}

// TestStatsLoadFilters: -task reads one task, -since drops older turns and
// a task left with none.
func TestStatsLoadFilters(t *testing.T) {
	st := storage.NewInMemory()
	ctx := context.Background()
	for _, rec := range statsRecords() {
		if err := st.Tasks.Create(ctx, rec.Task); err != nil {
			t.Fatal(err)
		}
		for i, tr := range rec.Turns {
			tr.ID = domain.TurnID(string(rec.Task.ID) + "-" + string(rune('a'+i)))
			if err := st.Turns.Create(ctx, tr); err != nil {
				t.Fatal(err)
			}
		}
	}
	all, err := Load(ctx, *st, Filter{})
	if err != nil || len(all) != 2 {
		t.Fatalf("all = %d tasks, %v", len(all), err)
	}
	one, err := Load(ctx, *st, Filter{Task: "TASK-002"})
	if err != nil || len(one) != 1 || one[0].Task.ID != "TASK-002" || len(one[0].Turns) != 5 {
		t.Fatalf("one = %+v, %v", one, err)
	}
	late, err := Load(ctx, *st, Filter{Since: at(120)})
	if err != nil || len(late) != 1 || len(late[0].Turns) != 3 {
		t.Fatalf("since = %+v, %v", late, err)
	}
	if _, err := Load(ctx, *st, Filter{Task: "TASK-404"}); err == nil {
		t.Error("an unknown task is an error")
	}
}

// TestStatsCountsAcks: the pure acknowledgements recorded are counted per
// sender and in all, from the filter's time on, and printed.
func TestStatsCountsAcks(t *testing.T) {
	records := statsRecords()
	ack := map[string]string{domain.MetaAck: "true"}
	records[0].Messages = append(records[0].Messages,
		&domain.Message{ID: "MSG-4", FromAgent: "codex", Timestamp: at(21), Metadata: ack},
		&domain.Message{ID: "MSG-5", FromAgent: "codex", Timestamp: at(22), Metadata: ack},
		&domain.Message{ID: "MSG-6", FromAgent: "opus", Timestamp: at(23), Metadata: ack},
		&domain.Message{ID: "MSG-7", FromAgent: "opus", Timestamp: at(24), Metadata: map[string]string{domain.MetaAck: "false"}})
	r := Summarize(records)
	if r.KPIs.Acks != 3 || r.Agents[0].Acks != 2 || r.Agents[1].Acks != 1 {
		t.Errorf("acks %d, codex %d, opus %d; want 3, 2, 1", r.KPIs.Acks, r.Agents[0].Acks, r.Agents[1].Acks)
	}
	var b bytes.Buffer
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "pure acknowledgements (recorded, woke nobody)  3") {
		t.Errorf("the report does not print the acknowledgements:\n%s", b.String())
	}
	records[0].Since = at(22)
	if r := Summarize(records); r.KPIs.Acks != 2 {
		t.Errorf("from 22s on, %d acknowledgements; want 2", r.KPIs.Acks)
	}
}

// TestStatsMeanBatchSize: the mean messages per turn is over the turns
// that carried any, and the report prints it, or a dash with none.
func TestStatsMeanBatchSize(t *testing.T) {
	records := statsRecords()
	// opus's first and third turns and codex's first carry one message
	// each; one more turn carries three.
	records[1].Turns[0].Messages = []domain.MessageID{"MSG-7", "MSG-8", "MSG-9"}
	r := Summarize(records)
	if r.KPIs.MeanBatchSize != 1.5 {
		t.Errorf("mean batch size %v, want 6 messages over 4 turns, 1.5", r.KPIs.MeanBatchSize)
	}
	batchLine := func(r Report) string {
		var b bytes.Buffer
		if err := r.WriteText(&b); err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(b.String(), "\n") {
			if strings.HasPrefix(l, "batch ") {
				return strings.Join(strings.Fields(l), " ")
			}
		}
		return ""
	}
	if got := batchLine(r); got != "batch mean messages per turn that carried any 1.50" {
		t.Errorf("batch line %q", got)
	}
	none := Summarize([]TaskRecord{{Task: records[1].Task, Turns: records[1].Turns[1:]}})
	if got := batchLine(none); none.KPIs.MeanBatchSize != 0 || got != "batch mean messages per turn that carried any -" {
		t.Errorf("no turn carried a message: %v, %q", none.KPIs.MeanBatchSize, got)
	}
}
