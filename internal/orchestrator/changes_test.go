package orchestrator_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// turnStamps records the turn id on each delivery an agent was handed.
type turnStamps struct {
	mu  sync.Mutex
	ids map[domain.AgentID][]string
}

func (s *turnStamps) add(agent domain.AgentID, in domain.Message) domain.TurnID {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids == nil {
		s.ids = map[domain.AgentID][]string{}
	}
	id := in.Metadata[ports.TurnIDMetadataKey]
	s.ids[agent] = append(s.ids[agent], id)
	return domain.TurnID(id)
}

func (s *turnStamps) of(agent domain.AgentID) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ids[agent]...)
}

// changeTask runs the usual short task, in which codex's one turn reports
// the change set made for it by csFor, given the turn id it was handed.
func changeTask(t *testing.T, csFor func(h *harness, task domain.TaskID, turn domain.TurnID) domain.ChangeSetID) (*harness, *domain.Task, *turnStamps) {
	t.Helper()
	stamps := &turnStamps{}
	var h *harness
	opus := fakeAuthority()
	authority := func(n int, task *domain.Task, in domain.Message) fake.Turn {
		stamps.add("opus", in)
		return opus(n, task, in)
	}
	codex := func(_ int, task *domain.Task, in domain.Message) fake.Turn {
		turn := stamps.add("codex", in)
		return fake.Turn{Reply: codexAnswer.Reply,
			Usage: &ports.Usage{InputTokens: 10, CostUSD: 0.01, ChangeSet: csFor(h, task.ID, turn)}}
	}
	gw := newGateway()
	gw.add(fake.New("opus", authority), domain.RoleAuthority)
	gw.add(fake.New("codex", codex), domain.RoleImplementer)
	h = newHarness(t, defaultLimits(), 5*time.Second, gw)
	task := createTask(t, h, "opus", "opus", "codex")
	runCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h.orch.RunTask(runCtx, task.ID); err != nil {
		t.Fatal(err)
	}
	return h, task, stamps
}

func storeChangeSet(t *testing.T, h *harness, task domain.TaskID, agent domain.AgentID, turn domain.TurnID) domain.ChangeSetID {
	files := []domain.FileChange{
		{Path: "auth/cookie.go", Op: domain.FileModified, Added: 2, Removed: 1},
		{Path: "auth/cookie_test.go", Op: domain.FileAdded, Added: 1},
	}
	cs := &domain.ChangeSet{TaskID: task, TurnID: turn, AgentID: agent, Files: files,
		Hash: domain.ChangeSetHash(files), State: domain.ChangeCaptured}
	err := h.store.WithTx(context.Background(), func(tx *ports.Storage) error {
		n, err := tx.ChangeSets.NextSequence(context.Background())
		if err != nil {
			return err
		}
		cs.ID = domain.FormatChangeSetID(n)
		return tx.ChangeSets.Create(context.Background(), cs)
	})
	if err != nil {
		t.Error(err)
	}
	return cs.ID
}

// TestChangeCapturedEventEmitted: a usage report that names the change set
// its turn made links it to that turn's record and announces it, with what
// it changed.
func TestChangeCapturedEventEmitted(t *testing.T) {
	ctx := context.Background()
	h, task, stamps := changeTask(t, func(h *harness, task domain.TaskID, turn domain.TurnID) domain.ChangeSetID {
		return storeChangeSet(t, h, task, "codex", turn)
	})
	evs, _ := h.store.Events.ListByTask(ctx, task.ID)
	var got []domain.Event
	for _, e := range evs {
		if e.Type == domain.EvtChangeCaptured {
			got = append(got, e)
		}
	}
	codexTurns := stamps.of("codex")
	if len(got) != 1 || len(codexTurns) != 1 {
		t.Fatalf("want one ChangeCaptured event for codex's one turn, got %+v (turns %v)", got, codexTurns)
	}
	e := got[0]
	if e.AgentID != "codex" || e.Summary != "codex changed 2 files (+3 −1) in CS-001" ||
		e.Details["changeSet"] != "CS-001" || e.Details["files"] != "2" || e.Details["added"] != "3" ||
		e.Details["removed"] != "1" || e.Details["turn"] != codexTurns[0] || e.Details["hash"] == "" {
		t.Fatalf("event %+v", e)
	}
	turns, _ := h.store.Turns.ListByTask(ctx, task.ID)
	linked := 0
	for _, tr := range turns {
		if tr.ChangeSet != "" {
			linked++
			if tr.ChangeSet != "CS-001" || tr.AgentID != "codex" || string(tr.ID) != codexTurns[0] {
				t.Fatalf("the change set is linked to the turn that made it: %+v", tr)
			}
		}
	}
	if linked != 1 {
		t.Fatalf("one turn carries the change set, got %d", linked)
	}
}

// TestEveryDeliveryNamesItsTurn: what an agent is handed carries the id of
// the turn it is handed over as, and that is the turn on record.
func TestEveryDeliveryNamesItsTurn(t *testing.T) {
	h, task, stamps := changeTask(t, func(*harness, domain.TaskID, domain.TurnID) domain.ChangeSetID { return "" })
	turns, _ := h.store.Turns.ListByTask(context.Background(), task.ID)
	byAgent := map[domain.AgentID][]string{}
	for _, tr := range turns {
		byAgent[tr.AgentID] = append(byAgent[tr.AgentID], string(tr.ID))
		if tr.ChangeSet != "" {
			t.Fatalf("a turn that changed nothing names no change set: %+v", tr)
		}
	}
	for _, agent := range []domain.AgentID{"opus", "codex"} {
		got := stamps.of(agent)
		if len(got) == 0 || strings.Join(got, ",") != strings.Join(byAgent[agent], ",") {
			t.Fatalf("%s was handed turns %v; on record %v", agent, got, byAgent[agent])
		}
	}
}

// TestAChangeSetOfAnotherAgentIsNotTakenFromAReport: a report naming a
// change set that is not the reporting agent's, or not on this task, is
// neither linked nor announced.
func TestAChangeSetOfAnotherAgentIsNotTakenFromAReport(t *testing.T) {
	ctx := context.Background()
	h, task, _ := changeTask(t, func(h *harness, task domain.TaskID, turn domain.TurnID) domain.ChangeSetID {
		return storeChangeSet(t, h, task, "opus", turn)
	})
	evs, _ := h.store.Events.ListByTask(ctx, task.ID)
	for _, e := range evs {
		if e.Type == domain.EvtChangeCaptured {
			t.Fatalf("announced: %+v", e)
		}
	}
	turns, _ := h.store.Turns.ListByTask(ctx, task.ID)
	for _, tr := range turns {
		if tr.ChangeSet != "" {
			t.Fatalf("linked: %+v", tr)
		}
	}

	h2, task2, _ := changeTask(t, func(h *harness, _ domain.TaskID, turn domain.TurnID) domain.ChangeSetID {
		return storeChangeSet(t, h, "TASK-999", "codex", turn)
	})
	evs, _ = h2.store.Events.ListByTask(ctx, task2.ID)
	for _, e := range evs {
		if e.Type == domain.EvtChangeCaptured {
			t.Fatalf("another task's change set was announced: %+v", e)
		}
	}
}

// TestAChangeSetIsLinkedOnlyToTheTurnItNames: a change set is linked by the
// turn id it carries, not by which turn the report happened to end; one
// that names no turn on record is announced but linked to none.
func TestAChangeSetIsLinkedOnlyToTheTurnItNames(t *testing.T) {
	ctx := context.Background()
	h, task, _ := changeTask(t, func(h *harness, task domain.TaskID, _ domain.TurnID) domain.ChangeSetID {
		return storeChangeSet(t, h, task, "codex", "TURN-of-another-run")
	})
	turns, _ := h.store.Turns.ListByTask(ctx, task.ID)
	for _, tr := range turns {
		if tr.ChangeSet != "" {
			t.Fatalf("linked to a turn it does not name: %+v", tr)
		}
	}
	evs, _ := h.store.Events.ListByTask(ctx, task.ID)
	n := 0
	for _, e := range evs {
		if e.Type == domain.EvtChangeCaptured {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the change set is still announced once, got %d", n)
	}
}
