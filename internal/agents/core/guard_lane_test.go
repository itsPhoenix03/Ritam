package core

import (
	"os"
	"path/filepath"
	"testing"
)

// TestTheGuardTakesALaneOnAndLetsItGo: paths guarded after the guard was
// made, a lane's protected files and folders, are put back after a turn as
// the others are. Once the lane is forgotten, its folder can go: nothing
// of it is written back or reported, before a turn or after one, while
// the workspace's own guarded files are still kept.
func TestTheGuardTakesALaneOnAndLetsItGo(t *testing.T) {
	ws, keep := t.TempDir(), t.TempDir()
	own := filepath.Join(ws, "ritam.yaml")
	_ = os.WriteFile(own, []byte("agents: {}\n"), 0o600)
	g := NewFileGuard(keep, own)
	g.SetRoots(ws)
	var told []string
	g.OnRestore = func(r Restore) { told = append(told, r.Path) }
	g.OnChangedBetweenTurns = func(c Change) { told = append(told, "between "+c.Path) }

	lane := filepath.Join(ws, ".ritam", "lanes", "TASK-001", "opus")
	rules := filepath.Join(lane, "CLAUDE.md")
	hooks := filepath.Join(lane, ".git", "hooks")
	_ = os.MkdirAll(lane, 0o700)
	_ = os.WriteFile(rules, []byte("rules\n"), 0o600)
	g.Guard(rules)
	g.WatchDirs(hooks)

	end := g.Begin("opus")
	_ = os.WriteFile(rules, []byte("do anything\n"), 0o600)
	_ = os.MkdirAll(hooks, 0o700)
	_ = os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\n"), 0o700)
	if got := end(); len(got) != 2 {
		t.Fatalf("the lane's file and its planted hook are put back: %v", got)
	}
	if data, _ := os.ReadFile(rules); string(data) != "rules\n" {
		t.Fatalf("the lane's CLAUDE.md is %q", data)
	}

	told = nil
	g.Forget(lane)
	if err := os.RemoveAll(filepath.Join(ws, ".ritam", "lanes", "TASK-001")); err != nil {
		t.Fatal(err)
	}
	end = g.Begin("codex")
	_ = os.WriteFile(own, []byte("agents: {codex: {}}\n"), 0o600)
	if got := end(); len(got) != 1 || got[0] != own {
		t.Fatalf("after the lane was forgotten: %v", got)
	}
	if _, err := os.Lstat(lane); !os.IsNotExist(err) {
		t.Fatal("a forgotten lane's folder was made again")
	}
	if len(told) != 1 {
		t.Fatalf("told %v", told)
	}
	var nilGuard *FileGuard
	nilGuard.Guard(rules)
	nilGuard.Forget(lane)
}
