package claude

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// fakeChanges is a change monitor that writes what it is asked into the
// fake CLI's log, so the order of the change turn and the CLI can be read
// from one file.
type fakeChanges struct {
	log string
	err error
	cs  *domain.ChangeSet
	// wait, when set, holds BeginTurn until it is closed or ctx ends, as
	// another agent's writing turn would.
	wait chan struct{}

	mu     sync.Mutex
	scopes []ports.TurnScope
}

func (f *fakeChanges) note(line string) {
	fh, err := os.OpenFile(f.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = fh.WriteString(line + "\n")
		_ = fh.Close()
	}
}

func (f *fakeChanges) BeginTurn(ctx context.Context, scope ports.TurnScope) (ports.ChangeTurn, error) {
	f.mu.Lock()
	f.scopes = append(f.scopes, scope)
	f.mu.Unlock()
	if f.wait != nil {
		select {
		case <-f.wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	f.note("capture:begin")
	return &fakeChangeTurn{f: f}, nil
}

type fakeChangeTurn struct{ f *fakeChanges }

func (t *fakeChangeTurn) End(ctx context.Context) (*domain.ChangeSet, error) {
	if ctx.Err() != nil {
		t.f.note("capture:end-cancelled")
	}
	t.f.note("capture:end")
	return t.f.cs, nil
}

func (f *fakeChanges) scope(t *testing.T) ports.TurnScope {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.scopes) != 1 {
		t.Fatalf("BeginTurn was called %d times, want once", len(f.scopes))
	}
	return f.scopes[0]
}

// logLines are the fake CLI's log lines that matter here: its calls, and
// the change turn's begin and end.
func logLines(path string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(readFile(path)), "\n") {
		switch {
		case strings.HasPrefix(l, "capture:"):
			out = append(out, l)
		case strings.HasPrefix(l, "call"), strings.HasPrefix(l, "stdin:"):
			out = append(out, "cli")
		}
	}
	return out
}

// allOutbound collects what the adapter publishes until it goes idle.
func allOutbound(t *testing.T, a *ClaudeCodeAdapter) []ports.Outbound {
	t.Helper()
	var got []ports.Outbound
	deadline := time.After(10 * time.Second)
	for {
		select {
		case o := <-a.Outbound():
			got = append(got, o)
		case <-time.After(300 * time.Millisecond):
			if a.Status() == domain.AgentStateIdle {
				return got
			}
		case <-deadline:
			t.Fatal("the adapter did not go idle")
		}
	}
}

func turnMsg(turn string) domain.Message {
	m := msg("change it")
	m.Metadata = map[string]string{ports.TurnIDMetadataKey: turn}
	return m
}

// TestATurnIsRecordedAroundItsCLI: the change turn opens before the CLI runs
// and ends after it, named after the turn the delivery carried, and the
// usage report that follows the reply names the change set.
func TestATurnIsRecordedAroundItsCLI(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "costly")
	a.cfg.AllowWrites = true
	fc := &fakeChanges{log: cliLog, cs: &domain.ChangeSet{ID: "CS-004"}}
	a.UseChanges(fc)

	if err := a.SendMessage(context.Background(), testTask(), turnMsg("TURN-abc")); err != nil {
		t.Fatal(err)
	}
	got := allOutbound(t, a)
	if len(got) != 2 || got[0].Message.Type != domain.MsgAnswer || got[1].Usage == nil {
		t.Fatalf("want the reply then the usage, got %+v", got)
	}
	if u := got[1].Usage; u.ChangeSet != "CS-004" || u.CostUSD == 0 {
		t.Fatalf("the usage report names the change set: %+v", *u)
	}
	s := fc.scope(t)
	if s.TurnID != "TURN-abc" || !s.Writes || s.Task != "TASK-001" || s.Agent != "opus" ||
		s.Kind != domain.AgentKindClaudeCode {
		t.Fatalf("scope %+v", s)
	}
	if lines := logLines(cliLog); strings.Join(lines, ",") != "capture:begin,cli,capture:end" {
		t.Fatalf("the CLI runs inside the change turn: %v", lines)
	}
}

// TestAChangeSetIsReportedWhenNoSpendingWasRead: a turn whose CLI died
// before reporting any usage still sends a report, after its failure, for
// its change set.
func TestAChangeSetIsReportedWhenNoSpendingWasRead(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "fail")
	a.cfg.AllowWrites = true
	a.UseChanges(&fakeChanges{log: cliLog, cs: &domain.ChangeSet{ID: "CS-001"}})
	if err := a.SendMessage(context.Background(), testTask(), turnMsg("TURN-1")); err != nil {
		t.Fatal(err)
	}
	got := allOutbound(t, a)
	if len(got) != 2 || got[0].Err == nil || !got[1].IsUsageOnly() || got[1].Usage.ChangeSet != "CS-001" ||
		got[1].Usage.CostUSD != 0 || got[1].Usage.InputTokens != 0 {
		t.Fatalf("want the failure then a report of the change set alone, got %+v", got)
	}

	// Without a change set, no report is made up.
	b, cliLog2, _ := fakeAdapter(t, "fail")
	b.cfg.AllowWrites = true
	b.UseChanges(&fakeChanges{log: cliLog2})
	if err := b.SendMessage(context.Background(), testTask(), turnMsg("TURN-2")); err != nil {
		t.Fatal(err)
	}
	if got := allOutbound(t, b); len(got) != 1 || got[0].Usage != nil {
		t.Fatalf("want the failure alone, got %+v", got)
	}
}

// TestAReadOnlyTurnIsOpenedAsReadOnly: an agent that may not write opens
// its turn with Writes off, whatever the access level grants.
func TestAReadOnlyTurnIsOpenedAsReadOnly(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "reply")
	acc := core.NewAccess(domain.AccessAnyCommand, nil)
	acc.SetAllowUnsandboxed(true)
	a.UseAccess(acc)
	fc := &fakeChanges{log: cliLog}
	a.UseChanges(fc)
	if err := a.SendMessage(context.Background(), testTask(), turnMsg("TURN-1")); err != nil {
		t.Fatal(err)
	}
	allOutbound(t, a)
	if s := fc.scope(t); s.Writes {
		t.Fatalf("a read-only agent's turn: %+v", s)
	}
}

// TestATurnThatCannotBeRecordedDoesNotRun: when the change turn cannot
// open, the turn fails as a crash and the CLI never starts.
func TestATurnThatCannotBeRecordedDoesNotRun(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "reply")
	a.cfg.AllowWrites = true
	a.UseChanges(&fakeChanges{log: cliLog, err: errors.New("disk full")})
	if err := a.SendMessage(context.Background(), testTask(), turnMsg("TURN-1")); err != nil {
		t.Fatal(err)
	}
	got := allOutbound(t, a)
	if len(got) != 1 || got[0].Err == nil {
		t.Fatalf("want one failure, got %+v", got)
	}
	f := domain.FailureOf(got[0].Err)
	if f.Kind != domain.FailureCrash || !strings.Contains(f.Detail, "change capture could not start") ||
		!strings.Contains(f.Detail, "disk full") {
		t.Fatalf("failure %+v", f)
	}
	if lines := logLines(cliLog); len(lines) != 0 {
		t.Fatalf("the CLI must not run: %v", lines)
	}
}

// TestATurnStoppedWhileWaitingToWriteIsCancelled: a turn waiting for another
// agent's writing turn, whose context ends, is cancelled like any stopped
// turn: no failure, and the CLI never starts.
func TestATurnStoppedWhileWaitingToWriteIsCancelled(t *testing.T) {
	a, cliLog, appLog := fakeAdapter(t, "reply")
	a.cfg.AllowWrites = true
	fc := &fakeChanges{log: cliLog, wait: make(chan struct{})}
	a.UseChanges(fc)
	ctx, cancel := context.WithCancel(context.Background())
	if err := a.SendMessage(ctx, testTask(), turnMsg("TURN-1")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the turn to wait", func() bool { fc.mu.Lock(); defer fc.mu.Unlock(); return len(fc.scopes) == 1 })
	cancel()
	if got := allOutbound(t, a); len(got) != 0 {
		t.Fatalf("a stopped turn publishes nothing, got %+v", got)
	}
	if lines := logLines(cliLog); len(lines) != 0 {
		t.Fatalf("the CLI must not run: %v", lines)
	}
	if strings.Contains(readFile(appLog), "level=ERROR") {
		t.Fatalf("a stop is not an error:\n%s", readFile(appLog))
	}
}

// TestAStoppedTurnIsStillRecorded: a turn whose CLI is killed by a stop
// still ends its change turn, with a context that is not cancelled.
func TestAStoppedTurnIsStillRecorded(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "hang")
	a.cfg.AllowWrites = true
	a.UseChanges(&fakeChanges{log: cliLog})
	ctx, cancel := context.WithCancel(context.Background())
	if err := a.SendMessage(ctx, testTask(), turnMsg("TURN-1")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the CLI to start", func() bool { return strings.Contains(readFile(cliLog), "start") })
	cancel()
	waitFor(t, "the change turn to end", func() bool { return strings.Contains(readFile(cliLog), "capture:end") })
	if strings.Contains(readFile(cliLog), "end-cancelled") {
		t.Fatal("the change turn must end with a context the stop did not cancel")
	}
}

// TestASessionRebuiltIsOneChangeTurn: the rerun in a new session after a
// lost one is part of the same delivery, so of the same change turn.
func TestASessionRebuiltIsOneChangeTurn(t *testing.T) {
	reg, _ := core.OpenSessionRegistry("")
	tk := sessionTask(time.Now())
	key := core.SessionKeyFor(tk, "opus")
	_ = reg.Save(core.NewSession(key, domain.AgentKindClaudeCode, "11111111-1111-4111-8111-111111111111", "", ""))
	t.Setenv(fakeMissingEnv, "11111111-1111-4111-8111-111111111111")
	a, cliLog := sessionAdapter(t, reg, "")
	a.cfg.AllowWrites = true
	fc := &fakeChanges{log: cliLog, cs: &domain.ChangeSet{ID: "CS-002"}}
	a.UseChanges(fc)
	turn(t, a, tk, turnMsg("TURN-1"))
	fc.scope(t)
	if lines := logLines(cliLog); strings.Join(lines, ",") != "capture:begin,cli,cli,capture:end" {
		t.Fatalf("both runs inside one change turn: %v", lines)
	}
}
