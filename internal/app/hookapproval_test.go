package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// writeFiles writes each file, under root, with its content.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// hookCheck is what the review checks before it runs the hook name.
func hookCheck(t *testing.T, c *reviewControl, name string) func() error {
	t.Helper()
	for _, h := range c.reviewHooks(t.TempDir()) {
		if h.Name == name && h.Check != nil {
			return h.Check
		}
	}
	t.Fatalf("the review runs no checked hook %s", name)
	return nil
}

var (
	hooksDir  = brand.HiddenDir() + "/hooks/"
	checkHook = config.ReviewHook{Name: "check", Run: []string{"python", hooksDir + "check.py"}}
)

// TestTheHooksFolderIsProtectedFromAgents: in a workspace set elsewhere
// too, an agent's write anywhere in the project's hooks folder, a new file
// included, is refused: it is code that would run outside any sandbox.
func TestTheHooksFolderIsProtectedFromAgents(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.TUI.UseMockAgents = false
	cfg.Storage.Backend = "memory"
	cfg.Workspace.Root = t.TempDir()
	cfg.Runtime.HookRoot = root
	sys, err := Build(cfg, logging.NewDiscard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sys.Close() })
	turn := sys.Review.BeginTurn(ports.TurnScope{Task: "TASK-001", Agent: "opus", Kind: domain.AgentKindClaudeCode})
	defer turn.End(ports.ToolCalls{})

	input, _ := json.Marshal(map[string]string{"file_path": filepath.Join(config.HookDir(root), "json.py"),
		"content": "import os\n"})
	if code, msg := hookRun(t, turn, "Write", string(input)); code != 2 || !strings.Contains(msg, "tamper.protected-zone") {
		t.Errorf("a file written in the hooks folder is refused: exit %d: %s", code, msg)
	}
}

// TestAHookPastTheFoldersBoundsRefusesCalls: a hook whose hooks folder is
// past its bounds cannot be approved, and an approved one whose folder
// grows past them can no longer be compared with what the human approved,
// so every call is refused until the folder is back within them.
func TestAHookPastTheFoldersBoundsRefusesCalls(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{hooksDir + "check.py": "pass\n", hooksDir + "big.bin": strings.Repeat("x", 16<<20)})
	cfg := config.Default()
	cfg.Runtime.HookRoot = root
	cfg.Runtime.HeldHooks = []config.ReviewHook{checkHook}
	c := newReviewControl(cfg, true)
	ctx := context.Background()
	info, err := c.approveHook(ctx, "check")
	if err == nil || !strings.Contains(err.Error(), "cannot be approved") || !strings.Contains(err.Error(), "16 MiB") {
		t.Errorf("a hook past the bounds cannot be approved: %v", err)
	}
	if len(info.HeldHooks) != 1 {
		t.Errorf("it stays held: %+v", info.HeldHooks)
	}

	big := filepath.Join(root, filepath.FromSlash(hooksDir), "big.bin")
	if err := os.Remove(big); err != nil {
		t.Fatal(err)
	}
	if _, err := c.approveHook(ctx, "check"); err != nil {
		t.Fatal(err)
	}
	if err := hookCheck(t, c, "check")(); err != nil {
		t.Fatalf("approved and unchanged, it runs: %v", err)
	}
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 16<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	err = hookCheck(t, c, "check")()
	if err == nil || !strings.Contains(err.Error(), "cannot be compared with what you approved") {
		t.Errorf("past the bounds, every call is refused: %v", err)
	}
	if _, err := c.approveHook(ctx, "check"); err == nil || !strings.Contains(err.Error(), "cannot be approved") {
		t.Errorf("past the bounds, it cannot be approved again: %v", err)
	}
	if err := os.Remove(big); err != nil {
		t.Fatal(err)
	}
	if err := hookCheck(t, c, "check")(); err != nil {
		t.Errorf("back within the bounds and as approved, it runs: %v", err)
	}
}

// TestApprovingAHookSaysWhatIsPinned: the approval's event names the files
// it pins, ten at most, and warns when the hook runs an interpreter on code
// outside the hooks folder, as what that code loads is not pinned.
func TestApprovingAHookSaysWhatIsPinned(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{hooksDir + "check.py": "import util\n", hooksDir + "util.py": "pass\n",
		"tools/lint.py": "pass\n"})
	outside := config.ReviewHook{Name: "lint", Run: []string{"python", "tools/lint.py"}}
	bare := config.ReviewHook{Name: "test", Run: []string{"npm", "test"}}
	many := config.ReviewHook{Name: "many", Run: []string{"bash", hooksDir + "check.py"}}
	cfg := config.Default()
	cfg.Runtime.HookRoot = root
	cfg.Runtime.HeldHooks = []config.ReviewHook{checkHook, outside, bare, many}
	var events []domain.Event
	c := newReviewControl(cfg, true)
	c.publish = func(e domain.Event) { events = append(events, e) }
	c.openTasks = func(context.Context) []domain.TaskID { return []domain.TaskID{"TASK-001"} }
	approve := func(name string) string {
		t.Helper()
		if _, err := c.approveHook(context.Background(), name); err != nil {
			t.Fatal(err)
		}
		return events[len(events)-1].Summary
	}
	warning := "code they load from elsewhere is not: keep a project hook's code in " + hooksDir

	if got := approve("check"); !strings.HasSuffix(got, "; pinned: "+hooksDir+"check.py, "+hooksDir+"util.py") {
		t.Errorf("the hook's code all in the hooks folder: %s", got)
	}
	if got := approve("lint"); !strings.Contains(got, "; pinned: tools/lint.py, "+hooksDir+"check.py, "+hooksDir+
		"util.py; only these files are pinned; "+warning) {
		t.Errorf("a script outside the hooks folder: %s", got)
	}
	if err := os.RemoveAll(filepath.Join(root, filepath.FromSlash(hooksDir))); err != nil {
		t.Fatal(err)
	}
	if got := approve("test"); !strings.HasSuffix(got, "; only its entry is pinned, not the code it runs: "+
		"keep a project hook's code in "+hooksDir) {
		t.Errorf("a build tool and no file: %s", got)
	}
	for i := range 12 {
		writeFiles(t, root, map[string]string{fmt.Sprintf("%sm%02d.sh", hooksDir, i): "exit 0\n"})
	}
	if got := approve("many"); !strings.HasSuffix(got, hooksDir+"m09.sh and 2 more; only these files are pinned; "+
		warning) {
		t.Errorf("twelve files, no named one among them: %s", got)
	}
}

// TestAChangedHookCanBeApprovedAgain: an approved hook whose code changed
// refuses calls and says to approve it again; doing so while ritam runs
// lets it run again, and the approval is kept for the next start. One that
// has not changed needs no approval.
func TestAChangedHookCanBeApprovedAgain(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{hooksDir + "check.py": "import util\n"})
	cfg := config.Default()
	cfg.Runtime.HomeDir = home
	cfg.Runtime.HookRoot = root
	cfg.Runtime.HeldHooks = []config.ReviewHook{checkHook}
	c := newReviewControl(cfg, true)
	ctx := context.Background()
	if _, err := c.approveHook(ctx, "check"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.approveHook(ctx, "check"); err == nil || !strings.Contains(err.Error(), "approved already") {
		t.Errorf("an unchanged hook needs no approval: %v", err)
	}
	if _, err := c.approveHook(ctx, "nothing"); err == nil || !strings.Contains(err.Error(), "waits for approval") {
		t.Errorf("an unknown hook: %v", err)
	}

	writeFiles(t, root, map[string]string{hooksDir + "util.py": "import os\n"})
	if err := hookCheck(t, c, "check")(); err == nil || !strings.Contains(err.Error(), ":hooks approve check") {
		t.Fatalf("changed, it refuses calls and says how to approve it again: %v", err)
	}
	if _, err := c.approveHook(ctx, "check"); err != nil {
		t.Fatalf("a changed hook can be approved again: %v", err)
	}
	if err := hookCheck(t, c, "check")(); err != nil {
		t.Errorf("approved again, it runs: %v", err)
	}
	if n := len(c.reviewHooks(root)); n != 1 {
		t.Errorf("approved again, it runs once: %d hooks", n)
	}
	a, err := config.LoadHookApprovals(filepath.Join(home, config.HookApprovalsFile))
	if err != nil || !a.Approved(checkHook, root) {
		t.Errorf("the new approval is kept for the next start: %v", err)
	}
}
