package core

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// roleAccess is the widest policy there is -- any command, unsandboxed
// agents allowed -- with every agent let write and sandboxed, so whatever
// an agent is refused is refused for its role.
func roleAccess() *Access {
	acc := NewAccess(domain.AccessAnyCommand, []string{"go test"})
	acc.SetAllowUnsandboxed(true)
	for id, role := range map[domain.AgentID]domain.AgentRole{"opus": domain.RoleAuthority,
		"codex": domain.RoleImplementer, "sonnet": domain.RoleReviewer, "watch": domain.RoleObserver} {
		acc.SetWrites(id, true)
		acc.SetSandboxed(id, true)
		acc.SetRole(id, role)
	}
	return acc
}

func roleTask() *domain.Task {
	return &domain.Task{AuthorityAgent: "opus", Participants: []domain.AgentID{"opus", "codex", "sonnet", "watch"}}
}

// TestReviewerGrantReadOnly: a reviewer and an observer are granted files
// only, whatever the level, its write access and its sandbox: no command,
// no build folder, nobody to assign; they are told who builds. They have
// no write rights to report and are never named as running commands
// unsandboxed.
func TestReviewerGrantReadOnly(t *testing.T) {
	acc := roleAccess()
	acc.SetSandboxed("sonnet", false) // it would run commands unsandboxed, were it let write
	for _, id := range []domain.AgentID{"sonnet", "watch"} {
		g := acc.GrantFor(roleTask(), id, []string{"make"})
		if g.Level != domain.AccessFilesOnly || g.RunsCommands() || g.AnyCommand || g.BuildDir != "" || len(g.Assigns) != 0 {
			t.Errorf("%s is granted more than files: %+v", id, g)
		}
		if slices.Contains(g.Builders, "sonnet") || slices.Contains(g.Builders, "watch") {
			t.Errorf("%s is pointed at a builder that is not one: %v", id, g.Builders)
		}
	}
	if g := acc.GrantFor(roleTask(), "codex", nil); !g.AnyCommand || g.Level != domain.AccessAnyCommand {
		t.Errorf("the implementer keeps its grant: %+v", g)
	}
	if got := acc.Unsandboxed(); len(got) != 0 {
		t.Errorf("a reviewer runs no command, unsandboxed or not: %v", got)
	}
	acc.SetRole("sonnet", domain.RoleImplementer)
	if got := acc.Unsandboxed(); !slices.Equal(got, []domain.AgentID{"sonnet"}) {
		t.Errorf("an implementer with no sandbox is named: %v", got)
	}
	acc.SetRole("sonnet", domain.RoleReviewer)

	reg := NewRegistry()
	for _, id := range []domain.AgentID{"opus", "codex", "sonnet", "watch"} {
		if err := reg.RegisterFactory(domain.Agent{ID: id, Kind: domain.AgentKindClaudeCode}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mgr := NewManager(reg, nil)
	mgr.UseAccess(acc)
	for id, want := range map[domain.AgentID]ports.AgentRights{
		"sonnet": {}, "watch": {}, "codex": {Writes: true, Builds: true}, "opus": {Writes: true, Builds: true},
	} {
		if got, known := mgr.AgentRights(roleTask(), id); !known || got != want {
			t.Errorf("%s: rights %+v (known %v), want %+v", id, got, known, want)
		}
	}
}

// TestAReadOnlyRoleIsNeverABuilder: a reviewer or an observer is not one of
// the sandboxed builders at level 1, is no builder when named, and is not
// among the builders the authority assigns work to.
func TestAReadOnlyRoleIsNeverABuilder(t *testing.T) {
	acc := roleAccess()
	acc.Set(domain.AccessSandboxedBuilder, []string{"go test"})
	if b, everyone := acc.BuildersFor(roleTask()); everyone || !slices.Equal(b, []domain.AgentID{"opus", "codex"}) {
		t.Errorf("level 1 builders: %v (everyone %v)", b, everyone)
	}

	for _, named := range []domain.AgentID{"sonnet", "watch"} {
		task := roleTask()
		task.Builder = string(named)
		for _, level := range []domain.AccessLevel{domain.AccessSandboxedBuilder, domain.AccessAnyCommand} {
			acc.Set(level, []string{"go test"})
			if b, everyone := acc.BuildersFor(task); everyone || len(b) != 0 {
				t.Errorf("level %s, %s named: builders %v (everyone %v)", level, named, b, everyone)
			}
			if g := acc.GrantFor(task, named, nil); g.RunsCommands() || !g.Manual {
				t.Errorf("level %s: named, %s still runs nothing, and the build is the human's: %+v", level, named, g)
			}
		}
	}

	acc.Set(domain.AccessBuildAndTest, []string{"go test"})
	if g := acc.GrantFor(roleTask(), "opus", nil); !slices.Equal(g.Assigns, []domain.AgentID{"opus", "codex"}) {
		t.Errorf("the authority assigns only the agents that build: %v", g.Assigns)
	}
	// With one builder left, there is nothing to assign.
	task := roleTask()
	task.Participants = []domain.AgentID{"opus", "sonnet", "watch"}
	if g := acc.GrantFor(task, "opus", nil); len(g.Assigns) != 0 {
		t.Errorf("the authority has nobody to assign: %v", g.Assigns)
	}
}

// TestTakingARoleThatChangesNothingNarrowsTheGrant: a turn under way when
// its agent became a reviewer or an observer had a wider grant than it has
// now, as when its write access was taken (Access.NarrowedSince).
func TestTakingARoleThatChangesNothingNarrowsTheGrant(t *testing.T) {
	for _, tc := range []struct {
		name string
		from domain.AgentRole
		to   domain.AgentRole
		want bool
	}{
		{"implementer to reviewer", domain.RoleImplementer, domain.RoleReviewer, true},
		{"implementer to observer", domain.RoleImplementer, domain.RoleObserver, true},
		{"unknown to lower-case reviewer", "BOSS", "reviewer", true},
		{"authority to observer", domain.RoleAuthority, domain.RoleObserver, true},
		{"reviewer to observer", domain.RoleReviewer, domain.RoleObserver, false},
		{"still a reviewer", domain.RoleReviewer, domain.RoleReviewer, false},
		{"reviewer to implementer", domain.RoleReviewer, domain.RoleImplementer, false},
		{"implementer to authority", domain.RoleImplementer, domain.RoleAuthority, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acc := NewAccess(domain.AccessBuildAndTest, nil)
			acc.SetWrites("codex", true)
			acc.SetRole("codex", tc.from)
			// The setting-up is not the change under test; on a coarse
			// clock it would fall in the same tick as the turn's start.
			delete(acc.narrowedFor, "codex")
			began := time.Now()
			acc.SetRole("codex", tc.to)
			if got := acc.NarrowedSince("codex", began); got != tc.want {
				t.Errorf("NarrowedSince = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTurnWrites: a turn writes only when the agent's settings let it and
// its role is not a read-only one; an unknown role is an implementer's.
func TestTurnWrites(t *testing.T) {
	for _, tc := range []struct {
		role   string
		writes bool
		want   bool
	}{
		{"IMPLEMENTER", true, true},
		{"AUTHORITY", true, true},
		{"", true, true},
		{"BOSS", true, true},
		{"REVIEWER", true, false},
		{"reviewer", true, false},
		{" Observer ", true, false},
		{"IMPLEMENTER", false, false},
		{"REVIEWER", false, false},
	} {
		cfg := config.AgentConfig{Role: tc.role, AllowWrites: tc.writes}
		if got := TurnWrites(roleTask(), "codex", cfg); got != tc.want {
			t.Errorf("role %q, allowWrites %v: TurnWrites = %v, want %v", tc.role, tc.writes, got, tc.want)
		}
	}
}

// typeNames are the message types a type guide offers.
var typeNames = regexp.MustCompile(`\b([A-Z][A-Z_]+) \(`)

func offered(guide string) []domain.MessageType {
	var out []domain.MessageType
	for _, m := range typeNames.FindAllStringSubmatch(guide, -1) {
		if typ := domain.MessageType(m[1]); slices.Contains(domain.AllMessageTypes(), typ) {
			out = append(out, typ)
		}
	}
	slices.Sort(out)
	return out
}

// TestTypeGuideForReviewer: a reviewer's turn offers what a reviewer may
// send -- questions and answers, information, proposals, reviews and
// challenges -- and nothing that reports work it did not do or decides.
func TestTypeGuideForReviewer(t *testing.T) {
	in := goldenInputs()["reviewer_turn"]
	got, _ := in.render()
	checkGolden(t, "reviewer_turn", got)

	var b strings.Builder
	WriteTypeGuide(&b, domain.RoleReviewer, false)
	want := slices.Clone(domain.AllowedTypesFor(domain.RoleReviewer, false))
	slices.Sort(want)
	if got := offered(b.String()); !slices.Equal(got, want) {
		t.Errorf("a reviewer is offered %v, want %v", got, want)
	}
	for _, banned := range []string{"IMPLEMENTATION_RESULT", "TEST_RESULT", "APPROVE", "FINAL_DECISION", "ERROR"} {
		if strings.Contains(b.String(), banned) {
			t.Errorf("a reviewer is offered %s:\n%s", banned, b.String())
		}
	}
	for _, want := range []string{"a REVIEWER", "you change no files", testDialect.ReadOnly} {
		if !strings.Contains(got, want) {
			t.Errorf("the reviewer's turn must say %q", want)
		}
	}
	if strings.Contains(got, "WRITE RULES") {
		t.Error("a reviewer's turn has no write rules")
	}
}

// TestEachRoleIsOfferedWhatItMaySend: whatever the role and whether the
// agent holds the task's authority, its prompt offers exactly the types
// the orchestrator accepts from it.
func TestEachRoleIsOfferedWhatItMaySend(t *testing.T) {
	m := domain.Message{FromAgent: "opus-1", ToAgent: "sonnet-1", Type: domain.MsgQuestion, Content: "Seen anything?"}
	for _, role := range []domain.AgentRole{domain.RoleAuthority, domain.RoleImplementer, domain.RoleReviewer,
		domain.RoleObserver, "", "BOSS"} {
		for _, authority := range []bool{false, true} {
			task := goldenTask()
			if authority {
				task.AuthorityAgent = "sonnet-1"
			}
			want := slices.Clone(domain.AllowedTypesFor(domain.RoleOn(task, "sonnet-1", role), authority))
			slices.Sort(want)
			for name, p := range map[string]string{
				"brief": RenderBrief(task, m, testDialect, "", role),
				"turn":  RenderTurn(task, m, testDialect, "", role),
			} {
				guide := p[strings.LastIndex(p, "REPLY FORMAT (mandatory):"):]
				if got := offered(guide); !slices.Equal(got, want) {
					t.Errorf("role %q, authority %v, %s: offered %v, want %v", role, authority, name, got, want)
				}
			}
		}
	}
}

// TestAnObserversPromptOnlyInforms: an observer is told what it is, that
// its questions go to the human, and is shown an INFORMATION example, not
// the answer a supporting agent would owe.
func TestAnObserversPromptOnlyInforms(t *testing.T) {
	m := domain.Message{FromAgent: "opus-1", ToAgent: "sonnet-1", Type: domain.MsgQuestion, Content: "Seen anything?"}
	brief := RenderBrief(goldenTask(), m, testDialect, "", domain.RoleObserver)
	turn := RenderTurn(goldenTask(), m, testDialect, "", domain.RoleObserver)
	for name, p := range map[string]string{"brief": brief, "turn": turn} {
		for _, want := range []string{
			"QUESTION (to the human only)",
			"a QUESTION to an agent is refused",
			"reply with INFORMATION to whoever asked",
			"type=INFORMATION to=opus-1",
			testDialect.ReadOnly,
		} {
			if !strings.Contains(p, want) {
				t.Errorf("%s: missing %q:\n%s", name, want, p)
			}
		}
		for _, banned := range []string{"REVIEW (", "PROPOSAL (", "ANSWER (", "type=ANSWER"} {
			if strings.Contains(p, banned) {
				t.Errorf("%s: an observer is offered %s", name, banned)
			}
		}
	}
	if !strings.Contains(brief, "YOUR ROLE: OBSERVER") || !strings.Contains(turn, "an OBSERVER") {
		t.Errorf("the observer is not told its role:\n%s\n%s", brief, turn)
	}
	// Holding the task's authority, an observer decides: it is not limited
	// to informing.
	task := goldenTask()
	task.AuthorityAgent = "sonnet-1"
	if p := RenderTurn(task, m, testDialect, "", domain.RoleObserver); strings.Contains(p, "an OBSERVER") ||
		!strings.Contains(p, "FINAL_DECISION (") {
		t.Errorf("the authority is briefed as one whatever its role:\n%s", p)
	}
}
