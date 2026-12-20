package orchestrator_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// gatesOn turns on the change sets' gates, with a checker, which they
// need.
func gatesOn(d *orchestrator.Deps) {
	d.GateChanges = true
	if d.Checker == nil {
		d.Checker = answering(nil, nil)
	}
}

// newGatedReviewRig is the review rig with the change sets' gates on.
func newGatedReviewRig(t *testing.T) *reviewRig {
	t.Helper()
	return newReviewRigWith(t, true, gatesOn)
}

// review routes from's REVIEW of the change set named change, with the
// verdict given ("" for none), and returns the message and what Route
// said.
func (r *reviewRig) review(from domain.AgentID, change, verdict string) (*domain.Message, error) {
	md := map[string]string{domain.MetaChange: change}
	if verdict != "" {
		md[domain.MetaVerdict] = verdict
	}
	m := &domain.Message{FromAgent: from, ToAgent: "opus", Type: domain.MsgReview, Content: "Read it.", Metadata: md}
	return m, r.h.orch.Bus.Route(context.Background(), r.task, m)
}

// reviewsOf are the reviews stored for change set id.
func reviewsOf(t *testing.T, h *harness, id domain.ChangeSetID) []*domain.ChangeReview {
	t.Helper()
	rs, err := h.store.ChangeReviews.ListByChangeSet(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// gateOf is the result of the gate of kind for change set id, as a
// decision would read it now; the zero result when it has none.
func gateOf(t *testing.T, h *harness, task domain.TaskID, id domain.ChangeSetID, kind domain.GateKind) domain.GateResult {
	t.Helper()
	reports, err := h.orch.GateReports(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	for _, rep := range reports {
		if rep.ChangeSet != id {
			continue
		}
		for _, g := range rep.Results {
			if g.Kind == kind {
				return g
			}
		}
	}
	return domain.GateResult{}
}

// checkedSet records a change set of codex's that passed its checks.
func (r *reviewRig) checkedSet(t *testing.T) *domain.ChangeSet {
	t.Helper()
	return r.changeSet(t, func(cs *domain.ChangeSet) {
		cs.State, cs.Checked = domain.ChangeChecked, true
	})
}

// TestReviewBoundToHash: a REVIEW that names a change set is stored with
// the hash of the change it judged, the request it answers and its
// verdict, and passes the change set's review gate. One that answers a
// request made for another hash of the change set is bound to that hash,
// and counts for nothing.
func TestReviewBoundToHash(t *testing.T) {
	ctx := context.Background()
	r := newGatedReviewRig(t)
	cs := r.checkedSet(t)
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateReview); g.Status != domain.GatePending ||
		!strings.Contains(g.Reason, "CS-001 waits for 1 review") {
		t.Fatalf("before any review: %+v", g)
	}
	req, err := r.h.orch.RequestReview(ctx, cs.ID, "rev")
	if err != nil {
		t.Fatal(err)
	}
	// The stored form of the id, with its zeros, names it as CS-1 does.
	m, err := r.review("rev", "CS-001", "approve")
	if err != nil {
		t.Fatal(err)
	}
	rs := reviewsOf(t, r.h, cs.ID)
	if len(rs) != 1 || rs[0].Hash != cs.Hash || rs[0].Request != req.ID || rs[0].MessageID != m.ID ||
		rs[0].Reviewer != "rev" || rs[0].Verdict != domain.VerdictApprove || rs[0].Stale || rs[0].TaskID != r.task.ID {
		t.Fatalf("stored %+v, want rev's approval of %s answering %s", rs, cs.Hash, req.ID)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateReview); g.Status != domain.GatePassed ||
		g.Reason != "CS-001 was approved by rev" {
		t.Errorf("approved: %+v", g)
	}
	if e := r.h.eventsFor(domain.EvtChangeReviewed, r.task.ID); len(e) != 1 || e[0].Summary != "rev reviewed CS-001: approve" ||
		e[0].Details["hash"] != cs.Hash || e[0].Details["request"] != string(req.ID) {
		t.Errorf("events %+v", e)
	}

	// A request for a hash the change set no longer has: the review
	// answering it judged that change, not this one.
	other := r.checkedSet(t)
	old := &domain.Message{FromAgent: domain.OrchestratorID, ToAgent: "rev", Type: domain.MsgReviewRequest,
		RequiresResponse: true, Content: "Review CS-2.",
		Metadata: map[string]string{domain.MetaChange: other.ID.Short(), domain.MetaChangeHash: "sha256:older"}}
	if err := r.h.orch.Bus.Route(ctx, r.task, old); err != nil {
		t.Fatal(err)
	}
	if _, err := r.review("rev", "cs-2", "approve"); err != nil {
		t.Fatal(err)
	}
	if rs := reviewsOf(t, r.h, other.ID); len(rs) != 1 || rs[0].Hash != "sha256:older" || rs[0].Request != old.ID {
		t.Fatalf("stored %+v, want it bound to the hash it was asked about", rs)
	}
	if g := gateOf(t, r.h, r.task.ID, other.ID, domain.GateReview); g.Status != domain.GatePending {
		t.Errorf("a review of another hash passed the gate: %+v", g)
	}
}

// TestReviewFromIneligibleIgnoredForGate: the author's REVIEW of its own
// change is delivered as advice, its sender told why it counts for
// nothing, and nothing is stored; an observer may not send one at all; a
// REVIEW that names no change set is advice as before. A reviewer made an
// observer after approving no longer passes the gate.
func TestReviewFromIneligibleIgnoredForGate(t *testing.T) {
	ctx := context.Background()
	r := newGatedReviewRig(t)
	cs := r.checkedSet(t)
	m, err := r.review("codex", "CS-1", "approve")
	if err != nil {
		t.Fatalf("the author's review is advice, not refused: %v", err)
	}
	if got := m.Metadata[ports.ProtocolProblemsMetadataKey]; !strings.Contains(got,
		"your REVIEW of CS-1 counts for no gate (codex made CS-1") || !strings.Contains(got, "delivered as advice") {
		t.Errorf("the author is told %q", got)
	}
	if _, err := r.review("obs", "CS-1", "approve"); err == nil {
		t.Error("an observer's REVIEW was taken")
	}
	plain := &domain.Message{FromAgent: "rev", ToAgent: "opus", Type: domain.MsgReview, Content: "Looks fine.",
		Metadata: map[string]string{domain.MetaVerdict: "approve"}}
	if err := r.h.orch.Bus.Route(ctx, r.task, plain); err != nil {
		t.Fatal(err)
	}
	if rs := reviewsOf(t, r.h, cs.ID); len(rs) != 0 {
		t.Fatalf("stored %+v", rs)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateReview); g.Status != domain.GatePending {
		t.Errorf("an author's or an unnamed review passed the gate: %+v", g)
	}
	if e := r.h.eventsFor(domain.EvtChangeReviewed, r.task.ID); len(e) != 0 {
		t.Errorf("announced %+v", e)
	}

	if _, err := r.review("rev", "CS-1", "approve"); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateReview); g.Status != domain.GatePassed {
		t.Fatalf("rev's approval: %+v", g)
	}
	if err := r.h.orch.SetRole(ctx, r.task.ID, "rev", domain.RoleObserver); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateReview); g.Status != domain.GatePending {
		t.Errorf("the approval of an agent now an observer passed the gate: %+v", g)
	}
}

// TestAReviewOfAnUnknownChangeSetIsRefused: a REVIEW naming a change set
// that does not exist, or another task's, or naming one with no verdict,
// is refused as a protocol problem: not recorded, and its sender told. An
// unreadable verdict is refused as before.
func TestAReviewOfAnUnknownChangeSetIsRefused(t *testing.T) {
	ctx := context.Background()
	r := newGatedReviewRig(t)
	r.checkedSet(t)
	elsewhere, err := r.h.orch.CreateTask(ctx, ports.CreateTaskInput{Title: "Another task", Authority: "opus",
		Participants: []domain.AgentID{"opus", "codex"}})
	if err != nil {
		t.Fatal(err)
	}
	theirs := addChangeSet(t, r.h, elsewhere.ID, nil)
	for _, tc := range []struct{ change, verdict, says string }{
		{"CS-9", "approve", "unknown change set CS-9: no change set of " + string(r.task.ID) + " has that id"},
		{theirs.ID.Short(), "approve", "unknown change set " + theirs.ID.Short()},
		{"CS-1", "", "a REVIEW of a change set (change=CS-1) needs a verdict: approve, changes or reject"},
		{"CS-1", "maybe", "verdict"},
	} {
		_, err := r.review("rev", tc.change, tc.verdict)
		var v *orchestrator.Violation
		if !errors.As(err, &v) || v.Kind != orchestrator.ViolationProtocol || !strings.Contains(v.Reason, tc.says) {
			t.Errorf("change=%s verdict=%q: %v, want a protocol problem saying %q", tc.change, tc.verdict, err, tc.says)
		}
	}
	msgs, err := r.h.store.Messages.ListByTask(ctx, r.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Type == domain.MsgReview {
			t.Errorf("a refused REVIEW was recorded: %+v", m)
		}
	}
	if n := len(r.h.eventsFor(domain.EvtValidationRejected, r.task.ID)); n != 4 {
		t.Errorf("%d refusals recorded, want 4", n)
	}
	if rs, _ := r.h.store.ChangeReviews.ListByTask(ctx, r.task.ID); len(rs) != 0 {
		t.Errorf("stored %+v", rs)
	}
}

// TestEachVerdictMovesTheGate: changes fails the review gate and leaves
// the change set as it is; reject fails it and rejects the change set; the
// reviewer may change its mind, and its latest verdict is the one read.
func TestEachVerdictMovesTheGate(t *testing.T) {
	r := newGatedReviewRig(t)
	cs := r.checkedSet(t)
	if _, err := r.review("rev", "CS-1", "changes"); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateReview); g.Status != domain.GateFailed ||
		g.Reason != "CS-001: changes requested by rev" {
		t.Errorf("changes: %+v", g)
	}
	if st := r.stateOf(t, cs.ID); st != domain.ChangeChecked {
		t.Errorf("changes requested left it %s", st)
	}
	if _, err := r.review("rev", "CS-1", "approve"); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateReview); g.Status != domain.GatePassed {
		t.Errorf("approved after all: %+v", g)
	}
	if _, err := r.review("rev", "CS-1", "reject"); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateReview); g.Status != domain.GateFailed ||
		g.Reason != "CS-001 was rejected by rev" {
		t.Errorf("reject: %+v", g)
	}
	if st := r.stateOf(t, cs.ID); st != domain.ChangeRejected {
		t.Errorf("rejected, it is %s", st)
	}
	e := r.h.eventsFor(domain.EvtChangeReviewed, r.task.ID)
	if len(e) != 3 || e[2].Summary != "rev reviewed CS-001: reject; CS-001 is rejected" {
		t.Errorf("events %+v", e)
	}
}

func (r *reviewRig) stateOf(t *testing.T, id domain.ChangeSetID) domain.ChangeState {
	t.Helper()
	cs, err := r.h.store.ChangeSets.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return cs.State
}

// TestHumanApproveChangeSatisfiesGate: :approve-change stores the human's
// approval of the change set as it stands, which passes its review gate
// whatever its reviewers said, and its human gate, and is recorded as the
// human's override. A finished change set or task has nothing to approve.
func TestHumanApproveChangeSatisfiesGate(t *testing.T) {
	ctx := context.Background()
	r := newGatedReviewRig(t)
	p := domain.DefaultReviewPolicy()
	p.Human = true
	if err := r.h.orch.SetReviewPolicy(ctx, r.task.ID, p); err != nil {
		t.Fatal(err)
	}
	r.task, _ = r.h.orch.Tasks.Get(ctx, r.task.ID)
	cs := r.checkedSet(t)
	if _, err := r.review("rev", "CS-1", "reject"); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateHuman); g.Status != domain.GatePending ||
		g.Reason != "CS-001 waits for the human's approval (:approve-change CS-1)" {
		t.Errorf("human gate before: %+v", g)
	}
	if err := r.h.orch.ApproveChange(ctx, "CS-001", "looks fine"); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateReview); g.Status != domain.GatePassed ||
		g.Reason != "CS-001 was approved by the human" {
		t.Errorf("review gate: %+v", g)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateHuman); g.Status != domain.GatePassed {
		t.Errorf("human gate: %+v", g)
	}
	rs := reviewsOf(t, r.h, cs.ID)
	if last := rs[len(rs)-1]; last.Reviewer != domain.HumanAgentID || last.Hash != cs.Hash || last.Note != "looks fine" ||
		last.Verdict != domain.VerdictApprove || last.MessageID == "" {
		t.Errorf("stored %+v", last)
	}
	if o := r.h.eventsFor(domain.EvtHumanOverride, r.task.ID); len(o) != 1 ||
		o[0].Summary != "APPROVE-CHANGE CS-1: looks fine" || o[0].Details["changeSet"] != "CS-001" {
		t.Errorf("override %+v", o)
	}

	gone := r.changeSet(t, func(cs *domain.ChangeSet) { cs.State = domain.ChangeReverted })
	if err := r.h.orch.ApproveChange(ctx, gone.ID, ""); err == nil ||
		!strings.Contains(err.Error(), "nothing left to approve") {
		t.Errorf("a reverted change set: %v", err)
	}
	reports, err := r.h.orch.GateReports(ctx, r.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, rep := range reports {
		if rep.ChangeSet == gone.ID {
			t.Errorf("a reverted change set holds the decision: %+v", rep)
		}
	}
	if err := r.h.orch.ApproveChange(ctx, "CS-099", ""); err == nil {
		t.Error("an unknown change set was approved")
	}
}

// TestWaiveFindingPassesTheChecksGate: :waive records the reason on the
// one finding it names, which then lets the checks gate pass, and is the
// human's override; a waiver needs a reason and a finding the change set
// has.
func TestWaiveFindingPassesTheChecksGate(t *testing.T) {
	ctx := context.Background()
	r := newGatedReviewRig(t)
	cs := r.changeSet(t, func(cs *domain.ChangeSet) {
		cs.State, cs.Checked, cs.Findings = domain.ChangeChecked, true, findings(domain.SeverityHarmful, domain.SeverityHarmful)
	})
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateChecks); g.Status != domain.GateFailed ||
		!strings.Contains(g.Reason, ":waive CS-1 <finding> <reason>") {
		t.Fatalf("before: %+v", g)
	}
	for _, bad := range []struct{ finding, reason, says string }{
		{"F1", " ", "a waiver needs a reason"},
		{"F9", "fine", "it has no finding F9"},
	} {
		if err := r.h.orch.WaiveFinding(ctx, cs.ID, bad.finding, bad.reason); err == nil ||
			!strings.Contains(err.Error(), bad.says) {
			t.Errorf("waive %s %q: %v", bad.finding, bad.reason, err)
		}
	}
	if err := r.h.orch.WaiveFinding(ctx, cs.ID, "f1", "the folder is meant to go"); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateChecks); g.Status != domain.GateFailed {
		t.Errorf("one of two waived: %+v", g)
	}
	if err := r.h.orch.WaiveFinding(ctx, cs.ID, "F2", "known"); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(t, r.h, r.task.ID, cs.ID, domain.GateChecks); g.Status != domain.GatePassed {
		t.Errorf("both waived: %+v", g)
	}
	got, _ := r.h.store.ChangeSets.Get(ctx, cs.ID)
	if got.Findings[0].Waived != "the folder is meant to go" || got.Findings[1].Waived != "known" {
		t.Errorf("findings %+v", got.Findings)
	}
	if o := r.h.eventsFor(domain.EvtHumanOverride, r.task.ID); len(o) != 2 ||
		o[0].Summary != "WAIVE CS-1 F1: the folder is meant to go" || o[0].Details["finding"] != "F1" {
		t.Errorf("overrides %+v", o)
	}
}

// TestStoredReviewsCountAfterARestart: reviews are kept with the change
// sets, so after a restart one that counted counts still, and one made
// stale does not.
func TestStoredReviewsCountAfterARestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ritam.db")
	db, err := storage.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	gw := newGateway()
	for _, id := range []domain.AgentID{"opus", "codex", "rev"} {
		a := newPromptAgent(id)
		gw.add(a, domain.RoleImplementer)
		_ = a.Start(ctx)
	}
	h := newHarnessOnWith(t, gw, gw, db.Storage(), nil, gatesOn)
	task := createTask(t, h, "opus", "opus", "codex", "rev")
	if err := h.orch.Bus.Route(ctx, task, &domain.Message{FromAgent: "opus", ToAgent: "codex",
		Type: domain.MsgInformation, Content: "Clear the cookie on logout."}); err != nil {
		t.Fatal(err)
	}
	kept := addChangeSet(t, h, task.ID, func(cs *domain.ChangeSet) { cs.State, cs.Checked = domain.ChangeChecked, true })
	stale := addChangeSet(t, h, task.ID, func(cs *domain.ChangeSet) { cs.State, cs.Checked = domain.ChangeChecked, true })
	for _, cs := range []*domain.ChangeSet{kept, stale} {
		if err := h.orch.Bus.Route(ctx, task, &domain.Message{FromAgent: "rev", ToAgent: "opus", Type: domain.MsgReview,
			Content: "Fine.", Metadata: map[string]string{domain.MetaChange: cs.ID.Short(), domain.MetaVerdict: "approve"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Storage().ChangeReviews.MarkStale(ctx, stale.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = storage.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	again := newHarnessOnWith(t, gw, gw, db.Storage(), nil, gatesOn)
	if g := gateOf(t, again, task.ID, kept.ID, domain.GateReview); g.Status != domain.GatePassed {
		t.Errorf("a stored approval after the restart: %+v", g)
	}
	if g := gateOf(t, again, task.ID, stale.ID, domain.GateReview); g.Status != domain.GatePending {
		t.Errorf("a stale approval after the restart: %+v", g)
	}
}
