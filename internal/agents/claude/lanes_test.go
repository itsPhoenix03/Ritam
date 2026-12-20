package claude

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/changes"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// fakePeersEnv names the agents whose turns the lanewrite CLI waits for,
// so that every turn has written before any reads.
const fakePeersEnv = "RITAM_FAKE_CLAUDE_PEERS"

// runFakeLaneWriteCLI is a writing turn: it writes shared.txt in the
// folder it runs in, waits until every peer's turn has written its own,
// then reads the file back and records what it saw, where it ran, and the
// git variables it was given.
func runFakeLaneWriteCLI() {
	_ = readAll(os.Stdin)
	agent := "?"
	for i, a := range os.Args {
		if a == "-n" && i+1 < len(os.Args) {
			agent = os.Args[i+1][strings.LastIndex(os.Args[i+1], " ")+1:]
		}
	}
	_ = os.WriteFile("shared.txt", []byte("edited by "+agent+"\n"), 0o600)
	dir := filepath.Dir(os.Getenv(fakeLogEnv))
	_ = os.WriteFile(filepath.Join(dir, agent+".wrote"), nil, 0o600)
	deadline := time.Now().Add(20 * time.Second)
	for _, p := range strings.Split(os.Getenv(fakePeersEnv), ",") {
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(dir, p+".wrote")); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	saw, _ := os.ReadFile("shared.txt")
	cwd, _ := os.Getwd()
	fakeLog(fmt.Sprintf("lanewrite agent=%s saw=%q cwd=%s gitdir=%s ceiling=%s worktree=%s", agent,
		strings.TrimSpace(string(saw)), cwd, os.Getenv("GIT_DIR"), os.Getenv("GIT_CEILING_DIRECTORIES"),
		os.Getenv("GIT_WORK_TREE")))
	_, _ = os.Stdout.WriteString(fakeReply)
}

// laneWorkspace is a workspace with lanes on: its lane manager and change
// monitor, sharing one store and one blob store, as ritam wires them.
type laneWorkspace struct {
	root  string
	store *ports.Storage
	lanes *changes.LaneManager
	mon   *changes.Monitor
}

func newLaneWorkspace(t *testing.T, files map[string]string) *laneWorkspace {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := &laneWorkspace{root: root, store: storage.NewInMemory()}
	blobs, err := changes.OpenBlobStore(filepath.Join(root, ".ritam", "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	w.lanes = changes.NewLaneManager(changes.LaneOptions{Root: root, Enabled: true, Keep: time.Hour,
		Scan: changes.ScanOptions{RespectGitignore: true}, Blobs: blobs, Store: w.store})
	w.mon = changes.NewMonitor(changes.MonitorOptions{Root: root, Enabled: true, SerializeWriters: true,
		Scan: changes.ScanOptions{RespectGitignore: true}, Blobs: blobs, Store: w.store,
		StateDir: filepath.Join(root, ".ritam", "changes"), Baseline: w.lanes.Baseline})
	if err := w.mon.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *laneWorkspace) lane(task domain.TaskID, agent domain.AgentID) string {
	return filepath.Join(w.root, ".ritam", "lanes", string(task), string(agent))
}

// laneAdapter starts agent id, which may write, on the fake CLI in mode,
// working in w, with its lanes when lanes is set.
func laneAdapter(t *testing.T, id domain.AgentID, w *laneWorkspace, reg *core.SessionRegistry, lanes bool) *ClaudeCodeAdapter {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	a := New(id, config.AgentConfig{Executable: exe, ResponseTimeout: time.Minute, WriteResponseTimeout: time.Minute,
		AllowWrites: true, WorkingDir: w.root, WorkspaceRoot: w.root,
		Protected: []string{filepath.Join(w.root, ".ritam"), filepath.Join(w.root, "CLAUDE.md")}}, logging.NewDiscard())
	if reg != nil {
		a.UseSessions(reg)
	}
	a.UseChanges(w.mon)
	if lanes {
		a.UseLanes(w.lanes)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = a.Stop(context.Background()) })
	return a
}

// laneTask is a task of id with agent in it.
func laneTask(id domain.TaskID, agent domain.AgentID) *domain.Task {
	tk := testTask()
	tk.ID, tk.CreatedAt = id, time.Now()
	tk.Participants = append(tk.Participants, agent)
	return tk
}

// TestLaneWorkingDirFixedForTask: with lanes on, an agent that writes runs
// its first turn on a task in a lane of its own, made for it, and every
// later turn on the task there too, resuming the session made there, even
// once its role on the task is a read-only one. Another task gets another
// lane. Its file tools are denied the protected files in the lane, and the
// workspace's own, but not the workspace's .ritam folder whole, which
// holds the lane.
func TestLaneWorkingDirFixedForTask(t *testing.T) {
	w := newLaneWorkspace(t, map[string]string{"a.txt": "a", "CLAUDE.md": "rules"})
	reg, _ := core.OpenSessionRegistry("")
	cliLog := filepath.Join(t.TempDir(), "cli.log")
	t.Setenv(fakeModeEnv, "session")
	t.Setenv(fakeLogEnv, cliLog)
	a := laneAdapter(t, "opus", w, reg, true)
	tk := laneTask("TASK-001", "opus")

	turn(t, a, tk, msg("one"))
	turn(t, a, tk, msg("two"))
	tk.Roles = map[domain.AgentID]domain.AgentRole{"opus": domain.RoleReviewer}
	turn(t, a, tk, msg("three"))
	other := laneTask("TASK-002", "opus")
	turn(t, a, other, msg("elsewhere"))

	cs := calls(t, cliLog)
	if len(cs) != 4 {
		t.Fatalf("calls %+v", cs)
	}
	lane := w.lane("TASK-001", "opus")
	for i, c := range cs[:3] {
		if !sameDir(c.cwd, lane) {
			t.Errorf("turn %d ran in %s, want the lane %s", i, c.cwd, lane)
		}
	}
	if !sameDir(cs[3].cwd, w.lane("TASK-002", "opus")) {
		t.Errorf("another task's turn ran in %s", cs[3].cwd)
	}
	id := uuidRe.FindStringSubmatch(cs[0].args)
	if id == nil || !strings.Contains(cs[1].args, "--resume "+id[1]) || !strings.Contains(cs[2].args, "--resume "+id[1]) {
		t.Fatalf("the lane's session is resumed: %+v", cs)
	}
	if !strings.Contains(cs[2].args, "--permission-mode dontAsk") {
		t.Errorf("the read-only turn: %s", cs[2].args)
	}
	for _, rule := range protectedRules([]string{filepath.Join(lane, "CLAUDE.md"), filepath.Join(lane, ".ritam"),
		filepath.Join(w.root, "CLAUDE.md")}) {
		if !strings.Contains(cs[0].args, rule) {
			t.Errorf("%s is not denied: %s", rule, cs[0].args)
		}
	}
	if whole := protectedRules([]string{filepath.Join(w.root, ".ritam")})[0]; strings.Contains(cs[0].args, whole+",") {
		t.Errorf("the workspace's .ritam, which holds the lane, is denied whole: %s", cs[0].args)
	}
	if sess, _ := reg.Get(core.SessionKeyFor(tk, "opus")); !sameDir(sess.WorkingDir, lane) {
		t.Errorf("the session is recorded in %s", sess.WorkingDir)
	}
	if data, err := os.ReadFile(filepath.Join(lane, "a.txt")); err != nil || string(data) != "a" {
		t.Errorf("the lane holds the workspace's files: %q %v", data, err)
	}
}

// TestLaneSessionRebuiltWhenDirChanges: a session made in the workspace is
// not resumed once the agent works in its lane, since Claude files
// sessions by folder: a new one is made there, the agent re-briefed in
// full with the recap, and the old id kept. With lanes off again, the
// session made in the lane is not resumed in the workspace either.
func TestLaneSessionRebuiltWhenDirChanges(t *testing.T) {
	w := newLaneWorkspace(t, map[string]string{"a.txt": "a"})
	reg, _ := core.OpenSessionRegistry("")
	cliLog := filepath.Join(t.TempDir(), "cli.log")
	t.Setenv(fakeModeEnv, "session")
	t.Setenv(fakeLogEnv, cliLog)
	a := laneAdapter(t, "opus", w, reg, false)
	tk := laneTask("TASK-001", "opus")
	m := msg("go on")
	m.Metadata = map[string]string{core.RecapKey: "opus -> human ANSWER: started"}

	turn(t, a, tk, m)
	key := core.SessionKeyFor(tk, "opus")
	before, _ := reg.Get(key)
	a.UseLanes(w.lanes)
	turn(t, a, tk, m)
	turn(t, a, tk, m)
	inLane, _ := reg.Get(key)
	a.UseLanes(nil)
	turn(t, a, tk, m)
	after, _ := reg.Get(key)

	cs := calls(t, cliLog)
	lane := w.lane("TASK-001", "opus")
	if len(cs) != 4 || !sameDir(cs[0].cwd, w.root) || !sameDir(cs[1].cwd, lane) || !sameDir(cs[2].cwd, lane) ||
		!sameDir(cs[3].cwd, w.root) {
		t.Fatalf("calls %+v", cs)
	}
	if strings.Contains(cs[1].args, "--resume") || uuidRe.FindStringSubmatch(cs[1].args) == nil ||
		cs[1].prompt != "full" || !cs[1].recap {
		t.Fatalf("the first turn in the lane is a new session, fully briefed: %+v", cs[1])
	}
	if !strings.Contains(cs[2].args, "--resume "+inLane.ID) || cs[2].prompt != "turn" {
		t.Fatalf("the lane's session is then resumed: %+v", cs[2])
	}
	if inLane.ID == before.ID || inLane.State != core.SessionRebuilt || !slices.Contains(inLane.Previous, before.ID) ||
		!sameDir(inLane.WorkingDir, lane) {
		t.Fatalf("the session in the lane: %+v (before %+v)", inLane, before)
	}
	if strings.Contains(cs[3].args, "--resume") || after.ID == inLane.ID || !sameDir(after.WorkingDir, w.root) {
		t.Fatalf("with lanes off, the lane's session is not resumed: %+v %+v", cs[3], after)
	}
}

// TestALaneTurnIsToldWhereItWorks: the write rules of a turn in a lane
// name the lane as the folder the agent may write, and say what a lane is.
func TestALaneTurnIsToldWhereItWorks(t *testing.T) {
	w := newLaneWorkspace(t, map[string]string{"a.txt": "a"})
	cliLog := filepath.Join(t.TempDir(), "cli.log")
	t.Setenv(fakeModeEnv, "reply")
	t.Setenv(fakeLogEnv, cliLog)
	a := laneAdapter(t, "opus", w, nil, true)
	turn(t, a, laneTask("TASK-001", "opus"), msg("go"))
	prompt := readFile(cliLog)
	lane := w.lane("TASK-001", "opus")
	if !strings.Contains(prompt, "only inside the project folder "+lane+".") ||
		!strings.Contains(prompt, "your own copy of the project for this task") {
		t.Fatalf("the brief:\n%s", prompt)
	}
}

// TestALaneThatCannotBeGivenRefusesTheTurn: when the agent's lane cannot
// be made, the turn fails and its CLI never runs, in the workspace or
// anywhere else.
func TestALaneThatCannotBeGivenRefusesTheTurn(t *testing.T) {
	w := newLaneWorkspace(t, map[string]string{"a.txt": "a"})
	cliLog := filepath.Join(t.TempDir(), "cli.log")
	t.Setenv(fakeModeEnv, "session")
	t.Setenv(fakeLogEnv, cliLog)
	a := laneAdapter(t, "opus", w, nil, true)
	// A file where the task's lanes would go.
	if err := os.MkdirAll(filepath.Join(w.root, ".ritam", "lanes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.root, ".ritam", "lanes", "TASK-001"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.SendMessage(context.Background(), laneTask("TASK-001", "opus"), msg("go")); err != nil {
		t.Fatal(err)
	}
	if o := nextOutbound(t, a); o.Err == nil || !strings.Contains(o.Err.Error(), "lane") {
		t.Fatalf("the turn: %+v", o)
	}
	if got := calls(t, cliLog); len(got) != 0 {
		t.Fatalf("the CLI ran: %+v", got)
	}
}

var laneWriteRe = regexp.MustCompile(`^lanewrite agent=(\S+) saw=(".*") cwd=(.*) gitdir=(.*) ceiling=(.*) worktree=(.*)$`)

// TestLaneAcceptanceTwoAgentsEditTheSameFile: two agents that write edit
// the same file at the same time, each in its own lane. Neither sees the
// other's edit, the workspace's file is untouched, and each turn's change
// set lists the file, with the agent's lane as its root. Each CLI ran with
// git pointed at its lane's own .git, never at the workspace's, whatever
// ritam's environment said.
func TestLaneAcceptanceTwoAgentsEditTheSameFile(t *testing.T) {
	w := newLaneWorkspace(t, map[string]string{"shared.txt": "as the workspace has it\n"})
	cliLog := filepath.Join(t.TempDir(), "cli.log")
	t.Setenv(fakeModeEnv, "lanewrite")
	t.Setenv(fakeLogEnv, cliLog)
	t.Setenv(fakePeersEnv, "alpha,bravo")
	t.Setenv("GIT_WORK_TREE", w.root)
	agents := []domain.AgentID{"alpha", "bravo"}
	tk := laneTask("TASK-001", "alpha")
	tk.Participants = append(tk.Participants, "bravo")
	adapters := map[domain.AgentID]*ClaudeCodeAdapter{}
	for _, id := range agents {
		adapters[id] = laneAdapter(t, id, w, nil, true)
	}
	for _, id := range agents {
		m := turnMsg("TURN-" + string(id))
		m.ToAgent = id
		if err := adapters[id].SendMessage(context.Background(), tk, m); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	sets := map[domain.AgentID]domain.ChangeSetID{}
	var wg sync.WaitGroup
	for _, id := range agents {
		wg.Go(func() {
			for _, o := range allOutbound(t, adapters[id]) {
				if o.Err != nil {
					t.Errorf("%s: %v", id, o.Err)
				}
				if o.Usage != nil && o.Usage.ChangeSet != "" {
					mu.Lock()
					sets[id] = o.Usage.ChangeSet
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()

	seen := map[string]bool{}
	for _, line := range strings.Split(readFile(cliLog), "\n") {
		m := laneWriteRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		id := domain.AgentID(m[1])
		lane := w.lane("TASK-001", id)
		seen[m[1]] = true
		if m[2] != fmt.Sprintf("%q", "edited by "+m[1]) {
			t.Errorf("%s saw %s", id, m[2])
		}
		if !sameDir(m[3], lane) || !strings.EqualFold(filepath.Clean(m[4]), filepath.Join(lane, ".git")) ||
			!strings.EqualFold(filepath.Clean(m[5]), filepath.Dir(lane)) || m[6] != "" {
			t.Errorf("%s ran in %s with GIT_DIR %s, the ceiling %s and GIT_WORK_TREE %q", id, m[3], m[4], m[5], m[6])
		}
	}
	if !seen["alpha"] || !seen["bravo"] {
		t.Fatalf("both turns ran: %v\n%s", seen, readFile(cliLog))
	}
	if data, _ := os.ReadFile(filepath.Join(w.root, "shared.txt")); string(data) != "as the workspace has it\n" {
		t.Fatalf("the workspace's file is %q", data)
	}
	for _, id := range agents {
		cs, err := w.store.ChangeSets.Get(context.Background(), sets[id])
		if err != nil {
			t.Fatalf("%s's change set %q: %v", id, sets[id], err)
		}
		if len(cs.Files) != 1 || cs.Files[0].Path != "shared.txt" || cs.Files[0].Op != domain.FileModified ||
			cs.AgentID != id || !sameDir(cs.Root, w.lane("TASK-001", id)) {
			t.Errorf("%s's change set: %+v", id, cs)
		}
	}
}
