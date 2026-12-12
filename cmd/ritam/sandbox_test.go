package main

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
)

// TestSandboxStatusListsEveryBackend: none is available everywhere, the
// backends of other systems say which system they are for, the ones not
// built yet say so, and the line for builders says why nothing serves them.
func TestSandboxStatusListsEveryBackend(t *testing.T) {
	home, _ := inProject(t)
	writeGlobal(t, home, "sandbox:\n  requireNetworkIsolation: true\n")
	var out bytes.Buffer
	if ok, err := runCommand([]string{"sandbox", "status"}, &out); !ok || err != nil {
		t.Fatalf("sandbox status: %v %v", ok, err)
	}
	got := out.String()
	want := []string{
		"settings: backend auto, requireVerified true, network off",
		"none                   available\n",
		"verified: nothing yet",
		"a builder's commands need: write-confine, process-tree, env-scrub, network-off",
		"no backend serves them: ",
		"none does not enforce write-confine",
	}
	switch runtime.GOOS {
	case "windows":
		want = append(want, "windows-lowil          not available: not built yet",
			"windows-appcontainer   not available: not built yet",
			"linux-bwrap            not available: only for linux")
	case "linux":
		want = append(want, "linux-bwrap            not available: not built yet",
			"windows-lowil          not available: only for windows")
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("the output must hold %q:\n%s", w, got)
		}
	}
	if strings.Index(got, "windows-appcontainer") > strings.Index(got, "none ") {
		t.Errorf("the strongest is listed first:\n%s", got)
	}
}

// TestSandboxStatusRefusesWhatItDoesNotKnow: an unknown sandbox command, or
// a settings mistake in the sandbox section, is an error.
func TestSandboxStatusRefusesWhatItDoesNotKnow(t *testing.T) {
	home, _ := inProject(t)
	var out bytes.Buffer
	for _, args := range [][]string{{"sandbox"}, {"sandbox", "bogus"}, {"sandbox", "status", "extra"}} {
		if ok, err := runCommand(args, &out); !ok || err == nil {
			t.Errorf("%v: want an error, got %v %v", args, ok, err)
		}
	}
	writeGlobal(t, home, "sandbox:\n  backend: docker\n")
	if _, err := runCommand([]string{"sandbox", "status"}, &out); err == nil || !strings.Contains(err.Error(), "sandbox.backend") {
		t.Errorf("want the settings error, got %v", err)
	}
}
