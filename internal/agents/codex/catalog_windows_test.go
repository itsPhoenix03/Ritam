//go:build windows

package codex

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTheCatalogHonoursItsTimeoutBehindAShim(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	shim := filepath.Join(t.TempDir(), "codex.cmd")
	if err := os.WriteFile(shim, []byte("@\""+exe+"\" %*\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeModeEnv, "hang") // TestMain runs the fake CLI, which sleeps 2 minutes
	old := catalogTimeout
	catalogTimeout = 2 * time.Second
	t.Cleanup(func() { catalogTimeout = old })

	start := time.Now()
	_, _ = Catalog{Executable: shim, CacheFile: filepath.Join(t.TempDir(), "none.json")}.Models(context.Background())
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("Models took %s with a 2s timeout", d)
	}
}
