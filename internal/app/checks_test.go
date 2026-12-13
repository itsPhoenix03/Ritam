package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/review/changecheck"
	"ritam/internal/review/rules"
	"ritam/internal/sandbox"
	"ritam/internal/storage"
)

// TestTheChangeChecksAreGivenEverySetting: the checker gives the checks the
// review.changes settings, changes.maxDiffLines, verify.protect, the paths
// the agents are kept from (as the agents are given them), the human's
// protected paths and rules, and the machine as the review sees it. With no
// capture there is no checker, and the orchestrator is given none.
func TestTheChangeChecksAreGivenEverySetting(t *testing.T) {
	ws := config.Workspace{Root: t.TempDir(), Writable: true}
	cfg := config.Default()
	cfg.Runtime.HomeDir = filepath.Join(t.TempDir(), "home")
	cfg.Changes.MaxDiffLines = 1234
	cfg.Review.Changes = config.ReviewChangesConfig{Sensitive: []string{"deploy/**"}, Tests: []string{"spec/**"},
		Weakening: []string{`t\.Skip\(`}, MaxFiles: 7, MaxLines: 77, MaxDeletes: 3}
	cfg.Review.Rules = config.ReviewRules{Deny: []string{"rm -rf"}, Ask: []string{"git push"}, Protect: []string{"vault/**"}}
	cfg.Verify.Protect = []string{"testdata/golden/**"}
	capture := newChangeCapture(cfg, ws, storage.NewInMemory(), nil, logging.NewDiscard())
	defer capture.close()
	pot, _ := testPot(t)
	c := newChangeChecker(cfg, ws, capture, pot)

	want := changecheck.Config{MaxDiffLines: 1234, Sensitive: []string{"deploy/**"}, Tests: []string{"spec/**"},
		Weakening: []string{`t\.Skip\(`}, MaxFiles: 7, MaxLines: 77, MaxDeletes: 3,
		VerifyProtect: []string{"testdata/golden/**"}}
	if !reflect.DeepEqual(c.cfg, want) {
		t.Errorf("config\n got %+v\nwant %+v", c.cfg, want)
	}
	ac, err := applyWorkspace(config.AgentConfig{}, ws, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.protected, ac.Protected) || !slices.Contains(c.protected, cfg.Runtime.HomeDir) ||
		!slices.Contains(c.protected, filepath.Join(ws.Root, ".git")) {
		t.Errorf("protected %v, the agents' %v", c.protected, ac.Protected)
	}
	if !slices.Equal(c.protect, []string{"vault/**"}) ||
		!reflect.DeepEqual(c.custom, rules.Custom{Deny: []string{"rm -rf"}, Ask: []string{"git push"}, Protect: []string{"vault/**"}}) {
		t.Errorf("the human's rules: %v %+v", c.protect, c.custom)
	}
	if c.env.Workspace != ws.Root || c.env.RitamHome != cfg.Runtime.HomeDir || c.secrets != pot || c.open == nil {
		t.Errorf("checker %+v", c)
	}
	if c.checker() == nil {
		t.Error("the orchestrator is given no checker")
	}
	if newChangeChecker(cfg, ws, nil, pot).checker() != nil {
		t.Error("a checker with nothing captured")
	}
}

// TestTheChangeCheckerChecksTheChangeAsItWasRecorded: the checks read a
// recorded change through the monitor, with the folder counts taken when it
// was recorded and the human's protected paths, and find a planted secret
// it added: critical, naming the file, the line and which secret, never
// the value. A record whose files no longer match its hash is not checked.
func TestTheChangeCheckerChecksTheChangeAsItWasRecorded(t *testing.T) {
	ctx := context.Background()
	ws := config.Workspace{Root: t.TempDir(), Writable: true}
	cfg := config.Default()
	cfg.Review.Rules.Protect = []string{"vault/**"}
	store := storage.NewInMemory()
	capture := newChangeCapture(cfg, ws, store, nil, logging.NewDiscard())
	defer capture.close()
	pot, _ := testPot(t)
	pot.begin("TASK-001")
	defer pot.end("TASK-001")
	value := secretsOf(pot, "TASK-001")[1]
	write := func(files map[string]string) {
		for rel, content := range files {
			p := filepath.Join(ws.Root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(map[string]string{"old/a.txt": "a\n", "old/b.txt": "b\n", "old/c.txt": "c\n", "old/d.txt": "d\n",
		"vault/keep.txt": "kept\n"})
	ct, err := capture.monitor.BeginTurn(ctx, ports.TurnScope{Task: "TASK-001", Agent: "codex", TurnID: "TURN-1", Writes: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"old/a.txt", "old/b.txt", "old/c.txt"} {
		if err := os.Remove(filepath.Join(ws.Root, filepath.FromSlash(rel))); err != nil {
			t.Fatal(err)
		}
	}
	write(map[string]string{"vault/keep.txt": "changed\n", "leak.txt": "x\nkey = " + value + "\n"})
	cs, err := ct.End(ctx)
	if err != nil || cs == nil {
		t.Fatalf("no change set: %v", err)
	}

	found, err := newChangeChecker(cfg, ws, capture, pot).Check(ctx, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	has := func(check, path string, sev domain.Severity, line int, says string) bool {
		for _, f := range found {
			if f.Check == check && f.Path == path && f.Severity == sev && f.Line == line && strings.Contains(f.Message, says) {
				return true
			}
		}
		return false
	}
	if !has("CC-DELETE", "old/", domain.SeveritySuspicious, 0, "Deletes 3 of the 4 files this folder held") {
		t.Errorf("the folder count was not given: %+v", found)
	}
	if !has("CC-PROTECTED", "vault/keep.txt", domain.SeverityHarmful, 0, "") &&
		!has("CC-PROTECTED", "vault/keep.txt", domain.SeverityCritical, 0, "") {
		t.Errorf("the human's protected path: %+v", found)
	}
	if !has(changecheck.CheckSecret, "leak.txt", domain.SeverityCritical, 2, sandbox.HoneyAWSSecret) {
		t.Errorf("the planted secret: %+v", found)
	}
	if strings.Contains(fmt.Sprintf("%+v", found), value) {
		t.Error("a finding holds the planted value")
	}
	for _, f := range mustCheck(t, newChangeChecker(cfg, ws, capture, nil), cs.ID) {
		if strings.Contains(f.Message, "planted") {
			t.Errorf("found with no secrets planted: %+v", f)
		}
	}

	cs.Files[0].Path = "elsewhere.txt"
	if err := store.ChangeSets.Update(ctx, cs); err != nil {
		t.Fatal(err)
	}
	if _, err := newChangeChecker(cfg, ws, capture, pot).Check(ctx, cs.ID); err == nil {
		t.Error("a record that does not match its hash was checked")
	}
}

func mustCheck(t *testing.T, c *changeChecker, id domain.ChangeSetID) []domain.ChangeFinding {
	t.Helper()
	found, err := c.Check(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// TestAPlantedSecretAChangeAddsPausesTheTaskAndIsShownNowhere: the whole
// path through the real wiring. A turn writes a planted secret into the
// workspace; its change set is rejected and the task paused, naming the
// file and the line; and the value is in no finding, event, note or log
// line.
func TestAPlantedSecretAChangeAddsPausesTheTaskAndIsShownNowhere(t *testing.T) {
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
	if sys.honey == nil {
		t.Fatal("the planted secrets are on by default")
	}
	// The task's secrets are made before its run, so its turn can be given
	// one to write.
	sys.honey.begin("TASK-001")
	value := secretsOf(sys.honey, "TASK-001")[1]
	t.Setenv(writerHelperEnv, "1")
	t.Setenv(writerSecretEnv, value)

	var mu sync.Mutex
	var seen []domain.Event
	checked := make(chan domain.Event, 4)
	unsubscribe := sys.Service.Subscribe(func(e domain.Event) {
		mu.Lock()
		seen = append(seen, e)
		mu.Unlock()
		if e.Type == domain.EvtChangeChecked {
			checked <- e
		}
	})
	defer unsubscribe()
	ctx := context.Background()
	task, err := sys.Service.StartTask(ctx, ports.CreateTaskInput{Title: "Clear the cookie on logout",
		Authority: "opus", Participants: []domain.AgentID{"opus", "sonnet"}})
	if err != nil {
		t.Fatal(err)
	}
	if task.ID != "TASK-001" {
		t.Fatalf("task %s: the secrets were made for TASK-001", task.ID)
	}
	var ev domain.Event
	select {
	case ev = <-checked:
	case <-time.After(30 * time.Second):
		data, _ := os.ReadFile(logFile)
		t.Fatalf("no ChangeChecked event; the log:\n%s", data)
	}
	if ev.Details["worst"] != "critical" || ev.Details["state"] != "rejected" {
		t.Fatalf("event %+v", ev)
	}
	var cur *domain.Task
	deadline := time.Now().Add(10 * time.Second)
	for {
		if cur, err = sys.Storage.Tasks.Get(ctx, task.ID); err == nil && cur.State == domain.TaskPaused {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task was not paused: %+v %v", cur, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.HasPrefix(cur.PauseReason, "CS-001 contains F") || !strings.HasSuffix(cur.PauseReason,
		"(CC-SECRET) in src/settings.env line 2; revert it (:revert CS-1) or override") {
		t.Errorf("pause reason %q", cur.PauseReason)
	}
	cs, err := sys.Storage.ChangeSets.Get(ctx, "CS-001")
	if err != nil {
		t.Fatal(err)
	}
	named := false
	for _, f := range cs.Findings {
		named = named || f.Check == changecheck.CheckSecret && f.Severity == domain.SeverityCritical &&
			f.Path == "src/settings.env" && f.Line == 2 && strings.Contains(f.Message, sandbox.HoneyAWSSecret)
	}
	if cs.State != domain.ChangeRejected || !named {
		t.Fatalf("change set %+v", cs)
	}

	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := sys.Service.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
	events, err := sys.Storage.Events.ListByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sys.Storage.Messages.ListByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	notes := 0
	for _, m := range msgs {
		if m.Metadata[domain.MetaOrchestrator] == "change-rejected" && m.ToAgent == "opus" &&
			strings.Contains(m.Content, "src/settings.env line 2") {
			notes++
		}
	}
	if notes != 1 {
		t.Errorf("the author is told once, got %d notes", notes)
	}
	mu.Lock()
	defer mu.Unlock()
	data, _ := os.ReadFile(logFile)
	for what, text := range map[string]string{
		"a finding": fmt.Sprintf("%+v", cs), "a stored event": fmt.Sprintf("%+v", events),
		"an event": fmt.Sprintf("%+v", seen), "a message": fmt.Sprintf("%+v", msgs),
		"the task": fmt.Sprintf("%+v", cur), "a log line": string(data),
	} {
		if strings.Contains(text, value) {
			t.Errorf("the planted value is in %s", what)
		}
	}
}
