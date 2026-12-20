package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestReviewPowerShellDefaults: PowerShell is read by ritam's parser alone
// unless a setting says otherwise, as the example shows.
func TestReviewPowerShellDefaults(t *testing.T) {
	p := Default().Review.PowerShell
	if p.Parser != PowerShellBuiltin || p.UsesPwsh() {
		t.Errorf("defaults %+v", p)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if example.Review.PowerShell != p {
		t.Errorf("ritam.example.yaml shows the default: %+v", example.Review.PowerShell)
	}
	// A file that sets the review's other keys keeps the default.
	f := filepath.Join(t.TempDir(), "ritam.yaml")
	_ = os.WriteFile(f, []byte("review: {scripts: {depth: 5}}\n"), 0o600)
	cfg, err := LoadLayers(f)
	if err != nil || cfg.Review.PowerShell.Parser != PowerShellBuiltin {
		t.Errorf("not set: %+v %v", cfg.Review.PowerShell, err)
	}
	_ = os.WriteFile(f, []byte("review: {powershell: {parser: pwsh}}\n"), 0o600)
	cfg, err = LoadLayers(f)
	if err != nil || !cfg.Review.PowerShell.UsesPwsh() {
		t.Errorf("pwsh: %+v %v", cfg.Review.PowerShell, err)
	}
}

// TestReviewPowerShellInvalidValuesAreRefused: a parser ritam does not
// know is named with its key and the values allowed; the names are exact.
func TestReviewPowerShellInvalidValuesAreRefused(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"review: {powershell: {parser: powershell}}", `review.powershell.parser must be builtin or pwsh, got "powershell"`},
		{"review: {powershell: {parser: PWSH}}", `review.powershell.parser must be builtin or pwsh, got "PWSH"`},
		{"review: {powershell: {parser: ''}}", `review.powershell.parser must be builtin or pwsh, got ""`},
		{"review: {powershell: {parser: [pwsh]}}", "cannot unmarshal"},
		{"review: {powershell: {parsr: pwsh}}", "parsr"},
	} {
		p := filepath.Join(t.TempDir(), "ritam.yaml")
		if err := os.WriteFile(p, []byte(tc.yaml+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadLayers(p)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error saying %q", tc.yaml, err, tc.want)
		}
	}
	for _, v := range []string{PowerShellBuiltin, PowerShellPwsh} {
		c := Default()
		c.Review.PowerShell.Parser = v
		if err := c.Validate(); err != nil {
			t.Errorf("%s is fine: %v", v, err)
		}
	}
}

// TestAProjectMayAddPowerShellsParser: a project may have PowerShell read
// a second time, but not read once only when the global settings read it
// twice; that is put back and named.
func TestAProjectMayAddPowerShellsParser(t *testing.T) {
	cfg, held := restrictChangesFrom(t, "review: {mode: auto}\n", "review: {powershell: {parser: pwsh}}\n")
	if len(held) != 0 || !cfg.Review.PowerShell.UsesPwsh() {
		t.Errorf("a project may add the second reading: %v %+v", held, cfg.Review.PowerShell)
	}
	cfg, held = restrictChangesFrom(t, "review: {powershell: {parser: pwsh}}\n", "review: {powershell: {parser: builtin}}\n")
	if !cfg.Review.PowerShell.UsesPwsh() || !slices.Contains(held, "review.powershell.parser") {
		t.Errorf("dropping it is held back and named: %v %+v", held, cfg.Review.PowerShell)
	}
	// Saying nothing keeps the global value, either way.
	cfg, held = restrictChangesFrom(t, "review: {powershell: {parser: pwsh}}\n", "review: {mode: manual}\n")
	if len(held) != 0 || !cfg.Review.PowerShell.UsesPwsh() {
		t.Errorf("pwsh globally: %v %+v", held, cfg.Review.PowerShell)
	}
	cfg, held = restrictChangesFrom(t, "review: {mode: auto}\n", "review: {mode: manual}\n")
	if len(held) != 0 || cfg.Review.PowerShell.UsesPwsh() {
		t.Errorf("builtin globally: %v %+v", held, cfg.Review.PowerShell)
	}
}
