package orchestrator_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// fakeVerifier answers each run with what answer returns, and records the
// runs it was asked for.
type fakeVerifier struct {
	mu     sync.Mutex
	reqs   []ports.VerifyRequest
	answer func(ctx context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error)
}

func (v *fakeVerifier) Run(ctx context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
	v.mu.Lock()
	v.reqs = append(v.reqs, req)
	answer := v.answer
	v.mu.Unlock()
	return answer(ctx, req)
}

func (v *fakeVerifier) Cancel(domain.VerificationRunID) {}

func (v *fakeVerifier) asked() []ports.VerifyRequest {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.reqs)
}

// ranOn are the names of the commands run on target, in order.
func (v *fakeVerifier) ranOn(target domain.ChangeSetID) []string {
	var out []string
	for _, r := range v.asked() {
		if r.ChangeSet == target {
			out = append(out, r.Name)
		}
	}
	return out
}

// ended is a run of req that ran once and ended as status.
func ended(req ports.VerifyRequest, s domain.VerificationStatus) *domain.VerificationRun {
	now := time.Now()
	return &domain.VerificationRun{ID: req.ID, TaskID: req.Task, ChangeSet: req.ChangeSet, Hash: req.Hash,
		Name: req.Name, Status: s, Attempts: 1, Backend: "none", StartedAt: now, EndedAt: now}
}

// endingAs is a verifier whose every run ends as status.
func endingAs(s domain.VerificationStatus) *fakeVerifier {
	return &fakeVerifier{answer: func(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		return ended(req, s), nil
	}}
}

// blockingUntilCancelled is a verifier whose runs on block go on until
// they are cancelled, and end then as the runner ends them, cancelled;
// started is told of each. Every other run passes.
func blockingUntilCancelled(block func(ports.VerifyRequest) bool, started chan<- ports.VerifyRequest) *fakeVerifier {
	return &fakeVerifier{answer: func(ctx context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		if !block(req) {
			return ended(req, domain.VerificationPassed), nil
		}
		started <- req
		<-ctx.Done()
		return ended(req, domain.VerificationCancelled), nil
	}}
}

// plan is a fixed set of verification commands in force.
type plan []ports.VerifyCommand

func (p plan) VerifyCommands() []ports.VerifyCommand { return p }

// command is a required verification command run at the points given.
func command(name string, when ...string) ports.VerifyCommand {
	return ports.VerifyCommand{Name: name, When: when, Required: true}
}

// verifying adds a verifier and its plan to the orchestrator's
// dependencies.
func verifying(v ports.Verifier, p plan) func(d *orchestrator.Deps) {
	return func(d *orchestrator.Deps) {
		d.Verifier, d.VerifyPlan = v, p
	}
}

// eventOf is the first event of type tp whose detail key is value, once it
// is out.
func (r *checkRun) eventOf(t *testing.T, tp domain.EventType, key, value string) domain.Event {
	t.Helper()
	var got domain.Event
	waitFor(t, func() bool {
		for _, e := range r.h.eventsFor(tp, r.task.ID) {
			if e.Details[key] == value {
				got = e
				return true
			}
		}
		return false
	})
	return got
}

// run is the stored verification run id.
func (r *checkRun) run(t *testing.T, id domain.VerificationRunID) *domain.VerificationRun {
	t.Helper()
	got, err := r.h.store.VerificationRuns.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// runEnded waits until the stored run id is no longer running, and
// returns it.
func (r *checkRun) runEnded(t *testing.T, id domain.VerificationRunID) *domain.VerificationRun {
	t.Helper()
	var got *domain.VerificationRun
	waitFor(t, func() bool {
		var err error
		got, err = r.h.store.VerificationRuns.Get(context.Background(), id)
		return err == nil && got.Status != domain.VerificationRunning
	})
	return got
}

// TestAfterChangeTriggersVerify: a change set that passed its checks is
// verified by every after-change command in force whose paths match it,
// and by no other: not one that runs only before a decision, not one that
// runs only when asked, not one whose paths it does not touch. The run is
// stored, numbered from the store, tied to the change set's hash, and
// evented as it starts and as it ends; the change set's gate passes.
func TestAfterChangeTriggersVerify(t *testing.T) {
	fv := endingAs(domain.VerificationPassed)
	docs := command("docs", ports.VerifyAfterChange)
	docs.Watches = func(p string) bool { return strings.HasPrefix(p, "docs/") }
	cookies := command("cookies", ports.VerifyAfterChange)
	cookies.Watches = func(p string) bool { return strings.HasPrefix(p, "auth/") }
	p := plan{command("unit", ports.VerifyAfterChange), command("e2e", ports.VerifyBeforeDecision),
		command("manual"), docs, cookies}
	r := startCheckRun(t, answering(nil, nil), checkOpts{deps: verifying(fv, p)})
	r.eventOf(t, domain.EvtVerificationPassed, "name", "cookies")
	r.pause(t)

	cs := r.changeSet(t, "CS-001")
	asked := fv.asked()
	if len(asked) != 2 || asked[0].Name != "unit" || asked[1].Name != "cookies" {
		t.Fatalf("ran %+v, want unit and cookies", asked)
	}
	for i, req := range asked {
		if req.ChangeSet != "CS-001" || req.Hash != cs.Hash || req.Task != r.task.ID ||
			req.ID != domain.FormatVerificationRunID(i+1) {
			t.Errorf("request %+v", req)
		}
	}
	runs, err := r.h.store.VerificationRuns.ListByTask(context.Background(), r.task.ID)
	if err != nil || len(runs) != 2 {
		t.Fatalf("stored %v %+v", err, runs)
	}
	for _, run := range runs {
		if run.Status != domain.VerificationPassed || run.ChangeSet != "CS-001" || run.Hash != cs.Hash ||
			run.EndedAt.IsZero() {
			t.Errorf("stored run %+v", run)
		}
	}
	started := r.eventOf(t, domain.EvtVerificationStarted, "run", "VR-001")
	if started.AgentID != "codex" || started.Details["trigger"] != ports.VerifyAfterChange ||
		started.Details["changeSet"] != "CS-001" || started.Details["hash"] != cs.Hash ||
		started.Summary != "unit started on CS-001 (VR-001)" {
		t.Errorf("started %+v", started)
	}
	passed := r.eventOf(t, domain.EvtVerificationPassed, "run", "VR-001")
	if passed.Summary != "unit passed on CS-001 (VR-001)" || passed.Details["status"] != "passed" ||
		passed.Details["trigger"] != ports.VerifyAfterChange || passed.Details["backend"] != "none" {
		t.Errorf("passed %+v", passed)
	}
	g, err := r.h.orch.VerificationGate(context.Background(), "CS-001")
	if err != nil || g.Status != domain.GatePassed || !strings.Contains(g.Reason, "unit (VR-001), cookies (VR-002)") {
		t.Errorf("gate %v %+v", err, g)
	}
}

// TestAChangeWithFindingsNotWaivedIsNotVerified: verification follows the
// checks; a change set whose checks gate failed waits for the human, and
// nothing is run on it.
func TestAChangeWithFindingsNotWaivedIsNotVerified(t *testing.T) {
	fv := endingAs(domain.VerificationPassed)
	r := startCheckRun(t, answering(findings(domain.SeverityHarmful), nil),
		checkOpts{deps: verifying(fv, plan{command("unit", ports.VerifyAfterChange)})})
	r.checkedOf(t, "CS-001")
	time.Sleep(100 * time.Millisecond)
	r.pause(t)
	if got := fv.asked(); len(got) != 0 {
		t.Fatalf("ran %+v on a change set whose checks failed", got)
	}
}

// TestNewerChangeCancelsRunning: a newer change set from the same author
// cancels the author's running verification of the older one and is
// verified in its place. The run cut short is stored as cancelled, with
// why, and counts for nothing: the older set's gate waits.
func TestNewerChangeCancelsRunning(t *testing.T) {
	started := make(chan ports.VerifyRequest, 4)
	fv := blockingUntilCancelled(func(req ports.VerifyRequest) bool { return req.ChangeSet == "CS-001" }, started)
	r := startCheckRun(t, answering(nil, nil), checkOpts{deps: verifying(fv, plan{command("unit", ports.VerifyAfterChange)})})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("CS-001 was never verified")
	}
	newer := storeChangeSet(t, r.h, r.task.ID, "codex", "")
	r.h.orch.ChangeCaptured(context.Background(), r.changeSet(t, newer))

	r.eventOf(t, domain.EvtVerificationPassed, "changeSet", string(newer))
	old := r.runEnded(t, "VR-001")
	if old.Status != domain.VerificationCancelled || old.Reason != "replaced by CS-002, a newer change from codex" {
		t.Errorf("the older run %+v", old)
	}
	ev := r.eventOf(t, domain.EvtVerificationCancelled, "run", "VR-001")
	if !strings.Contains(ev.Summary, "unit was cancelled on CS-001 (VR-001): replaced by CS-002") {
		t.Errorf("cancelled %+v", ev)
	}
	if g, _ := r.h.orch.VerificationGate(context.Background(), "CS-001"); g.Status != domain.GatePending {
		t.Errorf("a cancelled run counts for nothing: %+v", g)
	}
	if n := len(r.notes(t, "verification-failed")); n != 0 {
		t.Errorf("a cancelled run is no failure to tell: %d notes", n)
	}
	r.pause(t)
	if got := fv.ranOn(newer); !slices.Equal(got, []string{"unit"}) {
		t.Errorf("CS-002 verified by %v", got)
	}
}

// TestAnotherAuthorsChangeDoesNotCancel: only the same author's newer
// change replaces a running verification.
func TestAnotherAuthorsChangeDoesNotCancel(t *testing.T) {
	started := make(chan ports.VerifyRequest, 4)
	release := make(chan struct{})
	fv := &fakeVerifier{answer: func(ctx context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		if req.ChangeSet == "CS-001" {
			started <- req
			select {
			case <-release:
			case <-ctx.Done():
				return ended(req, domain.VerificationCancelled), nil
			}
		}
		return ended(req, domain.VerificationPassed), nil
	}}
	r := startCheckRun(t, answering(nil, nil), checkOpts{deps: verifying(fv, plan{command("unit", ports.VerifyAfterChange)})})
	<-started
	other := storeChangeSet(t, r.h, r.task.ID, "", "")
	r.h.orch.ChangeCaptured(context.Background(), r.changeSet(t, other))
	r.checkedOf(t, other)
	close(release)
	r.eventOf(t, domain.EvtVerificationPassed, "changeSet", string(other))
	r.pause(t)
	if got := r.run(t, "VR-001"); got.Status != domain.VerificationPassed {
		t.Errorf("codex's run was cut short by changes no agent made: %+v", got)
	}
}

// TestFailureNotifiesAuthorWithSummary: a run on a change set that did not
// pass is told to its author, in a note from the orchestrator that names
// the run and the change set and carries the run's summary and the path of
// its full log. The authority is not told of its supporter's change, and a
// run that never started (a command held for approval) is told to nobody.
func TestFailureNotifiesAuthorWithSummary(t *testing.T) {
	summary := "--- FAIL: TestCookiePath (0.00s)\n    cookie_test.go:12: got Path=/api, want Path=/"
	fv := &fakeVerifier{answer: func(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		run := ended(req, domain.VerificationFailed)
		if req.Name == "lint" {
			run.Status, run.Attempts = domain.VerificationError, 0
			run.Reason = "the verification command lint does not run: it waits for your approval"
			return run, nil
		}
		run.ExitCode, run.Passed, run.Failed, run.Summary = 1, 40, 2, summary
		run.Log = "/ws/.ritam/artifacts/" + string(req.Task) + "/" + string(req.ID) + ".log"
		return run, nil
	}}
	r := startCheckRun(t, answering(nil, nil), checkOpts{deps: verifying(fv,
		plan{command("unit", ports.VerifyAfterChange), command("lint", ports.VerifyAfterChange)})})
	waitFor(t, func() bool { return handed(r.codex, "unit failed on CS-001") })
	held := r.eventOf(t, domain.EvtVerificationFailed, "name", "lint")
	r.pause(t)

	notes := r.notes(t, "verification-failed")
	if len(notes) != 1 {
		t.Fatalf("notes %+v", notes)
	}
	n := notes[0]
	want := fmt.Sprintf("unit failed on CS-001 (VR-001): 2 failures\n\n%s\n\nFull log: /ws/.ritam/artifacts/%s/VR-001.log",
		summary, r.task.ID)
	if n.ToAgent != "codex" || n.FromAgent != domain.OrchestratorID || n.Type != domain.MsgInformation ||
		!strings.HasPrefix(n.Content, want) || n.Metadata["changeSet"] != "CS-001" ||
		n.Metadata["verificationRun"] != "VR-001" {
		t.Errorf("the note %+v", n)
	}
	if handed(r.opus, "unit failed") {
		t.Error("the authority was told of its supporter's change")
	}
	if held.Details["status"] != "error" || !strings.Contains(held.Summary, "waits for your approval") ||
		held.Details["reason"] == "" {
		t.Errorf("the run that never started says why: %+v", held)
	}
	if got := r.run(t, "VR-002"); got.Status != domain.VerificationError || !strings.Contains(got.Reason, "approval") {
		t.Errorf("stored %+v", got)
	}
	if g, _ := r.h.orch.VerificationGate(context.Background(), "CS-001"); g.Status != domain.GateFailed {
		t.Errorf("gate %+v", g)
	}
}

// TestAFailedChangeNoAgentMadeIsToldToTheAuthority: changes made between
// turns have no author on the task; the authority is told instead.
func TestAFailedChangeNoAgentMadeIsToldToTheAuthority(t *testing.T) {
	fv := &fakeVerifier{answer: func(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		if req.ChangeSet == "CS-002" {
			return ended(req, domain.VerificationTimeout), nil
		}
		return ended(req, domain.VerificationPassed), nil
	}}
	r := startCheckRun(t, answering(nil, nil), checkOpts{deps: verifying(fv, plan{command("unit", ports.VerifyAfterChange)})})
	r.eventOf(t, domain.EvtVerificationPassed, "changeSet", "CS-001")
	between := storeChangeSet(t, r.h, r.task.ID, "", "")
	r.h.orch.ChangeCaptured(context.Background(), r.changeSet(t, between))
	waitFor(t, func() bool { return handed(r.opus, "unit timed out on CS-002 (VR-002)") })
	r.pause(t)
	if handed(r.codex, "timed out") {
		t.Error("codex was told of a change it did not make")
	}
	if !handed(r.opus, "changes made between turns") {
		t.Error("the authority is not told who made it")
	}
}

// decisionRun is a task whose authority, opus, decides on codex's answer,
// and again whenever the orchestrator tells it its decision may go ahead or
// that verification did not pass.
func decisionRun(t *testing.T, fv ports.Verifier, p plan, requireApproval bool) *checkRun {
	t.Helper()
	r := &checkRun{done: make(chan error, 1)}
	decide := fake.Reply(fake.Header(domain.MsgFinalDecision, "*", "Clear the cookie with Path=/."))
	r.opus = fake.New("opus", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Fix the cookie handling."))
		case strings.Contains(in.Content, "ANSWER from codex") || in.FromAgent == "codex" && in.Type == domain.MsgAnswer,
			strings.Contains(in.Content, "Send your FINAL_DECISION again"),
			strings.Contains(in.Content, "Send FINAL_DECISION again to have it verified"),
			strings.Contains(in.Content, "verification of the workspace did not pass"):
			return decide
		}
		return fake.Turn{}
	})
	r.codex = fake.New("codex", func(_ int, task *domain.Task, in domain.Message) fake.Turn {
		if in.Type != domain.MsgDelegate {
			return fake.Turn{}
		}
		cs := storeChangeSet(t, r.h, task.ID, "codex", "")
		return fake.Turn{Reply: codexAnswer.Reply, Usage: &ports.Usage{InputTokens: 10, CostUSD: 0.01, ChangeSet: cs}}
	})
	gw := newGateway()
	gw.add(r.opus, domain.RoleAuthority)
	gw.add(r.codex, domain.RoleImplementer)
	r.h = newHarnessOnWith(t, gw, gw, nil, []time.Duration{20 * time.Millisecond}, func(d *orchestrator.Deps) {
		d.Checker = answering(nil, nil)
		d.IdleTimeout = 10 * time.Second
		d.RequireHumanApproval = requireApproval
		verifying(fv, p)(d)
	})
	r.task = createTask(t, r.h, "opus", "opus", "codex")
	r.start()
	return r
}

// TestBeforeDecisionRunsOnWorkspace: a FINAL_DECISION is held back while
// the before-decision commands run on the workspace as it stands, which is
// announced; the authority is told when they passed, and its decision,
// sent again, completes the task without running them again.
func TestBeforeDecisionRunsOnWorkspace(t *testing.T) {
	fv := endingAs(domain.VerificationPassed)
	r := decisionRun(t, fv, plan{command("unit", ports.VerifyBeforeDecision)}, false)
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t).State; st != domain.TaskCompleted {
		t.Fatalf("the task is %s", st)
	}
	asked := fv.asked()
	if len(asked) != 1 || asked[0].ChangeSet != "" || !strings.HasPrefix(asked[0].Hash, "sha256:") ||
		asked[0].Name != "unit" {
		t.Fatalf("ran %+v, want unit once on the workspace", asked)
	}
	deferred := r.h.eventsFor(domain.EvtDecisionDeferred, r.task.ID)
	blocked := r.h.eventsFor(domain.EvtReviewGateBlocked, r.task.ID)
	if len(deferred) != 1 || !strings.Contains(deferred[0].Summary, "verification of the workspace by unit") ||
		len(blocked) != 1 || blocked[0].Details["gate"] != "verification" || blocked[0].Details["status"] != "pending" {
		t.Errorf("deferred %+v, blocked %+v", deferred, blocked)
	}
	if n := r.notes(t, "gates-passed"); len(n) != 1 || n[0].ToAgent != "opus" ||
		!strings.Contains(n[0].Content, "the workspace passed verification: unit (VR-001)") {
		t.Errorf("gates passed %+v", n)
	}
	if n := r.notes(t, "decision-deferred"); len(n) != 1 || !strings.Contains(n[0].Content, "waits for verification") {
		t.Errorf("deferred note %+v", n)
	}
	if run := r.run(t, "VR-001"); run.ChangeSet != "" || run.Hash != asked[0].Hash ||
		run.Status != domain.VerificationPassed {
		t.Errorf("stored %+v", run)
	}
}

// TestAWorkspaceThatChangedIsVerifiedAgain: a change made while the
// workspace was verified makes a new workspace; the authority is told the
// verification is not complete, and its decision, sent again, waits for
// the commands on the workspace as it is now.
func TestAWorkspaceThatChangedIsVerifiedAgain(t *testing.T) {
	var r *checkRun
	var once sync.Once
	// The run may reach the verifier before decisionRun has returned.
	ready := make(chan struct{})
	fv := &fakeVerifier{answer: func(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		<-ready
		once.Do(func() { storeChangeSet(t, r.h, r.task.ID, "", "") })
		return ended(req, domain.VerificationPassed), nil
	}}
	r = decisionRun(t, fv, plan{command("unit", ports.VerifyBeforeDecision)}, false)
	close(ready)
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t).State; st != domain.TaskCompleted {
		t.Fatalf("the task is %s", st)
	}
	asked := fv.asked()
	if len(asked) != 2 || asked[0].Hash == asked[1].Hash || asked[0].ChangeSet != "" || asked[1].ChangeSet != "" {
		t.Fatalf("ran %+v, want unit twice on two workspaces", asked)
	}
	notes := r.notes(t, "decision-deferred")
	if len(notes) != 3 || !strings.Contains(notes[1].Content, "the verification of the workspace is not complete") {
		t.Errorf("deferred notes %+v", notes)
	}
}

// TestAFailedDecisionGateWaitsForTheHuman: a before-decision command that
// fails holds the decision for the human, with a caveat that says why and
// what they can do, and the run ends rather than waiting; the human's
// approval completes the task, and so the task never hangs on a gate that
// will not pass.
func TestAFailedDecisionGateWaitsForTheHuman(t *testing.T) {
	fv := endingAs(domain.VerificationFailed)
	r := decisionRun(t, fv, plan{command("unit", ports.VerifyBeforeDecision)}, false)
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t).State; st != domain.TaskAwaitingDecision {
		t.Fatalf("the task is %s, want it awaiting the human's decision", st)
	}
	if n := r.notes(t, "verification-failed"); len(n) != 1 || n[0].ToAgent != "opus" ||
		!strings.Contains(n[0].Content, "unit failed on the workspace (VR-001)") ||
		!strings.Contains(n[0].Content, "approve it anyway or reject it") {
		t.Errorf("the authority is told %+v", n)
	}
	var caveat *domain.Event
	for _, e := range r.h.eventsFor(domain.EvtDecisionCaveat, r.task.ID) {
		if e.Details["kind"] == "VERIFICATION_FAILED" {
			caveat = &e
		}
	}
	if caveat == nil || !strings.Contains(caveat.Summary, "approve it anyway, or reject it") ||
		!strings.Contains(caveat.Details["refs"], "VR-001") {
		t.Fatalf("caveat %+v", caveat)
	}
	d, err := r.h.orch.Decisions.Latest(context.Background(), r.task.ID)
	if err != nil || d.Status != domain.DecisionProposed ||
		!slices.Contains(d.Evidence, "CAVEAT: verification did not pass: unit failed on the workspace (VR-001)") {
		t.Fatalf("decision %v %+v", err, d)
	}
	if len(fv.asked()) != 1 {
		t.Errorf("ran %+v; a decision sent again on the same workspace runs nothing again", fv.asked())
	}
	if err := r.h.orch.Approve(context.Background(), r.task.ID, "the failure is known"); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t).State; st != domain.TaskCompleted {
		t.Fatalf("approved, the task is %s", st)
	}
}

// TestANotRequiredCommandDoesNotHoldTheDecision: a command that is not
// required runs before the decision and is reported, and holds nothing.
func TestANotRequiredCommandDoesNotHoldTheDecision(t *testing.T) {
	fv := endingAs(domain.VerificationFailed)
	lint := command("lint", ports.VerifyBeforeDecision)
	lint.Required = false
	r := decisionRun(t, fv, plan{lint}, false)
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t).State; st != domain.TaskCompleted {
		t.Fatalf("the task is %s", st)
	}
	if got := fv.ranOn(""); !slices.Equal(got, []string{"lint"}) {
		t.Errorf("ran %v", got)
	}
	r.eventOf(t, domain.EvtVerificationFailed, "run", "VR-001")
}

// TestFlakyAddsCaveat: a decision taken on a change whose run passed only
// after a failed attempt is accepted with a caveat that names the run, in
// the events and in the decision's evidence.
func TestFlakyAddsCaveat(t *testing.T) {
	fv := &fakeVerifier{answer: func(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		run := ended(req, domain.VerificationPassed)
		run.Attempts, run.Flaky = 2, true
		return run, nil
	}}
	r := startCheckRun(t, answering(nil, nil), checkOpts{
		deps:       verifying(fv, plan{command("unit", ports.VerifyAfterChange)}),
		decideWhen: func(e domain.Event) bool { return e.Type == domain.EvtVerificationPassed },
	})
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t).State; st != domain.TaskCompleted {
		t.Fatalf("the task is %s", st)
	}
	passed := r.eventOf(t, domain.EvtVerificationPassed, "run", "VR-001")
	if passed.Summary != "unit passed on CS-001 (VR-001), flaky: it passed on attempt 2" || passed.Details["flaky"] != "true" {
		t.Errorf("passed %+v", passed)
	}
	caveat := r.eventOf(t, domain.EvtDecisionCaveat, "kind", "FLAKY_VERIFICATION")
	if caveat.Summary != "unit was flaky (VR-001)" || caveat.Details["runs"] != "VR-001" {
		t.Errorf("caveat %+v", caveat)
	}
	d, err := r.h.orch.Decisions.Latest(context.Background(), r.task.ID)
	if err != nil || d.Status != domain.DecisionAccepted || !slices.Contains(d.Evidence, "CAVEAT: unit was flaky (VR-001)") {
		t.Fatalf("decision %v %+v", err, d)
	}
}

// TestAVerificationCaveatCannotBeSentByAnAgent: the mark that carries a
// verification caveat into the evidence is the orchestrator's alone.
func TestAVerificationCaveatCannotBeSentByAnAgent(t *testing.T) {
	r := startCheckRun(t, answering(nil, nil), checkOpts{
		deps:       verifying(endingAs(domain.VerificationPassed), plan{command("unit", ports.VerifyAfterChange)}),
		decideWhen: func(e domain.Event) bool { return e.Type == domain.EvtVerificationPassed },
	})
	_ = r.wait(t)
	d, err := r.h.orch.Decisions.Latest(context.Background(), r.task.ID)
	if err != nil || len(d.Evidence) != 0 {
		t.Fatalf("a decision with nothing to caveat: %v %+v", err, d)
	}
}

// TestOwnVerificationChangeStartsNoRun: what ritam's own verification
// wrote is captured as a change set of ritam's and checked, but verified by
// no command: verifying it would run the commands for ever.
func TestOwnVerificationChangeStartsNoRun(t *testing.T) {
	fv := endingAs(domain.VerificationPassed)
	r := startCheckRun(t, answering(nil, nil), checkOpts{deps: verifying(fv, plan{command("unit", ports.VerifyAfterChange)})})
	r.eventOf(t, domain.EvtVerificationPassed, "changeSet", "CS-001")
	own := storeChangeSet(t, r.h, r.task.ID, domain.OrchestratorID, "")
	r.h.orch.ChangeCaptured(context.Background(), r.changeSet(t, own))
	r.checkedOf(t, own)
	// Runs go one at a time, in order: a change set queued after it is
	// verified after any run it had.
	later := storeChangeSet(t, r.h, r.task.ID, "", "")
	r.h.orch.ChangeCaptured(context.Background(), r.changeSet(t, later))
	r.eventOf(t, domain.EvtVerificationPassed, "changeSet", string(later))
	r.pause(t)
	if got := fv.ranOn(own); len(got) != 0 {
		t.Fatalf("ritam's own change was verified by %v", got)
	}
	// Nor is it verified when the next run starts.
	if err := r.h.orch.Resume(context.Background(), r.task.ID); err != nil {
		t.Fatal(err)
	}
	r.start()
	time.Sleep(200 * time.Millisecond)
	r.pause(t)
	if got := fv.ranOn(own); len(got) != 0 {
		t.Fatalf("ritam's own change was verified at the next start by %v", got)
	}
	if g, err := r.h.orch.VerificationGate(context.Background(), own); err != nil || g.Status != domain.GatePassed {
		t.Errorf("own gate %v %+v", err, g)
	}
}

// TestPauseStopAndTheTasksEndCancelVerification: a run in progress ends
// with the task's run, whatever ends it, and is stored as cancelled; the
// next run's start verifies the change set again.
func TestPauseStopAndTheTasksEndCancelVerification(t *testing.T) {
	cases := map[string]func(t *testing.T, r *checkRun){
		"pause": func(t *testing.T, r *checkRun) { r.pause(t) },
		"stop": func(t *testing.T, r *checkRun) {
			if err := r.h.orch.Cancel(context.Background(), r.task.ID, "stop"); err != nil {
				t.Fatal(err)
			}
			_ = r.wait(t)
		},
	}
	for name, end := range cases {
		t.Run(name, func(t *testing.T) {
			started := make(chan ports.VerifyRequest, 4)
			fv := blockingUntilCancelled(func(req ports.VerifyRequest) bool { return req.ID == "VR-001" }, started)
			r := startCheckRun(t, answering(nil, nil), checkOpts{deps: verifying(fv, plan{command("unit", ports.VerifyAfterChange)})})
			<-started
			end(t, r)
			run := r.runEnded(t, "VR-001")
			if run.Status != domain.VerificationCancelled || run.Reason != "the task's run ended before it finished" {
				t.Fatalf("the run %+v", run)
			}
			r.eventOf(t, domain.EvtVerificationCancelled, "run", "VR-001")
			if name != "pause" {
				return
			}
			if err := r.h.orch.Resume(context.Background(), r.task.ID); err != nil {
				t.Fatal(err)
			}
			r.start()
			r.eventOf(t, domain.EvtVerificationPassed, "run", "VR-002")
			r.pause(t)
			if got := fv.ranOn("CS-001"); !slices.Equal(got, []string{"unit", "unit"}) {
				t.Errorf("ran %v", got)
			}
		})
	}
	t.Run("the task's end", func(t *testing.T) {
		started := make(chan ports.VerifyRequest, 4)
		fv := blockingUntilCancelled(func(ports.VerifyRequest) bool { return true }, started)
		r := startCheckRun(t, answering(nil, nil), checkOpts{
			deps:       verifying(fv, plan{command("unit", ports.VerifyAfterChange)}),
			decideWhen: func(e domain.Event) bool { return e.Type == domain.EvtVerificationStarted },
		})
		if err := r.wait(t); err != nil {
			t.Fatal(err)
		}
		if st := r.state(t).State; st != domain.TaskCompleted {
			t.Fatalf("a running verification held up the run loop: the task is %s", st)
		}
		if run := r.runEnded(t, "VR-001"); run.Status != domain.VerificationCancelled {
			t.Fatalf("the run %+v", run)
		}
	})
}

// TestARunLeftRunningIsEndedAtStartUp: a run a stopped ritam left running
// is stored as cancelled when ritam starts again, and announced.
func TestARunLeftRunningIsEndedAtStartUp(t *testing.T) {
	h := newHarnessOnWith(t, newGateway(), newGateway(), nil, nil, nil)
	task := createTask(t, h, "opus", "opus", "codex")
	ctx := context.Background()
	left := &domain.VerificationRun{ID: "VR-001", TaskID: task.ID, ChangeSet: "CS-001", Hash: "sha256:1",
		Name: "unit", Status: domain.VerificationRunning, StartedAt: time.Now()}
	done := &domain.VerificationRun{ID: "VR-002", TaskID: task.ID, Name: "unit", Hash: "sha256:2",
		Status: domain.VerificationFailed, StartedAt: time.Now(), EndedAt: time.Now()}
	for _, r := range []*domain.VerificationRun{left, done} {
		if err := h.store.VerificationRuns.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.orch.RecoverInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := h.store.VerificationRuns.Get(ctx, "VR-001")
	if got.Status != domain.VerificationCancelled || got.Reason != "ritam stopped while it ran" || got.EndedAt.IsZero() {
		t.Errorf("the run left running %+v", got)
	}
	if got, _ := h.store.VerificationRuns.Get(ctx, "VR-002"); got.Status != domain.VerificationFailed {
		t.Errorf("a run that ended is left as it was: %+v", got)
	}
	evs := h.eventsFor(domain.EvtVerificationCancelled, task.ID)
	if len(evs) != 1 || evs[0].Details["run"] != "VR-001" {
		t.Errorf("events %+v", evs)
	}
}

// TestAVerifierThatFailsIsNoPass: a run the verifier could not make, or
// that it returned still running, is stored as an error, which fails the
// gate; it is never taken for a pass.
func TestAVerifierThatFailsIsNoPass(t *testing.T) {
	fv := &fakeVerifier{answer: func(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		switch req.Name {
		case "broken":
			return nil, fmt.Errorf("no such task")
		case "nothing":
			return nil, nil
		}
		return ended(req, domain.VerificationRunning), nil
	}}
	r := startCheckRun(t, answering(nil, nil), checkOpts{deps: verifying(fv, plan{command("broken", ports.VerifyAfterChange),
		command("nothing", ports.VerifyAfterChange), command("stuck", ports.VerifyAfterChange)})})
	r.eventOf(t, domain.EvtVerificationFailed, "name", "stuck")
	r.pause(t)
	for id, reason := range map[domain.VerificationRunID]string{"VR-001": "could not be made: no such task",
		"VR-002": "returned no run", "VR-003": `no result (status "running")`} {
		if got := r.run(t, id); got.Status != domain.VerificationError || !strings.Contains(got.Reason, reason) {
			t.Errorf("%s: %+v", id, got)
		}
	}
	if g, _ := r.h.orch.VerificationGate(context.Background(), "CS-001"); g.Status != domain.GateFailed {
		t.Errorf("gate %+v", g)
	}
}

// TestVerificationKeepsThePlantedSecretsOut: what a command printed is
// cleared of the planted secrets before it is stored, evented or told to
// an agent.
func TestVerificationKeepsThePlantedSecretsOut(t *testing.T) {
	fv := &fakeVerifier{answer: func(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		run := ended(req, domain.VerificationFailed)
		run.Failed, run.Reason = 1, "exit status 1 near "+honeyKeyID
		run.Summary = "--- FAIL: TestKeys\n    keys_test.go:3: got " + honeySecret
		run.Notes = []string{"it printed " + honeyKeyID}
		run.Failures = []domain.TestFailure{{Name: "TestKeys" + honeyKeyID, Output: honeySecret}}
		return run, nil
	}}
	r := startCheckRun(t, answering(nil, nil), checkOpts{deps: func(d *orchestrator.Deps) {
		verifying(fv, plan{command("unit", ports.VerifyAfterChange)})(d)
		d.Secrets = honeyScanner{}
	}})
	waitFor(t, func() bool { return handed(r.codex, "unit failed on CS-001") })
	r.pause(t)
	noHoney(t, "the stored run", fmt.Sprintf("%+v", *r.run(t, "VR-001")))
	evs, err := r.h.store.Events.ListByTask(context.Background(), r.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		noHoney(t, "a stored event", fmt.Sprintf("%+v", e))
	}
	for _, m := range r.notes(t, "verification-failed") {
		noHoney(t, "a note", m.Content)
	}
	for _, m := range r.codex.Received() {
		noHoney(t, "codex", m.Content)
	}
}

// TestTheVerificationGateOfAChangeSet: the gate counts the required
// after-change commands whose paths the change set touches, and only their
// latest runs on its current hash.
func TestTheVerificationGateOfAChangeSet(t *testing.T) {
	ctx := context.Background()
	onDocs := command("unit", ports.VerifyAfterChange)
	onDocs.Watches = func(p string) bool { return strings.HasPrefix(p, "docs/") }
	renamed := command("unit", ports.VerifyAfterChange)
	renamed.Watches = func(p string) bool { return p == "auth/old.go" }
	optional := command("unit", ports.VerifyAfterChange)
	optional.Required = false
	cases := []struct {
		name   string
		plan   plan
		off    bool
		agent  domain.AgentID
		status domain.VerificationStatus
		older  bool
		want   domain.GateStatus
	}{
		{name: "passed", plan: plan{command("unit", ports.VerifyAfterChange)}, status: domain.VerificationPassed,
			want: domain.GatePassed},
		{name: "failed", plan: plan{command("unit", ports.VerifyAfterChange)}, status: domain.VerificationFailed,
			want: domain.GateFailed},
		{name: "error", plan: plan{command("unit", ports.VerifyAfterChange)}, status: domain.VerificationError,
			want: domain.GateFailed},
		{name: "timeout", plan: plan{command("unit", ports.VerifyAfterChange)}, status: domain.VerificationTimeout,
			want: domain.GateFailed},
		{name: "no run yet", plan: plan{command("unit", ports.VerifyAfterChange)}, want: domain.GatePending},
		{name: "a pass on an older hash", plan: plan{command("unit", ports.VerifyAfterChange)},
			status: domain.VerificationPassed, older: true, want: domain.GatePending},
		{name: "paths it does not touch", plan: plan{onDocs}, want: domain.GatePassed},
		{name: "a rename from a path it watches", plan: plan{renamed}, want: domain.GatePending},
		{name: "not required", plan: plan{optional}, status: domain.VerificationFailed, want: domain.GatePassed},
		{name: "runs only before a decision", plan: plan{command("unit", ports.VerifyBeforeDecision)},
			want: domain.GatePassed},
		{name: "ritam's own change", plan: plan{command("unit", ports.VerifyAfterChange)},
			agent: domain.OrchestratorID, want: domain.GatePassed},
		{name: "verification off", plan: plan{command("unit", ports.VerifyAfterChange)}, off: true,
			want: domain.GatePassed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarnessOnWith(t, newGateway(), newGateway(), nil, nil, func(d *orchestrator.Deps) {
				if !c.off {
					verifying(endingAs(domain.VerificationPassed), c.plan)(d)
				}
			})
			files := []domain.FileChange{{Path: "auth/cookie.go", Op: domain.FileModified},
				{Path: "auth/new.go", OldPath: "auth/old.go", Op: domain.FileRenamed}}
			agent := cmpAgent(c.agent, "codex")
			cs := &domain.ChangeSet{ID: "CS-001", TaskID: "T", AgentID: agent, Files: files,
				Hash: domain.ChangeSetHash(files), State: domain.ChangeChecked, Checked: true}
			if err := h.store.ChangeSets.Create(ctx, cs); err != nil {
				t.Fatal(err)
			}
			if c.status != "" {
				hash := cs.Hash
				if c.older {
					hash = "sha256:older"
				}
				if err := h.store.VerificationRuns.Create(ctx, &domain.VerificationRun{ID: "VR-001", TaskID: "T",
					ChangeSet: "CS-001", Hash: hash, Name: "unit", Status: c.status}); err != nil {
					t.Fatal(err)
				}
			}
			g, err := h.orch.VerificationGate(ctx, "CS-001")
			if err != nil || g.Status != c.want || g.Kind != domain.GateVerification {
				t.Fatalf("got %v %+v, want %s", err, g, c.want)
			}
		})
	}
}

func cmpAgent(a, or domain.AgentID) domain.AgentID {
	if a != "" {
		return a
	}
	return or
}
