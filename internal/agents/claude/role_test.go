package claude

import (
	"context"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
)

// reviewerAccess is the widest policy, with agent id let write and
// registered as role: whatever the agent's turn is refused, its role
// refused it.
func reviewerAccess(id domain.AgentID, role domain.AgentRole) *core.Access {
	acc := core.NewAccess(domain.AccessAnyCommand, []string{"go test"})
	acc.SetAllowUnsandboxed(true)
	acc.SetWrites(id, true)
	acc.SetRole(id, role)
	return acc
}

// reviewedTask is a task opus supports: codex holds its authority.
func reviewedTask() *domain.Task {
	tk := sessionTask(time.Now())
	tk.AuthorityAgent = "codex"
	return tk
}

// TestAReviewersTurnIsReadOnlyWhateverItsWriteAccess: a Claude Code agent
// registered as a reviewer, configured to write and granted any command,
// runs every turn -- new session or resumed -- with the read-only tools and
// permissions, opens it as a turn that writes nothing, and is briefed as a
// reviewer with no write rules. The same agent as an implementer writes.
func TestAReviewersTurnIsReadOnlyWhateverItsWriteAccess(t *testing.T) {
	for _, tc := range []struct {
		role   domain.AgentRole
		writes bool
	}{
		{domain.RoleReviewer, false},
		{domain.RoleObserver, false},
		{domain.RoleImplementer, true},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			reg, _ := core.OpenSessionRegistry("")
			a, log := sessionAdapter(t, reg, "")
			a.cfg.AllowWrites, a.cfg.Role = true, string(tc.role)
			a.UseAccess(reviewerAccess("opus", tc.role))
			fc := &fakeChanges{log: log}
			a.UseChanges(fc)
			tk := reviewedTask()
			turn(t, a, tk, msg("one"))
			turn(t, a, tk, msg("two"))

			cs := calls(t, log)
			if len(cs) != 2 {
				t.Fatalf("want 2 calls, got %+v", cs)
			}
			for i, c := range cs {
				if got := strings.Contains(c.args, "--permission-mode acceptEdits"); got != tc.writes {
					t.Errorf("call %d: acceptEdits %v, want %v: %s", i, got, tc.writes, c.args)
				}
				if got := strings.Contains(c.args, "--permission-mode dontAsk"); got == tc.writes {
					t.Errorf("call %d: dontAsk %v, want %v: %s", i, got, !tc.writes, c.args)
				}
			}
			fc.mu.Lock()
			defer fc.mu.Unlock()
			if len(fc.scopes) != 2 {
				t.Fatalf("want 2 change turns, got %d", len(fc.scopes))
			}
			for i, s := range fc.scopes {
				if s.Writes != tc.writes {
					t.Errorf("turn %d opened with Writes %v, want %v", i, s.Writes, tc.writes)
				}
			}
		})
	}

	// The brief it reads says so.
	a, cliLog, _ := fakeAdapter(t, "reply")
	a.cfg.AllowWrites, a.cfg.Role = true, "reviewer"
	a.UseAccess(reviewerAccess("opus", domain.RoleReviewer))
	tk := testTask()
	tk.AuthorityAgent = "codex"
	if err := a.SendMessage(context.Background(), tk, msg("Review the change.")); err != nil {
		t.Fatal(err)
	}
	allOutbound(t, a)
	prompt := readFile(cliLog)
	for _, want := range []string{"YOUR ROLE: REVIEWER", dialect.ReadOnly} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the reviewer's brief is missing %q:\n%s", want, prompt)
		}
	}
	for _, banned := range []string{"WRITE RULES", "IMPLEMENTATION_RESULT ("} {
		if strings.Contains(prompt, banned) {
			t.Errorf("the reviewer's brief has %q:\n%s", banned, prompt)
		}
	}
	if args := strings.Join(a.buildArgs(), " "); strings.Contains(args, "acceptEdits") || strings.Contains(args, "Bash(") {
		t.Errorf("the reviewer's arguments outside a task are read-only too: %s", args)
	}
}
