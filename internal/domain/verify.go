package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// VerificationRunID identifies one run of a verification command: "VR-012",
// numbered per project. It names the run's log file and, once lanes exist,
// its lane folder, so only the VR-n form is ever used as one.
type VerificationRunID string

// FormatVerificationRunID renders a sequential verification-run number.
func FormatVerificationRunID(n int) VerificationRunID {
	return VerificationRunID(fmt.Sprintf("VR-%03d", n))
}

// Valid reports whether id is in the form FormatVerificationRunID gives:
// "VR-" and one to nine digits, nothing a path could read otherwise.
func (id VerificationRunID) Valid() bool {
	n, ok := strings.CutPrefix(string(id), "VR-")
	return ok && n != "" && len(n) <= 9 && strings.Trim(n, "0123456789") == ""
}

// VerificationStatus is where a verification run stands or how it ended.
type VerificationStatus string

const (
	// VerificationRunning has not ended yet.
	VerificationRunning VerificationStatus = "running"
	// VerificationPassed ran to the end, exited 0, and its results, when
	// they were read, hold no failure.
	VerificationPassed VerificationStatus = "passed"
	// VerificationFailed ran to the end and failed: a non-zero exit code,
	// or a failure in its results.
	VerificationFailed VerificationStatus = "failed"
	// VerificationError could not be run as configured, or did not run to
	// the end for a reason of its own (no sandbox, a limit, results that
	// could not be read). Never a pass.
	VerificationError VerificationStatus = "error"
	// VerificationTimeout was ended at its timeout.
	VerificationTimeout VerificationStatus = "timeout"
	// VerificationSkipped was not run because it did not apply.
	VerificationSkipped VerificationStatus = "skipped"
	// VerificationCancelled was ended before it finished: cancelled, or
	// replaced by a newer run.
	VerificationCancelled VerificationStatus = "cancelled"
)

// The bounds of what a run keeps of its failures: the tests are what the
// command's own code printed, which agents can change, so how much of it is
// kept and passed on is fixed here.
const (
	MaxTestFailures   = 20
	MaxFailureOutput  = 2 << 10
	failureOutputMark = "\n… (cut)"
)

// TestFailure is one test a verification run's results say failed. A
// package that failed with no failing test of its own (it did not build,
// say) is one too, with no Name.
type TestFailure struct {
	Name    string `json:"name,omitempty"`
	Package string `json:"package,omitempty"`
	// Output is what the test printed, trimmed to MaxFailureOutput bytes.
	Output string `json:"output,omitempty"`
}

// TrimFailureOutput is out trimmed to MaxFailureOutput bytes, cut at a
// character's end and marked as cut.
func TrimFailureOutput(out string) string {
	if len(out) <= MaxFailureOutput {
		return out
	}
	keep := MaxFailureOutput - len(failureOutputMark)
	for keep > 0 && !utf8Start(out[keep]) {
		keep--
	}
	return out[:keep] + failureOutputMark
}

// utf8Start reports whether b can start a character in UTF-8.
func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// VerificationRun is one run of a configured verification command against
// one target: a change set, or the workspace as it stands.
type VerificationRun struct {
	ID     VerificationRunID `json:"id"`
	TaskID TaskID            `json:"taskId"`
	// ChangeSet is the change set verified, "" for the workspace as it
	// stands (before a decision).
	ChangeSet ChangeSetID `json:"changeSet"`
	// Hash is the change set's hash, or the workspace manifest's, that was
	// verified: what a gate compares with the current one.
	Hash string `json:"hash"`
	// Name is the command's; Fingerprint is the one it ran with
	// (config.VerifyFingerprint); Argv is what it ran.
	Name        string   `json:"name"`
	Fingerprint string   `json:"fingerprint"`
	Argv        []string `json:"argv"`
	// Backend is the sandbox backend it ran in, "" when it never started.
	Backend string `json:"backend"`
	// Isolation is where it ran: workspace, or lane once lanes exist.
	Isolation string             `json:"isolation,omitempty"`
	Status    VerificationStatus `json:"status"`
	// Reason says why a run that did not pass ended as it did, when the
	// exit code and the results do not say it: why it could not run, which
	// limit ended it, why its results could not be read.
	Reason   string `json:"reason,omitempty"`
	ExitCode int    `json:"exitCode"`
	// Attempts counts the runs made; a pass after a failed attempt is
	// Flaky.
	Attempts int  `json:"attempts"`
	Flaky    bool `json:"flaky"`
	// Passed, Failed and Skipped count the tests of the last attempt, as
	// its results say; all 0 when it has no parser.
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
	// Failures are the last attempt's, at most MaxTestFailures.
	Failures []TestFailure `json:"failures,omitempty"`
	// Notes say what the human should know of how it ran: unconfined, in
	// the workspace for want of lanes, a variable it was not given.
	Notes []string `json:"notes,omitempty"`
	// Log is the path of the full log, recorded as a LOG artifact;
	// LogCut says the log was cut at its size limit.
	Log    string `json:"log"`
	LogCut bool   `json:"logCut,omitempty"`
	// Summary is the condensed log, for the agents and the human.
	Summary   string    `json:"summary"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt"`
}

// Clone returns a deep copy of the run.
func (r *VerificationRun) Clone() *VerificationRun {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Argv = slices.Clone(r.Argv)
	cp.Failures = slices.Clone(r.Failures)
	cp.Notes = slices.Clone(r.Notes)
	return &cp
}

// Fails reports whether a run that ended so fails its gate: failed, error
// and timeout. A run that could not be run, or did not run to the end, is
// never taken for a pass.
func (s VerificationStatus) Fails() bool {
	switch s {
	case VerificationFailed, VerificationError, VerificationTimeout:
		return true
	}
	return false
}

// Settled reports whether a run that ended so says something of its
// target: it passed, or it fails the gate. A run still running, cancelled
// or skipped says nothing, and the command is run again when it is wanted.
func (s VerificationStatus) Settled() bool {
	return s == VerificationPassed || s.Fails()
}

// LatestVerification is the last of runs of the command name on target at
// hash, nil when there is none. A run on another hash of the same target
// verified a change that is no longer there, so it is never the latest; nor
// is a run with no hash, which verified nothing a gate can name.
func LatestVerification(runs []*VerificationRun, target ChangeSetID, hash, name string) *VerificationRun {
	if hash == "" {
		return nil
	}
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if r != nil && r.ChangeSet == target && r.Hash == hash && r.Name == name {
			return r
		}
	}
	return nil
}
