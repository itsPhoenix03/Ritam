package codex

import (
	"context"
	"strings"
	"testing"

	"ritam/internal/agents/core"
	"ritam/internal/config"
	"ritam/internal/domain"
)

// TestAReviewersTurnIsReadOnlyWhateverItsWriteAccess: a Codex agent
// registered as a reviewer, configured to write and granted any command,
// runs every turn -- a new thread or a resumed one -- in the read-only
// sandbox with no write confinement, opens it as a turn that writes
// nothing, and is briefed as a reviewer with no write rules. The same agent
// as an implementer writes.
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
			a, log := sessionAdapter(t, reg, config.AgentConfig{AllowWrites: true, Role: string(tc.role)})
			acc := core.NewAccess(domain.AccessAnyCommand, []string{"go test"})
			acc.SetAllowUnsandboxed(true)
			acc.SetWrites("codex", true)
			acc.SetSandboxed("codex", true)
			acc.SetRole("codex", tc.role)
			a.UseAccess(acc)
			fc := &fakeChanges{log: log}
			a.UseChanges(fc)
			tk := sessionTask()
			turn(t, a, tk, codexMsg("one"))
			turn(t, a, tk, codexMsg("two"))

			cs := calls(t, log)
			if len(cs) != 2 {
				t.Fatalf("want 2 calls, got %+v", cs)
			}
			sandbox := map[bool]string{false: "read-only", true: "workspace-write"}[tc.writes]
			if !strings.Contains(cs[0].args, "--sandbox "+sandbox) {
				t.Errorf("a new thread must run in the %s sandbox: %s", sandbox, cs[0].args)
			}
			if !strings.Contains(cs[1].args, `-c sandbox_mode="`+sandbox+`"`) {
				t.Errorf("a resumed thread must run in the %s sandbox: %s", sandbox, cs[1].args)
			}
			for i, c := range cs {
				if got := strings.Contains(c.args, "sandbox_workspace_write"); got != tc.writes {
					t.Errorf("call %d: write confinement %v, want %v: %s", i, got, tc.writes, c.args)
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
	a.cfg.AllowWrites, a.cfg.Role = true, "REVIEWER"
	acc := core.NewAccess(domain.AccessAnyCommand, []string{"go test"})
	acc.SetAllowUnsandboxed(true)
	acc.SetWrites("opus", true)
	acc.SetSandboxed("opus", true)
	acc.SetRole("opus", domain.RoleReviewer)
	a.UseAccess(acc)
	tk := testTask()
	tk.AuthorityAgent = "codex"
	tk.Participants = []domain.AgentID{"codex", "opus"}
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
	for name, args := range map[string]string{
		"exec":   strings.Join(a.buildArgs("out.txt"), " "),
		"resume": strings.Join(a.buildResumeArgs("thread-1", "out.txt"), " "),
	} {
		if strings.Contains(args, "workspace-write") || strings.Contains(args, "sandbox_workspace_write") {
			t.Errorf("%s: the reviewer's arguments outside a task are read-only too: %s", name, args)
		}
	}
}
