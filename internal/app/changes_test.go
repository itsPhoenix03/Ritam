package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// writerHelperEnv makes the test binary play a Claude Code CLI whose turn
// writes two files in the folder it runs in, then answers the human.
const writerHelperEnv = "RITAM_WRITER_HELPER"

func fakeWriterCLI() {
	buf := make([]byte, 4096)
	for {
		if _, err := os.Stdin.Read(buf); err != nil {
			break
		}
	}
	_ = os.MkdirAll("src", 0o700)
	_ = os.WriteFile(filepath.Join("src", "cookie.go"), []byte("package src\n\nconst Path = \"/\"\n"), 0o600)
	_ = os.WriteFile("NOTES.txt", []byte("cleared on logout\n"), 0o600)
	_, _ = os.Stdout.WriteString(`{"type":"result","subtype":"success","is_error":false,` +
		`"total_cost_usd":0.01,"usage":{"input_tokens":10,"output_tokens":5},` +
		`"result":"@@ORCH type=ANSWER to=human\nDone: the cookie is cleared."}` + "\n")
}

// TestAWritingTurnIsRecordedThroughTheRealWiring: a real adapter whose turn
// writes two files, in a workspace agents may write in, leaves one change
// set of two files, linked to the turn on record and announced. Before
// that turn, nothing of capture's is written in the workspace.
func TestAWritingTurnIsRecordedThroughTheRealWiring(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	ws := t.TempDir()
	cfg := config.Default()
	cfg.Workspace.Root = ws
	cfg.Agents = map[string]config.AgentConfig{
		"opus": {Type: "claude-code", Role: "AUTHORITY", Enabled: true, Executable: exe, AllowWrites: true,
			ResponseTimeout: time.Minute, WriteResponseTimeout: time.Minute},
		// A reviewer, which never gets a turn here: a task needs someone
		// to deliberate with.
		"sonnet": {Type: "claude-code", Role: "REVIEWER", Enabled: true, Executable: exe,
			ResponseTimeout: time.Minute},
	}
	cfg.Orchestrator.DefaultAuthority = "opus"
	cfg.Storage.Path = filepath.Join(t.TempDir(), "ritam.db")
	cfg.Sessions.File = ""
	cfg.Logging.File = ""
	cfg.TUI.UseMockAgents = false
	t.Setenv(writerHelperEnv, "1")

	logFile := filepath.Join(t.TempDir(), "app.log")
	lg, err := logging.New(logging.Options{Level: "debug", File: logFile})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lg.Close() })
	sys, err := Build(cfg, lg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	if !sys.Workspace.Writable {
		t.Skip("the temp folder is not a writable workspace here")
	}
	state := filepath.Join(ws, brand.HiddenDir(), "changes")
	if _, err := os.Stat(filepath.Join(ws, brand.HiddenDir(), "blobs")); err == nil {
		t.Fatal("nothing of capture's is written before a writing turn")
	}

	captured := make(chan domain.Event, 4)
	unsubscribe := sys.Service.Subscribe(func(e domain.Event) {
		if e.Type == domain.EvtChangeCaptured {
			captured <- e
		}
	})
	defer unsubscribe()
	ctx := context.Background()
	task, err := sys.Service.StartTask(ctx, ports.CreateTaskInput{Title: "Clear the cookie on logout",
		Authority: "opus", Participants: []domain.AgentID{"opus", "sonnet"}})
	if err != nil {
		t.Fatal(err)
	}
	var e domain.Event
	select {
	case e = <-captured:
	case <-time.After(30 * time.Second):
		data, _ := os.ReadFile(logFile)
		t.Fatalf("no ChangeCaptured event; the log:\n%s", data)
	}
	if e.TaskID != task.ID || e.AgentID != "opus" || e.Details["files"] != "2" {
		t.Fatalf("event %+v", e)
	}
	sets, err := sys.Storage.ChangeSets.ListByTask(ctx, task.ID)
	if err != nil || len(sets) != 1 {
		t.Fatalf("one change set: %v %+v", err, sets)
	}
	cs := sets[0]
	var paths []string
	for _, f := range cs.Files {
		paths = append(paths, string(f.Op)+" "+f.Path)
	}
	if !slices.Equal(paths, []string{"add NOTES.txt", "add src/cookie.go"}) || cs.AgentID != "opus" || cs.TurnID == "" {
		t.Fatalf("change set %+v", cs)
	}
	turns, _ := sys.Storage.Turns.ListByTask(ctx, task.ID)
	linked := false
	for _, tr := range turns {
		linked = linked || (tr.ID == cs.TurnID && tr.ChangeSet == cs.ID)
	}
	if !linked {
		t.Fatalf("the change set is linked to its turn: %+v", turns)
	}
	if _, err := os.Stat(filepath.Join(state, "last-manifest.json.gz")); err != nil {
		t.Fatalf("the snapshot after the turn is kept for a restart: %v", err)
	}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := sys.Service.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
}

// TestTheGuardsRestoresReachTheMonitor: a guarded file the file guard put
// back during a turn is left out of the turn's change set; one it could not
// put back, or a folder, is not taken for put back.
func TestTheGuardsRestoresReachTheMonitor(t *testing.T) {
	ws := t.TempDir()
	cfg := config.Default()
	c := newChangeCapture(cfg, config.Workspace{Root: ws, Writable: true}, storage.NewInMemory(), nil, logging.NewDiscard())
	if c == nil {
		t.Fatal("a writable workspace with capture on has a monitor")
	}
	defer c.close()
	reported := 0
	onRestore := c.noteRestored(func(core.Restore) { reported++ })
	guarded := filepath.Join(ws, "tasks.json")
	write := func(s string) {
		if err := os.WriteFile(guarded, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	turn := func(r core.Restore) *domain.ChangeSet {
		write("changed between turns")
		ct, err := c.monitor.BeginTurn(ctx, ports.TurnScope{Task: "TASK-001", Agent: "codex", Writes: true})
		if err != nil {
			t.Fatal(err)
		}
		write("ritam's") // the guard puts its version back
		onRestore(r)
		cs, err := ct.End(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	if cs := turn(core.Restore{Path: guarded}); cs != nil {
		t.Fatalf("what the guard put back is no change of the agent's: %+v", cs.Files)
	}
	if cs := turn(core.Restore{Path: guarded, Err: errors.New("access is denied")}); cs == nil {
		t.Fatal("a restore that failed is not taken for one that worked")
	}
	if cs := turn(core.Restore{Path: guarded, Folder: true}); cs == nil {
		t.Fatal("a folder's report is not taken for its file's")
	}
	if reported != 3 {
		t.Fatalf("every restore is still reported, got %d", reported)
	}

	off := newChangeCapture(cfg, config.Workspace{Root: ws}, storage.NewInMemory(), nil, logging.NewDiscard())
	if off != nil || off.changeMonitor() != nil {
		t.Fatal("a workspace agents may not write in has no monitor")
	}
	off.noteRestored(func(core.Restore) { reported++ })(core.Restore{Path: guarded})
	if reported != 4 {
		t.Fatal("without a monitor the guard's report still goes out")
	}
}
