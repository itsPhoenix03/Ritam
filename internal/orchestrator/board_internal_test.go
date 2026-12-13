package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// boardGateway records what each agent is handed; none of its agents runs,
// so every one is shown as stopped.
type boardGateway struct {
	mu   sync.Mutex
	sent []domain.Message
}

func (g *boardGateway) StartFor(context.Context, domain.TaskID, domain.AgentID) error { return nil }
func (g *boardGateway) StopFor(context.Context, domain.TaskID, domain.AgentID) error  { return nil }
func (g *boardGateway) Send(_ context.Context, _ *domain.Task, m domain.Message) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sent = append(g.sent, m)
	return nil
}

// count is how many turns were handed over, and at the i-th of them.
func (g *boardGateway) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.sent)
}

func (g *boardGateway) at(i int) domain.Message {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sent[i]
}
func (g *boardGateway) SendTask(ctx context.Context, t *domain.Task, m domain.Message) error {
	return g.Send(ctx, t, m)
}
func (g *boardGateway) AdapterFor(domain.TaskID, domain.AgentID) (ports.AgentAdapter, bool) {
	return nil, false
}
func (g *boardGateway) Statuses() []domain.Agent                                        { return nil }
func (g *boardGateway) ReportOutboundFor(domain.TaskID, domain.AgentID, ports.Outbound) {}

// boardRig is a running task's inbox with three agents, handing turns over
// as flush does and ending them as the run loop would.
type boardRig struct {
	t    *testing.T
	o    *Orchestrator
	gw   *boardGateway
	task *domain.Task
	ib   *taskInbox
	// history is the task's messages, and ledger the requests in them.
	history []*domain.Message
	ledger  []domain.Request
}

func newBoardRig(t *testing.T, comm Communication) *boardRig {
	t.Helper()
	gw := &boardGateway{}
	o := New(Deps{Storage: *storage.NewInMemory(), Agents: gw, Communication: comm})
	task := &domain.Task{ID: "TASK-1", AuthorityAgent: "opus", Participants: []domain.AgentID{"opus", "codex", "sonnet"},
		AgentUsage: map[domain.AgentID]domain.AgentUsage{}}
	o.openInbox(task.ID)
	return &boardRig{t: t, o: o, gw: gw, task: task, ib: o.inbox(task.ID)}
}

// hand hands agent a turn as flush does, and returns what it was sent.
func (r *boardRig) hand(agent domain.AgentID) domain.Message {
	r.t.Helper()
	board := r.o.boardFor(r.task, r.ledger, r.ib, agent)
	m := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "opus", ToAgent: agent,
		Type: domain.MsgInformation, Content: "carry on", Timestamp: time.Now()}
	n := r.gw.count()
	r.o.deliverInbox(context.Background(), r.task, nil, agent, []*domain.Message{m}, board, false)
	if r.gw.count() != n+1 {
		r.t.Fatalf("%s was handed %d turns, want 1", agent, r.gw.count()-n)
	}
	return r.gw.at(n)
}

// complete ends agent's turn with its usage report, its prompt rendered in
// mode.
func (r *boardRig) complete(agent domain.AgentID, mode string) {
	r.o.turnUsage(context.Background(), r.task.ID, agent, ports.Usage{InputTokens: 1,
		Prompt: &ports.PromptStats{Mode: mode}})
}

// turn hands agent a turn and completes it as a resumed one.
func (r *boardRig) turn(agent domain.AgentID) domain.Message {
	m := r.hand(agent)
	r.complete(agent, ports.PromptTurn)
	return m
}

// spend changes what agent has spent, which changes its roster row.
func (r *boardRig) spend(agent domain.AgentID, usd float64) {
	r.task.AgentUsage[agent] = domain.AgentUsage{Turns: 1, CostUSD: usd}
}

// ask opens a request from one agent to another.
func (r *boardRig) ask(from, to domain.AgentID, typ domain.MessageType) *domain.Message {
	m := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: from, ToAgent: to, Type: typ,
		Content: "please", Timestamp: time.Now(), RequiresResponse: true}
	r.history = append(r.history, m)
	r.ledger = domain.BuildLedger(r.history)
	return m
}

// answer closes the request q.
func (r *boardRig) answer(q *domain.Message) {
	m := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: q.ToAgent, ToAgent: q.FromAgent,
		Type: domain.MsgAnswer, Content: "done", Timestamp: time.Now(), InReplyTo: q.ID}
	r.history = append(r.history, m)
	r.ledger = domain.BuildLedger(r.history)
}

func full(m domain.Message) bool    { return m.Metadata[ports.TeamDeltaMetadataKey] == "" }
func board(m domain.Message) string { return steadyAges(m.Metadata[ports.TeamDeltaMetadataKey]) }

// boardAges matches the ages a board gives requests ("2m)").
var boardAges = regexp.MustCompile(`\b\d+[smh]\)`)

// steadyAges sets every age on a board to 0s, so that a slow run, where a
// request is a second old, reads the same.
func steadyAges(s string) string { return boardAges.ReplaceAllString(s, "0s)") }

// TestBoardFullFirstThenDelta: an agent's first board is the full one, and
// once that turn is seen to complete, the next carries only what changed,
// with the full board beside it for a prompt that opens a session.
func TestBoardFullFirstThenDelta(t *testing.T) {
	r := newBoardRig(t, Communication{DeltaBoard: true})
	first := r.turn("codex")
	if !full(first) || first.Metadata[ports.TeamMetadataKey] == "" {
		t.Fatalf("the first board is not the full one: %v", first.Metadata)
	}
	r.spend("opus", 0.41)
	second := r.turn("codex")
	changes := board(second)
	if !strings.HasPrefix(changes, ports.TeamChangesHeading+"\n") || !strings.Contains(changes, "opus ") ||
		strings.Contains(changes, "\nsonnet ") || !strings.Contains(changes, "(unchanged: codex stopped, sonnet stopped)") {
		t.Errorf("the second board is not opus's change:\n%s", changes)
	}
	if second.Metadata[ports.TeamMetadataKey] != r.o.teamBoard(r.task, r.ledger, r.ib, "codex") {
		t.Errorf("the full board does not travel beside the changes:\n%s", second.Metadata[ports.TeamMetadataKey])
	}
}

// TestBoardNoChangesOneLine: with nothing changed since the agent's last
// board, the board is one line.
func TestBoardNoChangesOneLine(t *testing.T) {
	r := newBoardRig(t, Communication{DeltaBoard: true})
	r.ask("opus", "codex", domain.MsgImplement)
	r.turn("sonnet")
	if got := board(r.turn("sonnet")); got != ports.TeamNoChanges {
		t.Errorf("an unchanged board is %q, want %q", got, ports.TeamNoChanges)
	}
}

// TestBoardAgesAreNotChanges: a request that only grew older is not a
// change, so the board stays one line.
func TestBoardAgesAreNotChanges(t *testing.T) {
	r := newBoardRig(t, Communication{DeltaBoard: true})
	q := r.ask("opus", "codex", domain.MsgImplement)
	r.turn("sonnet")
	q.Timestamp = q.Timestamp.Add(-3 * time.Minute)
	r.ledger = domain.BuildLedger(r.history)
	if got := board(r.turn("sonnet")); got != ports.TeamNoChanges {
		t.Errorf("an older request is shown as a change: %q", got)
	}
}

// TestBoardFullEveryN: the full board is sent again once boardFullEvery
// deliveries have passed, the full one included; 1 sends it every time.
func TestBoardFullEveryN(t *testing.T) {
	for _, every := range []int{1, 2, 3, 10} {
		r := newBoardRig(t, Communication{DeltaBoard: true, BoardFullEvery: every})
		for i := range 2*every + 1 {
			want := i%every == 0
			if got := full(r.turn("codex")); got != want {
				t.Errorf("every %d: delivery %d full %v, want %v", every, i+1, got, want)
			}
		}
	}
	r := newBoardRig(t, Communication{DeltaBoard: true})
	for i := range 21 {
		if got, want := full(r.turn("codex")), i%defaultBoardFullEvery == 0; got != want {
			t.Errorf("unset: delivery %d full %v, want %v", i+1, got, want)
		}
	}
}

// TestBoardQuietTurnsCount: a turn the quiescence rule starts carries a
// board like any other and counts towards the next full one.
func TestBoardQuietTurnsCount(t *testing.T) {
	r := newBoardRig(t, Communication{DeltaBoard: true, BoardFullEvery: 2})
	r.turn("codex")
	board := r.o.boardFor(r.task, r.ledger, r.ib, "codex")
	m := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "opus", ToAgent: "codex",
		Type: domain.MsgInformation, Content: "fyi", Timestamp: time.Now()}
	r.o.deliverInbox(context.Background(), r.task, nil, "codex", []*domain.Message{m}, board, true)
	if full(r.gw.at(r.gw.count() - 1)) {
		t.Fatal("the quiet turn did not carry the changes")
	}
	r.complete("codex", ports.PromptTurn)
	if !full(r.turn("codex")) {
		t.Error("the quiet turn was not counted: the third board is not full")
	}
}

// TestBoardFullAfterSessionChange: a turn whose prompt opened a session,
// new or rebuilt, showed the full board whatever was attached, so the
// count towards the next full board starts again from it; a turn that
// resumed the session did not.
func TestBoardFullAfterSessionChange(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		thirdFull bool
	}{
		{ports.PromptBrief, false},
		{ports.PromptRebuilt, false},
		{ports.PromptTurn, true},
		{"", true}, // an adapter that says nothing of its prompt
	} {
		r := newBoardRig(t, Communication{DeltaBoard: true, BoardFullEvery: 2})
		r.turn("codex")
		if full(r.hand("codex")) {
			t.Fatal("the second board is full")
		}
		r.complete("codex", tc.mode)
		if got := full(r.turn("codex")); got != tc.thirdFull {
			t.Errorf("after a %q prompt the third board is full %v, want %v", tc.mode, got, tc.thirdFull)
		}
	}
}

// TestBoardChangesShowWhatChanged: a row that changed, a row that went
// away, and a line of waiting or owing that opened or closed each appear,
// and nothing that stayed the same does.
func TestBoardChangesShowWhatChanged(t *testing.T) {
	r := newBoardRig(t, Communication{DeltaBoard: true})
	r.task.Participants = append(r.task.Participants, "scout")
	old := r.ask("opus", "sonnet", domain.MsgQuestion)
	r.turn("codex")

	r.spend("sonnet", 0.08)
	r.answer(old)
	r.ask("opus", "codex", domain.MsgImplement)
	r.task.Participants = r.task.Participants[:3]
	got := board(r.turn("codex"))
	for _, want := range []string{
		"id      role        spent", // the column that changed, with its name
		"sonnet  supporting  $0.08",
		"- scout: no longer on the team",
		"- opus: waiting on codex (IMPLEMENT, 0s)",
		"- codex: owes opus a reply (IMPLEMENT, 0s)",
		"(unchanged: opus stopped, codex stopped)",
		// Its question answered, sonnet owes nothing any more.
		"- sonnet: no unread messages, waiting on nobody, owes nothing",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "\nopus ") || strings.Contains(got, "codex (you)") || strings.Count(got, "scout") != 1 {
		t.Errorf("an unchanged row is shown:\n%s", got)
	}

	// Now opus's request to codex closes: both lines go away.
	r.answer(r.history[len(r.history)-1])
	got = board(r.turn("codex"))
	for _, want := range []string{
		"- opus: no unread messages, waiting on nobody, owes nothing",
		"- codex: no unread messages, waiting on nobody, owes nothing",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}

	// The human waits on opus, then no longer.
	h := r.ask(domain.HumanAgentID, "opus", domain.MsgQuestion)
	if got := board(r.turn("codex")); !strings.Contains(got, "- human: waiting on opus (0s)") ||
		!strings.Contains(got, "- opus: owes human a reply (QUESTION, 0s)") {
		t.Errorf("the human's question is not shown:\n%s", got)
	}
	r.answer(h)
	if got := board(r.turn("codex")); !strings.Contains(got, "- human: waiting on nobody") {
		t.Errorf("the human's answered question is not shown closed:\n%s", got)
	}

	// Unread messages that come and go are changes too.
	r.ib.add("sonnet", &domain.Message{ID: domain.NewMessageID()})
	if got := board(r.turn("codex")); !strings.Contains(got, "- sonnet: 1 unread") {
		t.Errorf("an unread message is not shown:\n%s", got)
	}
	r.ib.mu.Lock()
	delete(r.ib.pending, "sonnet")
	r.ib.mu.Unlock()
	if got := board(r.turn("codex")); !strings.Contains(got, "- sonnet: no unread messages") {
		t.Errorf("a read message is not shown:\n%s", got)
	}
}

// TestBoardChangedColumnShownWhenAllAgree: a cell that changed is shown
// even when the column it is in is now the same for everyone, which the
// full board leaves out.
func TestBoardChangedColumnShownWhenAllAgree(t *testing.T) {
	r := newBoardRig(t, Communication{DeltaBoard: true})
	r.spend("opus", 0.10)
	r.turn("codex")
	r.spend("codex", 0.10)
	r.spend("sonnet", 0.10)
	got := board(r.turn("codex"))
	if !strings.Contains(got, "codex (you)  supporting  $0.10") || !strings.Contains(got, "sonnet       supporting  $0.10") {
		t.Errorf("the spending that changed is not shown:\n%s", got)
	}
	if strings.Contains(r.o.teamBoard(r.task, r.ledger, r.ib, "codex"), "$0.10") {
		t.Fatal("the full board shows a column everyone agrees on; the test no longer tests anything")
	}
}

// TestBoardNotSeenUnlessCompleted: the board of a turn that failed, was
// killed, or ended without its usage report yet is not taken as read, and
// the next board is the full one. A report that comes late still counts.
func TestBoardNotSeenUnlessCompleted(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		end  func(r *boardRig)
		full bool
	}{
		{"completed", func(r *boardRig) { r.complete("codex", ports.PromptTurn) }, false},
		{"failed", func(r *boardRig) { r.o.turnFailure(ctx, r.task.ID, "codex", domain.FailureCrash) }, true},
		{"killed", func(r *boardRig) { r.o.turnFailure(ctx, r.task.ID, "codex", domain.FailureCancelled) }, true},
		{"malformed", func(r *boardRig) { r.o.turnFailure(ctx, r.task.ID, "codex", domain.FailureMalformed) }, true},
		{"stopped with the run", func(r *boardRig) { r.o.killTurns(ctx, r.task.ID) }, true},
		{"seen idle, report to come", func(r *boardRig) { r.o.closeIdleTurns(ctx, r.task.ID, r.ib) }, true},
		{"seen idle, report came", func(r *boardRig) {
			r.o.closeIdleTurns(ctx, r.task.ID, r.ib)
			r.complete("codex", ports.PromptTurn)
		}, false},
		{"seen idle, then failed", func(r *boardRig) {
			r.o.closeIdleTurns(ctx, r.task.ID, r.ib)
			r.o.turnFailure(ctx, r.task.ID, "codex", domain.FailureOverloaded)
			r.complete("codex", ports.PromptTurn)
		}, true},
		{"still running", func(*boardRig) {}, true},
	} {
		r := newBoardRig(t, Communication{DeltaBoard: true})
		r.turn("codex") // codex holds a board, and reports usage
		if full(r.hand("codex")) {
			t.Fatalf("%s: the second board is full", tc.name)
		}
		tc.end(r)
		if got := full(r.hand("codex")); got != tc.full {
			t.Errorf("%s: the next board is full %v, want %v", tc.name, got, tc.full)
		}
	}
}

// TestBoardRetryNotSeen: a retry, which re-sends a failed turn as it was,
// carries no board to remember, and the turn after it gets the full board.
func TestBoardRetryNotSeen(t *testing.T) {
	ctx := context.Background()
	r := newBoardRig(t, Communication{DeltaBoard: true})
	r.turn("codex")
	r.hand("codex")
	ft := r.o.turnFailure(ctx, r.task.ID, "codex", domain.FailureCrash)
	if err := r.o.sendTurn(ctx, r.task, "codex", ft.msg, ft.msg, ft.carried, false, nil); err != nil {
		t.Fatal(err)
	}
	r.complete("codex", ports.PromptTurn)
	if !full(r.hand("codex")) {
		t.Error("after a retry the board is not the full one")
	}
}

// TestBoardRetryShowsTheFullBoard: the retry of a failed turn that carried
// what changed shows the full board instead: whether the failed turn
// reached the agent is not known, so neither is the board it holds.
func TestBoardRetryShowsTheFullBoard(t *testing.T) {
	ctx := context.Background()
	r := newBoardRig(t, Communication{DeltaBoard: true})
	if err := r.o.storage.Tasks.Create(ctx, r.task); err != nil {
		t.Fatal(err)
	}
	r.turn("codex")
	r.spend("opus", 0.3)
	if full(r.hand("codex")) {
		t.Fatal("the second board is full")
	}
	n := r.gw.count()
	ft := r.o.turnFailure(ctx, r.task.ID, "codex", domain.FailureOverloaded)
	r.o.retryTurn(ctx, r.task, "codex", &domain.AgentFailure{Kind: domain.FailureOverloaded}, ft, 1, 3, 0, "try again")
	deadline := time.Now().Add(10 * time.Second)
	for r.gw.count() == n {
		if time.Now().After(deadline) {
			t.Fatal("the retry was never sent")
		}
		time.Sleep(5 * time.Millisecond)
	}
	retry := r.gw.at(n)
	if !full(retry) || retry.Metadata[ports.TeamMetadataKey] == "" || !strings.Contains(retry.Content, "try again") {
		t.Errorf("the retry does not show the full board: %v", retry.Metadata)
	}
}

// TestBoardEarlierTurnDoesNotDecide: a late report of an agent's earlier
// turn does not restore the board it carried once a later turn is out.
func TestBoardEarlierTurnDoesNotDecide(t *testing.T) {
	ctx := context.Background()
	r := newBoardRig(t, Communication{DeltaBoard: true})
	r.turn("codex")
	r.hand("codex")
	r.o.closeIdleTurns(ctx, r.task.ID, r.ib) // seen idle; its report is late
	r.spend("opus", 0.5)
	r.hand("codex") // full, as the first is not settled
	r.complete("codex", ports.PromptTurn)
	if full(r.hand("codex")) == false {
		t.Error("the earlier turn's late report made its board the one held")
	}
}

// TestBoardMemoryPerRecipient: each agent's board is its own: one agent's
// turns never move what another is shown.
func TestBoardMemoryPerRecipient(t *testing.T) {
	ctx := context.Background()
	r := newBoardRig(t, Communication{DeltaBoard: true, BoardFullEvery: 3})
	r.turn("codex")
	if !full(r.turn("sonnet")) {
		t.Fatal("sonnet's first board is not full")
	}
	r.turn("sonnet")
	r.hand("sonnet")
	r.o.turnFailure(ctx, r.task.ID, "sonnet", domain.FailureCrash)
	r.spend("opus", 1)
	// Neither sonnet's turns nor its failure moved codex: its second board
	// is the changes since its first, and its third too.
	if got := board(r.turn("codex")); !strings.Contains(got, "opus") {
		t.Errorf("codex's second board is not opus's change:\n%s", got)
	}
	if full(r.turn("codex")) {
		t.Error("codex's third board is full: another agent's turns counted")
	}
	if !full(r.turn("sonnet")) {
		t.Error("sonnet's board after its failed turn is not full")
	}
}

// TestBoardOffIsTodaysBoard: with delta boards off every delivery carries
// the full board as before, word for word, and nothing is remembered.
func TestBoardOffIsTodaysBoard(t *testing.T) {
	r := newBoardRig(t, Communication{})
	r.spend("opus", 0.42)
	r.ask("opus", "codex", domain.MsgImplement)
	r.ask(domain.HumanAgentID, "opus", domain.MsgQuestion)
	r.ib.add("sonnet", &domain.Message{ID: domain.NewMessageID()})
	for i := range 3 {
		m := r.turn("codex")
		if _, ok := m.Metadata[ports.TeamDeltaMetadataKey]; ok {
			t.Fatalf("delivery %d carries changes", i+1)
		}
		checkBoardGolden(t, "board_full", steadyAges(m.Metadata[ports.TeamMetadataKey]))
	}
	if len(r.ib.boards) != 0 || len(r.ib.boardTurn) != 0 {
		t.Errorf("boards remembered with the switch off: %v %v", r.ib.boards, r.ib.boardTurn)
	}
}

// checkBoardGolden compares a board with testdata/<name>.golden, which
// RITAM_UPDATE_GOLDEN=1 rewrites.
func checkBoardGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if os.Getenv("RITAM_UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.ReplaceAll(string(raw), "\r\n", "\n"); got != want {
		t.Errorf("the board differs from %s:\n got: %q\nwant: %q", path, got, want)
	}
}
