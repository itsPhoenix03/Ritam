package orchestrator_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// The end-to-end scenarios of change review that the change sets' gates
// make possible. Scenario 3 is with the supersession tests (gaterun_test.go).

// TestScenario1 is the happy path: codex changes two files in CS-1, whose
// checks are clean; sonnet is asked for its review and approves with
// change=CS-1; unit passes after the change; and the authority's
// FINAL_DECISION is accepted.
func TestScenario1(t *testing.T) {
	fv := endingAs(domain.VerificationPassed)
	r := newGateRun(t, gateOpts{deps: verifying(fv, plan{command("unit", ports.VerifyAfterChange)})})
	r.start()
	final := r.finish(t)
	acceptedOnce(t, r, final)
	cs := r.changeSet(t, "CS-001")
	if len(cs.Files) != 2 || !cs.Checked || len(cs.Findings) != 0 {
		t.Fatalf("CS-001 %+v", cs)
	}
	if n := requestsFor(t, r.h, r.task.ID, "sonnet", "CS-1"); n != 1 {
		t.Errorf("sonnet was asked %d times", n)
	}
	if rs := reviewsOf(t, r.h, "CS-001"); len(rs) != 1 || rs[0].Verdict != domain.VerdictApprove || !rs[0].Counts(cs) {
		t.Errorf("reviews %+v", rs)
	}
	if got := fv.ranOn("CS-001"); len(got) != 1 || got[0] != "unit" {
		t.Errorf("ran %v on CS-001", got)
	}
	n := r.notes(t, "gates-passed")
	if len(n) != 1 || !strings.Contains(n[0].Content, "CS-001 was approved by sonnet") ||
		!strings.Contains(n[0].Content, "CS-001 passed verification: unit") {
		t.Errorf("gates passed %+v", n)
	}
}

// TestScenario4 is the failing tests: unit fails on CS-1, and codex is
// handed the failures; it fixes them in CS-2, on which unit passes; the
// authority's deferred decision is told every gate passed, and is accepted
// when sent again.
func TestScenario4(t *testing.T) {
	summary := "--- FAIL: TestCookiePath (0.00s)\n--- FAIL: TestCookieExpiry (0.00s)"
	var deferred <-chan struct{}
	fv := &fakeVerifier{answer: func(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
		if req.ChangeSet != "CS-001" {
			return ended(req, domain.VerificationPassed), nil
		}
		// unit fails on CS-1 once the authority's decision waits for it.
		wait10(deferred)
		run := ended(req, domain.VerificationFailed)
		run.ExitCode, run.Passed, run.Failed, run.Summary = 1, 40, 2, summary
		return run, nil
	}}
	p := domain.DefaultReviewPolicy()
	p.Required = 0
	r := newGateRun(t, gateOpts{
		policy: &p,
		deps:   verifying(fv, plan{command("unit", ports.VerifyAfterChange)}),
		again:  func(in domain.Message) bool { return strings.Contains(in.Content, "unit failed on CS-001") },
	})
	deferred = r.once(domain.EvtDecisionDeferred, nil)
	r.start()
	final := r.finish(t)
	acceptedOnce(t, r, final)
	if !handed(r.codex, "TestCookiePath") || !handed(r.codex, "TestCookieExpiry") {
		t.Error("codex was not handed the two failures")
	}
	failed := r.notes(t, "verification-failed")
	var toOpus int
	for _, m := range failed {
		if m.ToAgent == "opus" {
			toOpus++
			if !strings.Contains(m.Content, "verification of CS-001 did not pass: unit") {
				t.Errorf("the authority is told %q", m.Content)
			}
		}
	}
	if toOpus != 1 {
		t.Errorf("the authority was told of the failure %d times", toOpus)
	}
	if old := r.changeSet(t, "CS-001"); old.State != domain.ChangeSuperseded {
		t.Errorf("CS-001 is %s", old.State)
	}
	n := r.notes(t, "gates-passed")
	if len(n) != 1 || !strings.Contains(n[0].Content, "CS-002 passed verification: unit") {
		t.Errorf("gates passed %+v", n)
	}
	if d := r.h.eventsFor(domain.EvtDecisionDeferred, r.task.ID); len(d) != 1 {
		t.Errorf("deferred %+v", d)
	}
}

// TestScenario5 is no reviewer: codex, the authority, made the change,
// and the task's only other agent is an observer, so no agent can review
// it; codex's decision is held, with a reason that tells the human so,
// and the human's :approve-change CS-1 lets it through, recorded as the
// human's override.
func TestScenario5(t *testing.T) {
	var h *harness
	codex := fake.New("codex", func(_ int, task *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			cs := storeFiles(t, h, task.ID, "codex", cookieFiles(1))
			return fake.Turn{Reply: fake.Header(domain.MsgInformation, "obs", "Logout clears the cookie now."),
				Usage: &ports.Usage{InputTokens: 10, ChangeSet: cs}}
		case strings.Contains(in.Content, "Decide now."), strings.Contains(in.Content, "Send your FINAL_DECISION again"):
			return decide
		case strings.Contains(in.Content, "because work is still outstanding"):
			// obs was handed codex's note and is on its turn; sent again
			// once it is done, as the note asks.
			return fake.Turn{Latency: 20 * time.Millisecond, Reply: decide.Reply}
		}
		return fake.Turn{}
	})
	obs := fake.New("obs", func(int, *domain.Task, domain.Message) fake.Turn { return fake.Turn{} })
	gw := newGateway()
	gw.add(codex, domain.RoleAuthority)
	gw.add(obs, domain.RoleObserver)
	h = newHarnessOnWith(t, gw, gw, nil, []time.Duration{20 * time.Millisecond}, func(d *orchestrator.Deps) {
		d.IdleTimeout = 10 * time.Second
		gatesOn(d)
	})
	task := createTask(t, h, "codex", "codex", "obs")
	r := &gateRun{checkRun: &checkRun{h: h, task: task, done: make(chan error, 1)}}
	checked := r.once(domain.EvtChangeChecked, nil)
	blocked := r.once(domain.EvtReviewGateBlocked, nil)
	r.start()
	wait10(checked)
	// The human tells codex to finish, now that its change is in.
	if err := h.orch.SendInstruction(context.Background(), task.ID, "codex", "Decide now."); err != nil {
		t.Fatal(err)
	}
	wait10(blocked)
	b := h.eventsFor(domain.EvtReviewGateBlocked, task.ID)
	if len(b) != 1 || !strings.Contains(b[0].Summary,
		"CS-001 waits for 1 review (no agent of the task can review it: the human may approve it with :approve-change CS-1)") {
		t.Fatalf("blocked %+v", b)
	}
	if err := h.orch.ApproveChange(context.Background(), "CS-1", "looks fine"); err != nil {
		t.Fatal(err)
	}
	final := r.finish(t)
	if final.State != domain.TaskCompleted {
		t.Fatalf("the task is %s (%s)", final.State, final.PauseReason)
	}
	var approvals []string
	for _, e := range h.eventsFor(domain.EvtHumanOverride, task.ID) {
		if strings.HasPrefix(e.Summary, "APPROVE-CHANGE") {
			approvals = append(approvals, e.Summary)
		}
	}
	if len(approvals) != 1 || approvals[0] != "APPROVE-CHANGE CS-1: looks fine" {
		t.Errorf("overrides %q", approvals)
	}
	if n := len(reviewRequests(t, h, task.ID)); n != 0 {
		t.Errorf("%d review requests; nobody could be asked", n)
	}
}
