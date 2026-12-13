package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestConfigCheckShowsTheReviewPolicy: `config check` lists each review
// policy setting with its value, the reviewers as auto when none are
// named, and says that nothing asks a reviewer yet.
func TestConfigCheckShowsTheReviewPolicy(t *testing.T) {
	inProject(t)
	var out bytes.Buffer
	if _, err := runCommand([]string{"config", "check"}, &out); err != nil {
		t.Fatal(err)
	}
	lines := map[string]string{}
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && strings.HasPrefix(f[0], "review.changes.") {
			lines[strings.TrimSuffix(f[0], ":")] = f[1]
		}
	}
	for key, want := range map[string]string{"review.changes.required": "1", "review.changes.reviewers": "auto",
		"review.changes.allowSelf": "false", "review.changes.human": "false", "review.changes.settle": "20s"} {
		if lines[key] != want {
			t.Errorf("config check shows %s as %q, want %q:\n%s", key, lines[key], want, out.String())
		}
	}
	if !strings.Contains(out.String(), "no reviewer is asked and no decision waits for one yet") {
		t.Errorf("config check must say the policy gates nothing yet:\n%s", out.String())
	}
}
