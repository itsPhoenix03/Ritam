package main

import (
	"strings"
	"testing"

	"ritam/internal/config"
)

// TestPowerShellNote: config check says nothing of PowerShell with
// builtin; with pwsh, which PowerShell reads it a second time, or openly
// that none is installed to.
func TestPowerShellNote(t *testing.T) {
	builtin := config.ReviewPowerShell{Parser: config.PowerShellBuiltin}
	pwsh := config.ReviewPowerShell{Parser: config.PowerShellPwsh}
	if n := powerShellNote(builtin, func() string { return `C:\Program Files\PowerShell\7\pwsh.exe` }); n != "" {
		t.Errorf("builtin: %q", n)
	}
	if n := powerShellNote(pwsh, func() string { return `C:\Program Files\PowerShell\7\pwsh.exe` }); !strings.Contains(n,
		`C:\Program Files\PowerShell\7\pwsh.exe`) || n == powerShellMissing {
		t.Errorf("pwsh found: %q", n)
	}
	if n := powerShellNote(pwsh, func() string { return "" }); n != powerShellMissing ||
		!strings.Contains(n, "read by the review's own parser alone") {
		t.Errorf("none: %q", n)
	}
}
