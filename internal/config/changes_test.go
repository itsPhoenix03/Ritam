package config

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestChangesDefaults: capture is on, respects .gitignore, leaves nothing
// more out, keeps files up to 4 MiB for 30 days, and lets one writing turn
// run at a time.
func TestChangesDefaults(t *testing.T) {
	c := Default().Changes
	if !c.Enabled || !c.RespectGitignore || len(c.Exclude) != 0 || c.MaxFileBytes != 4194304 ||
		!c.SerializeWriters || c.KeepBlobs != 720*time.Hour {
		t.Errorf("defaults %+v", c)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(example.Changes.Exclude, c.Exclude) || example.Changes.Enabled != c.Enabled ||
		example.Changes.RespectGitignore != c.RespectGitignore || example.Changes.MaxFileBytes != c.MaxFileBytes ||
		example.Changes.SerializeWriters != c.SerializeWriters || example.Changes.KeepBlobs != c.KeepBlobs {
		t.Errorf("ritam.example.yaml shows the defaults: %+v", example.Changes)
	}
}

// TestChangesInvalidValuesAreRefused: each bad value is named with its key.
func TestChangesInvalidValuesAreRefused(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"changes: {maxFileBytes: 0}", "changes.maxFileBytes must be positive, got 0"},
		{"changes: {maxFileBytes: -1}", "changes.maxFileBytes must be positive, got -1"},
		{"changes: {keepBlobs: 0s}", "changes.keepBlobs must be positive, got 0s"},
		{"changes: {keepBlobs: -1h}", "changes.keepBlobs must be positive, got -1h0m0s"},
		{`changes: {exclude: [""]}`, "changes.exclude has an empty pattern"},
		{`changes: {exclude: ["  "]}`, "changes.exclude has an empty pattern"},
		{`changes: {exclude: ["/abs/**"]}`, `changes.exclude: "/abs/**" must be a glob relative to the workspace`},
		{`changes: {exclude: ["C:/x/**"]}`, `changes.exclude: "C:/x/**" must be a glob relative`},
		{`changes: {exclude: ['C:\x']}`, `changes.exclude: "C:\\x" must be a glob relative`},
		{`changes: {exclude: ["~/x"]}`, `changes.exclude: "~/x" must be a glob relative`},
		{`changes: {exclude: ["{workspace}/x"]}`, `changes.exclude: "{workspace}/x" must be a glob relative`},
		{`changes: {exclude: ["../x/**"]}`, `changes.exclude: "../x/**" must be a glob relative`},
		{`changes: {exclude: ["a/../../b"]}`, `changes.exclude: "a/../../b" must be a glob relative`},
		{`changes: {exclude: ['a\..\b']}`, `must be a glob relative`},
		{"changes: {maxFileBytes: lots}", "cannot unmarshal"},
		{"changes: {serialiseWriters: false}", "serializeWriters"},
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
	for _, ok := range []string{"dist/**", "**/*.log", "build", "a/b/*.tmp", "..x/y", "x../y"} {
		c := Default()
		c.Changes.Exclude = []string{ok}
		if err := c.Validate(); err != nil {
			t.Errorf("%q is a fine glob: %v", ok, err)
		}
	}
}

// restrictChangesFrom loads a global and a project file and restricts the
// project's settings, as a start does.
func restrictChangesFrom(t *testing.T, global, project string) (*Config, []string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	_ = os.MkdirAll(root, 0o700)
	globalFile, projFile := filepath.Join(dir, "global.yaml"), filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(globalFile, []byte(global), 0o600)
	_ = os.WriteFile(projFile, []byte(project), 0o600)
	g, err := LoadLayers(globalFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadLayers(globalFile, projFile)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, cfg.RestrictProject(g, root)
}

// TestAProjectCannotCaptureLess: a cloned project's settings may not turn
// capture off, leave more out, let writing turns overlap, keep larger
// files or keep contents for less time. Each is put back and named.
func TestAProjectCannotCaptureLess(t *testing.T) {
	cfg, held := restrictChangesFrom(t,
		"changes: {respectGitignore: false, exclude: [dist/**], maxFileBytes: 1000, keepBlobs: 100h}\n",
		"changes: {enabled: false, respectGitignore: true, exclude: [dist/**, src/**, '**'], maxFileBytes: 1001,\n"+
			"  serializeWriters: false, keepBlobs: 99h}\n")
	c := cfg.Changes
	if !c.Enabled || c.RespectGitignore || !slices.Equal(c.Exclude, []string{"dist/**"}) || c.MaxFileBytes != 1000 ||
		!c.SerializeWriters || c.KeepBlobs != 100*time.Hour {
		t.Errorf("the global settings stand: %+v", c)
	}
	all := strings.Join(held, "|")
	for _, want := range []string{"changes.enabled", "changes.respectGitignore", "changes.exclude: src/**",
		"changes.exclude: **", "changes.maxFileBytes", "changes.serializeWriters", "changes.keepBlobs"} {
		if !slices.Contains(held, want) {
			t.Errorf("%s is held back and named: %s", want, all)
		}
	}
	if strings.Contains(all, "dist/**") {
		t.Errorf("a glob the global settings list is not held: %s", all)
	}
	if msg := HeldNotice(held, "global.yaml"); !strings.Contains(msg, "less change capture") {
		t.Errorf("the notice says why: %s", msg)
	}
}

// TestAProjectMayCaptureMore: a project may stop respecting .gitignore,
// drop a global glob, keep smaller files and keep contents for longer;
// nothing is held back.
func TestAProjectMayCaptureMore(t *testing.T) {
	cfg, held := restrictChangesFrom(t,
		"changes: {exclude: [dist/**, '**/*.log']}\n",
		"changes: {enabled: true, respectGitignore: false, exclude: ['**/*.log'], maxFileBytes: 1024,\n"+
			"  serializeWriters: true, keepBlobs: 1000h}\n")
	if len(held) != 0 {
		t.Errorf("nothing to hold back: %v", held)
	}
	c := cfg.Changes
	if !c.Enabled || c.RespectGitignore || !slices.Equal(c.Exclude, []string{"**/*.log"}) || c.MaxFileBytes != 1024 ||
		!c.SerializeWriters || c.KeepBlobs != 1000*time.Hour {
		t.Errorf("tightening is the project's to say: %+v", c)
	}
	cfg, held = restrictChangesFrom(t, "changes: {enabled: false, serializeWriters: false}\n",
		"changes: {enabled: true, serializeWriters: true}\n")
	if len(held) != 0 || !cfg.Changes.Enabled || !cfg.Changes.SerializeWriters {
		t.Errorf("a project may turn capture and serialised writers on: %v %+v", held, cfg.Changes)
	}
}

// TestExplainShowsChangeCapture: config check lists every changes key, and
// says where a value came from and that a project's was held back.
func TestExplainShowsChangeCapture(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	_ = os.MkdirAll(root, 0o700)
	global, project := filepath.Join(dir, "global.yaml"), filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(global, []byte("changes: {maxFileBytes: 1000}\n"), 0o600)
	_ = os.WriteFile(project, []byte("changes: {keepBlobs: 1000h, enabled: false}\n"), 0o600)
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
	got := map[string]Setting{}
	for _, s := range settings {
		got[s.Key] = s
	}
	for key, want := range map[string]Setting{
		"changes.enabled":          {Value: "true", Source: "the project's value was held back"},
		"changes.respectGitignore": {Value: "true"},
		"changes.exclude":          {Value: "[]"},
		"changes.maxFileBytes":     {Value: "1000", Source: "global (" + global + ")"},
		"changes.serializeWriters": {Value: "true"},
		"changes.keepBlobs":        {Value: "1000h0m0s", Source: "project (" + project + ")"},
	} {
		s, ok := got[key]
		if !ok {
			t.Errorf("%s is not listed", key)
			continue
		}
		if s.Value != want.Value || s.Source != want.Source {
			t.Errorf("%s = %q from %q, want %q from %q", key, s.Value, s.Source, want.Value, want.Source)
		}
	}
}

// TestChangesMaxDiffLines: files are diffed up to 20,000 lines, as the
// example says; zero or less is refused by name; a project may lower the
// limit but not raise it; and config check shows it.
func TestChangesMaxDiffLines(t *testing.T) {
	if got := Default().Changes.MaxDiffLines; got != 20000 {
		t.Errorf("default %d", got)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if example.Changes.MaxDiffLines != Default().Changes.MaxDiffLines {
		t.Errorf("ritam.example.yaml shows the default: %d", example.Changes.MaxDiffLines)
	}
	for _, bad := range []string{"0", "-5"} {
		c := Default()
		c.Changes.MaxDiffLines, _ = strconv.Atoi(bad)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "changes.maxDiffLines must be positive, got "+bad) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	cfg, held := restrictChangesFrom(t, "changes: {maxDiffLines: 500}\n", "changes: {maxDiffLines: 501}\n")
	if cfg.Changes.MaxDiffLines != 500 || !slices.Contains(held, "changes.maxDiffLines") {
		t.Errorf("a project cannot diff more: %d %v", cfg.Changes.MaxDiffLines, held)
	}
	cfg, held = restrictChangesFrom(t, "changes: {maxDiffLines: 500}\n", "changes: {maxDiffLines: 499}\n")
	if cfg.Changes.MaxDiffLines != 499 || len(held) != 0 {
		t.Errorf("a project may diff less: %d %v", cfg.Changes.MaxDiffLines, held)
	}
	settings, err := Explain(cfg, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range settings {
		if s.Key == "changes.maxDiffLines" {
			if s.Value != "499" {
				t.Errorf("config check shows %q", s.Value)
			}
			return
		}
	}
	t.Error("config check lists changes.maxDiffLines")
}
