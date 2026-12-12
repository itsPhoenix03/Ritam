package tui

import (
	"errors"
	"strings"
	"testing"
)

// TestHeldVerifyCommandsAreShownAndApproved: the settings tab lists the
// project's held verification commands with why and what an approval
// covers, :verify approve approves one, and a refusal is shown.
func TestHeldVerifyCommandsAreShownAndApproved(t *testing.T) {
	svc := newFakeService()
	svc.review.HeldVerify = []string{"lint (golangci-lint run): waits for your approval on this machine (:verify approve lint)"}
	m := populatedModel(svc)
	m.width, m.height = 160, 50

	next, cmd := m.runCommand("verify")
	m = runReview(t, next, cmd)
	if m.centerOrDefault() != tabSettings {
		t.Fatalf(":verify opens the settings tab, got %s", m.centerOrDefault())
	}
	view := stripANSI(m.View())
	for _, want := range []string{"verification commands", "lint (golangci-lint", ":verify approve <name>",
		"code it runs is the project's", "waits for your approval on this machine (:verify approve lint)"} {
		if !strings.Contains(view, want) {
			t.Errorf("the settings tab is missing %q", want)
		}
	}
	checkFits(t, "settings tab with a held verification command", m.View(), 160)

	next, cmd = m.runCommand("verify approve lint")
	m = runReview(t, next, cmd)
	if svc.callCount("ApproveVerify") != 1 || svc.lastApproved != "lint" {
		t.Errorf("ApproveVerify called %d times, last with %q", svc.callCount("ApproveVerify"), svc.lastApproved)
	}
	if !strings.Contains(m.statusLine, "approved the verification command lint") || len(m.review.HeldVerify) != 0 {
		t.Errorf("status %q, held %v", m.statusLine, m.review.HeldVerify)
	}

	svc.verifyErr = errors.New("this project's verification command e2e cannot be approved: sandbox: off")
	next, cmd = m.runCommand("verify approve e2e")
	m = runReview(t, next, cmd)
	if !strings.Contains(m.statusLine, "cannot be approved") {
		t.Errorf("the refusal is shown: %q", m.statusLine)
	}
	for _, bad := range []string{"verify approve", "verify frobnicate x"} {
		if mm, cmd := m.runCommand(bad); cmd != nil || !strings.Contains(mm.statusLine, "usage: :verify approve <name>") {
			t.Errorf("%q must only explain itself: %q", bad, mm.statusLine)
		}
	}
}
