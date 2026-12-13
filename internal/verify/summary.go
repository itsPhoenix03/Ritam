package verify

import (
	"fmt"
	"strings"

	"ritam/internal/domain"
	"ritam/internal/textutil"
)

// The bounds of a summary's failures: how many tests are shown, and how
// many lines of each one's output.
const (
	summaryFailures    = 10
	summaryFailureRows = 30
)

// summarize is a run's summary for the agents and the human: a line that
// says how it went, its notes, then either its failed tests, each with the
// start of its output, and the last lines of its output, or, when its
// results name no failed test, its whole output condensed (textutil). The
// whole is capped at maxBytes, keeping its start and its end.
func summarize(run *domain.VerificationRun, out output, maxBytes int) string {
	var b strings.Builder
	b.WriteString(headline(run))
	for _, n := range run.Notes {
		b.WriteString("\nnote: " + n)
	}
	shown := min(len(run.Failures), summaryFailures)
	for _, f := range run.Failures[:shown] {
		b.WriteString("\n--- FAIL: " + failureName(f))
		if o := textutil.Condense(f.Output, textutil.Options{Head: summaryFailureRows}); o != "" {
			b.WriteString("\n" + o)
		}
	}
	if more := run.Failed - shown; more > 0 && shown > 0 {
		fmt.Fprintf(&b, "\n(and %d more failed test(s))", more)
	}
	switch {
	case shown > 0 && out.tail != "":
		b.WriteString("\n--- the last lines of its output:\n" + out.tail)
	case out.full != "":
		b.WriteString("\n--- its output, condensed:\n" + out.full)
	}
	return textutil.Cap(b.String(), maxBytes)
}

// headline says in one line how a run went, as "unit failed on CS-007
// (VR-012): exit code 1; 10 passed, 2 failed, 0 skipped".
func headline(run *domain.VerificationRun) string {
	counts, attempts := "", ""
	if run.Passed+run.Failed+run.Skipped > 0 {
		counts = fmt.Sprintf("%d passed, %d failed, %d skipped", run.Passed, run.Failed, run.Skipped)
	}
	if run.Attempts > 1 {
		attempts = fmt.Sprintf("%d attempts", run.Attempts)
	}
	var verb string
	var details []string
	switch run.Status {
	case domain.VerificationPassed:
		verb, details = "passed", []string{counts, attempts}
		if run.Flaky {
			details = append(details, "flaky")
		}
	case domain.VerificationFailed:
		verb, details = "failed", []string{fmt.Sprintf("exit code %d", run.ExitCode), counts, run.Reason, attempts}
	case domain.VerificationTimeout:
		verb, details = "timed out", []string{run.Reason, counts}
	case domain.VerificationCancelled:
		verb, details = "was cancelled", []string{run.Reason, counts}
	case domain.VerificationError:
		verb, details = "could not be verified", []string{run.Reason}
	default:
		verb = string(run.Status)
	}
	s := run.Name + " " + verb
	if run.ChangeSet != "" {
		s += " on " + string(run.ChangeSet)
	}
	s += " (" + string(run.ID) + ")"
	var kept []string
	for _, d := range details {
		if d != "" {
			kept = append(kept, d)
		}
	}
	if len(kept) > 0 {
		s += ": " + strings.Join(kept, "; ")
	}
	return s
}

// failureName names a failed test with its package, or a package that
// failed on its own.
func failureName(f domain.TestFailure) string {
	switch {
	case f.Name == "":
		return "package " + f.Package
	case f.Package == "":
		return f.Name
	}
	return f.Name + " (" + f.Package + ")"
}
