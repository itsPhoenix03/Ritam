package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ritam/internal/backup"
	"ritam/internal/bench"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// writeGlobal writes the global settings file in the app home.
func writeGlobal(t *testing.T, home, body string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, brand.ConfigFile()), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestBackupsNowKeepsTheBackupItTook: with keep 1 and a snapshot dated in
// the future (a clock set back since), pruning after `backups now` used to
// delete the backup just asked for.
func TestBackupsNowKeepsTheBackupItTook(t *testing.T) {
	home, _ := inProject(t)
	writeGlobal(t, home, "backups:\n  keep: 1\n")
	_, pl, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	dir := pl.home.BackupDir(pl.proj)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	future := filepath.Join(dir, "20991231-235959.000-periodic.db.gz")
	if err := os.WriteFile(future, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if _, err := runCommand([]string{"backups", "now"}, &out); err != nil {
		t.Fatalf("backups now: %v", err)
	}
	taken := strings.TrimSpace(strings.TrimPrefix(strings.SplitN(out.String(), "\n", 2)[0], "backup taken:"))
	if _, err := os.Stat(taken); err != nil {
		t.Errorf("the backup just taken must survive pruning (%s): %v\n%s", taken, err, out.String())
	}
	if list, _ := backup.List(dir); len(list) != 2 {
		t.Errorf("the newest and the one just taken are kept: %+v", list)
	}
}

// TestASettingsMistakeStopsEveryCommand: a negative keep used to reach
// `backups now` and panic; now the settings do not load.
func TestASettingsMistakeStopsEveryCommand(t *testing.T) {
	home, _ := inProject(t)
	writeGlobal(t, home, "backups:\n  keep: -1\n")
	var out bytes.Buffer
	_, err := runCommand([]string{"backups", "now"}, &out)
	if err == nil || !strings.Contains(err.Error(), "backups.keep must be at least 1, got -1") {
		t.Errorf("want the settings error, got %v", err)
	}
}

// TestConfigCheckShowsTheSettingsAndWhereTheyCameFrom: the global file, the
// project's, what was held back and the idle floor are each named.
func TestConfigCheckShowsTheSettingsAndWhereTheyCameFrom(t *testing.T) {
	home, project := inProject(t)
	writeGlobal(t, home, "orchestrator:\n  stallMessages: 11\ntui:\n  useMockAgents: false\n")
	if err := os.WriteFile(filepath.Join(project, brand.ConfigFile()),
		[]byte("orchestrator:\n  maxTaskCostUSD: 2\nbackups:\n  keep: 9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if ok, err := runCommand([]string{"config", "check"}, &out); !ok || err != nil {
		t.Fatalf("config check: %v %v", ok, err)
	}
	got := out.String()
	for _, want := range []string{
		"stallMessages: 11    <- global (" + filepath.Join(home, brand.ConfigFile()) + ")",
		"maxTaskCostUSD: 2    <- project (" + filepath.Join(project, brand.ConfigFile()) + ")",
		"backups.keep: 5    <- the project's value was held back",
		"orchestrator.idleTimeout: 10m0s    <- raised to 10m0s for the real CLIs",
		"orchestrator.maxDailyCostUSD: 50\n",
		"held back from the project's settings",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the output must hold %q:\n%s", want, got)
		}
	}

	if _, err := runCommand([]string{"config", "bogus"}, &out); err == nil {
		t.Error("an unknown config command is an error")
	}
}

// TestRealAgentsFromTheSettingsGetTheIdleFloorWithoutTheFlag: only -real
// used to raise the idle timeout; settings choosing real agents did not.
func TestRealAgentsFromTheSettingsGetTheIdleFloorWithoutTheFlag(t *testing.T) {
	home, _ := inProject(t)
	writeGlobal(t, home, "tui:\n  useMockAgents: false\n")
	cfg, _, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if err := chooseAgents(cfg, false, false); err != nil {
		t.Fatal(err)
	}
	if cfg.TUI.UseMockAgents || cfg.Orchestrator.IdleTimeout != config.RealAgentIdleFloor {
		t.Errorf("real agents without -real get the floor: mocks %v, idle %v",
			cfg.TUI.UseMockAgents, cfg.Orchestrator.IdleTimeout)
	}

	cfg, _, err = prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if err := chooseAgents(cfg, false, true); err != nil {
		t.Fatal(err)
	}
	if !cfg.TUI.UseMockAgents || cfg.Orchestrator.IdleTimeout == config.RealAgentIdleFloor {
		t.Errorf("-mock wins and keeps the mocks' timeout: mocks %v, idle %v",
			cfg.TUI.UseMockAgents, cfg.Orchestrator.IdleTimeout)
	}
	if chooseAgents(cfg, true, true) == nil {
		t.Error("-real and -mock together are an error")
	}
}

// TestStatsCommandOutput: `stats` reads the project's database and prints
// each agent's turns and prompt sizes by section, each task, and the KPIs;
// -json prints the same report as JSON, and -task and -since narrow it.
func TestStatsCommandOutput(t *testing.T) {
	inProject(t)
	var out bytes.Buffer
	if ok, err := runCommand([]string{"stats"}, &out); !ok || err != nil || !strings.Contains(out.String(), "no tasks recorded") {
		t.Fatalf("stats with no database: %v %v %q", ok, err, out.String())
	}

	cfg, _, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Storage.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := storage.OpenSQLite(cfg.Storage.Path)
	if err != nil {
		t.Fatal(err)
	}
	st := db.Storage()
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	for i, id := range []domain.TaskID{"TASK-001", "TASK-002"} {
		if err := st.Tasks.Create(ctx, &domain.Task{ID: id, Title: "Made-up task " + string(id),
			AuthorityAgent: "opus", Participants: []domain.AgentID{"opus"}}); err != nil {
			t.Fatal(err)
		}
		at := start.AddDate(0, 0, i)
		end := at.Add(90 * time.Second)
		if err := st.Turns.Create(ctx, &domain.Turn{ID: domain.TurnID("TURN-" + string(id)), TaskID: id, AgentID: "opus",
			StartedAt: at, EndedAt: &end, Outcome: domain.TurnCompleted, ReplyKind: domain.ReplyMessage,
			CostUSD: 0.25, CacheReadTokens: 1000, PromptMode: ports.PromptTurn, PromptBytes: 1200 + 100*i,
			PromptSections: map[string]int{"rules": 900, "incoming": 300 + 100*i}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if _, err := runCommand([]string{"stats"}, &out); err != nil {
		t.Fatalf("stats: %v", err)
	}
	t.Logf("\n%s", out.String())
	for _, want := range []string{"AGENTS", "MEAN PROMPT BYTES PER TURN, BY SECTION", "rules", "incoming",
		"TASK-001", "TASK-002", "1m30s", "KPIS (2 tasks, 2 turns)", "K1", "K6"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stats must print %q:\n%s", want, out.String())
		}
	}

	out.Reset()
	if _, err := runCommand([]string{"stats", "-json", "-task", "TASK-002"}, &out); err != nil {
		t.Fatalf("stats -json: %v", err)
	}
	var report bench.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("stats -json is not JSON: %v\n%s", err, out.String())
	}
	if len(report.Tasks) != 1 || report.Tasks[0].Task != "TASK-002" || report.KPIs.MedianResumedPromptBytes != 1300 ||
		len(report.Agents) != 1 || report.Agents[0].MeanSectionBytes["incoming"] != 400 {
		t.Errorf("stats -json -task TASK-002 = %s", out.String())
	}

	out.Reset()
	if _, err := runCommand([]string{"stats", "-json", "-since", "2026-12-02"}, &out); err != nil {
		t.Fatalf("stats -since: %v", err)
	}
	report = bench.Report{}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Tasks) != 1 || report.Tasks[0].Task != "TASK-002" {
		t.Errorf("stats -since 2026-12-02 keeps only the second day: %v %s", err, out.String())
	}

	for _, bad := range [][]string{{"stats", "-since", "yesterday"}, {"stats", "-task", "TASK-404"}} {
		if _, err := runCommand(bad, &out); err == nil {
			t.Errorf("%v is an error", bad)
		}
	}
}
