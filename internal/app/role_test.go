package app

import (
	"context"
	"slices"
	"testing"
	"time"

	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// roleConfig is a team of real agents, none of them started: opus the
// authority, rev a reviewer and watch an observer, all three configured to
// write.
func roleConfig(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv(brand.HomeEnv(), t.TempDir())
	cfg := config.Default()
	cfg.TUI.UseMockAgents = false
	cfg.Storage.Backend = "memory"
	cfg.Sessions.File = ""
	cfg.Logging.File = ""
	cfg.Workspace.Root = t.TempDir()
	cfg.Agents = map[string]config.AgentConfig{
		"opus":  {Type: "claude-code", Role: "AUTHORITY", Enabled: true, AllowWrites: true},
		"rev":   {Type: "claude-code", Role: "REVIEWER", Enabled: true, AllowWrites: true},
		"watch": {Type: "claude-code", Role: "observer", Enabled: true, AllowWrites: true},
	}
	return cfg
}

// TestAReviewerInTheSettingsIsReadOnlyWhateverItMayWrite: the roles the
// settings give reach both the access policy and the bus. A reviewer or an
// observer configured to write neither writes nor runs commands, and its
// messages are checked against its role.
func TestAReviewerInTheSettingsIsReadOnlyWhateverItMayWrite(t *testing.T) {
	sys, err := Build(roleConfig(t), logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	sys.Access.Set(domain.AccessAnyCommand, []string{"go test"})
	sys.Access.SetAllowUnsandboxed(true)

	if got := sys.Access.Unsandboxed(); !slices.Equal(got, []domain.AgentID{"opus"}) {
		t.Errorf("only the authority writes: %v", got)
	}
	task := &domain.Task{ID: "TASK-001", AuthorityAgent: "opus", Participants: []domain.AgentID{"opus", "rev", "watch"}}
	for id, want := range map[domain.AgentID]ports.AgentRights{
		"opus": {Writes: true, Builds: true}, "rev": {}, "watch": {},
	} {
		if got, known := sys.Agents.AgentRights(task, id); !known || got != want {
			t.Errorf("%s: rights %+v (known %v), want %+v", id, got, known, want)
		}
	}
	for id, want := range map[domain.AgentID]domain.AgentRole{
		"opus": domain.RoleAuthority, "rev": domain.RoleReviewer, "watch": domain.RoleObserver,
	} {
		if got := sys.Orchestrator.Authority.RoleOf(task, id); got != want {
			t.Errorf("the bus reads %s as %s, want %s", id, got, want)
		}
	}
}

// TestARecruitPlaysItsRole: an agent recruited as a reviewer is read-only
// whatever the level, as one in the settings is; one recruited with no
// role is an implementer.
func TestARecruitPlaysItsRole(t *testing.T) {
	cfg := roleConfig(t)
	cfg.TUI.UseMockAgents = true
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	ctx := context.Background()
	for name, role := range map[domain.AgentID]domain.AgentRole{"rev-2": domain.RoleReviewer, "impl-2": ""} {
		if _, err := sys.Service.Recruit(ctx, ports.RecruitInput{Name: name, Provider: "claude-code", Model: "opus",
			Role: role}); err != nil {
			t.Fatalf("recruit %s: %v", name, err)
		}
	}
	sys.Access.Set(domain.AccessAnyCommand, nil)
	task := &domain.Task{AuthorityAgent: "opus", Participants: []domain.AgentID{"opus", "rev-2", "impl-2"}}
	if g := sys.Access.GrantFor(task, "rev-2", nil); g.Level != domain.AccessFilesOnly {
		t.Errorf("a recruited reviewer is granted %+v", g)
	}
	if g := sys.Access.GrantFor(task, "impl-2", nil); g.Level != domain.AccessAnyCommand {
		t.Errorf("a recruited implementer is granted %+v", g)
	}
	if got := sys.Orchestrator.Authority.RoleOf(task, "rev-2"); got != domain.RoleReviewer {
		t.Errorf("the bus reads the recruit as %s", got)
	}
}

// TestAMockPlaysItsRole: a scripted agent answers as its role lets it --
// asked to implement, a reviewer reviews and an observer informs -- unless
// it holds the task's authority, which decides whatever its role.
func TestAMockPlaysItsRole(t *testing.T) {
	ctx := context.Background()
	implement := domain.Message{TaskID: "TASK-001", FromAgent: "opus", ToAgent: "x", Type: domain.MsgImplement,
		RequiresResponse: true}
	for _, tc := range []struct {
		role      domain.AgentRole
		authority domain.AgentID
		in        domain.Message
		want      domain.MessageType
	}{
		{domain.RoleReviewer, "opus", implement, domain.MsgReview},
		{domain.RoleObserver, "opus", implement, domain.MsgInformation},
		{domain.RoleImplementer, "opus", implement, domain.MsgImplementationResult},
		{"", "opus", implement, domain.MsgImplementationResult},
		{domain.RoleReviewer, "x", domain.Message{TaskID: "TASK-001", FromAgent: domain.HumanAgentID, ToAgent: "x",
			Type: domain.MsgTaskAssignment}, domain.MsgDelegate},
	} {
		a, kind, err := buildAdapter("x", config.AgentConfig{Type: "mock"}, tc.role, true, nil, nil, nil, nil, nil, nil,
			logging.NewDiscard())
		if err != nil || kind != domain.AgentKindMock {
			t.Fatalf("%s: %v (%s)", tc.role, err, kind)
		}
		if err := a.Start(ctx); err != nil {
			t.Fatal(err)
		}
		task := &domain.Task{ID: "TASK-001", AuthorityAgent: tc.authority, Participants: []domain.AgentID{"opus", "x"}}
		if err := a.SendMessage(ctx, task, tc.in); err != nil {
			t.Fatal(err)
		}
		select {
		case o := <-a.Outbound():
			if o.Message.Type != tc.want {
				t.Errorf("role %q, authority %s: replied %s, want %s", tc.role, tc.authority, o.Message.Type, tc.want)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("role %q: no reply", tc.role)
		}
		_ = a.Stop(ctx)
	}
}
