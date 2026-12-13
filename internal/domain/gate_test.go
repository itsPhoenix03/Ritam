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

// TestTheVerificationGateReadsOnlyTheLatestRunOnTheCurrentHash: the gate
// passes only when the latest run of every required command on the
// target's current hash passed; failed, error and timeout fail it; a run
// on an older hash, on another target, still running, cancelled or
// skipped counts for nothing, so the gate waits.
func TestTheVerificationGateReadsOnlyTheLatestRunOnTheCurrentHash(t *testing.T) {
	run := func(id, cs, hash, name string, s VerificationStatus) *VerificationRun {
		return &VerificationRun{ID: VerificationRunID(id), ChangeSet: ChangeSetID(cs), Hash: hash, Name: name, Status: s}
	}
	unit := []string{"unit"}
	cases := []struct {
		name     string
		target   ChangeSetID
		hash     string
		required []string
		runs     []*VerificationRun
		want     GateStatus
		reason   string
	}{
		{"passed", "CS-1", "h2", unit, []*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationPassed)},
			GatePassed, "CS-1 passed verification: unit (VR-1)"},
		{"failed", "CS-1", "h2", unit, []*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationFailed)},
			GateFailed, "verification of CS-1 did not pass: unit failed (VR-1)"},
		{"error", "CS-1", "h2", unit, []*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationError)},
			GateFailed, "unit error (VR-1)"},
		{"timeout", "CS-1", "h2", unit, []*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationTimeout)},
			GateFailed, "unit timeout (VR-1)"},
		{"no run yet", "CS-1", "h2", unit, nil, GatePending, "CS-1 waits for verification: unit"},
		{"running", "CS-1", "h2", unit, []*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationRunning)},
			GatePending, "waits"},
		{"cancelled", "CS-1", "h2", unit, []*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationCancelled)},
			GatePending, "waits"},
		{"skipped", "CS-1", "h2", unit, []*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationSkipped)},
			GatePending, "waits"},
		{"a status this build does not know", "CS-1", "h2", unit,
			[]*VerificationRun{run("VR-1", "CS-1", "h2", "unit", "exploded")}, GatePending, "waits"},
		{"a pass on an older hash counts for nothing", "CS-1", "h2", unit,
			[]*VerificationRun{run("VR-1", "CS-1", "h1", "unit", VerificationPassed)}, GatePending, "waits"},
		{"a failure on an older hash counts for nothing", "CS-1", "h2", unit,
			[]*VerificationRun{run("VR-1", "CS-1", "h1", "unit", VerificationFailed),
				run("VR-2", "CS-1", "h2", "unit", VerificationPassed)}, GatePassed, "unit (VR-2)"},
		{"a pass on another change set counts for nothing", "CS-1", "h2", unit,
			[]*VerificationRun{run("VR-1", "CS-2", "h2", "unit", VerificationPassed)}, GatePending, "waits"},
		{"a pass on the workspace counts for nothing on a change set", "CS-1", "h2", unit,
			[]*VerificationRun{run("VR-1", "", "h2", "unit", VerificationPassed)}, GatePending, "waits"},
		{"a pass of another command counts for nothing", "CS-1", "h2", unit,
			[]*VerificationRun{run("VR-1", "CS-1", "h2", "lint", VerificationPassed)}, GatePending, "waits"},
		{"the latest run decides: a failure after a pass", "CS-1", "h2", unit,
			[]*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationPassed),
				run("VR-2", "CS-1", "h2", "unit", VerificationFailed)}, GateFailed, "unit failed (VR-2)"},
		{"the latest run decides: a pass after a failure", "CS-1", "h2", unit,
			[]*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationTimeout),
				run("VR-2", "CS-1", "h2", "unit", VerificationPassed)}, GatePassed, "unit (VR-2)"},
		{"the latest run decides: one still running after a pass", "CS-1", "h2", unit,
			[]*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationPassed),
				run("VR-2", "CS-1", "h2", "unit", VerificationRunning)}, GatePending, "waits"},
		{"every required command must pass", "CS-1", "h2", []string{"unit", "lint"},
			[]*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationPassed)}, GatePending, "waits for verification: lint"},
		{"a failure outweighs a wait", "CS-1", "h2", []string{"unit", "lint"},
			[]*VerificationRun{run("VR-1", "CS-1", "h2", "lint", VerificationFailed)}, GateFailed, "lint failed"},
		{"no required command", "CS-1", "h2", nil,
			[]*VerificationRun{run("VR-1", "CS-1", "h2", "unit", VerificationFailed)}, GatePassed,
			"no required verification command applies to CS-1"},
		{"no hash to match", "CS-1", "", unit,
			[]*VerificationRun{run("VR-1", "CS-1", "", "unit", VerificationPassed)}, GatePending, "waits"},
		{"the workspace", "", "ws1", unit,
			[]*VerificationRun{run("VR-1", "", "ws1", "unit", VerificationPassed)}, GatePassed,
			"the workspace passed verification"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := VerificationGate(c.target, c.hash, c.required, c.runs)
			if g.Kind != GateVerification || g.Status != c.want || !strings.Contains(g.Reason, c.reason) {
				t.Fatalf("got %s %q, want %s with %q", g.Status, g.Reason, c.want, c.reason)
			}
			if c.target != "" && (len(g.Refs) == 0 || g.Refs[0] != string(c.target)) {
				t.Fatalf("refs %v name the change set first", g.Refs)
			}
		})
	}
}

func TestVerificationStatusesThatFailAndThatSettle(t *testing.T) {
	for s, want := range map[VerificationStatus][2]bool{
		VerificationPassed: {false, true}, VerificationFailed: {true, true}, VerificationError: {true, true},
		VerificationTimeout: {true, true}, VerificationRunning: {false, false}, VerificationCancelled: {false, false},
		VerificationSkipped: {false, false}, "exploded": {false, false},
	} {
		if s.Fails() != want[0] || s.Settled() != want[1] {
			t.Errorf("%s: fails %v settled %v, want %v", s, s.Fails(), s.Settled(), want)
		}
	}
}
