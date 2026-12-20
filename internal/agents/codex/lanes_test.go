package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ritam/internal/agents/core"
	"ritam/internal/config"
	"ritam/internal/domain"
)

// oneLane gives every writing turn the lane lane, made when missing.
type oneLane struct{ lane string }

func (o oneLane) LaneFor(_ context.Context, _ domain.TaskID, _ domain.AgentID, wants bool) (string, error) {
	if !wants {
		return "", nil
	}
	return o.lane, os.MkdirAll(o.lane, 0o700)
}

func (o oneLane) Mirror(_ context.Context, _ domain.TaskID, _ domain.AgentID, file string) (string, error) {
	return file, nil
}

// TestCodexRunsInItsLane: with lanes on, a Codex turn that may write is
// pointed at the lane with --cd, its resumed turns run there, since `exec
// resume` has no --cd, and its change turn scans the lane. A thread
// started in the workspace is not resumed in the lane: a new one is
// started there.
func TestCodexRunsInItsLane(t *testing.T) {
	ws := t.TempDir()
	lane := filepath.Join(ws, ".ritam", "lanes", "TASK-001", "codex")
	reg, _ := core.OpenSessionRegistry("")
	a, log := sessionAdapter(t, reg, config.AgentConfig{AllowWrites: true, WorkingDir: ws, WorkspaceRoot: ws})
	fc := &fakeChanges{log: filepath.Join(t.TempDir(), "changes.log")}
	a.UseChanges(fc)
	tk := sessionTask()

	turn(t, a, tk, codexMsg("in the workspace"))
	a.UseLanes(oneLane{lane: lane})
	turn(t, a, tk, codexMsg("in the lane"))
	turn(t, a, tk, codexMsg("resumed in the lane"))

	cs := calls(t, log)
	if len(cs) != 3 {
		t.Fatalf("calls %+v", cs)
	}
	if !strings.Contains(cs[1].args, "--cd "+lane) || strings.Contains(cs[1].args, "resume") || cs[1].prompt != "full" {
		t.Fatalf("the first turn in the lane starts a thread there: %+v", cs[1])
	}
	if !strings.Contains(cs[2].args, "resume") || !sameFolder(cs[2].cwd, lane) {
		t.Fatalf("the resumed turn runs in the lane: %+v", cs[2])
	}
	sess, _ := reg.Get(core.SessionKeyFor(tk, "codex"))
	if !sameFolder(sess.WorkingDir, lane) || len(sess.Previous) != 1 {
		t.Fatalf("the thread on record: %+v", sess)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.scopes) != 3 || fc.scopes[0].Lane != "" || fc.scopes[1].Lane != lane || fc.scopes[2].Lane != lane {
		t.Fatalf("change turns %+v", fc.scopes)
	}
}

func sameFolder(a, b string) bool {
	ea, _ := filepath.EvalSymlinks(a)
	eb, _ := filepath.EvalSymlinks(b)
	return strings.EqualFold(filepath.Clean(ea), filepath.Clean(eb))
}
