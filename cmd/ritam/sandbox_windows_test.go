//go:build windows

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/sandbox"
)

// TestSandboxCleanupPutsBackLabels: the labels a low-integrity sandbox set
// in the project, never released as after a crash, are put back by
// `sandbox cleanup`, and the private folders of its finished task are
// removed. Every label is on folders under the test's temporary folder,
// and is put back when the test ends, whatever happened.
func TestSandboxCleanupPutsBackLabels(t *testing.T) {
	inProject(t)
	cfg, _, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := config.ResolveWorkspace(cfg.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := sandbox.Cleanup(ws.Root, "", func(string) bool { return true }); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	build := filepath.Join(ws.Root, "build", "opus")
	if err := os.MkdirAll(build, 0o700); err != nil {
		t.Fatal(err)
	}
	sbx := filepath.Join(ws.Root, brand.HiddenDir(), "sbx", "TASK-001", "opus")
	p := &sandbox.Profile{
		Version: sandbox.ProfileVersion, Purpose: sandbox.PurposeAgentCommand, Backend: sandbox.BackendLowIL,
		TaskID: "TASK-001", AgentID: "opus", Workspace: ws.Root, WorkDir: ws.Root,
		WriteRoots: []string{build}, TempDir: filepath.Join(sbx, "tmp"), HomeDir: filepath.Join(sbx, "home"),
	}
	if _, err := sandbox.LowIL().Prepare(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	label := func(path string) string {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	if got := label(build); !strings.Contains(got, ";LW)") {
		t.Fatalf("the write root is labelled low: %s", got)
	}

	db, err := openDatabase(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Storage().Tasks.Create(context.Background(),
		&domain.Task{ID: "TASK-001", Title: "done", State: domain.TaskCompleted}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	var out bytes.Buffer
	if _, err := runCommand([]string{"sandbox", "cleanup"}, &out); err != nil {
		t.Fatalf("cleanup: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "TASK-001/opus: 3 labels put back, ") {
		t.Errorf("output:\n%s", out.String())
	}
	if got := label(build); strings.Contains(got, "(ML;") {
		t.Errorf("the write root's label is put back: %s", got)
	}
	if _, err := os.Stat(p.TempDir); !os.IsNotExist(err) {
		t.Errorf("the private folders are removed: %v", err)
	}
}
