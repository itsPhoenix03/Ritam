package domain

import (
	"slices"
	"strings"
	"testing"
)

// TestAGateReportPassesOnlyWhenEveryGateSaysSo: passed needs every result
// passed or waived, and at least one result; blocked is any result failed,
// or in a status this build does not know. A pending gate neither passes
// nor blocks.
func TestAGateReportPassesOnlyWhenEveryGateSaysSo(t *testing.T) {
	report := func(st ...GateStatus) GateReport {
		r := GateReport{ChangeSet: "CS-001", Hash: "sha256:1"}
		for _, s := range st {
			r.Results = append(r.Results, GateResult{Kind: GateChecks, Status: s})
		}
		return r
	}
	for _, c := range []struct {
		st              []GateStatus
		passed, blocked bool
	}{
		{nil, false, false},
		{[]GateStatus{GatePassed}, true, false},
		{[]GateStatus{GateWaived}, true, false},
		{[]GateStatus{GatePassed, GateWaived}, true, false},
		{[]GateStatus{GatePending}, false, false},
		{[]GateStatus{GatePassed, GatePending}, false, false},
		{[]GateStatus{GateFailed}, false, true},
		{[]GateStatus{GatePassed, GateFailed}, false, true},
		{[]GateStatus{GateWaived, GatePending, GateFailed}, false, true},
		{[]GateStatus{GatePassed, "bogus"}, false, true},
		{[]GateStatus{""}, false, true},
	} {
		r := report(c.st...)
		if r.Passed() != c.passed || r.Blocked() != c.blocked {
			t.Errorf("%v: passed %v blocked %v, want %v %v", c.st, r.Passed(), r.Blocked(), c.passed, c.blocked)
		}
	}
}

// TestTheChecksGateFailsUntilEachHarmfulFindingIsWaived: unchecked is
// pending; a harmful or critical finding not waived fails it, named by its
// id; a waiver of spaces waives nothing; once each is waived it passes; a
// suspicious finding alone does not hold it.
func TestTheChecksGateFailsUntilEachHarmfulFindingIsWaived(t *testing.T) {
	if g := ChecksGate(nil); g.Kind != GateChecks || g.Status != GateFailed {
		t.Errorf("no change set: %+v", g)
	}
	cs := &ChangeSet{ID: "CS-007", State: ChangeCaptured}
	if g := ChecksGate(cs); g.Status != GatePending || g.Kind != GateChecks || !slices.Equal(g.Refs, []string{"CS-007"}) {
		t.Errorf("unchecked: %+v", g)
	}
	cs.Checked, cs.State = true, ChangeChecked
	if g := ChecksGate(cs); g.Status != GatePassed {
		t.Errorf("no findings: %+v", g)
	}
	cs.Findings = []ChangeFinding{
		{ID: "F1", Severity: SeveritySuspicious},
		{ID: "F2", Severity: SeverityHarmful},
		{ID: "F3", Severity: SeverityInfo},
		{ID: "F4", Severity: SeverityHarmful},
	}
	g := ChecksGate(cs)
	if g.Status != GateFailed || !strings.Contains(g.Reason, "F2, F4") || strings.Contains(g.Reason, "F1") {
		t.Errorf("two harmful findings: %+v", g)
	}
	cs.Findings[1].Waived = "the old config is meant to go"
	cs.Findings[3].Waived = "  \t"
	if g := ChecksGate(cs); g.Status != GateFailed || !strings.Contains(g.Reason, "F4") || strings.Contains(g.Reason, "F2") {
		t.Errorf("one waived, one waived with nothing: %+v", g)
	}
	cs.Findings[3].Waived = "reviewed"
	if g := ChecksGate(cs); g.Status != GatePassed || !strings.Contains(g.Reason, "F2, F4") {
		t.Errorf("each waived: %+v", g)
	}
	cs.Findings = append(cs.Findings, ChangeFinding{ID: "F5", Severity: SeverityCritical})
	if g := ChecksGate(cs); g.Status != GateFailed || !strings.Contains(g.Reason, "F5") {
		t.Errorf("a critical finding: %+v", g)
	}
	cs.Findings[4].Severity = "bogus"
	if g := ChecksGate(cs); g.Status != GateFailed {
		t.Errorf("an unknown severity: %+v", g)
	}
	cs.Findings = []ChangeFinding{{ID: "F1", Severity: SeveritySuspicious}}
	if g := ChecksGate(cs); g.Status != GatePassed {
		t.Errorf("suspicious alone: %+v", g)
	}
}
