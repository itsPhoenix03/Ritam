package core

import (
	"slices"
	"strings"
	"testing"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// reviewerOnTask is roleTask with codex, an implementer on the team, made
// a reviewer on the task alone.
func reviewerOnTask() *domain.Task {
	task := roleTask()
	task.Roles = map[domain.AgentID]domain.AgentRole{"codex": domain.RoleReviewer}
	return task
}

// TestAReviewerOnTheTaskIsReadOnly: an implementer the task makes a
// reviewer is read-only on that task as a registered reviewer is -- its
// grant, its rights, its turn's write mode and its prompt -- and keeps its
// grant on a task that sets no role for it.
func TestAReviewerOnTheTaskIsReadOnly(t *testing.T) {
	acc := roleAccess()
	task := reviewerOnTask()
	g := acc.GrantFor(task, "codex", []string{"make"})
	if g.Level != domain.AccessFilesOnly || g.RunsCommands() || g.BuildDir != "" {
		t.Errorf("a reviewer on the task is granted more than files: %+v", g)
	}
	if g := acc.GrantFor(roleTask(), "codex", nil); !g.AnyCommand {
		t.Errorf("on another task it keeps its grant: %+v", g)
	}
	// The authority is not offered it as a builder to assign work to.
	if g := acc.GrantFor(task, "opus", nil); slices.Contains(g.Assigns, "codex") {
		t.Errorf("the authority may assign builds to a reviewer: %v", g.Assigns)
	}
	if g := acc.GrantFor(roleTask(), "opus", nil); !slices.Contains(g.Assigns, "codex") {
		t.Errorf("elsewhere the implementer builds: %v", g.Assigns)
	}
	if acc.WritesOn(task, "codex") || !acc.WritesOn(roleTask(), "codex") {
		t.Error("WritesOn reads the role on the task")
	}
	if got := acc.RoleOn(task, "codex"); got != domain.RoleReviewer {
		t.Errorf("RoleOn = %s", got)
	}
	if got := acc.Unsandboxed(); len(got) != 0 {
		t.Errorf("nobody runs unsandboxed: %v", got)
	}

	reg := NewRegistry()
	for _, id := range []domain.AgentID{"opus", "codex"} {
		if err := reg.RegisterFactory(domain.Agent{ID: id, Kind: domain.AgentKindCodex}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mgr := NewManager(reg, nil)
	mgr.UseAccess(acc)
	if got, known := mgr.AgentRights(task, "codex"); !known || got != (ports.AgentRights{}) {
		t.Errorf("rights on the task: %+v (known %v)", got, known)
	}
	if got, _ := mgr.AgentRights(roleTask(), "codex"); !got.Writes {
		t.Errorf("rights elsewhere: %+v", got)
	}

	cfg := config.AgentConfig{Role: "IMPLEMENTER", AllowWrites: true}
	if TurnWrites(task, "codex", cfg) || !TurnWrites(roleTask(), "codex", cfg) {
		t.Error("the turn's write mode reads the role on the task")
	}
	// The task never gives writes the settings did not.
	cfg.AllowWrites = false
	task.Roles["codex"] = domain.RoleImplementer
	if TurnWrites(task, "codex", cfg) {
		t.Error("an implementer on the task that may not write writes nothing")
	}
}

// TestAReviewerOnTheTaskIsBriefedAsOne: the prompt of an implementer the
// task makes a reviewer says so, offers a reviewer's types, and has no
// write rules to follow.
func TestAReviewerOnTheTaskIsBriefedAsOne(t *testing.T) {
	task := goldenTask()
	task.Roles = map[domain.AgentID]domain.AgentRole{"sonnet-1": domain.RoleReviewer}
	m := domain.Message{FromAgent: "opus-1", ToAgent: "sonnet-1", Type: domain.MsgQuestion, Content: "Seen anything?"}
	for name, p := range map[string]string{
		"brief": RenderBrief(task, m, testDialect, "", domain.RoleImplementer),
		"turn":  RenderTurn(task, m, testDialect, "", domain.RoleImplementer),
	} {
		for _, want := range []string{"REVIEWER", "no files", testDialect.ReadOnly} {
			if !strings.Contains(p, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
		if strings.Contains(p, "WRITE RULES") {
			t.Errorf("%s: a reviewer has no write rules", name)
		}
		guide := p[strings.LastIndex(p, "REPLY FORMAT (mandatory):"):]
		for _, banned := range []string{"IMPLEMENTATION_RESULT (", "TEST_RESULT ("} {
			if strings.Contains(guide, banned) {
				t.Errorf("%s: a reviewer is offered %s", name, banned)
			}
		}
	}
}
