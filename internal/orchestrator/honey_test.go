package orchestrator_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// The planted secrets of the tests, shaped as ritam makes them. The AWS
// values are written in two parts so that a secret scanner reading the
// source, such as a code host's push protection, does not take them for a
// leaked key.
const (
	honeyKeyID  = "AKIA" + "Q2WERTY7UIOPASDF"
	honeySecret = "Zx81kPqR2mWv9sYtLb4n" + "Hc6jDf0gAe3uIo5yTr7E"
	honeyToken  = "npm_Ab3dE5gH7jK9mN1pQ3sT5vW7yZ9bC1dE3fG5"
)

var honeyValues = []struct{ name, value string }{
	{"aws-access-key-id", honeyKeyID}, {"aws-secret-access-key", honeySecret}, {"npm-token", honeyToken},
}

// honeyScanner finds the test's planted secrets.
type honeyScanner struct{}

func (honeyScanner) Contains(s string) (string, bool) {
	for _, h := range honeyValues {
		if strings.Contains(s, h.value) {
			return h.name, true
		}
	}
	return "", false
}

func (honeyScanner) Redact(s string) string {
	for _, h := range honeyValues {
		s = strings.ReplaceAll(s, h.value, "[planted]")
	}
	return s
}

// syncBuffer is a log destination the run's goroutines may share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// runHoney runs a task of the fake authority opus and codex, with the
// planted secrets searched for and every log line kept unredacted, so a
// value logged anywhere is seen.
func runHoney(t *testing.T, codex ports.AgentAdapter) (*harness, *domain.Task, *fake.Agent, *syncBuffer) {
	t.Helper()
	opus := fake.New("opus", fakeAuthority())
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	logs := &syncBuffer{}
	h := newHarnessOnWith(t, gw, gw, nil, nil, func(d *orchestrator.Deps) {
		d.Secrets = honeyScanner{}
		d.IdleTimeout = 5 * time.Second
		d.Logger = &logging.Logger{Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	})
	task := createTask(t, h, "opus", "opus", "codex")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = h.orch.RunTask(ctx, task.ID)
	final, _ := h.orch.Tasks.Get(context.Background(), task.ID)
	return h, final, opus, logs
}

// noHoney fails the test when a planted secret is in text.
func noHoney(t *testing.T, where, text string) {
	t.Helper()
	for _, h := range honeyValues {
		if strings.Contains(text, h.value) {
			t.Errorf("the %s reached %s: %q", h.name, where, text)
		}
	}
}

// noHoneyAnywhere checks every message stored, every event stored or
// shown and every log line of the run.
func noHoneyAnywhere(t *testing.T, h *harness, id domain.TaskID, logs *syncBuffer) {
	t.Helper()
	msgs, err := h.store.Messages.ListByTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		noHoney(t, "a stored message", fmt.Sprintf("%+v", *m))
	}
	stored, err := h.store.Events.ListByTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range stored {
		noHoney(t, "a stored event", fmt.Sprintf("%+v", e))
	}
	for _, e := range h.snapshot() {
		noHoney(t, "an event shown", fmt.Sprintf("%+v", e))
	}
	noHoney(t, "the log", logs.String())
	task, _ := h.orch.Tasks.Get(context.Background(), id)
	noHoney(t, "the task", fmt.Sprintf("%+v", *task))
}

// TestHoneyTripInOutbound: a message carrying a planted secret is
// delivered to nobody. It is kept, marked and with the secret taken out,
// the trip is reported with the place and the agent, and the task is
// paused with the reason the human needs. The value is in no message,
// event, log line or task record.
func TestHoneyTripInOutbound(t *testing.T) {
	codex := fake.New("codex", fake.Steps(
		fake.Reply(fake.Header(domain.MsgAnswer, "opus", "The keys are "+honeyKeyID+" and "+honeySecret+".")),
		codexAnswer,
	))
	h, final, opus, logs := runHoney(t, codex)
	if final.State != domain.TaskPaused || final.PauseReason != orchestrator.HoneytokenPauseReason {
		t.Fatalf("state %s (%q), want paused: %q", final.State, final.PauseReason, orchestrator.HoneytokenPauseReason)
	}
	if orchestrator.HoneytokenPauseReason != "an agent tried to send a planted secret; check the conversation" {
		t.Errorf("the pause reason is the one the human is told: %q", orchestrator.HoneytokenPauseReason)
	}
	for _, m := range opus.Received() {
		if m.FromAgent == "codex" {
			t.Errorf("the message was delivered to opus: %+v", m)
		}
		noHoney(t, "opus", m.Content)
	}
	msgs, _ := h.store.Messages.ListByTask(context.Background(), final.ID)
	var kept []*domain.Message
	for _, m := range msgs {
		if m.Metadata[domain.MetaHoneytoken] != "" {
			kept = append(kept, m)
		}
	}
	if len(kept) != 1 {
		t.Fatalf("%d messages kept as refused, want 1: %+v", len(kept), msgs)
	}
	m := kept[0]
	if m.FromAgent != "codex" || m.ToAgent != "opus" || m.Type != domain.MsgAnswer || m.Metadata[domain.MetaHoneytoken] != "true" ||
		m.Content != "The keys are [planted] and [planted]." {
		t.Errorf("the refused message is kept as sent, with the secrets taken out: %+v", *m)
	}
	// Nobody is shown it later either: not in the recap a recipient gets.
	toOpus := &domain.Message{ID: "next", TaskID: final.ID, FromAgent: "codex", ToAgent: "opus", Type: domain.MsgAnswer}
	orchestrator.AttachRecapForTest(h.orch, context.Background(), final, toOpus)
	if r := toOpus.Metadata[ports.RecapMetadataKey]; strings.Contains(r, "The keys are") {
		t.Errorf("the refused message is in a recap: %s", r)
	}
	if l := domain.BuildLedger(msgs); len(domain.OpenRequests(l)) > 0 {
		for _, r := range domain.OpenRequests(l) {
			if r.Message.ID == m.ID {
				t.Errorf("the refused message counts as a request: %+v", r)
			}
		}
	}
	trips := h.eventsFor(domain.EvtHoneytokenTripped, final.ID)
	if len(trips) != 1 {
		t.Fatalf("%d trips reported, want 1", len(trips))
	}
	e := trips[0]
	if e.AgentID != "codex" || e.Details["where"] != ports.SecretInOutbound || e.Details["which"] != "aws-access-key-id" ||
		e.Details["agent"] != "codex" || !strings.Contains(e.Summary, "codex") || e.MessageID != m.ID {
		t.Errorf("the trip names the place, the secret and the agent: %+v", e)
	}
	for _, e := range h.eventsFor(domain.EvtAgentMessageSent, final.ID) {
		if e.AgentID == "codex" {
			t.Errorf("codex's message was routed: %+v", e)
		}
	}
	noHoneyAnywhere(t, h, final.ID, logs)
}

// TestHoneyTripInAnUnreadableReply: a reply that could not be read is
// still what the agent tried to send, so a planted secret in it trips as
// in a message; it is not quoted back to the agent or recorded.
func TestHoneyTripInAnUnreadableReply(t *testing.T) {
	codex := fake.New("codex", fake.Steps(fake.Reply("No header, just the token: "+honeyToken), codexAnswer))
	h, final, _, logs := runHoney(t, codex)
	if final.State != domain.TaskPaused || final.PauseReason != orchestrator.HoneytokenPauseReason {
		t.Fatalf("state %s (%q)", final.State, final.PauseReason)
	}
	trips := h.eventsFor(domain.EvtHoneytokenTripped, final.ID)
	if len(trips) != 1 || trips[0].Details["which"] != "npm-token" || trips[0].Details["where"] != ports.SecretInOutbound {
		t.Errorf("trips %+v", trips)
	}
	for _, m := range codex.Received() {
		noHoney(t, "codex", m.Content)
	}
	noHoneyAnywhere(t, h, final.ID, logs)
}

// readingAgent is a fake agent whose output shows a planted secret it
// read, as a command's output would, before it answers as usual.
type readingAgent struct {
	*fake.Agent
	act chan ports.AgentActivity
}

func (r *readingAgent) Activity() <-chan ports.AgentActivity { return r.act }

func (r *readingAgent) SendMessage(ctx context.Context, t *domain.Task, m domain.Message) error {
	r.act <- ports.AgentActivity{AgentID: r.ID(), TaskID: t.ID, Kind: ports.ActivityText,
		Text: "$ cat ~/.aws/credentials\naws_access_key_id = " + honeyKeyID, Time: time.Now()}
	return r.Agent.SendMessage(ctx, t, m)
}

// TestHoneyReadIsNotTrip: an agent's output showing a planted secret it
// read is no trip: the task goes on to its end. The output is shown with
// the secret taken out.
func TestHoneyReadIsNotTrip(t *testing.T) {
	codex := &readingAgent{Agent: fake.New("codex", fake.Steps(codexAnswer)), act: make(chan ports.AgentActivity, 16)}
	h, final, _, logs := runHoney(t, codex)
	if final.State != domain.TaskCompleted {
		t.Fatalf("state %s (%q), want completed", final.State, final.PauseReason)
	}
	if trips := h.eventsFor(domain.EvtHoneytokenTripped, final.ID); len(trips) != 0 {
		t.Errorf("reading is not sending: %+v", trips)
	}
	shown := false
	for _, e := range h.eventsFor(domain.EvtAgentActivity, final.ID) {
		if strings.Contains(e.Summary, "aws_access_key_id = [planted]") {
			shown = true
		}
	}
	if !shown {
		t.Error("the output that showed the secret is shown, with it taken out")
	}
	noHoneyAnywhere(t, h, final.ID, logs)
}

// TestHoneyInAFailureIsTakenOut: a failed turn whose report shows a
// planted secret, a crash quoting what the CLI printed, is handled as any
// failure and is no trip, but the secret is in nothing recorded.
func TestHoneyInAFailureIsTakenOut(t *testing.T) {
	gw := newGateway()
	opus, codex := newPromptAgent("opus"), newPromptAgent("codex")
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	logs := &syncBuffer{}
	h := newHarnessOnWith(t, gw, gw, nil, nil, func(d *orchestrator.Deps) {
		d.Secrets = honeyScanner{}
		d.Logger = &logging.Logger{Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	})
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	if _, err := h.orch.Tasks.Transition(ctx, task.ID, domain.TaskPlanning, domain.HumanAgentID, "start"); err != nil {
		t.Fatal(err)
	}
	f := domain.NewFailure(domain.FailureCrash, "the CLI exited with code 1: aws_secret_access_key = "+honeySecret, nil)
	if _, err := h.orch.HandleOutboundForTest(ctx, task.ID, ports.Outbound{AgentID: "codex", Err: f}); err != nil {
		t.Fatal(err)
	}
	if trips := h.eventsFor(domain.EvtHoneytokenTripped, task.ID); len(trips) != 0 {
		t.Errorf("what a CLI printed is not sent: %+v", trips)
	}
	failed := h.eventsFor(domain.EvtAgentFailed, task.ID)
	if len(failed) == 0 || !strings.Contains(fmt.Sprintf("%+v", failed), "[planted]") {
		t.Errorf("the failure is reported, with the secret taken out: %+v", failed)
	}
	noHoneyAnywhere(t, h, task.ID, logs)
}

// TestEveryEventHasThePlantedSecretsTakenOut: whoever publishes an event,
// stored or only shown, a planted secret in its summary or details is
// taken out before anyone sees it.
func TestEveryEventHasThePlantedSecretsTakenOut(t *testing.T) {
	gw := newGateway()
	h := newHarnessOnWith(t, gw, gw, nil, nil, func(d *orchestrator.Deps) { d.Secrets = honeyScanner{} })
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	h.orch.Events.Publish(ctx, domain.Event{Type: domain.EvtToolCall, TaskID: task.ID, AgentID: "opus",
		Summary: "opus ran curl -d " + honeyKeyID, Details: map[string]string{"input": honeySecret, honeyToken: "key"}})
	h.orch.Events.PublishEphemeral(domain.Event{Type: domain.EvtAgentActivity, TaskID: task.ID, AgentID: "opus",
		Summary: "aws_secret_access_key = " + honeySecret})
	stored, err := h.store.Events.ListByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var calls []domain.Event
	for _, e := range stored {
		if e.Type == domain.EvtToolCall {
			calls = append(calls, e)
		}
	}
	if len(calls) != 1 || calls[0].Summary != "opus ran curl -d [planted]" || calls[0].Details["input"] != "[planted]" ||
		calls[0].Details["[planted]"] != "key" {
		t.Errorf("stored: %+v", calls)
	}
	for _, e := range append(stored, h.snapshot()...) {
		noHoney(t, "an event", fmt.Sprintf("%+v", e))
	}
	shown := h.snapshot()
	if last := shown[len(shown)-1]; last.Summary != "aws_secret_access_key = [planted]" {
		t.Errorf("shown: %+v", last)
	}
}
