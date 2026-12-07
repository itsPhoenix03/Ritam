//go:build !windows

package app

import (
	"os"
	"path/filepath"
	"testing"
)

// TestHooksRunWithBashElseSh: off Windows a hook's command line runs with
// bash, with sh where there is no bash, and not at all with neither.
func TestHooksRunWithBashElseSh(t *testing.T) {
	dir := t.TempDir()
	put := func(name string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Setenv("PATH", dir)
	sh := put("sh")
	if got := shellLine("guard.sh"); len(got) != 3 || got[0] != sh || got[1] != "-c" || got[2] != "guard.sh" {
		t.Errorf("with only sh: %v", got)
	}
	bash := put("bash")
	if got := shellLine("guard.sh"); len(got) == 0 || got[0] != bash {
		t.Errorf("bash first: %v", got)
	}
	t.Setenv("PATH", t.TempDir())
	if got := shellLine("guard.sh"); got != nil {
		t.Errorf("with neither, no shell line: %v", got)
	}
}
