package domain

import (
	"fmt"
	"strings"
)

// GateKind names one of the gates a change set must pass before it is
// accepted for a decision, or landed.
type GateKind string

const (
	// GateChecks is the automated checks on the change set.
	GateChecks GateKind = "checks"
	// GateReview is the approvals of independent reviewers.
	GateReview GateKind = "review"
	// GateVerification is the configured commands, such as the tests.
	GateVerification GateKind = "verification"
	// GateHuman is the human's own approval, when the task asks for it.
	GateHuman GateKind = "human"
)

// GateStatus is where one gate stands for one change set.
type GateStatus string

const (
	// GatePending has not been decided yet: the work it waits for has not
	// run, or has not finished.
	GatePending GateStatus = "pending"
	GatePassed  GateStatus = "passed"
	GateFailed  GateStatus = "failed"
	// GateWaived failed and was let through by the human, always with a
	// reason.
	GateWaived GateStatus = "waived"
)

// GateResult is one gate's outcome for one change set.
type GateResult struct {
	Kind   GateKind   `json:"kind"`
	Status GateStatus `json:"status"`
	// Reason is one line, for the authority and the human.
	Reason string `json:"reason"`
	// Refs are the ids the reason is about: CS-, VR- and MSG- ids.
	Refs []string `json:"refs"`
}

// GateReport is every gate's outcome for one change set, as it stood at
// Hash: a report on what a change set was is no report on what it is now.
type GateReport struct {
	ChangeSet ChangeSetID  `json:"changeSet"`
	Hash      string       `json:"hash"`
	Results   []GateResult `json:"results"`
}

// Passed reports whether every gate passed or was waived. A report with no
// results has not passed: no gate having been asked is not the same as
// every gate having said yes.
func (r GateReport) Passed() bool {
	if len(r.Results) == 0 {
		return false
	}
	for _, g := range r.Results {
		if g.Status != GatePassed && g.Status != GateWaived {
			return false
		}
	}
	return true
}

// Blocked reports whether any gate failed. A status this build does not
// know blocks too, so that a damaged or newer record never lets a change
// set through.
func (r GateReport) Blocked() bool {
	for _, g := range r.Results {
		switch g.Status {
		case GatePassed, GateWaived, GatePending:
		default:
			return true
		}
	}
	return false
}

// ChecksGate is the checks gate's result for a change set, from its
// findings. It is pending until the checks have run on the whole of it, and
// failed while any finding harmful or worse is not waived, whatever state
// the change set is in: a state says where the set stands, its findings
// say what is wrong with it. A waiver of nothing but spaces is no reason,
// so it waives nothing.
func ChecksGate(cs *ChangeSet) GateResult {
	if cs == nil {
		return GateResult{Kind: GateChecks, Status: GateFailed, Reason: "no change set to check"}
	}
	g := GateResult{Kind: GateChecks, Refs: []string{string(cs.ID)}}
	if !cs.Checked {
		g.Status, g.Reason = GatePending, fmt.Sprintf("%s has not been checked yet", cs.ID)
		return g
	}
	var open, waived []string
	for _, f := range cs.Findings {
		if f.Severity.Rank() < SeverityHarmful.Rank() {
			continue
		}
		if strings.TrimSpace(f.Waived) == "" {
			open = append(open, f.ID)
		} else {
			waived = append(waived, f.ID)
		}
	}
	switch {
	case len(open) > 0:
		g.Status = GateFailed
		g.Reason = fmt.Sprintf("%s has %s not waived: %s", cs.ID, plural(len(open), "finding"), strings.Join(open, ", "))
	case len(waived) > 0:
		g.Status = GatePassed
		g.Reason = fmt.Sprintf("%s passed its checks, with %s waived: %s", cs.ID, plural(len(waived), "finding"),
			strings.Join(waived, ", "))
	default:
		g.Status, g.Reason = GatePassed, fmt.Sprintf("%s passed its checks", cs.ID)
	}
	return g
}

// plural is "1 finding" or "3 findings".
func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// VerificationGate is the verification gate's result for one target, a
// change set or ("" ) the workspace as it stands, at hash, its current
// hash. required are the names of the required commands whose when and
// paths apply to it, and runs are the task's runs in the order they were
// stored. The gate passes only when the latest run of every one of them on
// hash passed; it fails when any such latest run failed, ended in an error
// or timed out; it is pending otherwise. A run on an older hash counts for
// nothing, so a target that changed waits for its commands again. With no
// required command, there is nothing to wait for, and it passes.
func VerificationGate(target ChangeSetID, hash string, required []string, runs []*VerificationRun) GateResult {
	what := string(target)
	g := GateResult{Kind: GateVerification}
	if target == "" {
		what = "the workspace"
	} else {
		g.Refs = []string{string(target)}
	}
	var passed, failed, waiting []string
	seen := map[string]bool{}
	for _, name := range required {
		if seen[name] {
			continue
		}
		seen[name] = true
		r := LatestVerification(runs, target, hash, name)
		switch {
		case r == nil:
			waiting = append(waiting, name)
		case r.Status == VerificationPassed:
			passed = append(passed, fmt.Sprintf("%s (%s)", name, r.ID))
			g.Refs = append(g.Refs, string(r.ID))
		case r.Status.Fails():
			failed = append(failed, fmt.Sprintf("%s %s (%s)", name, r.Status, r.ID))
			g.Refs = append(g.Refs, string(r.ID))
		default:
			waiting = append(waiting, name)
			g.Refs = append(g.Refs, string(r.ID))
		}
	}
	switch {
	case len(failed) > 0:
		g.Status = GateFailed
		g.Reason = fmt.Sprintf("verification of %s did not pass: %s", what, strings.Join(failed, ", "))
	case len(waiting) > 0:
		g.Status = GatePending
		g.Reason = fmt.Sprintf("%s waits for verification: %s", what, strings.Join(waiting, ", "))
	case len(passed) == 0:
		g.Status = GatePassed
		g.Reason = fmt.Sprintf("no required verification command applies to %s", what)
	default:
		g.Status = GatePassed
		g.Reason = fmt.Sprintf("%s passed verification: %s", what, strings.Join(passed, ", "))
	}
	return g
}
