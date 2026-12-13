package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

var (
	update = flag.Bool("update", false, "rewrite testdata/budgets.json from this replay")
	dbPath = flag.String("db", "", "replay a task from this database (it is copied first): TestReplayDB")
	dbTask = flag.String("task", "", "the task -db replays")
)

func fixtures(t *testing.T) []*Fixture {
	t.Helper()
	fxs, err := LoadFixtures(filepath.Join("testdata", "fixtures"))
	if err != nil {
		t.Fatal(err)
	}
	if len(fxs) < 4 {
		t.Fatalf("%d fixtures, want the four the design names", len(fxs))
	}
	return fxs
}

func replay(t *testing.T, fx *Fixture, p Policy) *Result {
	t.Helper()
	r, err := Replay(context.Background(), fx, p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestReplay prints, per fixture, the turns and the prompt bytes per
// section with every switch off against every switch on (go test -run
// TestReplay -v), and checks that each fixture plays as it was recorded:
// the task completes and every reply is used.
func TestReplay(t *testing.T) {
	for _, fx := range fixtures(t) {
		off, on := replay(t, fx, Baseline), replay(t, fx, AllOn)
		var b bytes.Buffer
		if err := WriteComparison(&b, off, on); err != nil {
			t.Fatal(err)
		}
		t.Logf("\n%s", b.String())
		if off.State != domain.TaskCompleted || off.UnusedReplies != 0 {
			t.Errorf("%s: %s with %d replies unused; the fixture does not play as recorded",
				fx.Name, off.State, off.UnusedReplies)
		}
		// The switches save prompts and turns; none may leave a task that
		// completed without them standing still, or cost it a turn.
		if on.State != off.State || on.Turns > off.Turns {
			t.Errorf("%s: %s in %d turns with every switch on, %s in %d with none",
				fx.Name, on.State, on.Turns, off.State, off.Turns)
		}
		sum := 0
		for _, n := range off.Sections {
			sum += n
		}
		if sum != off.PromptBytes || off.PromptBytes == 0 {
			t.Errorf("%s: sections add up to %d of %d bytes", fx.Name, sum, off.PromptBytes)
		}
	}
}

// TestReplayDeterministic: the same fixture gives the same numbers twice,
// down to each turn's prompt.
func TestReplayDeterministic(t *testing.T) {
	for _, fx := range fixtures(t) {
		a, b := replay(t, fx, Baseline), replay(t, fx, Baseline)
		if !reflect.DeepEqual(a, b) {
			ja, _ := json.Marshal(a)
			jb, _ := json.Marshal(b)
			t.Errorf("%s replayed differently:\n%s\n%s", fx.Name, ja, jb)
		}
	}
}

// TestReplayTurnsAsRecorded pins what the three-agent fixture exercises:
// the order its turns run in, the turn woken for nothing, and the two
// messages handed over in one turn.
func TestReplayTurnsAsRecorded(t *testing.T) {
	var fx *Fixture
	for _, f := range fixtures(t) {
		if f.Name == "three-agent-deliberation" {
			fx = f
		}
	}
	r := replay(t, fx, Baseline)
	var got []string
	for _, s := range r.PerTurn {
		got = append(got, s.Key()+"/"+s.Mode+"/"+string(rune('0'+s.Messages)))
	}
	want := []string{"opus#1/brief/1", "codex#1/brief/1", "sonnet#1/brief/1", "opus#2/turn/1",
		"sonnet#2/turn/1", "codex#2/turn/1", "opus#3/turn/2"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("turns\n got %v\nwant %v", got, want)
	}
}

// budgetsFile holds, per fixture, each resumed turn's prompt bytes as last
// accepted.
var budgetsFile = filepath.Join("testdata", "budgets.json")

// TestPromptBudget fails when a fixture's resumed turn grows more than 5%
// over its recorded budget. A deliberate change to the prompts updates the
// budgets: go test ./internal/bench -run TestPromptBudget -update.
func TestPromptBudget(t *testing.T) {
	budgets := map[string]map[string]int{}
	if b, err := os.ReadFile(budgetsFile); err == nil {
		if err := json.Unmarshal(b, &budgets); err != nil {
			t.Fatal(err)
		}
	} else if !*update {
		t.Fatal(err)
	}
	fresh := map[string]map[string]int{}
	for _, fx := range fixtures(t) {
		r := replay(t, fx, Baseline)
		fresh[fx.Name] = map[string]int{}
		for _, s := range r.PerTurn {
			if s.Mode != ports.PromptTurn {
				continue
			}
			fresh[fx.Name][s.Key()] = s.Bytes
			budget, ok := budgets[fx.Name][s.Key()]
			switch {
			case *update:
			case !ok:
				t.Errorf("%s %s: no budget; if the new turn is meant, run with -update", fx.Name, s.Key())
			case OverBudget(s.Bytes, budget):
				t.Errorf("%s %s: %d bytes, more than %d%% over its budget of %d", fx.Name, s.Key(), s.Bytes, BudgetSlack, budget)
			}
		}
	}
	if *update {
		b, err := json.MarshalIndent(fresh, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(budgetsFile, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestBudgetSlackIsFivePercent: a turn may grow to its budget plus 5%, and
// not a byte more.
func TestBudgetSlackIsFivePercent(t *testing.T) {
	for _, c := range []struct {
		bytes, budget int
		over          bool
	}{{1000, 1000, false}, {1050, 1000, false}, {1051, 1000, true}, {900, 1000, false}} {
		if got := OverBudget(c.bytes, c.budget); got != c.over {
			t.Errorf("OverBudget(%d, %d) = %v", c.bytes, c.budget, got)
		}
	}
}

// TestReplayDB replays a task from a real database, when given one:
// go test ./internal/bench -run TestReplayDB -v -db <ritam.db> -task TASK-001.
// The database is copied first and never written.
func TestReplayDB(t *testing.T) {
	if *dbPath == "" || *dbTask == "" {
		t.Skip("no -db and -task given")
	}
	fx, err := LoadDB(context.Background(), *dbPath, domain.TaskID(*dbTask))
	if err != nil {
		t.Fatal(err)
	}
	off, on := replay(t, fx, Baseline), replay(t, fx, AllOn)
	var b bytes.Buffer
	if err := WriteComparison(&b, off, on); err != nil {
		t.Fatal(err)
	}
	t.Logf("\n%s", b.String())
}

// TestLoadDB: a task read from a database becomes a fixture: each turn's
// messages one reply, a turn that sent nothing NO_REPLY, and the
// orchestrator's notes left out. The database file is not changed.
func TestLoadDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "made-up.db")
	db, err := storage.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	st := db.Storage()
	ctx := context.Background()
	task := &domain.Task{ID: "TASK-001", Title: "Fix the logout cookie bug", Description: "Made up.",
		AuthorityAgent: "opus", Participants: []domain.AgentID{"opus", "codex"}, State: domain.TaskCompleted}
	if err := st.Tasks.Create(ctx, task); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tick := func(s int) time.Time { return at.Add(time.Duration(s) * time.Second) }
	msgs := []*domain.Message{
		{ID: "MSG-1", FromAgent: domain.HumanAgentID, ToAgent: "opus", Type: domain.MsgTaskAssignment, Content: "Fix it.", Timestamp: tick(0)},
		{ID: "MSG-2", FromAgent: "opus", ToAgent: "codex", Type: domain.MsgImplement, Content: "Clear it with Path=/.", Timestamp: tick(10)},
		{ID: "MSG-3", FromAgent: "codex", ToAgent: "opus", Type: domain.MsgImplementationResult, Content: "Done.", Timestamp: tick(20)},
		{ID: "MSG-4", FromAgent: domain.OrchestratorID, ToAgent: "opus", Type: domain.MsgInformation, Content: "A note.", Timestamp: tick(21),
			Metadata: map[string]string{domain.MetaOrchestrator: "note"}},
		{ID: "MSG-5", FromAgent: "opus", ToAgent: "*", Type: domain.MsgFinalDecision, Content: "Accepted.", Timestamp: tick(40)},
	}
	for _, m := range msgs {
		m.TaskID = task.ID
		if err := st.Messages.Append(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	turns := []*domain.Turn{
		{ID: "TURN-1", AgentID: "opus", StartedAt: tick(1)},
		{ID: "TURN-2", AgentID: "codex", StartedAt: tick(11)},
		{ID: "TURN-3", AgentID: "opus", StartedAt: tick(22)},
		{ID: "TURN-4", AgentID: "opus", StartedAt: tick(30)},
	}
	for _, tr := range turns {
		tr.TaskID = task.ID
		if err := st.Turns.Create(ctx, tr); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	fx, err := LoadDB(ctx, path, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[domain.AgentID][]string{}
	for _, a := range fx.Agents {
		got[a.ID] = a.Replies
	}
	want := map[domain.AgentID][]string{
		"opus": {"@@ORCH type=IMPLEMENT to=codex\nClear it with Path=/.\n", core.NoReply,
			"@@ORCH type=FINAL_DECISION to=*\nAccepted.\n"},
		"codex": {"@@ORCH type=IMPLEMENTATION_RESULT to=opus\nDone.\n"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("replies = %q\nwant %q", got, want)
	}
	if fx.Title != task.Title || fx.Authority != "opus" {
		t.Errorf("fixture = %+v", fx)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the database itself was written; only its copy may be")
	}
}

// TestRepliesWithoutTurnsAreOneEach: a database from before turns were
// recorded gives each message a reply of its own.
func TestRepliesWithoutTurnsAreOneEach(t *testing.T) {
	own := []*domain.Message{
		{Type: domain.MsgAnswer, ToAgent: "opus", Content: "One."},
		{Type: domain.MsgAnswer, ToAgent: "opus", Content: "Two."},
	}
	got := repliesOf(own, nil)
	sort.Strings(got)
	if len(got) != 2 || !strings.Contains(got[0], "One.") || !strings.Contains(got[1], "Two.") {
		t.Errorf("replies = %q", got)
	}
}
