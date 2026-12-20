package domain

import (
	"strings"
	"testing"
)

// reviewedSet is a checked change set of codex's with a hash.
func reviewedSet() *ChangeSet {
	files := []FileChange{{Path: "auth/cookie.go", Op: FileModified, Added: 2, Removed: 1}}
	return &ChangeSet{ID: "CS-007", TaskID: "TASK-001", AgentID: "codex", Files: files, Hash: ChangeSetHash(files),
		State: ChangeChecked, Checked: true}
}

func verdictOn(cs *ChangeSet, by AgentID, v Verdict) *ChangeReview {
	return &ChangeReview{TaskID: cs.TaskID, ChangeSet: cs.ID, Hash: cs.Hash, Reviewer: by, Verdict: v,
		MessageID: MessageID("MSG-" + string(by) + "-" + string(v))}
}

// TestAReviewCountsOnlyForTheChangeItJudged: a review counts for the
// change set it names, at the hash it judged, while it is not stale and
// the change set not superseded; a review with no hash counts for
// nothing.
func TestAReviewCountsOnlyForTheChangeItJudged(t *testing.T) {
	cs := reviewedSet()
	ok := verdictOn(cs, "rev", VerdictApprove)
	if !ok.Counts(cs) {
		t.Fatal("a review of the change set as it stands does not count")
	}
	for name, edit := range map[string]func(r *ChangeReview, c *ChangeSet){
		"another hash":       func(r *ChangeReview, _ *ChangeSet) { r.Hash = "sha256:other" },
		"no hash":            func(r *ChangeReview, c *ChangeSet) { r.Hash, c.Hash = "", "" },
		"stale":              func(r *ChangeReview, _ *ChangeSet) { r.Stale = true },
		"another change set": func(r *ChangeReview, _ *ChangeSet) { r.ChangeSet = "CS-008" },
		"superseded":         func(_ *ChangeReview, c *ChangeSet) { c.State = ChangeSuperseded },
	} {
		r, c := *ok, *cs
		edit(&r, &c)
		if r.Counts(&c) {
			t.Errorf("%s: it counts", name)
		}
	}
	var none *ChangeReview
	if none.Counts(cs) || ok.Counts(nil) {
		t.Error("nothing counts for nothing")
	}
}

// TestReviewsNeeded: the policy's count when it reviews change sets; one
// for a change the checks found suspicious, whatever the policy says.
func TestReviewsNeeded(t *testing.T) {
	cs := reviewedSet()
	p := DefaultReviewPolicy()
	p.Required = 2
	if n := ReviewsNeeded(cs, p); n != 2 {
		t.Errorf("required 2: %d", n)
	}
	p.Required = 0
	if n := ReviewsNeeded(cs, p); n != 0 {
		t.Errorf("required 0: %d", n)
	}
	cs.Findings = []ChangeFinding{{ID: "F1", Severity: SeveritySuspicious}}
	if n := ReviewsNeeded(cs, p); n != 1 {
		t.Errorf("suspicious with none required: %d", n)
	}
	p.Required = 3
	if n := ReviewsNeeded(cs, p); n != 3 {
		t.Errorf("suspicious with three required: %d", n)
	}
}

// TestTheReviewGate: no gate when no review is needed; each reviewer's
// latest verdict that counts is read; enough approvals pass it, fewer
// wait, one changes or reject fails it; a barred reviewer's verdict and a
// stale one count for nothing; and the human's approval passes it whatever
// the agents said.
func TestTheReviewGate(t *testing.T) {
	cs := reviewedSet()
	p := DefaultReviewPolicy()
	if _, applies := ReviewGate(cs, ReviewPolicy{Required: 0, Scope: p.Scope}, nil, nil); applies {
		t.Error("a gate where no review is needed")
	}
	gate := func(p ReviewPolicy, barred func(AgentID) string, rs ...*ChangeReview) GateResult {
		t.Helper()
		g, applies := ReviewGate(cs, p, rs, barred)
		if !applies || g.Kind != GateReview {
			t.Fatalf("no review gate: %+v", g)
		}
		return g
	}
	if g := gate(p, nil); g.Status != GatePending || g.Reason != "CS-007 waits for 1 review" {
		t.Errorf("none: %+v", g)
	}
	approve := verdictOn(cs, "rev", VerdictApprove)
	if g := gate(p, nil, approve); g.Status != GatePassed || g.Reason != "CS-007 was approved by rev" ||
		!strings.Contains(strings.Join(g.Refs, ","), "CS-007,MSG-rev-approve") {
		t.Errorf("approved: %+v", g)
	}
	two := p
	two.Required = 2
	if g := gate(two, nil, approve); g.Status != GatePending ||
		g.Reason != "CS-007 waits for 1 more review (approved by rev)" {
		t.Errorf("one of two: %+v", g)
	}
	if g := gate(two, nil, approve, verdictOn(cs, "sonnet", VerdictApprove)); g.Status != GatePassed ||
		g.Reason != "CS-007 was approved by rev, sonnet" {
		t.Errorf("two of two: %+v", g)
	}
	if g := gate(p, nil, approve, verdictOn(cs, "sonnet", VerdictChanges)); g.Status != GateFailed ||
		g.Reason != "CS-007: changes requested by sonnet" {
		t.Errorf("changes: %+v", g)
	}
	if g := gate(p, nil, approve, verdictOn(cs, "sonnet", VerdictReject)); g.Status != GateFailed ||
		g.Reason != "CS-007 was rejected by sonnet" {
		t.Errorf("reject: %+v", g)
	}
	if g := gate(p, nil, approve, verdictOn(cs, "sonnet", Verdict("maybe"))); g.Status != GateFailed {
		t.Errorf("a verdict this build does not know: %+v", g)
	}
	if g := gate(p, nil, verdictOn(cs, "rev", VerdictReject), approve); g.Status != GatePassed {
		t.Errorf("the reviewer changed its mind: %+v", g)
	}
	barred := func(a AgentID) string {
		if a == "codex" {
			return "codex made it"
		}
		return ""
	}
	if g := gate(p, barred, verdictOn(cs, "codex", VerdictApprove)); g.Status != GatePending {
		t.Errorf("the author's approval: %+v", g)
	}
	if g := gate(p, barred, verdictOn(cs, "codex", VerdictReject)); g.Status != GatePending {
		t.Errorf("the author's rejection: %+v", g)
	}
	stale := verdictOn(cs, "rev", VerdictApprove)
	stale.Stale = true
	if g := gate(p, nil, stale); g.Status != GatePending {
		t.Errorf("a stale approval: %+v", g)
	}
	human := verdictOn(cs, HumanAgentID, VerdictApprove)
	if g := gate(two, nil, verdictOn(cs, "rev", VerdictReject), human); g.Status != GatePassed ||
		g.Reason != "CS-007 was approved by the human" {
		t.Errorf("the human's approval over a rejection: %+v", g)
	}
	staleHuman := *human
	staleHuman.Stale = true
	if g := gate(p, nil, &staleHuman); g.Status != GatePending {
		t.Errorf("the human's stale approval: %+v", g)
	}
	if g := gate(p, nil, approve, verdictOn(cs, HumanAgentID, VerdictReject)); g.Status != GateFailed ||
		g.Reason != "CS-007 was rejected by the human" {
		t.Errorf("the human's rejection: %+v", g)
	}
}

// TestTheHumanGate: there is one only when the policy asks for the human;
// it waits for the human's approval, which passes it, and only one that
// counts.
func TestTheHumanGate(t *testing.T) {
	cs := reviewedSet()
	p := DefaultReviewPolicy()
	if _, applies := HumanGate(cs, p, nil); applies {
		t.Error("a human gate the policy does not ask for")
	}
	p.Human = true
	g, applies := HumanGate(cs, p, []*ChangeReview{verdictOn(cs, "rev", VerdictApprove)})
	if !applies || g.Kind != GateHuman || g.Status != GatePending || g.Reason != "CS-007 waits for the human's approval" {
		t.Errorf("an agent's approval: %+v", g)
	}
	human := verdictOn(cs, HumanAgentID, VerdictApprove)
	if g, _ := HumanGate(cs, p, []*ChangeReview{human}); g.Status != GatePassed || g.Reason != "the human approved CS-007" {
		t.Errorf("approved: %+v", g)
	}
	other := *human
	other.Hash = "sha256:other"
	if g, _ := HumanGate(cs, p, []*ChangeReview{&other}); g.Status != GatePending {
		t.Errorf("an approval of another hash: %+v", g)
	}
	if g, _ := HumanGate(cs, p, []*ChangeReview{human, verdictOn(cs, HumanAgentID, VerdictReject)}); g.Status != GateFailed {
		t.Errorf("rejected after: %+v", g)
	}
}
