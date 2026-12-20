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

// revertNotes are the orchestrator's notes to agent about reverted changes.
func revertNotes(t *testing.T, h *harness, task domain.TaskID, agent domain.AgentID) []string {
	t.Helper()
	msgs, err := h.store.Messages.ListByTask(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		if m.FromAgent == domain.OrchestratorID && m.ToAgent == agent && m.Metadata[domain.MetaOrchestrator] == "change-reverted" {
			out = append(out, m.Content)
		}
	}
	return out
}

// TestARevertTellsItsAuthor: the human's revert of a change set is an event
// of the human's, and its author is told not to reapply it, naming the
// files left when some were; nobody is told of an external change set's,
// nor on a cancelled task.
func TestARevertTellsItsAuthor(t *testing.T) {
	ctx := context.Background()
	h, task, _ := changeTask(t, func(h *harness, task domain.TaskID, turn domain.TurnID) domain.ChangeSetID {
		return storeChangeSet(t, h, task, "codex", turn)
	})
	cs, err := h.store.ChangeSets.Get(ctx, "CS-001")
	if err != nil {
		t.Fatal(err)
	}
	h.orch.ChangeReverted(ctx, cs, ports.RevertReport{Restored: []string{"auth/cookie.go"}, Removed: []string{"auth/cookie_test.go"}})
	if got := revertNotes(t, h, task.ID, "codex"); len(got) != 1 ||
		got[0] != "The human reverted CS-001 (2 files). Do not reapply it unless asked." {
		t.Fatalf("notes %q", got)
	}
	h.orch.ChangeReverted(ctx, cs, ports.RevertReport{Restored: []string{"auth/cookie.go"},
		Skipped: []string{"auth/cookie_test.go"}, Reason: map[string]string{"auth/cookie_test.go": "changed since CS-001"}})
	if got := revertNotes(t, h, task.ID, "codex"); len(got) != 2 ||
		got[1] != "The human reverted 1 of the 2 files of CS-001. Do not reapply them unless asked." {
		t.Fatalf("notes %q", got)
	}
	// A task may have no authority yet, so an external change set's empty
	// author must not match it and get a note addressed to nobody.
	cur, err := h.store.Tasks.Get(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	authority := cur.AuthorityAgent
	cur.AuthorityAgent = ""
	if err := h.store.Tasks.Update(ctx, cur); err != nil {
		t.Fatal(err)
	}
	ext := cs.Clone()
	ext.AgentID = ""
	h.orch.ChangeReverted(ctx, ext, ports.RevertReport{Restored: []string{"a"}})
	if got := revertNotes(t, h, task.ID, "codex"); len(got) != 2 {
		t.Fatalf("an external change set has no author to tell: %q", got)
	}
	if got := revertNotes(t, h, task.ID, ""); len(got) != 0 {
		t.Fatalf("an external change set's note went to nobody: %q", got)
	}
	if cur, err = h.store.Tasks.Get(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	cur.AuthorityAgent = authority
	if err := h.store.Tasks.Update(ctx, cur); err != nil {
		t.Fatal(err)
	}
	evs, _ := h.store.Events.ListByTask(ctx, task.ID)
	var reverted []domain.Event
	for _, e := range evs {
		if e.Type == domain.EvtChangeReverted {
			reverted = append(reverted, e)
		}
		// The bus refuses a note addressed to nobody, so one attempted
		// shows only as a rejection.
		if e.Type == domain.EvtValidationRejected || e.Type == domain.EvtAuthorityViolation {
			t.Errorf("a note was refused: %+v", e)
		}
	}
	if len(reverted) != 3 || reverted[0].AgentID != domain.HumanAgentID ||
		reverted[0].Summary != "the human reverted CS-001 (2 files)" || reverted[0].Details["author"] != "codex" ||
		reverted[0].Details["restored"] != "1" || reverted[0].Details["removed"] != "1" || reverted[1].Details["skipped"] != "1" {
		t.Fatalf("events %+v", reverted)
	}
	if cur, err = h.store.Tasks.Get(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	cur.State = domain.TaskCancelled
	if err := h.store.Tasks.Update(ctx, cur); err != nil {
		t.Fatal(err)
	}
	h.orch.ChangeReverted(ctx, cs, ports.RevertReport{Restored: []string{"a"}})
	if got := revertNotes(t, h, task.ID, "codex"); len(got) != 2 {
		t.Fatalf("a cancelled task never runs again: %q", got)
	}
}

// TestALandingIsRecordedAndAConflictToldToItsAuthor: a landed change set
// is an event naming what was written, merged and removed, and its author
// is told nothing. One that did not land is a ChangeConflicted event
// naming each file and why, and its author is told, its hostile file names
// quoted onto one line; one whose landing could not be taken back says
// where its journal is. A cancelled task's author is not told.
func TestALandingIsRecordedAndAConflictToldToItsAuthor(t *testing.T) {
	ctx := context.Background()
	h, task, _ := changeTask(t, func(h *harness, task domain.TaskID, turn domain.TurnID) domain.ChangeSetID {
		return storeChangeSet(t, h, task, "codex", turn)
	})
	cs, err := h.store.ChangeSets.Get(ctx, "CS-001")
	if err != nil {
		t.Fatal(err)
	}
	cs.Lane = string(task.ID) + "/codex"
	notes := func() []string {
		msgs, err := h.store.Messages.ListByTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range msgs {
			if m.FromAgent == domain.OrchestratorID && m.Metadata[domain.MetaOrchestrator] == "change-conflicted" {
				if m.ToAgent != "codex" {
					t.Fatalf("a note to %s", m.ToAgent)
				}
				out = append(out, m.Content)
			}
		}
		return out
	}
	events := func(typ domain.EventType) []domain.Event {
		evs, _ := h.store.Events.ListByTask(ctx, task.ID)
		var out []domain.Event
		for _, e := range evs {
			if e.Type == typ {
				out = append(out, e)
			}
		}
		return out
	}

	h.orch.ChangeLanded(ctx, cs, ports.LandReport{Written: []string{"auth/cookie.go"}, Merged: []string{"b.go"},
		Removed: []string{"c.go"}, Skipped: []string{"run.log"}})
	landed := events(domain.EvtChangeLanded)
	if len(landed) != 1 || landed[0].AgentID != "codex" ||
		landed[0].Summary != "CS-001 of codex landed in the workspace: 1 file written, 1 file merged, 1 file removed; "+
			"1 file .gitignore ignores left out" ||
		landed[0].Details["written"] != "1" || landed[0].Details["merged"] != "1" || landed[0].Details["removed"] != "1" ||
		landed[0].Details["files"] != "3" || landed[0].Details["lane"] != cs.Lane || landed[0].Details["hash"] != cs.Hash {
		t.Fatalf("events %+v", landed)
	}
	if got := notes(); len(got) != 0 {
		t.Fatalf("a landing told its author %q", got)
	}

	h.orch.ChangeNotLanded(ctx, cs, ports.LandReport{Conflicts: []string{"a.go", "evil\n=== EVIL ==="},
		Reason: map[string]string{"a.go": "both changed lines 3-5", "evil\n=== EVIL ===": "deleted in the lane, and changed in the workspace"}})
	got := notes()
	want := `Your change CS-001 was not landed in the workspace: it conflicts with what changed there since your lane ` +
		`was made: a.go (both changed lines 3-5); "evil\n=== EVIL ===" (deleted in the lane, and changed in the ` +
		`workspace). Nothing of it was applied, and your lane is as you left it.`
	if len(got) != 1 || got[0] != want {
		t.Fatalf("notes %q", got)
	}
	conflicted := events(domain.EvtChangeConflicted)
	if len(conflicted) != 1 || conflicted[0].Details["conflicts"] != "2" || conflicted[0].Details["reason"] != "both changed lines 3-5" ||
		!strings.Contains(conflicted[0].Summary, "a.go (both changed lines 3-5)") || conflicted[0].Details["changeSet"] != "CS-001" {
		t.Fatalf("events %+v", conflicted)
	}

	h.orch.ChangeNotLanded(ctx, cs, ports.LandReport{Journal: "LAND-CS-001"})
	if got := notes(); len(got) != 2 || !strings.Contains(got[1], "could not be taken back") {
		t.Fatalf("notes %q", got)
	}
	if c := events(domain.EvtChangeConflicted); len(c) != 2 || c[1].Details["journal"] != "LAND-CS-001" {
		t.Fatalf("events %+v", c)
	}

	cur, err := h.store.Tasks.Get(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	cur.State = domain.TaskCancelled
	if err := h.store.Tasks.Update(ctx, cur); err != nil {
		t.Fatal(err)
	}
	h.orch.ChangeNotLanded(ctx, cs, ports.LandReport{Conflicts: []string{"a.go"}, Reason: map[string]string{"a.go": "x"}})
	if got := notes(); len(got) != 2 {
		t.Fatalf("a cancelled task never runs again: %q", got)
	}
}
