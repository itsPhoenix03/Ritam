package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"ritam/internal/agents/claude"
	"ritam/internal/agents/codex"
	"ritam/internal/agents/core"
	"ritam/internal/agents/fake"
	"ritam/internal/decisions"
	"ritam/internal/domain"
	"ritam/internal/knowledge"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// Fixture is a recorded task to replay: the task as the human set it, and
// what each agent replied, turn by turn, in order.
type Fixture struct {
	Name string `json:"name"`
	// About says what the fixture exercises, for whoever reads it.
	About       string         `json:"about"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Authority   domain.AgentID `json:"authority"`
	Agents      []FixtureAgent `json:"agents"`
}

// FixtureAgent is one participant and its recorded replies: raw reply text
// with @@ORCH headers, as a CLI returns it, or NO_REPLY.
type FixtureAgent struct {
	ID      domain.AgentID   `json:"id"`
	Kind    domain.AgentKind `json:"kind"`
	Model   string           `json:"model"`
	Writes  bool             `json:"writes"`
	Replies []string         `json:"replies"`
}

// LoadFixture reads a fixture file.
func LoadFixture(path string) (*Fixture, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fx Fixture
	if err := json.Unmarshal(b, &fx); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if fx.Name == "" || fx.Authority == "" || len(fx.Agents) == 0 {
		return nil, fmt.Errorf("%s: a fixture needs a name, an authority and its agents", path)
	}
	return &fx, nil
}

// LoadFixtures reads every *.json fixture in dir, sorted by name.
func LoadFixtures(dir string) ([]*Fixture, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	var out []*Fixture
	for _, p := range paths {
		fx, err := LoadFixture(p)
		if err != nil {
			return nil, err
		}
		out = append(out, fx)
	}
	return out, nil
}

// Policy is the configuration a replay runs under: the switches the
// communication changes add, each off in Baseline and on in AllOn. A change
// that adds a switch adds it here and applies it in Replay.
type Policy struct {
	Name          string
	Communication orchestrator.Communication
}

// Baseline is every switch off: the behaviour before any of them.
var Baseline = Policy{Name: "all switches off"}

// AllOn is every switch on, as the settings have them by default. The
// settle window is off by default, and stays off here.
var AllOn = Policy{Name: "all switches on", Communication: orchestrator.Communication{ShortIDs: true,
	Passive: true, Recap: orchestrator.RecapV2, DeltaBoard: true, DropAcks: true, BatchBoundary: 2 * time.Second,
	KnowledgeDedup: true, KnowledgeBytes: 1500, KnowledgeRanking: true}}

// Result is what one replay measured.
type Result struct {
	Fixture string           `json:"fixture"`
	Policy  string           `json:"policy"`
	State   domain.TaskState `json:"state"`
	Turns   int              `json:"turns"`
	// Deliveries are the messages the turns carried.
	Deliveries  int            `json:"deliveries"`
	PromptBytes int            `json:"promptBytes"`
	Sections    map[string]int `json:"sections"`
	// MedianResumedBytes is K1 over the replay's resumed turns.
	MedianResumedBytes int `json:"medianResumedBytes"`
	// EstimatedTokens is PromptBytes at 3.9 bytes a token; the benchmark has
	// no tokenizer.
	EstimatedTokens int `json:"estimatedTokens"`
	// UnusedReplies are recorded replies no turn asked for.
	UnusedReplies int        `json:"unusedReplies"`
	PerTurn       []TurnSize `json:"perTurn"`
}

// TurnSize is one turn's prompt: the agent's N-th turn.
type TurnSize struct {
	Agent    domain.AgentID `json:"agent"`
	N        int            `json:"n"`
	Mode     string         `json:"mode"`
	Bytes    int            `json:"bytes"`
	Messages int            `json:"messages"`
}

// Key names the turn in budgets.json.
func (s TurnSize) Key() string { return fmt.Sprintf("%s#%d", s.Agent, s.N) }

// BudgetSlack is how many percent a resumed turn's prompt may grow over its
// recorded budget before the budget test fails.
const BudgetSlack = 5

// OverBudget reports whether a prompt of bytes is more than BudgetSlack
// percent over budget.
func OverBudget(bytes, budget int) bool { return bytes*100 > budget*(100+BudgetSlack) }

// EstimateTokens converts prompt bytes to tokens at 3.9 bytes a token, the
// ratio the communication design's cost model uses.
func EstimateTokens(bytes int) int { return int(math.Round(float64(bytes) / 3.9)) }

// replayTimeout bounds one replay; a fixture that never settles is a
// broken fixture, not a reason to hang the tests.
const replayTimeout = 60 * time.Second

// quietFor is how long nothing may be left to run before a replay that has
// not ended its task is ended: longer than the orchestrator's dispatch
// interval, so a delivery it is about to hand over is not cut off.
const quietFor = 600 * time.Millisecond

// The limits a replay runs under: high enough that no checkpoint, stall or
// ceiling interrupts a recorded task, since the recording has none of the
// human's replies to them.
var replayLimits = domain.TaskLimits{MaxDeliberationRounds: 10000, MaxMessages: 100000, MaxDuration: time.Hour}

// Replay runs fx through a real orchestrator on an in-memory store, under p.
// Each agent's turn renders the prompt the agent would be sent, as its
// adapter does, and answers with the agent's next recorded reply. A turn
// the policy no longer starts leaves its reply for the agent's next turn.
//
// Turns run one at a time, in the order they are handed over (see baton),
// so the same fixture gives the same numbers every time.
func Replay(ctx context.Context, fx *Fixture, p Policy) (*Result, error) {
	store := storage.NewInMemory()
	b := newBaton()
	gw := &gateway{agents: map[domain.AgentID]*replayAgent{}}
	var participants []domain.AgentID
	for _, fa := range fx.Agents {
		gw.agents[fa.ID] = newReplayAgent(fa, fx.Authority, b)
		participants = append(participants, fa.ID)
	}
	orch := orchestrator.New(orchestrator.Deps{
		Storage:            *store,
		Agents:             gw,
		Knowledge:          knowledge.New(store.Knowledge),
		Decisions:          decisions.New(store.Decisions),
		Limits:             replayLimits,
		MaxConcurrentTasks: 1,
		IdleTimeout:        replayTimeout,
		Communication:      p.Communication,
	})
	// The usage report is the last thing a turn sends, and the
	// orchestrator takes it in on its run loop just before it hands out
	// what waits: that is when the next turn may run.
	unsubscribe := orch.Events.Subscribe(func(e domain.Event) {
		if e.Type == domain.EvtAgentUsage {
			b.settle(e.AgentID)
		}
	})
	defer unsubscribe()

	task, err := orch.CreateTask(ctx, ports.CreateTaskInput{
		Title: fx.Title, Description: fx.Description, Authority: fx.Authority, Participants: participants,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", fx.Name, err)
	}
	runCtx, cancel := context.WithTimeout(ctx, replayTimeout)
	defer cancel()
	quiet := make(chan struct{})
	go func() {
		defer close(quiet)
		b.untilQuiet(runCtx, quietFor)
		cancel()
	}()
	runErr := orch.RunTask(runCtx, task.ID)
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	cancel()
	<-quiet
	b.close()
	for _, a := range gw.agents {
		_ = a.Stop(context.Background())
	}
	if timedOut {
		return nil, fmt.Errorf("%s: the replay did not settle within %s", fx.Name, replayTimeout)
	}
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		return nil, fmt.Errorf("%s: %w", fx.Name, runErr)
	}

	final, err := orch.Tasks.Get(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	turns, err := store.Turns.ListByTask(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	r := &Result{Fixture: fx.Name, Policy: p.Name, State: final.State, Sections: map[string]int{}}
	n := map[domain.AgentID]int{}
	var resumed []int
	for _, t := range turns {
		n[t.AgentID]++
		r.Turns++
		r.Deliveries += len(t.Messages)
		r.PromptBytes += t.PromptBytes
		for s, b := range t.PromptSections {
			r.Sections[s] += b
		}
		if t.PromptMode == ports.PromptTurn {
			resumed = append(resumed, t.PromptBytes)
		}
		r.PerTurn = append(r.PerTurn, TurnSize{Agent: t.AgentID, N: n[t.AgentID], Mode: t.PromptMode,
			Bytes: t.PromptBytes, Messages: len(t.Messages)})
	}
	r.MedianResumedBytes = Percentile(resumed, 50)
	r.EstimatedTokens = EstimateTokens(r.PromptBytes)
	for _, a := range gw.agents {
		r.UnusedReplies += a.unused()
	}
	return r, nil
}

// WriteComparison prints two replays of one fixture side by side.
func WriteComparison(w io.Writer, a, b *Result) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "%s\t%s\t%s\t\n", a.Fixture, a.Policy, b.Policy)
	row := func(name string, x, y any) { fmt.Fprintf(tw, "%s\t%v\t%v\t\n", name, x, y) }
	row("final state", a.State, b.State)
	row("turns", a.Turns, b.Turns)
	row("deliveries per turn", perTurn(a), perTurn(b))
	row("prompt bytes", a.PromptBytes, b.PromptBytes)
	row("median resumed turn", a.MedianResumedBytes, b.MedianResumedBytes)
	row("estimated tokens", a.EstimatedTokens, b.EstimatedTokens)
	row("unused replies", a.UnusedReplies, b.UnusedReplies)
	names := map[string]int{}
	for s := range a.Sections {
		names[s] = 0
	}
	for s := range b.Sections {
		names[s] = 0
	}
	for _, s := range SectionOrder(names) {
		row("  "+s, a.Sections[s], b.Sections[s])
	}
	return tw.Flush()
}

func perTurn(r *Result) string {
	if r.Turns == 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f", float64(r.Deliveries)/float64(r.Turns))
}

// baton runs a replay's turns one at a time, in the order they were handed
// over, each once the orchestrator has taken in everything the one before
// it sent. Left to themselves the agents' turns run at once, and which
// messages wait to be combined into one turn, and so every number the
// replay reports, would depend on timing.
type baton struct {
	mu   sync.Mutex
	cond *sync.Cond
	// issued counts the tickets handed out, one per turn handed over;
	// running is the ticket that may run now, held by runner.
	issued  int
	running int
	runner  domain.AgentID
	// queue holds, per agent, its tickets not yet run, oldest first; open
	// counts its tickets not yet settled.
	queue  map[domain.AgentID][]int
	open   map[domain.AgentID]int
	closed bool
}

func newBaton() *baton {
	b := &baton{running: 1, queue: map[domain.AgentID][]int{}, open: map[domain.AgentID]int{}}
	b.cond = sync.NewCond(&b.mu)
	return b
}

// issue hands agent a ticket for the turn it was just handed.
func (b *baton) issue(agent domain.AgentID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.issued++
	b.queue[agent] = append(b.queue[agent], b.issued)
	b.open[agent]++
	b.cond.Broadcast()
}

// wait holds agent's turn until its ticket runs. It reports false once the
// replay is over.
func (b *baton) wait(agent domain.AgentID) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for !b.closed && (len(b.queue[agent]) == 0 || b.queue[agent][0] != b.running) {
		b.cond.Wait()
	}
	if b.closed {
		return false
	}
	b.queue[agent] = b.queue[agent][1:]
	b.runner = agent
	return true
}

// settle ends the running ticket once the orchestrator has taken in its
// turn's usage, and lets the next one run.
func (b *baton) settle(agent domain.AgentID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.runner != agent {
		return // a report from a turn that never ran under the baton
	}
	b.runner = ""
	b.open[agent]--
	b.running++
	b.cond.Broadcast()
}

// busy reports whether agent has a turn handed over and not yet settled.
func (b *baton) busy(agent domain.AgentID) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open[agent] > 0
}

// untilQuiet returns once no turn has been waiting or running for d, or
// when ctx ends.
func (b *baton) untilQuiet(ctx context.Context, d time.Duration) {
	const step = 50 * time.Millisecond
	still, last := time.Duration(0), -1
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(step):
		}
		b.mu.Lock()
		idle := b.issued > 0 && b.running > b.issued && b.issued == last
		last = b.issued
		b.mu.Unlock()
		if !idle {
			still = 0
			continue
		}
		if still += step; still >= d {
			return
		}
	}
}

// close ends the replay: turns still waiting run no more.
func (b *baton) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	b.cond.Broadcast()
}

// replayAgent is a scripted agent playing one fixture agent's replies under
// the baton. It reports itself working from the moment a turn is handed to
// it until the orchestrator has taken in that turn's usage, so the
// orchestrator sees the same states in the same order on every replay.
type replayAgent struct {
	*fake.Agent
	b       *baton
	info    domain.Agent
	writes  bool
	dialect core.Dialect
	rules   string

	mu      sync.Mutex
	replies []string
	used    int
}

func newReplayAgent(fa FixtureAgent, authority domain.AgentID, b *baton) *replayAgent {
	role := domain.RoleImplementer
	if fa.ID == authority {
		role = domain.RoleAuthority
	}
	a := &replayAgent{
		b:       b,
		info:    domain.Agent{ID: fa.ID, Kind: fa.Kind, Model: fa.Model, Role: role, Enabled: true},
		writes:  fa.Writes,
		dialect: claude.PromptDialect(),
		replies: fa.Replies,
	}
	if fa.Kind == domain.AgentKindCodex {
		a.dialect = codex.PromptDialect()
	}
	if fa.Writes {
		a.rules = core.WriteRules("/work/project", core.Grant{Level: domain.AccessBuildAndTest,
			Commands: []string{"go build", "go test"}, BuildDir: "build/" + string(fa.ID)})
	}
	a.Agent = fake.New(fa.ID, a.turn)
	return a
}

// SendMessage hands the agent a turn and gives the turn its ticket.
func (a *replayAgent) SendMessage(ctx context.Context, t *domain.Task, m domain.Message) error {
	if err := a.Agent.SendMessage(ctx, t, m); err != nil {
		return err
	}
	a.b.issue(a.ID())
	return nil
}

// SendTask is SendMessage: the opening assignment is a turn like any other.
func (a *replayAgent) SendTask(ctx context.Context, t *domain.Task, m domain.Message) error {
	return a.SendMessage(ctx, t, m)
}

// Status is working while a turn handed over is not yet settled.
func (a *replayAgent) Status() domain.AgentState {
	if s := a.Agent.Status(); s == domain.AgentStateStopped {
		return s
	}
	if a.b.busy(a.ID()) {
		return domain.AgentStateWorking
	}
	return domain.AgentStateIdle
}

// turn plays the agent's n-th turn: it waits for its ticket, measures the
// prompt the agent would be sent (the full brief on its first turn, the
// standing brief after), and answers with the next recorded reply.
func (a *replayAgent) turn(n int, t *domain.Task, in domain.Message) fake.Turn {
	if !a.b.wait(a.ID()) {
		return fake.Turn{Reply: core.NoReply}
	}
	a.mu.Lock()
	reply := core.NoReply
	if a.used < len(a.replies) {
		reply = a.replies[a.used]
		a.used++
	}
	a.mu.Unlock()
	in = steadyBoard(in)
	var stats ports.PromptStats
	if n == 1 {
		_, stats = core.RenderBriefStats(t, in, a.dialect, a.rules, a.info.Role)
	} else {
		_, stats = core.RenderTurnStats(t, in, a.dialect, a.rules, a.info.Role)
	}
	return fake.Turn{Reply: reply, Usage: &ports.Usage{
		InputTokens: int64(EstimateTokens(stats.Total)), OutputTokens: int64(EstimateTokens(len(reply))), Prompt: &stats,
	}}
}

// unused is how many recorded replies no turn asked for.
func (a *replayAgent) unused() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.replies) - a.used
}

// boardAge matches the ages the team board gives requests ("2m)").
var boardAge = regexp.MustCompile(`\b\d+[smh]\)`)

// steadyBoard sets every age on the team board, full or as changes, to 0s.
// The ages depend on how fast the machine replays; a request 10 seconds old
// on a slow one would add a byte.
func steadyBoard(m domain.Message) domain.Message {
	cp := m.Clone()
	for _, k := range []string{ports.TeamMetadataKey, ports.TeamDeltaMetadataKey} {
		if board := cp.Metadata[k]; board != "" {
			cp.Metadata[k] = boardAge.ReplaceAllString(board, "0s)")
		}
	}
	return *cp
}

// gateway serves the replay agents to the orchestrator, with the rights
// their fixture gives them, so the roster and the rules read as they would.
type gateway struct {
	agents map[domain.AgentID]*replayAgent
}

func (g *gateway) StartFor(ctx context.Context, _ domain.TaskID, id domain.AgentID) error {
	a, ok := g.agents[id]
	if !ok {
		return ports.ErrNotFound
	}
	return a.Start(ctx)
}

func (g *gateway) StopFor(ctx context.Context, _ domain.TaskID, id domain.AgentID) error {
	a, ok := g.agents[id]
	if !ok {
		return ports.ErrNotFound
	}
	return a.Stop(ctx)
}

func (g *gateway) Send(ctx context.Context, t *domain.Task, m domain.Message) error {
	a, ok := g.agents[m.ToAgent]
	if !ok {
		return ports.ErrNotFound
	}
	return a.SendMessage(ctx, t, m)
}

func (g *gateway) SendTask(ctx context.Context, t *domain.Task, m domain.Message) error {
	a, ok := g.agents[m.ToAgent]
	if !ok {
		return ports.ErrNotFound
	}
	return a.SendTask(ctx, t, m)
}

func (g *gateway) AdapterFor(_ domain.TaskID, id domain.AgentID) (ports.AgentAdapter, bool) {
	a, ok := g.agents[id]
	return a, ok
}

func (g *gateway) Statuses() []domain.Agent {
	out := make([]domain.Agent, 0, len(g.agents))
	for _, a := range g.agents {
		info := a.info
		info.State = a.Status()
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (g *gateway) ReportOutboundFor(domain.TaskID, domain.AgentID, ports.Outbound) {}

// AgentRights reports what the fixture lets the agent do.
func (g *gateway) AgentRights(_ *domain.Task, id domain.AgentID) (ports.AgentRights, bool) {
	a, ok := g.agents[id]
	if !ok {
		return ports.AgentRights{}, false
	}
	return ports.AgentRights{Writes: a.writes, Builds: a.writes}, true
}

var (
	_ orchestrator.AgentGateway   = (*gateway)(nil)
	_ orchestrator.RightsReporter = (*gateway)(nil)
	_ ports.BatchCapable          = (*replayAgent)(nil)
	_ ports.UsageReporter         = (*replayAgent)(nil)
)

// LoadDB reads task id from a copy of the database at path and makes it a
// fixture. The file is copied first and the copy opened, never the file
// itself: ritam may have it open, and opening it would migrate it.
func LoadDB(ctx context.Context, path string, id domain.TaskID) (*Fixture, error) {
	dir, err := os.MkdirTemp("", "ritam-replay-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	copyPath := filepath.Join(dir, "replay.db")
	if err := copyFile(path, copyPath); err != nil {
		return nil, err
	}
	// The write-ahead log holds what was committed since the last
	// checkpoint; without it the copy can be missing the latest turns.
	if err := copyFile(path+"-wal", copyPath+"-wal"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	db, err := storage.OpenSQLite(copyPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return FixtureFromStore(ctx, *db.Storage(), id)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// FixtureFromStore makes task id's recorded run a fixture. An agent's reply
// in a turn is the messages it sent between that turn's start and its next
// turn's, written back as header blocks; a turn that sent none replied
// NO_REPLY. Without turns recorded, each message is a reply of its own.
//
// What the database does not hold is left at its default: every agent is a
// Claude agent that does not write, since the team is kept elsewhere. A
// reply that could not be read was never stored, so it replays as NO_REPLY,
// and the human's later messages are not replayed.
func FixtureFromStore(ctx context.Context, st ports.Storage, id domain.TaskID) (*Fixture, error) {
	t, err := st.Tasks.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("task %s: %w", id, err)
	}
	msgs, err := st.Messages.ListByTask(ctx, id)
	if err != nil {
		return nil, err
	}
	turns, err := st.Turns.ListByTask(ctx, id)
	if err != nil {
		return nil, err
	}
	fx := &Fixture{Name: string(id), About: "task " + string(id) + ", read from a database",
		Title: t.Title, Description: t.Description, Authority: t.AuthorityAgent}
	for _, p := range t.Participants {
		fa := FixtureAgent{ID: p, Kind: domain.AgentKindClaudeCode}
		// The orchestrator's notes are sent as the orchestrator or the human,
		// never as a participant, so an agent's own messages are its replies.
		var own []*domain.Message
		for _, m := range msgs {
			if m.FromAgent == p {
				own = append(own, m)
			}
		}
		var starts []time.Time
		for _, tr := range turns {
			if tr.AgentID == p {
				starts = append(starts, tr.StartedAt)
			}
		}
		fa.Replies = repliesOf(own, starts)
		fx.Agents = append(fx.Agents, fa)
	}
	return fx, nil
}

// repliesOf groups an agent's messages into the replies of its turns, which
// started at starts; a message sent before the first turn belongs to it.
func repliesOf(own []*domain.Message, starts []time.Time) []string {
	if len(starts) == 0 {
		out := make([]string, 0, len(own))
		for _, m := range own {
			out = append(out, block(m))
		}
		return out
	}
	out := make([]string, len(starts))
	for _, m := range own {
		i := max(sort.Search(len(starts), func(i int) bool { return starts[i].After(m.Timestamp) })-1, 0)
		out[i] += block(m)
	}
	for i := range out {
		if out[i] == "" {
			out[i] = core.NoReply
		}
	}
	return out
}

// block writes a message back as the reply block that sent it.
func block(m *domain.Message) string {
	return fake.Header(m.Type, m.ToAgent, strings.TrimRight(m.Content, "\n"))
}
