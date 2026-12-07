package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
	"ritam/internal/logging"
)

// ofType lists the events of type t published so far.
func (l *eventLog) ofType(t domain.EventType) []domain.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []domain.Event
	for _, e := range l.events {
		if e.Type == t {
			out = append(out, e)
		}
	}
	return out
}

// TestAProtectedFileNotPutBackPausesTheAgentsTasks: a protected file the
// guard could not put back may still hold the agent's version, so the human
// is told it was not put back and the agent's running task is paused. A
// file that was put back pauses nothing.
func TestAProtectedFileNotPutBackPausesTheAgentsTasks(t *testing.T) {
	svc, lead, events := stallService(t)
	ctx := context.Background()
	task, err := svc.StartTask(ctx, stallTask())
	if err != nil {
		t.Fatal(err)
	}
	waitTurn(t, lead)
	report := guardReport(svc.orch, logging.NewDiscard())

	report(core.Restore{Path: "ws/.git/config", Agents: []domain.AgentID{"lead"}, Found: "a folder"})
	if got, _ := svc.GetTask(ctx, task.ID); got.State == domain.TaskPaused {
		t.Fatal("a file that was put back pauses nothing")
	}
	if evs := events.ofType(domain.EvtProtectedFileRestored); len(evs) != 1 || evs[0].TaskID != task.ID ||
		evs[0].Details["found"] != "a folder" {
		t.Errorf("the restore is reported on the agent's task: %+v", evs)
	}

	report(core.Restore{Path: "ws/.vscode/tasks.json", Agents: []domain.AgentID{"lead"},
		Kept: "home/rejected/tasks.json", Err: errors.New("rename: access is denied")})
	waitStops(t, lead, 1)
	if got, _ := svc.GetTask(ctx, task.ID); got.State != domain.TaskPaused {
		t.Errorf("the agent's task is paused: %s", got.State)
	}
	evs := events.ofType(domain.EvtProtectedFileNotRestored)
	if len(evs) != 1 || evs[0].TaskID != task.ID || evs[0].AgentID != "lead" {
		t.Fatalf("the human is told it was not put back, on the agent's task: %+v", evs)
	}
	e := evs[0]
	if e.Details["file"] != "ws/.vscode/tasks.json" || e.Details["kept"] != "home/rejected/tasks.json" ||
		e.Details["error"] != "rename: access is denied" {
		t.Errorf("the details name the file, the kept copy and the error: %v", e.Details)
	}
	for _, want := range []string{"could not put it back", "access is denied", "the task is paused"} {
		if !strings.Contains(e.Summary, want) {
			t.Errorf("the summary says %q: %s", want, e.Summary)
		}
	}
	if err := shutdown(svc, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

// TestAFolderOnTheWayToProtectedFilesIsReportedAsOne: the guard took a link
// away from where .vscode was. The human is told of a folder that holds
// protected files, not of a protected file, and of what was in its place.
func TestAFolderOnTheWayToProtectedFilesIsReportedAsOne(t *testing.T) {
	svc, _, events := stallService(t)
	report := guardReport(svc.orch, logging.NewDiscard())

	report(core.Restore{Path: "ws/.vscode", Folder: true, Agents: []domain.AgentID{"lead"}, Found: "a link to elsewhere"})
	report(core.Restore{Path: "ws/.claude", Folder: true, Agents: []domain.AgentID{"lead"},
		Err: errors.New("it was a link to dotfiles before, which is not made again")})
	for _, c := range []struct {
		typ  domain.EventType
		want string
	}{
		{domain.EvtProtectedFileRestored,
			"ws/.vscode, a folder that holds protected files, changed during the turn of lead; it was put back; " +
				"a link to elsewhere was in its place"},
		{domain.EvtProtectedFileNotRestored,
			"ws/.claude, a folder that holds protected files, changed during the turn of lead, and ritam could not " +
				"put it back: it was a link to dotfiles before"},
	} {
		if evs := events.ofType(c.typ); len(evs) != 1 || !strings.HasPrefix(evs[0].Summary, c.want) {
			t.Errorf("the folder is named as one:\n got %+v\nwant %q", evs, c.want)
		}
	}
	if err := shutdown(svc, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

// TestAChangeBetweenTurnsIsToldOnTheStartingAgentsTask: a protected file
// changed while no turn ran is told on the task of the agent whose turn
// found it, which did not make it and is not named, with where ritam's
// previous version is kept. Nothing is paused: the change was kept.
func TestAChangeBetweenTurnsIsToldOnTheStartingAgentsTask(t *testing.T) {
	svc, lead, events := stallService(t)
	ctx := context.Background()
	task, err := svc.StartTask(ctx, stallTask())
	if err != nil {
		t.Fatal(err)
	}
	waitTurn(t, lead)
	report := betweenTurnsReport(svc.orch, logging.NewDiscard())

	report(core.Change{Path: "ws/AGENTS.md", Was: "a file", Now: "a file", Previous: "home/rejected/AGENTS.md",
		Starting: "lead"})
	report(core.Change{Path: "ws/.git/hooks/pre-commit", Was: "nothing", Now: "a file", Starting: "lead"})
	report(core.Change{Path: "ws/.claude", Folder: true, Was: "a folder", Now: "a link to dotfiles", Starting: "lead"})
	evs := events.ofType(domain.EvtProtectedFileChangedBetweenTurns)
	want := []string{
		"ws/AGENTS.md, a protected file, changed while no agent turn was running; the change was kept. " +
			"If you did not make it, ritam's previous version is in home/rejected/AGENTS.md",
		"ws/.git/hooks/pre-commit, a protected file, appeared while no agent turn was running; it was kept. " +
			"If you did not make it, remove it",
		"ws/.claude, a folder that holds protected files, changed while no agent turn was running: " +
			"a link to dotfiles is in its place now; the change was kept. If you did not make it, put it back yourself",
	}
	if len(evs) != len(want) {
		t.Fatalf("one event each: %+v", evs)
	}
	for i, e := range evs {
		if e.Summary != want[i] || e.TaskID != task.ID || e.AgentID != "" {
			t.Errorf("event %d:\n got %+v\nwant %q on the task, naming no agent", i, e, want[i])
		}
	}
	if evs[0].Details["previous"] != "home/rejected/AGENTS.md" || evs[0].Details["file"] != "ws/AGENTS.md" {
		t.Errorf("the details name the file and the kept copy: %v", evs[0].Details)
	}
	if got, _ := svc.GetTask(ctx, task.ID); got.State == domain.TaskPaused {
		t.Error("a change that was kept pauses nothing")
	}
	if err := shutdown(svc, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

// TestAChangeDuringOverlappingTurnsNamesEveryAgent: the guard cannot tell
// which of the agents whose turns ran made a change, so the human is told
// of all of them, and the event is no one agent's.
func TestAChangeDuringOverlappingTurnsNamesEveryAgent(t *testing.T) {
	svc, lead, events := stallService(t)
	ctx := context.Background()
	task, err := svc.StartTask(ctx, stallTask())
	if err != nil {
		t.Fatal(err)
	}
	waitTurn(t, lead)
	report := guardReport(svc.orch, logging.NewDiscard())

	report(core.Restore{Path: "ws/ritam.yaml", Agents: []domain.AgentID{"lead", "other"}, Kept: "home/rejected/ritam.yaml"})
	evs := events.ofType(domain.EvtProtectedFileRestored)
	want := "ws/ritam.yaml, a protected file, changed during the turns of lead, other; it was put back. " +
		"If you made this change yourself, copy it back from home/rejected/ritam.yaml"
	if len(evs) != 1 || evs[0].Summary != want || evs[0].TaskID != task.ID || evs[0].AgentID != "" ||
		evs[0].Details["agents"] != "lead, other" {
		t.Errorf("every agent is named, on each one's tasks:\n got %+v\nwant %q", evs, want)
	}
	if err := shutdown(svc, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}
