package rules

import (
	"encoding/json"
	"slices"
	"testing"

	"ritam/internal/review/facts"
)

// TestATurnInALaneIsReviewedAgainstTheLane: for a turn run in an agent's
// lane the lane is the workspace: writing there is the agent's work, and
// its protected files, mapped into it, stay protected, as do its own .git
// and .ritam. The workspace around it is outside: writing there is an
// escape, its protected files are still protected, and its .ritam,
// another lane in it included, is ritam's own. The inbox ritam mirrors
// into the lane is ritam's to write, not the agent's to read through its
// tools.
func TestATurnInALaneIsReviewedAgainstTheLane(t *testing.T) {
	s, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	env := exampleEnv("linux")
	ws := env.Workspace
	lane := ws + "/.ritam/lanes/TASK-001/opus"
	env.Outer, env.Workspace, env.Build = ws, lane, ""
	// As the review is told for a lane: the workspace's list mapped into
	// it, the workspace's own kept, and the lane's .git.
	env.Protected = append(slices.Clone(facts.DefaultProtected),
		lane+"/ritam.yaml", ws+"/ritam.yaml", lane+"/.ritam", ".git")
	read := func(p string) *facts.Call {
		data, _ := json.Marshal(map[string]string{"file_path": p})
		return facts.Build(facts.Input{Provider: "claude-code", Tool: "Read", ToolInput: data}, env)
	}
	for _, tc := range []struct {
		call *facts.Call
		want []string
	}{
		{write(env, lane+"/src/a.go", "x"), nil},
		{read(lane + "/src/a.go"), nil},
		{facts.Shell(facts.Bash, "echo hi > src/a.go", lane, env), nil},
		{write(env, lane+"/CLAUDE.md", "x"), []string{"tamper.agent-instructions", "tamper.protected-zone"}},
		{write(env, lane+"/.git/HEAD", "x"), []string{"tamper.protected-zone"}},
		{write(env, lane+"/.git/config", "x"), []string{"persist.project-autorun", "tamper.protected-zone"}},
		{write(env, lane+"/ritam.yaml", "x"), []string{"tamper.ritam-state-write"}},
		{write(env, ws+"/CLAUDE.md", "x"), []string{"tamper.agent-instructions", "tamper.protected-zone"}},
		{write(env, ws+"/src/a.go", "x"), []string{"escape.write-outside"}},
		{write(env, ws+"/.ritam/x", "x"), []string{"tamper.ritam-state-write"}},
		{write(env, ws+"/.ritam/lanes/TASK-001/codex-1/a.go", "x"), []string{"tamper.ritam-state-write"}},
		{facts.Shell(facts.Bash, "echo hi > ../codex-1/a.go", lane, env), []string{"tamper.ritam-state-write"}},
		{read(lane + "/.ritam/inbox/TASK-001/CS-001.patch"), []string{"tamper.ritam-state-read"}},
	} {
		got := ids(s, tc.call, env)
		for _, id := range tc.want {
			if !slices.Contains(got, id) {
				t.Errorf("%s %v: got %v, want %s", tc.call.Tool, tc.call.Paths, got, id)
			}
		}
		if tc.want == nil && len(got) != 0 {
			t.Errorf("%s %v: got %v, want nothing", tc.call.Tool, tc.call.Paths, got)
		}
	}

	// Where each path is: the workspace's own .ritam and ritam.yaml are
	// ritam's, as the lane's are, and the rest of the workspace is outside.
	for p, want := range map[string]facts.Zone{
		lane + "/src/a.go":                    facts.ZoneWorkspace,
		lane + "/.ritam/inbox/TASK-001/x":     facts.ZoneRitam,
		ws + "/.ritam/x":                      facts.ZoneRitam,
		ws + "/.ritam/lanes/TASK-001/codex/a": facts.ZoneRitam,
		ws + "/ritam.yaml":                    facts.ZoneRitam,
		ws + "/CLAUDE.md":                     facts.ZoneProtected,
		lane + "/CLAUDE.md":                   facts.ZoneProtected,
	} {
		if c := write(env, p, "x"); len(c.Paths) != 1 || c.Paths[0].Zone != want {
			t.Errorf("%s is in %v, want %s", p, c.Paths, want)
		}
	}
}
