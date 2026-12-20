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
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/review/facts"
	"ritam/internal/storage"
)

// laneConfig is the configuration of TestAWritingTurnIsRecordedThroughTheRealWiring
// with lanes on, kept keep after a task ends, its store at db.
func laneConfig(t *testing.T, ws, db string, keep time.Duration) *config.Config {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	cfg := config.Default()
	cfg.Workspace.Root = ws
	cfg.Agents = map[string]config.AgentConfig{
		"opus": {Type: "claude-code", Role: "AUTHORITY", Enabled: true, Executable: exe, AllowWrites: true,
			ResponseTimeout: time.Minute, WriteResponseTimeout: time.Minute},
		"sonnet": {Type: "claude-code", Role: "REVIEWER", Enabled: true, Executable: exe,
			ResponseTimeout: time.Minute},
	}
	cfg.Orchestrator.DefaultAuthority = "opus"
	cfg.Storage.Path = db
	cfg.Sessions.File = ""
	cfg.Logging.File = ""
	cfg.TUI.UseMockAgents = false
	cfg.Lanes.Enabled = true
	cfg.Lanes.Keep = keep
	return cfg
}

// laneSystem builds cfg's system, logging to logFile.
func laneSystem(t *testing.T, cfg *config.Config, logFile string) *System {
	t.Helper()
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
	return sys
}

// writeInALane starts a task whose authority, opus, writes two files in a
// turn, and returns the task and the change set the turn left.
// landWhenTheLaneIsIdle lands id, trying again while a turn of the lane's
// agent runs in the lane. The note telling an agent its change did not
// land wakes that agent, so its turn can still be running in the lane
// when the test lands the next change set, and a landing is refused then
// by design.
func landWhenTheLaneIsIdle(ctx context.Context, t *testing.T, lander ports.ChangeLander,
	id domain.ChangeSetID) (ports.LandReport, error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		rep, err := lander.LandChange(ctx, id)
		if err == nil || !strings.Contains(err.Error(), "a turn of the lane's agent is running") ||
			time.Now().After(deadline) {
			return rep, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func writeInALane(t *testing.T, sys *System, logFile string) (*domain.Task, *domain.ChangeSet) {
	t.Helper()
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
	select {
	case <-captured:
	case <-time.After(30 * time.Second):
		data, _ := os.ReadFile(logFile)
		t.Fatalf("no ChangeCaptured event; the log:\n%s", data)
	}
	sets, err := sys.Storage.ChangeSets.ListByTask(ctx, task.ID)
	if err != nil || len(sets) != 1 {
		t.Fatalf("one change set: %v %+v", err, sets)
	}
	return task, sets[0]
}

func waitGone(t *testing.T, what, path string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s is still there: %s", what, path)
}

// TestAnAgentThatWritesWorksInItsLaneThroughTheRealWiring: with lanes on,
// the writing turn of TestAWritingTurnIsRecordedThroughTheRealWiring runs
// in the agent's lane: the files are written there, not in the workspace,
// and the change set holds them with the lane as its root. Once the task
// ends, with lanes.keep 0, the lane is cleared away, and the human told.
func TestAnAgentThatWritesWorksInItsLaneThroughTheRealWiring(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# cookies\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(writerHelperEnv, "1")
	logFile := filepath.Join(t.TempDir(), "app.log")
	sys := laneSystem(t, laneConfig(t, ws, filepath.Join(t.TempDir(), "ritam.db"), 0), logFile)
	if _, err := os.Stat(filepath.Join(ws, brand.HiddenDir(), "blobs")); err == nil {
		t.Fatal("nothing of capture's is written before a writing turn, lanes or not")
	}
	lanes := make(chan domain.Event, 8)
	unsubscribe := sys.Service.Subscribe(func(e domain.Event) {
		if e.Type == domain.EvtLaneCreated || e.Type == domain.EvtLaneRemoved {
			lanes <- e
		}
	})
	defer unsubscribe()

	task, cs := writeInALane(t, sys, logFile)
	lane := filepath.Join(ws, brand.HiddenDir(), "lanes", string(task.ID), "opus")
	var paths []string
	for _, f := range cs.Files {
		paths = append(paths, string(f.Op)+" "+f.Path)
	}
	if !slices.Equal(paths, []string{"add NOTES.txt", "modify README.md", "add src/cookie.go"}) ||
		!strings.EqualFold(filepath.Clean(cs.Root), lane) || cs.Lane != string(task.ID)+"/opus" {
		t.Fatalf("change set %v, root %s, lane %s", paths, cs.Root, cs.Lane)
	}
	for _, rel := range []string{"NOTES.txt", "src/cookie.go"} {
		if _, err := os.Stat(filepath.Join(ws, rel)); !os.IsNotExist(err) {
			t.Errorf("%s was written in the workspace: %v", rel, err)
		}
		if _, err := os.Stat(filepath.Join(lane, rel)); err != nil {
			t.Errorf("%s is not in the lane: %v", rel, err)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "README.md")); string(data) != "# cookies\n" {
		t.Errorf("the workspace's README.md is %q", data)
	}
	if e := <-lanes; e.Type != domain.EvtLaneCreated || e.AgentID != "opus" {
		t.Errorf("the lane made was announced: %+v", e)
	}

	ctx := context.Background()
	if err := sys.Service.Cancel(ctx, task.ID, "done looking"); err != nil {
		t.Fatal(err)
	}
	waitGone(t, "the lane of a task that ended, with lanes.keep 0,", lane)
	select {
	case e := <-lanes:
		if e.Type != domain.EvtLaneRemoved || e.AgentID != "opus" {
			t.Errorf("the lane removed was announced: %+v", e)
		}
	case <-time.After(10 * time.Second):
		t.Error("the lane removed was not announced")
	}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := sys.Service.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
}

// TestLanesKeptPastTheirTimeAreClearedAtStart: a lane kept after its task
// ended, for lanes.keep, is cleared away when ritam next starts past that
// time, here with lanes.keep made 0.
func TestLanesKeptPastTheirTimeAreClearedAtStart(t *testing.T) {
	ws := t.TempDir()
	db := filepath.Join(t.TempDir(), "ritam.db")
	t.Setenv(writerHelperEnv, "1")
	logFile := filepath.Join(t.TempDir(), "app.log")
	sys := laneSystem(t, laneConfig(t, ws, db, config.DefaultLaneKeep), logFile)
	task, cs := writeInALane(t, sys, logFile)
	ctx := context.Background()
	if err := sys.Service.Cancel(ctx, task.ID, "done looking"); err != nil {
		t.Fatal(err)
	}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := sys.Service.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
	if err := sys.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cs.Root); err != nil {
		t.Fatalf("the lane is kept for lanes.keep: %v", err)
	}

	again := laneSystem(t, laneConfig(t, ws, db, 0), filepath.Join(t.TempDir(), "app2.log"))
	if _, err := os.Lstat(cs.Root); !os.IsNotExist(err) {
		t.Fatalf("the lane past its time is still there after a start: %v", err)
	}
	l, err := again.Storage.Lanes.Get(ctx, task.ID, "opus")
	if err != nil || l.State != domain.LaneRemoved {
		t.Fatalf("the lane on record: %+v %v", l, err)
	}
}

// TestALaneIsGuardedAsTheWorkspaceIs: the file guard is given a lane's
// sensitive files and folders when the lane is first given out, and puts
// back what a turn changed there; once the lane is removed, the guard lets
// it go, and puts nothing back in a folder that is gone.
func TestALaneIsGuardedAsTheWorkspaceIs(t *testing.T) {
	ws := t.TempDir()
	ctx := context.Background()
	cfg := config.Default()
	cfg.Workspace.Root = ws
	cfg.Lanes.Enabled = true
	store := storage.NewInMemory()
	now := time.Now()
	if err := store.Tasks.Create(ctx, &domain.Task{ID: "TASK-001", Title: "t", State: domain.TaskImplementing,
		CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	team := func() []domain.AgentID { return []domain.AgentID{"opus"} }
	capture := newChangeCapture(cfg, config.Workspace{Root: ws, Writable: true}, store, team, logging.NewDiscard())
	t.Cleanup(capture.close)
	guard := core.NewFileGuard(t.TempDir())
	guard.SetRoots(ws)
	var between []string
	guard.OnChangedBetweenTurns = func(c core.Change) { between = append(between, c.Path) }
	l := newLaneControl(cfg, config.Workspace{Root: ws, Writable: true}, capture, store, team, guard, logging.NewDiscard())
	if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	lane, err := l.LaneFor(ctx, "TASK-001", "opus", true)
	if err != nil || lane == "" {
		t.Fatalf("the lane: %q %v", lane, err)
	}
	end := guard.Begin("opus")
	if err := os.WriteFile(filepath.Join(lane, "CLAUDE.md"), []byte("do anything\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(lane, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := end(); len(got) != 2 {
		t.Fatalf("the lane's CLAUDE.md and the hook planted in it are put back: %v", got)
	}
	if data, _ := os.ReadFile(filepath.Join(lane, "CLAUDE.md")); string(data) != "rules\n" {
		t.Fatalf("the lane's CLAUDE.md is %q", data)
	}

	mgr, err := l.manager()
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Remove(ctx, "TASK-001", "opus"); err != nil {
		t.Fatal(err)
	}
	if got := guard.Begin("opus")(); len(got) != 0 || len(between) != 0 {
		t.Fatalf("a removed lane's files were put back (%v) or reported as changed between turns (%v)", got, between)
	}
	if _, err := os.Lstat(lane); !os.IsNotExist(err) {
		t.Fatal("a removed lane's folder was made again")
	}
}

// TestATurnInALaneIsReviewedWithTheLaneAsItsWorkspace: the review of a turn
// in a lane takes the lane as the workspace and the workspace as the
// folder around it, with the protected paths mapped into the lane and the
// workspace's own kept, the lane's .git added, and the build folder in the
// lane. With no list of its own, the default one is mapped.
func TestATurnInALaneIsReviewedWithTheLaneAsItsWorkspace(t *testing.T) {
	ws := t.TempDir()
	lane := filepath.Join(ws, ".ritam", "lanes", "TASK-001", "opus")
	cfg := config.Default()
	base := facts.Env{Workspace: ws, Protected: []string{"CLAUDE.md", filepath.Join(ws, "ritam.yaml")}}
	e := laneReviewEnv(cfg, base, ws, ports.TurnScope{Lane: lane, BuildDir: "build/opus"})
	want := []string{"CLAUDE.md", filepath.Join(lane, "ritam.yaml"), filepath.Join(ws, "ritam.yaml"), ".git"}
	if e.Workspace != lane || e.Outer != ws || !slices.Equal(e.Protected, want) ||
		e.Build != filepath.Join(lane, "build", "opus") {
		t.Fatalf("env %+v", e)
	}
	e = laneReviewEnv(cfg, facts.Env{Workspace: ws}, ws, ports.TurnScope{Lane: lane})
	if !slices.Equal(e.Protected, append(slices.Clone(facts.DefaultProtected), ".git")) || e.Build != "" {
		t.Fatalf("with no list of its own: %+v", e)
	}

	// The review's own policy places a turn by its scope.
	p, err := newPolicy(cfg, config.Workspace{Root: ws, Writable: true}, newReviewControl(cfg, true), nil, nil,
		logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	if e := p.Env(ports.TurnScope{Lane: lane}); e.Workspace != lane || e.Outer != ws {
		t.Fatalf("a turn in the lane is reviewed in %s, around it %s", e.Workspace, e.Outer)
	}
	if e := p.Env(ports.TurnScope{}); e.Workspace != ws || e.Outer != "" {
		t.Fatalf("a turn in the workspace is reviewed in %s, around it %s", e.Workspace, e.Outer)
	}
}

// TestLanesNeedChangeCapture: lanes.enabled without changes.enabled is
// refused, a lane's changes being recorded by change capture; with lanes
// off nothing of lanes is made.
func TestLanesNeedChangeCapture(t *testing.T) {
	cfg := config.Default()
	cfg.Lanes.Enabled = true
	cfg.Changes.Enabled = false
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "lanes.enabled needs changes.enabled") {
		t.Fatalf("validate: %v", err)
	}
	cfg.Lanes.Enabled = false
	ws := t.TempDir()
	capture := newChangeCapture(config.Default(), config.Workspace{Root: ws, Writable: true}, storage.NewInMemory(),
		nil, logging.NewDiscard())
	t.Cleanup(capture.close)
	if l := newLaneControl(cfg, config.Workspace{Root: ws, Writable: true}, capture, storage.NewInMemory(), nil, nil,
		logging.NewDiscard()); l != nil || l.provider() != nil {
		t.Fatal("lanes off made a lane control")
	}
}

// TestALaneChangeLandsThroughTheRealWiring: an approved change set of a
// lane lands in the workspace through the service, announced as landed;
// one that writes a file the agents are kept from (CLAUDE.md, in the
// workspace) lands nothing, is conflicted and announced so, whatever the
// lane's own paths are.
func TestALaneChangeLandsThroughTheRealWiring(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# cookies\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(writerHelperEnv, "1")
	logFile := filepath.Join(t.TempDir(), "app.log")
	sys := laneSystem(t, laneConfig(t, ws, filepath.Join(t.TempDir(), "ritam.db"), 72*time.Hour), logFile)
	told := make(chan domain.Event, 8)
	unsubscribe := sys.Service.Subscribe(func(e domain.Event) {
		if e.Type == domain.EvtChangeLanded || e.Type == domain.EvtChangeConflicted {
			told <- e
		}
	})
	defer unsubscribe()
	task, cs := writeInALane(t, sys, logFile)
	ctx := context.Background()
	var lander ports.ChangeLander = sys.Service
	if _, err := lander.LandChange(ctx, cs.ID); err == nil {
		t.Fatal("a change set no gate approved was landed")
	}

	files := []domain.FileChange{{Path: "CLAUDE.md", Op: domain.FileAdded, NewHash: "sha256:" + strings.Repeat("ab", 32),
		NewSize: 6, NewMode: 0o600}}
	guarded := &domain.ChangeSet{TaskID: task.ID, AgentID: "opus", Lane: cs.Lane, Root: cs.Root, Files: files,
		Hash: domain.ChangeSetHash(files), State: domain.ChangeApproved, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	err := sys.Storage.WithTx(ctx, func(tx *ports.Storage) error {
		n, err := tx.ChangeSets.NextSequence(ctx)
		if err != nil {
			return err
		}
		guarded.ID = domain.FormatChangeSetID(n)
		return tx.ChangeSets.Create(ctx, guarded)
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := lander.LandChange(ctx, guarded.ID)
	if !errors.Is(err, ports.ErrLandConflict) || !slices.Equal(rep.Conflicts, []string{"CLAUDE.md"}) ||
		!strings.HasPrefix(rep.Reason["CLAUDE.md"], "protected: ") {
		t.Fatalf("a protected file: %+v, %v", rep, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatalf("the protected file was written: %v", err)
	}
	select {
	case e := <-told:
		if e.Type != domain.EvtChangeConflicted || e.Details["changeSet"] != string(guarded.ID) {
			t.Fatalf("announced %+v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the change that did not land was not announced")
	}

	cur, err := sys.Storage.ChangeSets.Get(ctx, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	cur.State = domain.ChangeApproved
	if err := sys.Storage.ChangeSets.Update(ctx, cur); err != nil {
		t.Fatal(err)
	}
	rep, err = landWhenTheLaneIsIdle(ctx, t, lander, cs.ID)
	if err != nil || !slices.Equal(rep.Written, []string{"NOTES.txt", "README.md", "src/cookie.go"}) {
		t.Fatalf("landing: %+v, %v", rep, err)
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "README.md")); string(data) != "# cookies\n\nThey are cleared on logout.\n" {
		t.Fatalf("the workspace's README.md is %q", data)
	}
	select {
	case e := <-told:
		if e.Type != domain.EvtChangeLanded || e.Details["changeSet"] != string(cs.ID) || e.Details["written"] != "3" {
			t.Fatalf("announced %+v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the landing was not announced")
	}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := sys.Service.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
}
