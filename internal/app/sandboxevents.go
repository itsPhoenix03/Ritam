package app

import (
	"fmt"
	"strconv"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review"
)

// sandboxCommandLimit is how much of a sandboxed command its event's
// summary shows, in characters.
const sandboxCommandLimit = 80

// sandboxEvents are the events for one sandboxed command's report: how it
// ended, and, when its sandbox could not be set up so it never ran, that
// the sandbox was unavailable to the agent.
func sandboxEvents(scope ports.TurnScope, t review.Ticket) []domain.Event {
	if t.Report == nil {
		return nil
	}
	events := []domain.Event{sandboxCommandEvent(scope, t)}
	if t.Report.SetupError != "" {
		events = append(events, sandboxUnavailableEvent(scope, t))
	}
	return events
}

// sandboxCommandEvent records how a sandboxed command ended, e.g. "opus ran
// go test ./... (exit 0, 2.3s, windows-lowil)".
func sandboxCommandEvent(scope ports.TurnScope, t review.Ticket) domain.Event {
	r := t.Report
	took := (time.Duration(r.DurationMS) * time.Millisecond).Round(100 * time.Millisecond)
	how := fmt.Sprintf("exit %d", r.Exit)
	if r.Killed != "" {
		how += ", stopped: " + r.Killed
	}
	backend := r.Backend
	if backend == "" {
		backend = "no backend"
	}
	details := map[string]string{
		"ticket":      t.ID,
		"exit":        strconv.Itoa(r.Exit),
		"durationMs":  strconv.FormatInt(r.DurationMS, 10),
		"stdoutBytes": strconv.FormatInt(r.StdoutBytes, 10),
		"stderrBytes": strconv.FormatInt(r.StderrBytes, 10),
	}
	for k, v := range map[string]string{"toolUseId": t.ToolUseID, "killed": r.Killed, "backend": r.Backend} {
		if v != "" {
			details[k] = v
		}
	}
	return domain.Event{
		Type:    domain.EvtSandboxCommand,
		TaskID:  scope.Task,
		AgentID: scope.Agent,
		Summary: fmt.Sprintf("%s ran %s (%s, %s, %s)", scope.Agent, clipText(t.Summary, sandboxCommandLimit), how, took, backend),
		Details: details,
	}
}

// sandboxUnavailableEvent tells the human that an agent's command did not
// run because its sandbox could not be set up.
func sandboxUnavailableEvent(scope ports.TurnScope, t review.Ticket) domain.Event {
	r := t.Report
	details := map[string]string{"agent": string(scope.Agent), "ticket": t.ID}
	for k, v := range map[string]string{"toolUseId": t.ToolUseID, "backend": r.Backend} {
		if v != "" {
			details[k] = v
		}
	}
	return domain.Event{
		Type:    domain.EvtSandboxUnavailable,
		TaskID:  scope.Task,
		AgentID: scope.Agent,
		Summary: fmt.Sprintf("%s's command %s did not run: its sandbox could not be set up (%s)",
			scope.Agent, clipText(t.Summary, sandboxCommandLimit), r.SetupError),
		Details: details,
	}
}
