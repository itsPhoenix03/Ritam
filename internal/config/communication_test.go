package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCommunicationDefaults: short ids are shown, and ritam.example.yaml
// says so.
func TestCommunicationDefaults(t *testing.T) {
	if c := Default().Communication; !c.ShortIDs {
		t.Errorf("defaults %+v", c)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if example.Communication != Default().Communication {
		t.Errorf("ritam.example.yaml shows the defaults: %+v", example.Communication)
	}
}

// TestCommunicationInvalidValuesAreRefused: a value that is not a switch,
// or the key misspelt, stops the start with the key named.
func TestCommunicationInvalidValuesAreRefused(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"communication: {shortIds: maybe}", "cannot unmarshal"},
		{"communication: {shortIDs: false}", "shortIds"},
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
}

// TestAProjectMaySetCommunicationEitherWay: the communication settings are
// not limits. A project turning short ids off where the global settings
// have them on is kept, as is the other way round, and nothing is held.
func TestAProjectMaySetCommunicationEitherWay(t *testing.T) {
	for _, tc := range []struct {
		global, project string
		want            bool
	}{
		{"communication: {shortIds: true}\n", "communication: {shortIds: false}\n", false},
		{"communication: {shortIds: false}\n", "communication: {shortIds: true}\n", true},
	} {
		cfg, held := restrictChangesFrom(t, tc.global, tc.project)
		if len(held) != 0 || cfg.Communication.ShortIDs != tc.want {
			t.Errorf("%s then %s: held %v, shortIds %v", tc.global, tc.project, held, cfg.Communication.ShortIDs)
		}
	}
}

// TestExplainShowsCommunication: config check lists communication.shortIds
// with its value and where it came from.
func TestExplainShowsCommunication(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	_ = os.MkdirAll(root, 0o700)
	global, project := filepath.Join(dir, "global.yaml"), filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(global, []byte("communication: {shortIds: true}\n"), 0o600)
	_ = os.WriteFile(project, []byte("communication: {shortIds: false}\n"), 0o600)
	g, err := LoadLayers(global)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadLayers(global, project)
	if err != nil {
		t.Fatal(err)
	}
	held := cfg.RestrictProject(g, root)
	settings, err := Explain(cfg, []Layer{{"global", global}, {"project", project}}, held, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range settings {
		if s.Key == "communication.shortIds" {
			if s.Value != "false" || s.Source != "project ("+project+")" {
				t.Errorf("communication.shortIds = %q from %q", s.Value, s.Source)
			}
			return
		}
	}
	t.Error("communication.shortIds is not listed")
}
