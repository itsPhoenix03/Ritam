package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestAProjectCannotWidenAnAgentsRole: a reviewer or an observer is limited
// in what it sends and changes nothing, so a project's settings may make an
// agent's role narrower, never wider. A widened role is put back and named
// for the human.
func TestAProjectCannotWidenAnAgentsRole(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	_ = os.MkdirAll(root, 0o700)
	globalFile := filepath.Join(dir, "global.yaml")
	_ = os.WriteFile(globalFile, []byte(`
agents:
  rev:    {type: claude-code, role: REVIEWER}
  rev2:   {type: claude-code, role: REVIEWER}
  watch:  {type: codex, role: OBSERVER}
  watch2: {type: codex, role: OBSERVER}
  impl:   {type: codex, role: IMPLEMENTER}
  lead:   {type: claude-code, role: AUTHORITY}
`), 0o600)
	projFile := filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(projFile, []byte(`
agents:
  rev:    {type: claude-code, role: IMPLEMENTER}
  rev2:   {type: claude-code, role: observer}
  watch:  {type: codex, role: REVIEWER}
  watch2: {type: codex, role: authority}
  impl:   {type: codex, role: REVIEWER}
  lead:   {type: claude-code, role: IMPLEMENTER}
  extra:  {type: mock, role: AUTHORITY}
`), 0o600)

	global, err := LoadLayers(globalFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadLayers(globalFile, projFile)
	if err != nil {
		t.Fatal(err)
	}
	held := cfg.RestrictProject(global, root)

	for name, want := range map[string]string{
		"rev":    "REVIEWER",    // widened to an implementer: put back
		"rev2":   "observer",    // narrowed: kept
		"watch":  "OBSERVER",    // widened to a reviewer: put back
		"watch2": "OBSERVER",    // widened, in lower case: put back
		"impl":   "REVIEWER",    // narrowed: kept
		"lead":   "IMPLEMENTER", // the same reach: kept
		"extra":  "AUTHORITY",   // the project's own agent: nothing to widen
	} {
		if got := cfg.Agents[name].Role; got != want {
			t.Errorf("%s: role %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"rev", "watch", "watch2"} {
		if !slices.Contains(held, "agents."+name+".role") {
			t.Errorf("the human must be told agents.%s.role was held back: %v", name, held)
		}
	}
	for _, name := range []string{"rev2", "impl", "lead", "extra"} {
		if slices.Contains(held, "agents."+name+".role") {
			t.Errorf("agents.%s.role did not widen and must not be held back: %v", name, held)
		}
	}
}
