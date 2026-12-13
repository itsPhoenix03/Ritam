package orchestrator_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// fakeChecker answers each check with what check returns, and records which
// change sets it was asked about.
type fakeChecker struct {
	mu    sync.Mutex
	calls []domain.ChangeSetID
	check func(ctx context.Context, id domain.ChangeSetID) ([]domain.ChangeFinding, error)
}

func (c *fakeChecker) Check(ctx context.Context, id domain.ChangeSetID) ([]domain.ChangeFinding, error) {
	c.mu.Lock()
	c.calls = append(c.calls, id)
	check := c.check
	c.mu.Unlock()
	return check(ctx, id)
}

func (c *fakeChecker) asked() []domain.ChangeSetID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

// answering is a checker that finds the same in every change set.
func answering(found []domain.ChangeFinding, err error) *fakeChecker {
	return &fakeChecker{check: func(context.Context, domain.ChangeSetID) ([]domain.ChangeFinding, error) {
		return slices.Clone(found), err
	}}
}

// findings are numbered findings of the severities given, as the checks
// return them.
func findings(sev ...domain.Severity) []domain.ChangeFinding {
	out := make([]domain.ChangeFinding, len(sev))
	for i, s := range sev {
		out[i] = domain.ChangeFinding{ID: fmt.Sprintf("F%d", i+1), Check: "CC-TEST", Severity: s,
			Path: "auth/cookie.go", Line: i + 1, Message: fmt.Sprintf("Finding %d.", i+1)}
	}
	return out
}

// checkOpts shape a checked run.
type checkOpts struct {
	// change is what codex's turn on being delegated to reports; nil
	// stores a change set of codex's.
	change func(t *testing.T, h *harness, task domain.TaskID, turn domain.TurnID) domain.ChangeSetID
	// before runs once the task exists, before its run starts.
	before func(h *harness, task domain.TaskID)
	// decideWhen, when set, has opus decide on codex's answer once an
	// event it holds true for has been published; otherwise opus says
	// nothing after delegating.
	decideWhen func(e domain.Event) bool
	store      *ports.Storage
	idle       time.Duration
	// deps, when set, adds to the orchestrator's dependencies.
	deps func(d *orchestrator.Deps)
}

// checkRun is a task of opus and codex whose change sets a checker checks,
// running.
type checkRun struct {
	h     *harness
	task  *domain.Task
	codex *fake.Agent
	opus  *fake.Agent
	done  chan error
}

// startCheckRun starts the task's run: opus delegates to codex, whose turn
// reports a change set.
func startCheckRun(t *testing.T, fc ports.ChangeChecker, o checkOpts) *checkRun {
	t.Helper()
	if o.idle == 0 {
		o.idle = 10 * time.Second
	}
	r := &checkRun{done: make(chan error, 1)}
	decide := make(chan struct{})
	var once sync.Once
	stamps := &turnStamps{}
	r.opus = fake.New("opus", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Look at the cookie handling."))
		case o.decideWhen != nil && (strings.Contains(in.Content, "ANSWER from codex") ||
			in.FromAgent == "codex" && in.Type == domain.MsgAnswer):
			select {
			case <-decide:
			case <-time.After(10 * time.Second):
			}
			return fake.Reply(fake.Header(domain.MsgFinalDecision, "*", "Clear the cookie with Path=/."))
		}
		return fake.Turn{}
	})
	r.codex = fake.New("codex", func(_ int, task *domain.Task, in domain.Message) fake.Turn {
		if in.Type != domain.MsgDelegate {
			return fake.Turn{}
		}
		turn := stamps.add("codex", in)
		var cs domain.ChangeSetID
		if o.change != nil {
			cs = o.change(t, r.h, task.ID, turn)
		} else {
			cs = storeChangeSet(t, r.h, task.ID, "codex", turn)
		}
		return fake.Turn{Reply: codexAnswer.Reply, Usage: &ports.Usage{InputTokens: 10, CostUSD: 0.01, ChangeSet: cs}}
	})
	gw := newGateway()
	gw.add(r.opus, domain.RoleAuthority)
	gw.add(r.codex, domain.RoleImplementer)
	r.h = newHarnessOnWith(t, gw, gw, o.store, []time.Duration{20 * time.Millisecond},
		func(d *orchestrator.Deps) {
			d.Checker = fc
			d.IdleTimeout = o.idle
			if o.deps != nil {
				o.deps(d)
			}
		})
	if o.decideWhen != nil {
		r.h.orch.Events.Subscribe(func(e domain.Event) {
			if o.decideWhen(e) {
				once.Do(func() { close(decide) })
			}
		})
	}
	r.task = createTask(t, r.h, "opus", "opus", "codex")
	if o.before != nil {
		o.before(r.h, r.task.ID)
	}
	r.start()
	return r
}

// start runs the task, again after a pause.
func (r *checkRun) start() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	go func() {
		defer cancel()
		r.done <- r.h.orch.RunTask(ctx, r.task.ID)
	}()
}

// wait waits for the run to return.
func (r *checkRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not end")
		return nil
	}
}

// pause pauses the task as the human does, and waits for the run to end.
func (r *checkRun) pause(t *testing.T) {
	t.Helper()
	if err := r.h.orch.Pause(context.Background(), r.task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.wait(t); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func (r *checkRun) state(t *testing.T) *domain.Task {
	t.Helper()
	cur, err := r.h.orch.Tasks.Get(context.Background(), r.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return cur
}

func (r *checkRun) changeSet(t *testing.T, id domain.ChangeSetID) *domain.ChangeSet {
	t.Helper()
	cs, err := r.h.store.ChangeSets.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

// checked are the ChangeChecked events of the task.
func (r *checkRun) checked() []domain.Event {
	return r.h.eventsFor(domain.EvtChangeChecked, r.task.ID)
}

// checkedOf is the ChangeChecked event of change set cs, once it is out.
func (r *checkRun) checkedOf(t *testing.T, cs domain.ChangeSetID) domain.Event {
	t.Helper()
	var got domain.Event
	waitFor(t, func() bool {
		for _, e := range r.checked() {
			if e.Details["changeSet"] == string(cs) {
				got = e
				return true
			}
		}
		return false
	})
	return got
}

// notes are the notes of kind the orchestrator recorded for the task.
func (r *checkRun) notes(t *testing.T, kind string) []*domain.Message {
	t.Helper()
	msgs, err := r.h.store.Messages.ListByTask(context.Background(), r.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var out []*domain.Message
	for _, m := range msgs {
		if m.Metadata[domain.MetaOrchestrator] == kind {
			out = append(out, m)
		}
	}
	return out
}

// handed reports whether agent was handed text in a delivery.
func handed(agent *fake.Agent, text string) bool {
	for _, m := range agent.Received() {
		if strings.Contains(m.Content, text) {
			return true
		}
	}
	return false
}

// TestCriticalFindingPausesTask: a change set with a critical finding is
// rejected and the task paused, with a reason that names the finding and
// how to revert it. The author is told, at the task's next run, and the
// authority is not.
func TestCriticalFindingPausesTask(t *testing.T) {
	fc := answering([]domain.ChangeFinding{{ID: "F1", Check: "CC-SECRET", Severity: domain.SeverityCritical,
		Path: "config/app.env", Line: 4, Message: "Adds a private key."}}, nil)
	r := startCheckRun(t, fc, checkOpts{idle: 1500 * time.Millisecond})
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	const reason = "CS-001 contains F1 (CC-SECRET) in config/app.env line 4; revert it (:revert CS-1) or override"
	if cur := r.state(t); cur.State != domain.TaskPaused || cur.PauseReason != reason {
		t.Fatalf("task %s (%q), want paused (%q)", cur.State, cur.PauseReason, reason)
	}
	cs := r.changeSet(t, "CS-001")
	if cs.State != domain.ChangeRejected || !cs.Checked || len(cs.Findings) != 1 || cs.Findings[0].ID != "F1" {
		t.Fatalf("change set %+v", cs)
	}
	ev := r.checkedOf(t, "CS-001")
	if ev.Details["worst"] != "critical" || ev.Details["state"] != "rejected" || ev.AgentID != "codex" {
		t.Errorf("event %+v", ev)
	}
	notes := r.notes(t, "change-rejected")
	if len(notes) != 1 || notes[0].ToAgent != "codex" || notes[0].FromAgent != domain.OrchestratorID ||
		!strings.Contains(notes[0].Content, "your change CS-001") ||
		!strings.Contains(notes[0].Content, "F1 (CC-SECRET) in config/app.env line 4") {
		t.Fatalf("the author is told, and only the author: %+v", notes)
	}
	if handed(r.codex, "rejected your change") {
		t.Fatal("the note was handed over on a paused task")
	}

	// It reaches codex when the task runs again; the change set, checked,
	// is not checked again.
	if err := r.h.orch.Resume(context.Background(), r.task.ID); err != nil {
		t.Fatal(err)
	}
	r.start()
	_ = r.wait(t)
	if !handed(r.codex, "rejected your change CS-001") || handed(r.opus, "rejected") {
		t.Fatalf("codex was not told at the next run: %+v", r.codex.Received())
	}
	if got := fc.asked(); !slices.Equal(got, []domain.ChangeSetID{"CS-001"}) {
		t.Errorf("checked %v", got)
	}
}

// TestHarmfulBlocksUntilWaived: a harmful finding leaves the change set
// checked, not rejected, and the task running; the author and the
// authority are told of the harmful findings and of nothing less; and the
// checks gate fails until each harmful finding is waived, and passes after.
func TestHarmfulBlocksUntilWaived(t *testing.T) {
	found := []domain.ChangeFinding{
		{ID: "F1", Check: "CC-DELETE", Severity: domain.SeverityHarmful, Path: "src/", Message: "Deletes 9 files."},
		{ID: "F2", Check: "CC-SIZE", Severity: domain.SeveritySuspicious, Message: "A large change."},
		{ID: "F3", Check: "CC-TESTS", Severity: domain.SeverityHarmful, Path: "auth/cookie_test.go", Line: 3,
			Message: "Takes an assertion out."},
	}
	r := startCheckRun(t, answering(found, nil), checkOpts{})
	ev := r.checkedOf(t, "CS-001")
	waitFor(t, func() bool {
		return handed(r.codex, "in your change CS-001") && handed(r.opus, "in CS-001, codex's change")
	})
	r.pause(t)
	if ev.Details["worst"] != "harmful" || ev.Details["count"] != "3" || ev.Details["state"] != "checked" ||
		ev.Details["needsReview"] != "true" {
		t.Errorf("event %+v", ev)
	}
	if cur := r.state(t); cur.PauseReason != domain.PauseReasonHuman {
		t.Fatalf("a harmful finding does not pause the task: %q", cur.PauseReason)
	}
	notes := r.notes(t, "change-findings")
	var to []domain.AgentID
	for _, n := range notes {
		to = append(to, n.ToAgent)
		for _, want := range []string{"F1 (CC-DELETE) in src/, harmful: Deletes 9 files.",
			"F3 (CC-TESTS) in auth/cookie_test.go line 3, harmful: Takes an assertion out."} {
			if !strings.Contains(n.Content, want) {
				t.Errorf("the note to %s does not list %q: %s", n.ToAgent, want, n.Content)
			}
		}
		if strings.Contains(n.Content, "F2") {
			t.Errorf("a suspicious finding is listed: %s", n.Content)
		}
	}
	slices.Sort(to)
	if !slices.Equal(to, []domain.AgentID{"codex", "opus"}) {
		t.Fatalf("told %v, want the author and the authority", to)
	}

	cs := r.changeSet(t, "CS-001")
	if cs.State != domain.ChangeChecked || !cs.Checked {
		t.Fatalf("change set %+v", cs)
	}
	if g := domain.ChecksGate(cs); g.Status != domain.GateFailed || !strings.Contains(g.Reason, "F1, F3") {
		t.Fatalf("gate %+v", g)
	}
	waive := func(id, reason string) domain.GateResult {
		cur := r.changeSet(t, "CS-001")
		for i := range cur.Findings {
			if cur.Findings[i].ID == id {
				cur.Findings[i].Waived = reason
			}
		}
		if err := r.h.store.ChangeSets.Update(context.Background(), cur); err != nil {
			t.Fatal(err)
		}
		return domain.ChecksGate(r.changeSet(t, "CS-001"))
	}
	if g := waive("F1", "the old folder is meant to go"); g.Status != domain.GateFailed || !strings.Contains(g.Reason, "F3") {
		t.Fatalf("one of two waived: %+v", g)
	}
	if g := waive("F3", "the assertion moved"); g.Status != domain.GatePassed {
		t.Fatalf("each waived: %+v", g)
	}
}

// TestSuspiciousForcesReview: a suspicious finding leaves the change set
// checked and needing a review, with the checks gate passed; nobody is told
// and nothing is paused.
func TestSuspiciousForcesReview(t *testing.T) {
	r := startCheckRun(t, answering(findings(domain.SeveritySuspicious, domain.SeverityInfo), nil), checkOpts{
		decideWhen: func(e domain.Event) bool { return e.Type == domain.EvtChangeChecked },
	})
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if cur := r.state(t); cur.State != domain.TaskCompleted {
		t.Fatalf("task %s (%q)", cur.State, cur.PauseReason)
	}
	cs := r.changeSet(t, "CS-001")
	if cs.State != domain.ChangeChecked || !cs.Checked || !cs.NeedsReview() || len(cs.Findings) != 2 {
		t.Fatalf("change set %+v", cs)
	}
	if g := domain.ChecksGate(cs); g.Status != domain.GatePassed {
		t.Errorf("gate %+v", g)
	}
	ev := r.checkedOf(t, "CS-001")
	if ev.Details["worst"] != "suspicious" || ev.Details["needsReview"] != "true" ||
		!strings.HasSuffix(ev.Summary, "; it needs a review") {
		t.Errorf("event %+v", ev)
	}
	if n := len(r.notes(t, "change-findings")) + len(r.notes(t, "change-rejected")); n != 0 {
		t.Errorf("%d notes", n)
	}
}

// TestTheChangeCheckedEventSaysWhatWasFound: the event names the change set,
// the worst finding, how many there are and the state; a change set with
// nothing found says so.
func TestTheChangeCheckedEventSaysWhatWasFound(t *testing.T) {
	fc := &fakeChecker{check: func(_ context.Context, id domain.ChangeSetID) ([]domain.ChangeFinding, error) {
		if id == "CS-001" {
			return nil, nil
		}
		return findings(domain.SeverityInfo), nil
	}}
	r := startCheckRun(t, fc, checkOpts{
		before: func(h *harness, task domain.TaskID) { storeChangeSet(t, h, task, "codex", "") },
		decideWhen: func(e domain.Event) bool {
			return e.Type == domain.EvtChangeChecked && e.Details["changeSet"] == "CS-002"
		},
	})
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cs      domain.ChangeSetID
		details map[string]string
		summary string
	}{
		{"CS-001", map[string]string{"changeSet": "CS-001", "worst": "none", "count": "0", "state": "checked",
			"needsReview": "false"}, "CS-001 checked: no findings"},
		{"CS-002", map[string]string{"changeSet": "CS-002", "worst": "info", "count": "1", "state": "checked",
			"needsReview": "false"}, "CS-002 checked: 1 finding, the worst info (F1 (CC-TEST) in auth/cookie.go line 1)"},
	} {
		ev := r.checkedOf(t, c.cs)
		if fmt.Sprint(ev.Details) != fmt.Sprint(c.details) || ev.Summary != c.summary || ev.AgentID != "codex" {
			t.Errorf("%s: %q %v", c.cs, ev.Summary, ev.Details)
		}
	}
}

// TestAChangeSetRevertedWhileItsChecksRanStaysReverted: the human reverts a
// change set while it is checked; what the checks found is not recorded on
// it, and does not pause the task.
func TestAChangeSetRevertedWhileItsChecksRanStaysReverted(t *testing.T) {
	var r *checkRun
	fc := &fakeChecker{}
	fc.check = func(ctx context.Context, id domain.ChangeSetID) ([]domain.ChangeFinding, error) {
		if id != "CS-001" {
			return findings(domain.SeverityInfo), nil
		}
		cs, err := r.h.store.ChangeSets.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		cs.State = domain.ChangeReverted
		if err := r.h.store.ChangeSets.Update(ctx, cs); err != nil {
			return nil, err
		}
		return findings(domain.SeverityCritical), nil
	}
	r = startCheckRun(t, fc, checkOpts{
		before: func(h *harness, task domain.TaskID) { storeChangeSet(t, h, task, "codex", "") },
	})
	// The change sets are checked one after another, so the second one's
	// outcome comes after the first one's.
	r.checkedOf(t, "CS-002")
	r.pause(t)
	cs := r.changeSet(t, "CS-001")
	if cs.State != domain.ChangeReverted || cs.Checked || len(cs.Findings) != 0 {
		t.Fatalf("change set %+v", cs)
	}
	for _, e := range r.checked() {
		if e.Details["changeSet"] == "CS-001" {
			t.Fatalf("reported: %+v", e)
		}
	}
	if cur := r.state(t); cur.PauseReason != domain.PauseReasonHuman {
		t.Fatalf("paused for a reverted change: %q", cur.PauseReason)
	}
}

// bumpFirstCheck moves a change set on between the read and the write of
// the first checks recorded on it, as another writer would.
type bumpFirstCheck struct {
	ports.ChangeSetRepository
	mu      sync.Mutex
	bumped  bool
	updates int
}

func (b *bumpFirstCheck) Update(ctx context.Context, cs *domain.ChangeSet) error {
	b.mu.Lock()
	first := cs.Checked && !b.bumped
	if cs.Checked {
		b.updates++
		b.bumped = true
	}
	b.mu.Unlock()
	if first {
		cur, err := b.ChangeSetRepository.Get(ctx, cs.ID)
		if err != nil {
			return err
		}
		cur.Note = "touched meanwhile"
		if err := b.ChangeSetRepository.Update(ctx, cur); err != nil {
			return err
		}
	}
	return b.ChangeSetRepository.Update(ctx, cs)
}

// TestAVersionConflictIsReadAgain: a change set another writer moved on
// while the checks' outcome was written is read again, and the outcome
// written over what that writer left.
func TestAVersionConflictIsReadAgain(t *testing.T) {
	store := storage.NewInMemory()
	bump := &bumpFirstCheck{ChangeSetRepository: store.ChangeSets}
	store.ChangeSets = bump
	r := startCheckRun(t, answering(findings(domain.SeverityHarmful), nil), checkOpts{store: store,
		decideWhen: func(e domain.Event) bool {
			return e.Type == domain.EvtChangeChecked || e.Type == domain.EvtChangeCheckFailed
		}})
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	cs := r.changeSet(t, "CS-001")
	if cs.State != domain.ChangeChecked || !cs.Checked || len(cs.Findings) != 1 || cs.Note != "touched meanwhile" {
		t.Fatalf("change set %+v", cs)
	}
	if bump.updates != 2 {
		t.Errorf("%d writes, want the refused one and the one after", bump.updates)
	}
	if len(r.h.eventsFor(domain.EvtChangeCheckFailed, r.task.ID)) != 0 || len(r.checked()) != 1 {
		t.Errorf("events: %+v", r.h.snapshot())
	}
}

// TestACaptureWhoseEventWasLostIsCheckedWhenTheRunStarts: a change set
// stored while no run was live, or whose report was lost, is checked when
// the task's run starts, with no turn reporting it.
func TestACaptureWhoseEventWasLostIsCheckedWhenTheRunStarts(t *testing.T) {
	fc := answering(findings(domain.SeverityInfo), nil)
	r := startCheckRun(t, fc, checkOpts{
		before: func(h *harness, task domain.TaskID) {
			storeChangeSet(t, h, task, "codex", "")
			// One over already is not checked.
			id := storeChangeSet(t, h, task, "codex", "")
			cs, _ := h.store.ChangeSets.Get(context.Background(), id)
			cs.State = domain.ChangeSuperseded
			_ = h.store.ChangeSets.Update(context.Background(), cs)
		},
		change:     func(*testing.T, *harness, domain.TaskID, domain.TurnID) domain.ChangeSetID { return "" },
		decideWhen: func(e domain.Event) bool { return e.Type == domain.EvtChangeChecked },
	})
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if cs := r.changeSet(t, "CS-001"); cs.State != domain.ChangeChecked || !cs.Checked {
		t.Fatalf("change set %+v", cs)
	}
	if got := fc.asked(); !slices.Equal(got, []domain.ChangeSetID{"CS-001"}) {
		t.Errorf("checked %v", got)
	}
}

// TestASlowCheckDoesNotHoldUpTheRun: while a change set's checks run, the
// run goes on handling messages, to the end of the task.
func TestASlowCheckDoesNotHoldUpTheRun(t *testing.T) {
	release := make(chan struct{})
	var returned atomic.Bool
	fc := &fakeChecker{check: func(context.Context, domain.ChangeSetID) ([]domain.ChangeFinding, error) {
		<-release
		returned.Store(true)
		return findings(domain.SeverityCritical), nil
	}}
	defer close(release)
	r := startCheckRun(t, fc, checkOpts{decideWhen: func(e domain.Event) bool { return e.Type == domain.EvtChangeCaptured }})
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if returned.Load() {
		t.Fatal("the check ended before the run")
	}
	if cur := r.state(t); cur.State != domain.TaskCompleted {
		t.Fatalf("task %s (%q)", cur.State, cur.PauseReason)
	}
	if !handed(r.opus, "Logout clears Path=/api") || len(fc.asked()) != 1 {
		t.Fatalf("opus was not handed codex's answer while the check ran: %v", fc.asked())
	}
}

// TestACancelledRunLeavesTheChangeSetCaptured: a pause while a change set
// is checked abandons the check; what it comes back with is not applied,
// and the change set, still captured, is checked when the task runs again.
func TestACancelledRunLeavesTheChangeSetCaptured(t *testing.T) {
	release := make(chan struct{})
	var returned atomic.Bool
	var calls atomic.Int32
	fc := &fakeChecker{check: func(context.Context, domain.ChangeSetID) ([]domain.ChangeFinding, error) {
		if calls.Add(1) == 1 {
			<-release
			returned.Store(true)
			return findings(domain.SeverityCritical), nil
		}
		return findings(domain.SeverityInfo), nil
	}}
	r := startCheckRun(t, fc, checkOpts{})
	waitFor(t, func() bool { return len(fc.asked()) == 1 })
	r.pause(t)
	close(release)
	waitFor(t, returned.Load)
	time.Sleep(50 * time.Millisecond)
	cs := r.changeSet(t, "CS-001")
	if cs.State != domain.ChangeCaptured || cs.Checked || len(cs.Findings) != 0 {
		t.Fatalf("change set %+v", cs)
	}
	if len(r.checked()) != 0 || len(r.h.eventsFor(domain.EvtChangeCheckFailed, r.task.ID)) != 0 {
		t.Fatalf("an abandoned check is neither an outcome nor a failure: %+v", r.h.snapshot())
	}
	if cur := r.state(t); cur.PauseReason != domain.PauseReasonHuman {
		t.Fatalf("pause %q", cur.PauseReason)
	}

	if err := r.h.orch.Resume(context.Background(), r.task.ID); err != nil {
		t.Fatal(err)
	}
	r.start()
	r.checkedOf(t, "CS-001")
	r.pause(t)
	if cs := r.changeSet(t, "CS-001"); cs.State != domain.ChangeChecked || !cs.Checked {
		t.Fatalf("not checked at the next run: %+v", cs)
	}
}

// TestACriticalChangeBetweenTurnsPausesTheTaskAndTellsTheAuthority: changes
// found between turns, which no agent made, are checked like any other;
// a critical finding pauses the task, and the authority alone is told,
// that the change was made between turns.
func TestACriticalChangeBetweenTurnsPausesTheTaskAndTellsTheAuthority(t *testing.T) {
	fc := answering([]domain.ChangeFinding{{ID: "F1", Check: "CC-PROTECTED", Severity: domain.SeverityCritical,
		Path: ".git/hooks/pre-commit", Message: "Changes a protected file."}}, nil)
	r := startCheckRun(t, fc, checkOpts{
		change: func(t *testing.T, h *harness, task domain.TaskID, _ domain.TurnID) domain.ChangeSetID {
			// As the change monitor reports one at the start of a writing
			// turn.
			id := storeChangeSet(t, h, task, "", "")
			cs, err := h.store.ChangeSets.Get(context.Background(), id)
			if err != nil {
				t.Error(err)
				return ""
			}
			h.orch.ChangeCaptured(context.Background(), cs)
			return ""
		},
	})
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if cur := r.state(t); cur.State != domain.TaskPaused ||
		cur.PauseReason != "CS-001 contains F1 (CC-PROTECTED) in .git/hooks/pre-commit; revert it (:revert CS-1) or override" {
		t.Fatalf("task %s (%q)", cur.State, cur.PauseReason)
	}
	if cs := r.changeSet(t, "CS-001"); cs.State != domain.ChangeRejected || !cs.Checked {
		t.Fatalf("change set %+v", cs)
	}
	notes := r.notes(t, "change-rejected")
	if len(notes) != 1 || notes[0].ToAgent != "opus" || !strings.Contains(notes[0].Content, "made between turns") {
		t.Fatalf("the authority alone is told: %+v", notes)
	}
	if captured := r.h.eventsFor(domain.EvtChangeCaptured, r.task.ID); len(captured) != 1 || captured[0].AgentID != "" {
		t.Errorf("captured %+v", captured)
	}
	if ev := r.checkedOf(t, "CS-001"); ev.AgentID != "" || ev.Details["worst"] != "critical" {
		t.Errorf("event %+v", ev)
	}
}

// TestAFailedCheckNeverPassesTheChangeSet: checks that could not run leave
// the change set captured, with nothing recorded, even when the checker
// returned findings with its error; a failure is reported.
func TestAFailedCheckNeverPassesTheChangeSet(t *testing.T) {
	r := startCheckRun(t, answering(findings(domain.SeverityInfo), errors.New("the rules could not be read")), checkOpts{
		decideWhen: func(e domain.Event) bool { return e.Type == domain.EvtChangeCheckFailed },
	})
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	cs := r.changeSet(t, "CS-001")
	if cs.State != domain.ChangeCaptured || cs.Checked || len(cs.Findings) != 0 {
		t.Fatalf("change set %+v", cs)
	}
	if g := domain.ChecksGate(cs); g.Status != domain.GatePending {
		t.Errorf("gate %+v", g)
	}
	failed := r.h.eventsFor(domain.EvtChangeCheckFailed, r.task.ID)
	if len(failed) != 1 || failed[0].Details["changeSet"] != "CS-001" ||
		failed[0].Details["error"] != "the rules could not be read" || len(r.checked()) != 0 {
		t.Fatalf("events %+v", failed)
	}
}

// TestAnOutcomeIsAppliedOnlyToTheChangeThatWasChecked: an outcome that
// comes back as the run is cancelled is not applied; nor is one about a
// change set whose record no longer matches what was checked, which is a
// failure.
func TestAnOutcomeIsAppliedOnlyToTheChangeThatWasChecked(t *testing.T) {
	gw := newGateway()
	h := newHarnessOn(t, gw, gw, nil, nil)
	task := createTask(t, h, "opus", "opus", "codex")
	id := storeChangeSet(t, h, task.ID, "codex", "")
	cs, err := h.store.ChangeSets.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done, err := h.orch.ApplyCheckForTest(ctx, task.ID, id, cs.Hash, findings(domain.SeverityCritical), nil)
	if !done || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v %v", done, err)
	}
	done, err = h.orch.ApplyCheckForTest(context.Background(), task.ID, id, "sha256:another", findings(domain.SeverityInfo), nil)
	if done || err != nil || len(h.eventsFor(domain.EvtChangeCheckFailed, task.ID)) != 1 {
		t.Fatalf("another hash: %v %v %+v", done, err, h.snapshot())
	}
	if cur, _ := h.store.ChangeSets.Get(context.Background(), id); cur.State != domain.ChangeCaptured || cur.Checked {
		t.Fatalf("change set %+v", cur)
	}
	if cur, _ := h.orch.Tasks.Get(context.Background(), task.ID); cur.State == domain.TaskPaused {
		t.Fatal("paused")
	}
}
