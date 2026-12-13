package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCommunicationDefaults: short ids are shown, a message that asks
// nothing waits for its recipient's next turn for up to ten minutes, and
// ritam.example.yaml says so.
func TestCommunicationDefaults(t *testing.T) {
	if c := Default().Communication; !c.ShortIDs || !c.Passive || c.MaxPassiveAge != 10*time.Minute {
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
// a wait that is not a positive duration, or the key misspelt, stops the
// start with the key named.
func TestCommunicationInvalidValuesAreRefused(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"communication: {shortIds: maybe}", "cannot unmarshal"},
		{"communication: {shortIDs: false}", "shortIds"},
		{"communication: {passive: maybe}", "cannot unmarshal"},
		{"communication: {maxPassiveAge: 0s}", "communication.maxPassiveAge"},
		{"communication: {maxPassiveAge: -1m}", "communication.maxPassiveAge"},
		{"communication: {maxPassiveAge: soon}", "soon"},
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
// The same goes for passive deliveries and how long one may wait.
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
	for _, tc := range []struct {
		global, project string
		passive         bool
		age             time.Duration
	}{
		{"communication: {passive: true, maxPassiveAge: 10m}\n", "communication: {passive: false, maxPassiveAge: 1h}\n", false, time.Hour},
		{"communication: {passive: false, maxPassiveAge: 10m}\n", "communication: {passive: true, maxPassiveAge: 1m}\n", true, time.Minute},
	} {
		cfg, held := restrictChangesFrom(t, tc.global, tc.project)
		if c := cfg.Communication; len(held) != 0 || c.Passive != tc.passive || c.MaxPassiveAge != tc.age {
			t.Errorf("%s then %s: held %v, communication %+v", tc.global, tc.project, held, c)
		}
	}
}

// TestExplainShowsCommunication: config check lists the communication
// settings with their values and where they came from.
func TestExplainShowsCommunication(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	_ = os.MkdirAll(root, 0o700)
	global, project := filepath.Join(dir, "global.yaml"), filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(global, []byte("communication: {shortIds: true}\n"), 0o600)
	_ = os.WriteFile(project, []byte("communication: {shortIds: false, passive: false, maxPassiveAge: 5m}\n"), 0o600)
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
	want := map[string]string{
		"communication.shortIds":      "false",
		"communication.passive":       "false",
		"communication.maxPassiveAge": "5m0s",
	}
	for _, s := range settings {
		if v, ok := want[s.Key]; ok {
			if s.Value != v || s.Source != "project ("+project+")" {
				t.Errorf("%s = %q from %q, want %q from the project", s.Key, s.Value, s.Source, v)
			}
			delete(want, s.Key)
		}
	}
	for k := range want {
		t.Errorf("%s is not listed", k)
	}
}
