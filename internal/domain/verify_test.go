package domain

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestVerificationRunIDs: an id is VR- and one to nine digits, as
// FormatVerificationRunID makes them, and nothing a path could read as
// more.
func TestVerificationRunIDs(t *testing.T) {
	if id := FormatVerificationRunID(12); id != "VR-012" || !id.Valid() {
		t.Errorf("formatted: %q", id)
	}
	if !FormatVerificationRunID(123456789).Valid() {
		t.Error("nine digits are valid")
	}
	for _, id := range []VerificationRunID{"", "VR-", "VR", "vr-1", "VR-1a", "VR-1/..", "VR-1234567890", "VR--1", "x/VR-1"} {
		if id.Valid() {
			t.Errorf("%q is not valid", id)
		}
	}
}

// TestTrimFailureOutput: a failure's output is kept whole up to its limit,
// and past it cut at a character's end and marked.
func TestTrimFailureOutput(t *testing.T) {
	whole := strings.Repeat("a", MaxFailureOutput)
	if TrimFailureOutput(whole) != whole {
		t.Error("output at the limit is kept whole")
	}
	long := strings.Repeat("é", MaxFailureOutput)
	got := TrimFailureOutput(long)
	if len(got) > MaxFailureOutput || !strings.HasSuffix(got, failureOutputMark) || !utf8.ValidString(got) {
		t.Errorf("cut to %d bytes, marked, valid UTF-8: %q", len(got), got[len(got)-20:])
	}
}

// TestVerificationRunClone: a clone shares no list with its original.
func TestVerificationRunClone(t *testing.T) {
	r := &VerificationRun{ID: "VR-001", Argv: []string{"go"}, Failures: []TestFailure{{Name: "TestA"}}, Notes: []string{"n"}}
	c := r.Clone()
	c.Argv[0], c.Failures[0].Name, c.Notes[0] = "x", "x", "x"
	if r.Argv[0] != "go" || r.Failures[0].Name != "TestA" || r.Notes[0] != "n" {
		t.Errorf("the clone shares its lists: %+v", r)
	}
	if (*VerificationRun)(nil).Clone() != nil {
		t.Error("nil clones to nil")
	}
}
