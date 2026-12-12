package codex

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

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

func (f *fakeChanges) BeginTurn(_ context.Context, scope ports.TurnScope) (ports.ChangeTurn, error) {
	f.mu.Lock()
	f.scopes = append(f.scopes, scope)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	f.note("capture:begin")
	return &fakeChangeTurn{f: f}, nil
}

type fakeChangeTurn struct{ f *fakeChanges }

func (t *fakeChangeTurn) End(context.Context) (*domain.ChangeSet, error) {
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

func logLines(path string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(readFile(path)), "\n") {
		switch {
		case strings.HasPrefix(l, "capture:"):
			out = append(out, l)
		case l == "call", strings.HasPrefix(l, "stdin:"):
			out = append(out, "cli")
		}
	}
	return out
}

func allOutbound(t *testing.T, a *CodexAdapter) []ports.Outbound {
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

// TestATurnIsRecordedAroundItsCLI: see the Claude adapter's twin test.
func TestATurnIsRecordedAroundItsCLI(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "costly")
	a.cfg.AllowWrites = true
	fc := &fakeChanges{log: cliLog, cs: &domain.ChangeSet{ID: "CS-004"}}
	a.UseChanges(fc)
	if err := a.SendMessage(context.Background(), testTask(), turnMsg("TURN-abc")); err != nil {
		t.Fatal(err)
	}
	got := allOutbound(t, a)
	if len(got) != 2 || got[0].Message.Type != domain.MsgAnswer || got[1].Usage == nil ||
		got[1].Usage.ChangeSet != "CS-004" || got[1].Usage.InputTokens == 0 {
		t.Fatalf("want the reply then the usage naming the change set, got %+v", got)
	}
	s := fc.scope(t)
	if s.TurnID != "TURN-abc" || !s.Writes || s.Task != "TASK-001" || s.Agent != "opus" || s.Kind != domain.AgentKindCodex {
		t.Fatalf("scope %+v", s)
	}
	if lines := logLines(cliLog); strings.Join(lines, ",") != "capture:begin,cli,capture:end" {
		t.Fatalf("the CLI runs inside the change turn: %v", lines)
	}
}

// TestAChangeSetIsReportedWhenNoSpendingWasRead: a turn whose output carried
// no usage still sends a report, for its change set; a read-only agent's
// turn is opened with Writes off.
func TestAChangeSetIsReportedWhenNoSpendingWasRead(t *testing.T) {
	a, cliLog, _ := fakeAdapter(t, "reply")
	fc := &fakeChanges{log: cliLog, cs: &domain.ChangeSet{ID: "CS-001"}}
	a.UseChanges(fc)
	if err := a.SendMessage(context.Background(), testTask(), turnMsg("TURN-1")); err != nil {
		t.Fatal(err)
	}
	got := allOutbound(t, a)
	if len(got) != 2 || !got[1].IsUsageOnly() || got[1].Usage.ChangeSet != "CS-001" || got[1].Usage.InputTokens != 0 {
		t.Fatalf("want the reply then a report of the change set alone, got %+v", got)
	}
	if s := fc.scope(t); s.Writes {
		t.Fatalf("a read-only agent's turn: %+v", s)
	}

	b, cliLog2, _ := fakeAdapter(t, "reply")
	b.UseChanges(&fakeChanges{log: cliLog2})
	if err := b.SendMessage(context.Background(), testTask(), turnMsg("TURN-2")); err != nil {
		t.Fatal(err)
	}
	if got := allOutbound(t, b); len(got) != 1 || got[0].Usage != nil {
		t.Fatalf("without a change set no report is made up, got %+v", got)
	}
}

// TestATurnThatCannotBeRecordedDoesNotRun: see the Claude adapter's twin.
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
	if f := domain.FailureOf(got[0].Err); f.Kind != domain.FailureCrash ||
		!strings.Contains(f.Detail, "change capture could not start") {
		t.Fatalf("failure %+v", f)
	}
	if lines := logLines(cliLog); len(lines) != 0 {
		t.Fatalf("the CLI must not run: %v", lines)
	}
}
