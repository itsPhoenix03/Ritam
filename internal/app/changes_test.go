package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/brand"
	"ritam/internal/changes"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// writerHelperEnv makes the test binary play a Claude Code CLI whose turn
// writes two files in the folder it runs in, and edits its README.md if
// there is one, then answers the human.
const writerHelperEnv = "RITAM_WRITER_HELPER"

// writerSecretEnv, when set, is a value the writer's turn also writes, on
// the second line of src/settings.env.
const writerSecretEnv = "RITAM_WRITER_SECRET"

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
	if v := os.Getenv(writerSecretEnv); v != "" {
		_ = os.WriteFile(filepath.Join("src", "settings.env"), []byte("# settings\nKEY="+v+"\n"), 0o600)
	}
	// A README the workspace already has is edited too.
	if _, err := os.Stat("README.md"); err == nil {
		_ = os.WriteFile("README.md", []byte("# cookies\n\nThey are cleared on logout.\n"), 0o600)
	}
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

// TestAChangeIsShownAndRevertedThroughTheService: through the real wiring,
// a writing turn that edits two files and adds one is shown as a patch,
// written once as an artifact of the task, and reverted: the three files
// are back byte for byte, a fresh snapshot is the one before the turn, and
// the revert is announced and its author told.
func TestAChangeIsShownAndRevertedThroughTheService(t *testing.T) {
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
		"sonnet": {Type: "claude-code", Role: "REVIEWER", Enabled: true, Executable: exe,
			ResponseTimeout: time.Minute},
	}
	cfg.Orchestrator.DefaultAuthority = "opus"
	cfg.Storage.Path = filepath.Join(t.TempDir(), "ritam.db")
	cfg.Sessions.File = ""
	cfg.Logging.File = ""
	cfg.TUI.UseMockAgents = false
	t.Setenv(writerHelperEnv, "1")
	before := map[string]string{"README.md": "# readme\r\n", "src/cookie.go": "package src\n\nconst Path = \"/app\"\n"}
	for rel, content := range before {
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pre, err := changes.Scan(context.Background(), ws, changes.ScanOptions{RespectGitignore: true})
	if err != nil {
		t.Fatal(err)
	}

	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	if !sys.Workspace.Writable {
		t.Skip("the temp folder is not a writable workspace here")
	}
	events := make(chan domain.Event, 32)
	unsubscribe := sys.Service.Subscribe(func(e domain.Event) {
		switch e.Type {
		case domain.EvtChangeCaptured, domain.EvtChangeReverted, domain.EvtArtifactRecorded:
			events <- e
		}
	})
	defer unsubscribe()
	ctx := context.Background()
	task, err := sys.Service.StartTask(ctx, ports.CreateTaskInput{Title: "Clear the cookie on logout",
		Authority: "opus", Participants: []domain.AgentID{"opus", "sonnet"}})
	if err != nil {
		t.Fatal(err)
	}
	wait := func(typ domain.EventType) domain.Event {
		t.Helper()
		for {
			select {
			case e := <-events:
				if e.Type == typ {
					return e
				}
			case <-time.After(30 * time.Second):
				t.Fatalf("no %s event", typ)
			}
		}
	}
	wait(domain.EvtChangeCaptured)
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := sys.Service.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
	sets, err := sys.Service.ListChanges(ctx, task.ID)
	if err != nil || len(sets) != 1 || len(sets[0].Files) != 3 {
		t.Fatalf("one change set of three files: %v %+v", err, sets)
	}
	cs := sets[0]

	text, path, err := sys.Service.ChangeDiff(ctx, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "--- a/src/cookie.go\n+++ b/src/cookie.go\n") ||
		!strings.Contains(text, "--- /dev/null\n+++ b/NOTES.txt\n") || !strings.Contains(text, "+They are cleared on logout.\n") {
		t.Errorf("the patch:\n%s", text)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != text ||
		path != filepath.Join(ws, brand.HiddenDir(), "artifacts", string(task.ID), string(cs.ID)+".patch") {
		t.Errorf("the patch is written to %s: %v", path, err)
	}
	if e := wait(domain.EvtArtifactRecorded); e.Details["changeSet"] != string(cs.ID) || e.Details["type"] != "PATCH" {
		t.Errorf("artifact event %+v", e)
	}
	if again, err := sys.Service.ChangePatch(ctx, cs.ID); err != nil || again != path {
		t.Errorf("the patch again: %s %v", again, err)
	}
	arts, _ := sys.Storage.Artifacts.ListByTask(ctx, task.ID)
	if got, _ := sys.Storage.ChangeSets.Get(ctx, cs.ID); len(arts) != 1 || arts[0].Location != path || got.Patch != path {
		t.Errorf("one artifact, named on the change set: %+v %+v", arts, got)
	}

	rep, err := sys.Service.RevertChange(ctx, cs.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.Restored, []string{"README.md", "src/cookie.go"}) || !slices.Equal(rep.Removed, []string{"NOTES.txt"}) {
		t.Errorf("report %+v", rep)
	}
	for rel, content := range before {
		data, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel)))
		if err != nil || changes.HashOf(data) != changes.HashOf([]byte(content)) {
			t.Errorf("%s is back byte for byte: %q %v", rel, data, err)
		}
	}
	now, err := changes.Scan(ctx, ws, changes.ScanOptions{RespectGitignore: true})
	if err != nil {
		t.Fatal(err)
	}
	if diff := changes.Compare(pre, now); len(diff) != 0 {
		t.Errorf("a fresh snapshot is the one before the turn: %+v", diff)
	}
	if e := wait(domain.EvtChangeReverted); e.Details["changeSet"] != string(cs.ID) || e.AgentID != domain.HumanAgentID {
		t.Errorf("revert event %+v", e)
	}
	if got, _ := sys.Storage.ChangeSets.Get(ctx, cs.ID); got.State != domain.ChangeReverted {
		t.Errorf("state %s", got.State)
	}
	msgs, _ := sys.Storage.Messages.ListByTask(ctx, task.ID)
	told := false
	for _, m := range msgs {
		told = told || m.ToAgent == "opus" && strings.Contains(m.Content, "The human reverted "+string(cs.ID)+" (3 files)")
	}
	if !told {
		t.Error("the author is told")
	}
}

// TestChangesWithoutCapture: where nothing is captured, change sets can
// still be listed, but a patch or a revert is refused, saying why.
func TestChangesWithoutCapture(t *testing.T) {
	s := &Service{storage: *storage.NewInMemory()}
	ctx := context.Background()
	if sets, err := s.ListChanges(ctx, "TASK-001"); err != nil || len(sets) != 0 {
		t.Errorf("list: %v %v", sets, err)
	}
	if _, err := s.ChangePatch(ctx, "CS-001"); !errors.Is(err, errNoCapture) {
		t.Errorf("patch: %v", err)
	}
	if _, _, err := s.ChangeDiff(ctx, "CS-001"); !errors.Is(err, errNoCapture) {
		t.Errorf("diff: %v", err)
	}
	if _, err := s.RevertChange(ctx, "CS-001", true); !errors.Is(err, errNoCapture) {
		t.Errorf("revert: %v", err)
	}
}

// TestARevertThatStoppedIsAnnounced: a revert that stopped at a file
// someone changed is an event naming the change set, the journal and the
// file.
func TestARevertThatStoppedIsAnnounced(t *testing.T) {
	c := newChangeCapture(config.Default(), config.Workspace{Root: t.TempDir(), Writable: true}, storage.NewInMemory(),
		nil, logging.NewDiscard())
	defer c.close()
	var got []domain.Event
	c.publish = func(e domain.Event) { got = append(got, e) }
	cs := &domain.ChangeSet{ID: "CS-004", TaskID: "TASK-001", AgentID: "codex"}
	c.conflicted(cs, "REVERT-CS-004", &changes.StepConflict{Step: changes.JournalStep{Path: "a.go"}, Found: "missing"})
	if len(got) != 1 || got[0].Type != domain.EvtChangeConflicted || got[0].TaskID != "TASK-001" ||
		got[0].Details["path"] != "a.go" || got[0].Details["journal"] != "REVERT-CS-004" ||
		!strings.Contains(got[0].Summary, "the revert of CS-004 stopped: a.go is not as expected: it is missing") {
		t.Fatalf("events %+v", got)
	}
}
