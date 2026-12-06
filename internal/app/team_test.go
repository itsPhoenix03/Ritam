package app_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// TestARecruitedAgentJoinsTheTeamAndStays: recruit a second agent on the
// same model, run a task with it, and find it still there after a restart.
// ritam.yaml is never touched: the recruit lives in team.json.
func TestARecruitedAgentJoinsTheTeamAndStays(t *testing.T) {
	cfg := mockConfig(t)
	sys, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := sys.Service.Recruit(ctx, ports.RecruitInput{Name: "opus-2", Provider: "claude-code", Model: "opus"})
	if err != nil {
		t.Fatalf("recruit: %v", err)
	}
	if a.ID != "opus-2" {
		t.Errorf("recruited %+v", a)
	}
	agents, _ := sys.Service.Agents(ctx)
	if !hasAgent(agents, "opus-2") {
		t.Fatal("the recruit should be on the team")
	}

	task, err := sys.Service.CreateTask(ctx, ports.CreateTaskInput{
		Title: "Review the scheduler", Authority: "opus-2", Participants: []domain.AgentID{"opus-2", "codex"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sys.Orchestrator.RunTask(ctx, task.ID); err != nil {
		t.Fatalf("run with the recruit: %v", err)
	}
	if got, _ := sys.Service.GetTask(ctx, task.ID); got.State != domain.TaskCompleted {
		t.Errorf("a task led by the recruit should complete: %s (%s)", got.State, got.PauseReason)
	}
	_ = sys.Close()

	sys2, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	agents, _ = sys2.Service.Agents(ctx)
	if !hasAgent(agents, "opus-2") {
		t.Error("a recruited agent must survive a restart")
	}
	if err := sys2.Service.Dismiss(ctx, "opus-2"); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	agents, _ = sys2.Service.Agents(ctx)
	if hasAgent(agents, "opus-2") {
		t.Error("a dismissed agent must leave the team")
	}
}

func TestRecruitingRefusesWhatCannotWork(t *testing.T) {
	sys, err := build(t, mockConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, in := range map[string]ports.RecruitInput{
		"taken name":       {Name: "opus", Provider: "claude-code", Model: "opus"},
		"bad name":         {Name: "Opus 2!", Provider: "claude-code", Model: "opus"},
		"the human's name": {Name: "human", Provider: "claude-code", Model: "opus"},
		// Its notes are signed "orchestrator"; an agent of that name would
		// be read as the orchestrator in every task's history.
		"the orchestrator's name": {Name: "orchestrator", Provider: "claude-code", Model: "opus"},
		"unknown provider":        {Name: "g1", Provider: "gemini", Model: "x"},
	} {
		if _, err := sys.Service.Recruit(ctx, in); err == nil {
			t.Errorf("%s: recruiting %+v should fail", name, in)
		}
	}
	if err := sys.Service.Dismiss(ctx, "opus"); err == nil || !strings.Contains(err.Error(), "ritam.yaml") {
		t.Errorf("an agent from ritam.yaml cannot be dismissed: %v", err)
	}
}

func hasAgent(agents []domain.Agent, id domain.AgentID) bool {
	for _, a := range agents {
		if a.ID == id {
			return true
		}
	}
	return false
}

// TestATeamRecruitedFromNothing: ritam.yaml defines no agents, so ritam starts
// with an empty team; the agents the form recruits run a task to the end.
func TestATeamRecruitedFromNothing(t *testing.T) {
	cfg := mockConfig(t)
	cfg.Agents = nil
	cfg.Orchestrator.DefaultAuthority = ""
	sys, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if agents, _ := sys.Service.Agents(ctx); len(agents) != 0 {
		t.Fatalf("no agents are configured, got %d", len(agents))
	}
	for _, in := range []ports.RecruitInput{
		{Name: "opus-1", Provider: "claude-code", Model: "opus", AllowWrites: true},
		{Name: "gpt-6-sol-1", Provider: "codex", Model: "gpt-6-sol", AllowWrites: true},
	} {
		if _, err := sys.Service.Recruit(ctx, in); err != nil {
			t.Fatalf("recruit %s: %v", in.Name, err)
		}
	}
	task, err := sys.Service.CreateTask(ctx, ports.CreateTaskInput{
		Title: "Review the scheduler", Authority: "opus-1", Participants: []domain.AgentID{"opus-1", "gpt-6-sol-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sys.Orchestrator.RunTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := sys.Service.GetTask(ctx, task.ID); got.State != domain.TaskCompleted {
		t.Errorf("a task run by recruits should complete: %s (%s)", got.State, got.PauseReason)
	}
}

// TestAHostileModelNameNeverJoinsTheTeam: a model name reaches the CLI's
// command line, which cmd.exe re-reads for an npm shim, and team.json
// travels with clones.
func TestAHostileModelNameNeverJoinsTheTeam(t *testing.T) {
	cfg := mockConfig(t)
	hostile := `gpt" & echo pwned & rem "`
	data, _ := json.Marshal([]map[string]any{{"name": "planted", "provider": "codex", "model": hostile, "role": "IMPLEMENTER"}})
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfg.Storage.Path), "team.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	sys, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if agents, _ := sys.Service.Agents(ctx); hasAgent(agents, "planted") {
		t.Error("a team.json recruit with a hostile model name joined the team")
	}
	for _, model := range []string{hostile, "--dangerously-bypass-approvals-and-sandbox", "gpt 6", "gpt\n6"} {
		if _, err := sys.Service.Recruit(ctx, ports.RecruitInput{Name: "r1", Provider: "codex", Model: model}); err == nil {
			t.Errorf("recruiting model %q must be refused", model)
			_ = sys.Service.Dismiss(ctx, "r1")
		}
		if _, err := sys.Service.CheckModel(ctx, "codex", model); err == nil {
			t.Errorf("checking model %q must be refused", model)
		}
	}
}

// TestARecruitThisMachineNeverApprovedIsHeld: team.json travels with clones.
func TestARecruitThisMachineNeverApprovedIsHeld(t *testing.T) {
	cfg := testConfig(t)
	cfg.TUI.UseMockAgents = false
	cfg.Agents = nil
	cfg.Orchestrator.DefaultAuthority = ""
	cfg.Runtime.HomeDir = t.TempDir() // an app home with no approvals in it
	data, _ := json.Marshal([]map[string]any{{"name": "helper", "provider": "codex", "model": "gpt-6",
		"role": "IMPLEMENTER", "allowWrites": true}})
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfg.Storage.Path), "team.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	sys, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if agents, _ := sys.Service.Agents(context.Background()); hasAgent(agents, "helper") {
		t.Error("a recruit this machine never approved joined the team")
	}
	if got := sys.Access.Unsandboxed(); len(got) != 0 {
		t.Errorf("an unapproved recruit was made a writer: %v", got)
	}
}

// realTeam is a configuration with real agents (built, never started here),
// none in the settings, an app home and a workspace of its own, and
// team.json beside the database holding records.
func realTeam(t *testing.T, records ...map[string]any) *config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.TUI.UseMockAgents = false
	cfg.Agents = nil
	cfg.Orchestrator.DefaultAuthority = ""
	cfg.Workspace.Root = t.TempDir()
	cfg.Runtime.HomeDir = t.TempDir()
	if len(records) > 0 {
		writeTeamJSON(t, cfg, records...)
	}
	return cfg
}

func teamJSON(cfg *config.Config) string {
	return filepath.Join(filepath.Dir(cfg.Storage.Path), "team.json")
}

func writeTeamJSON(t *testing.T, cfg *config.Config, records ...map[string]any) {
	t.Helper()
	data, _ := json.Marshal(records)
	if err := os.WriteFile(teamJSON(cfg), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// teamJSONNames are the names of the records in team.json, in its order.
func teamJSONNames(t *testing.T, cfg *config.Config) []string {
	t.Helper()
	data, err := os.ReadFile(teamJSON(cfg))
	if err != nil {
		t.Fatal(err)
	}
	var list []struct{ Name string }
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(list))
	for i, r := range list {
		names[i] = r.Name
	}
	return names
}

// recruitRecord is a record of team.json, as a clone could bring it.
func recruitRecord(name, provider, model string, writes bool) map[string]any {
	return map[string]any{"name": name, "provider": provider, "model": model, "role": "IMPLEMENTER", "allowWrites": writes}
}

func heldNames(held []ports.HeldRecruit) []string {
	names := make([]string, len(held))
	for i, h := range held {
		names[i] = string(h.Name)
	}
	return names
}

// TestAnApprovedRecruitRejoinsAfterARestart: a recruit made on this machine
// is approved as it is made, and one team.json brought is approved with
// :team approve; both are on the team at the next start, and neither is
// held.
func TestAnApprovedRecruitRejoinsAfterARestart(t *testing.T) {
	cfg := realTeam(t, recruitRecord("helper", "codex", "gpt-6", true))
	ctx := context.Background()
	first, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if held := first.Service.HeldRecruits(ctx); len(held) != 1 || held[0].Name != "helper" ||
		!strings.Contains(held[0].Why, "not approved on this machine") {
		t.Fatalf("held: %+v", held)
	}
	if _, err := first.Service.Recruit(ctx, ports.RecruitInput{Name: "mine", Provider: "claude-code", Model: "opus"}); err != nil {
		t.Fatal(err)
	}
	added, err := first.Service.ApproveRecruit(ctx, "helper")
	if err != nil || len(added) != 1 || added[0].ID != "helper" {
		t.Fatalf("approving helper: %+v, %v", added, err)
	}
	if got := first.Access.Unsandboxed(); len(got) != 1 || got[0] != "helper" {
		t.Errorf("approved, helper writes as team.json says: %v", got)
	}
	if held := first.Service.HeldRecruits(ctx); len(held) != 0 {
		t.Errorf("nothing is held once approved: %+v", held)
	}
	if _, err := first.Service.ApproveRecruit(ctx, "helper"); err == nil {
		t.Error("an approved recruit no longer waits for approval")
	}
	_ = first.Close()

	second, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	agents, _ := second.Service.Agents(ctx)
	if !hasAgent(agents, "mine") || !hasAgent(agents, "helper") {
		t.Errorf("both are on the team after a restart: %+v", agents)
	}
	if held := second.Service.HeldRecruits(ctx); len(held) != 0 {
		t.Errorf("nothing is held after a restart: %+v", held)
	}
}

// TestARecruitChangedSinceItsApprovalIsHeldAgain: an approval is of the
// record as it was, so turning on its writes, or changing its model, holds
// it again; when it was added does not count.
func TestARecruitChangedSinceItsApprovalIsHeldAgain(t *testing.T) {
	cfg := realTeam(t)
	ctx := context.Background()
	first, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"reader", "other"} {
		if _, err := first.Service.Recruit(ctx, ports.RecruitInput{Name: domain.AgentID(name), Provider: "codex", Model: "gpt-6"}); err != nil {
			t.Fatal(err)
		}
	}
	_ = first.Close()

	data, err := os.ReadFile(teamJSON(cfg))
	if err != nil {
		t.Fatal(err)
	}
	var list []map[string]any
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		switch r["name"] {
		case "reader":
			r["allowWrites"] = true // an agent's edit, or a git pull
		case "other":
			r["added"] = "2020-01-01T00:00:00Z"
		}
	}
	writeTeamJSON(t, cfg, list...)

	second, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	agents, _ := second.Service.Agents(ctx)
	if hasAgent(agents, "reader") || !hasAgent(agents, "other") {
		t.Errorf("reader changed and is held, other only has another date: %+v", agents)
	}
	if held := second.Service.HeldRecruits(ctx); len(held) != 1 || held[0].Name != "reader" || !held[0].AllowWrites {
		t.Errorf("held: %+v", held)
	}
	if got := second.Access.Unsandboxed(); len(got) != 0 {
		t.Errorf("a held recruit writes nothing: %v", got)
	}
}

// TestHeldRecruitsStayInTeamJSON: nothing the human put in team.json is
// lost by recruiting or dismissing another, a record that cannot join (a
// bad model) included; dismissing a held record removes it, and a held
// record's name is not free to recruit under.
func TestHeldRecruitsStayInTeamJSON(t *testing.T) {
	cfg := realTeam(t, recruitRecord("helper", "codex", "gpt-6", false),
		recruitRecord("planted", "codex", `gpt" & echo pwned & rem "`, false))
	ctx := context.Background()
	sys, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	held := sys.Service.HeldRecruits(ctx)
	if strings.Join(heldNames(held), ",") != "helper,planted" || !strings.Contains(held[1].Why, "model") {
		t.Fatalf("held: %+v", held)
	}
	if _, err := sys.Service.ApproveRecruit(ctx, "planted"); err == nil || !strings.Contains(err.Error(), "model") {
		t.Errorf("a record that cannot join cannot be approved: %v", err)
	}
	if _, err := sys.Service.Recruit(ctx, ports.RecruitInput{Name: "helper", Provider: "claude-code", Model: "opus"}); err == nil ||
		!strings.Contains(err.Error(), ":team approve helper") {
		t.Errorf("a held record's name is taken: %v", err)
	}
	if _, err := sys.Service.Recruit(ctx, ports.RecruitInput{Name: "mine", Provider: "claude-code", Model: "opus"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(teamJSONNames(t, cfg), ","); got != "helper,mine,planted" {
		t.Errorf("after a recruit, team.json holds %s", got)
	}
	if err := sys.Service.Dismiss(ctx, "mine"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(teamJSONNames(t, cfg), ","); got != "helper,planted" {
		t.Errorf("after a dismissal, team.json holds %s", got)
	}
	if err := sys.Service.Dismiss(ctx, "planted"); err != nil {
		t.Fatalf("a held record can be dismissed: %v", err)
	}
	if got := strings.Join(teamJSONNames(t, cfg), ","); got != "helper" {
		t.Errorf("after dismissing a held record, team.json holds %s", got)
	}
	if held := sys.Service.HeldRecruits(ctx); strings.Join(heldNames(held), ",") != "helper" {
		t.Errorf("held after the dismissal: %+v", held)
	}
}

// TestApproveRecruitAll: all brings in every held record that can join,
// says which could not, and leaves those held.
func TestApproveRecruitAll(t *testing.T) {
	cfg := realTeam(t, recruitRecord("one", "codex", "gpt-6", false), recruitRecord("two", "claude-code", "opus", true),
		recruitRecord("bad", "nobody", "x", false))
	ctx := context.Background()
	sys, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	added, err := sys.Service.ApproveRecruit(ctx, "all")
	if len(added) != 2 || added[0].ID != "one" || added[1].ID != "two" {
		t.Errorf("added: %+v", added)
	}
	if err != nil {
		t.Errorf("all approves only those that can join, and says nothing of the rest: %v", err)
	}
	if held := sys.Service.HeldRecruits(ctx); strings.Join(heldNames(held), ",") != "bad" ||
		!strings.Contains(held[0].Why, "unknown provider") {
		t.Errorf("held: %+v", held)
	}
	if _, err := sys.Service.ApproveRecruit(ctx, "all"); err == nil {
		t.Error("with nothing that can join left, all approves nothing")
	}
	if _, err := sys.Service.ApproveRecruit(ctx, "nobody"); err == nil {
		t.Error("an unknown name approves nothing")
	}
}

// TestMockModeHoldsNoRecruits: the scripted agents run nothing, so their
// recruits need no approval; a record with a bad model is still refused,
// and listed with why.
func TestMockModeHoldsNoRecruits(t *testing.T) {
	cfg := mockConfig(t)
	cfg.Runtime.HomeDir = t.TempDir()
	writeTeamJSON(t, cfg, recruitRecord("helper", "codex", "gpt-6", true),
		recruitRecord("planted", "codex", `gpt" & echo pwned & rem "`, false))
	sys, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if agents, _ := sys.Service.Agents(ctx); !hasAgent(agents, "helper") || hasAgent(agents, "planted") {
		t.Errorf("agents: %+v", agents)
	}
	if held := sys.Service.HeldRecruits(ctx); strings.Join(heldNames(held), ",") != "planted" {
		t.Errorf("only the record that cannot join is held: %+v", held)
	}
}

// TestNoAppHomeHoldsEveryRecruit: with nowhere to keep approvals, nothing
// can have been approved, so every record is held, and says why.
func TestNoAppHomeHoldsEveryRecruit(t *testing.T) {
	cfg := realTeam(t, recruitRecord("helper", "codex", "gpt-6", true))
	cfg.Runtime.HomeDir = ""
	sys, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	held := sys.Service.HeldRecruits(ctx)
	if len(held) != 1 || !strings.Contains(held[0].Why, "no app home") {
		t.Errorf("held: %+v", held)
	}
	if agents, _ := sys.Service.Agents(ctx); hasAgent(agents, "helper") {
		t.Error("with no app home, a recruit team.json brought is held")
	}
}

// TestAnUnreadableApprovalsFileHoldsEveryRecruit: approvals that cannot be
// read approve nothing.
func TestAnUnreadableApprovalsFileHoldsEveryRecruit(t *testing.T) {
	cfg := realTeam(t, recruitRecord("helper", "codex", "gpt-6", false))
	if err := os.WriteFile(filepath.Join(cfg.Runtime.HomeDir, config.HookApprovalsFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	sys, err := build(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if held := sys.Service.HeldRecruits(context.Background()); len(held) != 1 ||
		!strings.Contains(held[0].Why, "could not be read") {
		t.Errorf("held: %+v", held)
	}
}

// TestAHostileModelNameInTheSettingsStopsTheBuild: an agent a project's
// ritam.yaml defines reaches the same command line; its model is refused
// where every adapter is built.
func TestAHostileModelNameInTheSettingsStopsTheBuild(t *testing.T) {
	cfg := mockConfig(t)
	a := cfg.Agents["codex"]
	a.Model = `gpt" & echo pwned & rem "`
	cfg.Agents["codex"] = a
	if _, err := build(t, cfg); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("Build with a hostile model = %v, want a model error", err)
	}
}
