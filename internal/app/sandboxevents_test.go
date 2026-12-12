package app

import (
	"strings"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/review"
)

// TestSandboxCommandEvent: every report of a sandboxed command is put on
// its task's record, saying who ran what, how it ended, how long it took
// and in which backend; one whose sandbox could not be set up is also an
// unavailable sandbox, which the human must see.
func TestSandboxCommandEvent(t *testing.T) {
	svc, _, events := stallService(t)
	srv := &review.Server{}
	recordToolCalls(srv, svc.orch, logging.NewDiscard())
	scope := ports.TurnScope{Task: "TASK-001", Agent: "opus", Kind: domain.AgentKindClaudeCode}

	srv.OnSandboxReport(scope, review.Ticket{ID: "t1", ToolUseID: "toolu_1", Summary: "go test ./...",
		Report: &review.ExecReport{Exit: 0, DurationMS: 2345, StdoutBytes: 10, Backend: "windows-lowil"}})
	srv.OnSandboxReport(scope, review.Ticket{ID: "t2", ToolUseID: "toolu_2", Summary: strings.Repeat("x", 100),
		Report: &review.ExecReport{Exit: 124, Killed: "timeout", DurationMS: 300000, Backend: "none"}})
	srv.OnSandboxReport(scope, review.Ticket{ID: "t3", ToolUseID: "toolu_3", Summary: "make",
		Report: &review.ExecReport{Exit: 126, Backend: "windows-lowil", SetupError: "the label was refused"}})
	srv.OnSandboxReport(scope, review.Ticket{ID: "t4", Summary: "never reported"})

	cmds := events.ofType(domain.EvtSandboxCommand)
	if len(cmds) != 3 {
		t.Fatalf("one event per report: %+v", cmds)
	}
	first := cmds[0]
	if first.Summary != "opus ran go test ./... (exit 0, 2.3s, windows-lowil)" || first.TaskID != "TASK-001" ||
		first.AgentID != "opus" {
		t.Errorf("first: %+v", first)
	}
	want := map[string]string{"ticket": "t1", "toolUseId": "toolu_1", "exit": "0", "durationMs": "2345",
		"backend": "windows-lowil", "stdoutBytes": "10", "stderrBytes": "0"}
	for k, v := range want {
		if first.Details[k] != v {
			t.Errorf("details[%s] = %q, want %q", k, first.Details[k], v)
		}
	}
	if _, ok := first.Details["killed"]; ok {
		t.Errorf("a command that ended by itself was not killed: %+v", first.Details)
	}
	if s := cmds[1].Summary; s != "opus ran "+strings.Repeat("x", 77)+"... (exit 124, stopped: timeout, 5m0s, none)" ||
		cmds[1].Details["killed"] != "timeout" {
		t.Errorf("a long command, timed out: %q %+v", s, cmds[1].Details)
	}

	gone := events.ofType(domain.EvtSandboxUnavailable)
	if len(gone) != 1 || gone[0].Summary != "opus's command make did not run: its sandbox could not be set up (the label was refused)" ||
		gone[0].Details["ticket"] != "t3" || gone[0].Details["backend"] != "windows-lowil" || gone[0].TaskID != "TASK-001" {
		t.Errorf("an unavailable sandbox: %+v", gone)
	}
}
