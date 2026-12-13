//go:build windows

package review

import (
	"path/filepath"
	"testing"
)

// TestADeviceNamedAsTheMakefileDoesNotHang: Windows has no FIFO to put in
// a file's place, but make -f CON names the console in any folder. It is
// refused at once, never read until someone types.
func TestADeviceNamedAsTheMakefileDoesNotHang(t *testing.T) {
	ws := t.TempDir()
	read := ScriptReader(ws)
	for _, name := range []string{"CON", "NUL", "conin$", "COM1", "aux.mk"} {
		if err := waitRead(t, read, filepath.ToSlash(filepath.Join(ws, name))); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}
