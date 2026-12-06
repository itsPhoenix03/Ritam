package main

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"ritam/internal/app"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// TestRecruitsThroughStartUp: through the real start-up path, a recruit
// made on this machine is on the team at the next start, and one that a
// clone's team.json brought is held and named in the start-up notice.
func TestRecruitsThroughStartUp(t *testing.T) {
	inProject(t)
	ctx := context.Background()
	start := func() (*app.System, string) {
		t.Helper()
		cfg, _, err := prepare("")
		if err != nil {
			t.Fatal(err)
		}
		cfg.TUI.UseMockAgents = false
		sys, err := app.Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sys.Close() })
		return sys, cfg.Runtime.TeamFile
	}
	first, team := start()
	if _, err := first.Service.Recruit(ctx, ports.RecruitInput{Name: "mine", Provider: "codex", Model: "gpt-6"}); err != nil {
		t.Fatal(err)
	}
	_ = first.Close()

	data, err := os.ReadFile(team)
	if err != nil {
		t.Fatal(err)
	}
	var list []map[string]any
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	list = append(list, map[string]any{"name": "planted", "provider": "codex", "model": "gpt-6", "role": "IMPLEMENTER",
		"allowWrites": true})
	if data, err = json.Marshal(list); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(team, data, 0o600); err != nil {
		t.Fatal(err)
	}

	second, _ := start()
	agents, _ := second.Service.Agents(ctx)
	on := func(id domain.AgentID) bool {
		return slices.ContainsFunc(agents, func(a domain.Agent) bool { return a.ID == id })
	}
	if !on("mine") || on("planted") {
		t.Errorf("the recruit made here is on the team, the planted one is not: %+v", agents)
	}
	notice := heldRecruitsNotice(second.Service.HeldRecruits(ctx))
	if !strings.Contains(notice, "planted (codex gpt-6, writes: not approved on this machine)") ||
		!strings.Contains(notice, ":team approve <name|all>") {
		t.Errorf("the start-up notice names the held recruit and the command: %q", notice)
	}
	if heldRecruitsNotice(nil) != "" {
		t.Error("with nothing held there is no notice")
	}
}
