package core

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"ritam/internal/config"
	"ritam/internal/domain"
)

// fakeLanes is a lane provider that gives every turn that asks the lane
// lane (made when it is missing), and records what it was asked.
type fakeLanes struct {
	lane  string
	err   error
	asked []bool
}

func (f *fakeLanes) LaneFor(_ context.Context, _ domain.TaskID, _ domain.AgentID, wants bool) (string, error) {
	f.asked = append(f.asked, wants)
	if f.err != nil || !wants {
		return "", f.err
	}
	return f.lane, os.MkdirAll(f.lane, 0o700)
}

func (f *fakeLanes) Mirror(_ context.Context, _ domain.TaskID, _ domain.AgentID, file string) (string, error) {
	return file, nil
}

// TestPlaceTurnMakesALaneOnlyForAWriter: a turn asks for a lane that may
// be made only when the agent may write and its role on the task is not a
// read-only one; with no lanes, or no task, it runs in its working folder
// and asks nothing. In a lane the working folder is the same folder in the
// lane, and the protected paths are mapped there. A lane that cannot be
// given, a working folder outside the workspace or missing from the lane,
// refuses the turn rather than run it in the workspace.
func TestPlaceTurnMakesALaneOnlyForAWriter(t *testing.T) {
	ws := t.TempDir()
	lane := filepath.Join(ws, ".ritam", "lanes", "TASK-001", "opus")
	task := &domain.Task{ID: "TASK-001", Roles: map[domain.AgentID]domain.AgentRole{"rev": domain.RoleReviewer}}
	writer := config.AgentConfig{AllowWrites: true, WorkingDir: ws, WorkspaceRoot: ws,
		Protected: []string{filepath.Join(ws, "CLAUDE.md")}}
	c := context.Background()

	if p, f := PlaceTurn(c, nil, task, "opus", writer); f != nil || p.Lane != "" || !samePath(p.Dir, ws) ||
		!slices.Equal(p.Protected, writer.Protected) {
		t.Fatalf("no lanes: %+v %v", p, f)
	}
	fl := &fakeLanes{lane: lane}
	if p, f := PlaceTurn(c, fl, nil, "opus", writer); f != nil || p.Lane != "" || len(fl.asked) != 0 {
		t.Fatalf("no task: %+v %v %v", p, f, fl.asked)
	}
	reader := writer
	reader.AllowWrites = false
	if p, f := PlaceTurn(c, fl, task, "opus", reader); f != nil || p.Lane != "" || !slices.Equal(fl.asked, []bool{false}) {
		t.Fatalf("an agent that may not write: %+v %v %v", p, f, fl.asked)
	}
	if p, f := PlaceTurn(c, fl, task, "rev", writer); f != nil || p.Lane != "" || !slices.Equal(fl.asked, []bool{false, false}) {
		t.Fatalf("a reviewer on the task: %+v %v %v", p, f, fl.asked)
	}
	p, f := PlaceTurn(c, fl, task, "opus", writer)
	if f != nil || !samePath(p.Lane, lane) || !samePath(p.Dir, lane) || !slices.Equal(fl.asked, []bool{false, false, true}) {
		t.Fatalf("a writer: %+v %v %v", p, f, fl.asked)
	}
	if !slices.ContainsFunc(p.Protected, func(s string) bool { return samePath(s, filepath.Join(lane, "CLAUDE.md")) }) {
		t.Fatalf("the protected paths are not mapped: %v", p.Protected)
	}

	// A working folder below the workspace's root is the same folder in the
	// lane, and must be there.
	sub := writer
	sub.WorkingDir = filepath.Join(ws, "app")
	if _, f := PlaceTurn(c, fl, task, "opus", sub); f == nil || f.Kind != domain.FailureCrash {
		t.Fatalf("a working folder the lane does not hold: %v", f)
	}
	if err := os.MkdirAll(filepath.Join(lane, "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if p, f := PlaceTurn(c, fl, task, "opus", sub); f != nil || !samePath(p.Dir, filepath.Join(lane, "app")) {
		t.Fatalf("a working folder below the root: %+v %v", p, f)
	}
	away := writer
	away.WorkingDir = t.TempDir()
	if _, f := PlaceTurn(c, fl, task, "opus", away); f == nil {
		t.Fatal("a working folder outside the workspace was placed in the lane")
	}
	fl.err = errors.New("no room")
	if _, f := PlaceTurn(c, fl, task, "opus", writer); f == nil || !strings.Contains(f.Error(), "no room") {
		t.Fatalf("a lane that could not be given: %v", f)
	}
}

// TestLaneProtectedMapped: each protected path in the workspace gets its
// equivalent in the lane, and keeps protecting the workspace, save one
// that holds the lane. Paths outside the workspace, and relative ones, are
// kept as they are; the workspace itself is never mapped to the whole lane.
func TestLaneProtectedMapped(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "proj")
	lane := filepath.Join(ws, ".ritam", "lanes", "TASK-001", "opus")
	home := filepath.Join(t.TempDir(), "ritam-home")
	got := LaneProtected(ws, lane, []string{
		filepath.Join(ws, ".ritam"), filepath.Join(ws, "ritam.yaml"), filepath.Join(ws, ".git"),
		filepath.Join(ws, ".github", "workflows"), home, ".vscode/*", ws, filepath.Join(ws, "ritam.yaml"),
	})
	want := []string{
		filepath.Join(lane, ".ritam"),
		filepath.Join(lane, "ritam.yaml"), filepath.Join(ws, "ritam.yaml"),
		filepath.Join(lane, ".git"), filepath.Join(ws, ".git"),
		filepath.Join(lane, ".github", "workflows"), filepath.Join(ws, ".github", "workflows"),
		home, ".vscode/*",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("mapped\n%v\nwant\n%v", got, want)
	}
}

// TestLaneSessionFitsItsFolder: in a lane only a session made in the
// turn's folder is resumed; one made in the workspace, or with no folder
// on record, is not. In the workspace a session made in a lane is not
// resumed, nor one made outside it; one made there, or with no folder on
// record as before, is.
func TestLaneSessionFitsItsFolder(t *testing.T) {
	ws := t.TempDir()
	lane := filepath.Join(ws, ".ritam", "lanes", "TASK-001", "opus")
	inLane := TurnPlace{Lane: lane, Dir: lane}
	inWS := TurnPlace{Dir: ws}
	for _, tc := range []struct {
		dir   string
		place TurnPlace
		fits  bool
	}{
		{lane, inLane, true},
		{strings.ToUpper(lane[:1]) + lane[1:], inLane, true},
		{ws, inLane, false},
		{"", inLane, false},
		{filepath.Join(lane, "app"), inLane, false},
		{ws, inWS, true},
		{"", inWS, true},
		{filepath.Join(ws, "app"), inWS, true},
		{lane, inWS, false},
		{t.TempDir(), inWS, false},
	} {
		s := Session{ID: "x", WorkingDir: tc.dir}
		if got := s.FitsPlace(ws, tc.place); got != tc.fits {
			t.Errorf("a session made in %q, turn in %+v: fits %v", tc.dir, tc.place, got)
		}
	}
}

// TestLaneGitCannotReachTheWorkspace: a process run in a lane, as a turn
// there runs its CLI, finds no git repository: not from the lane, where
// git would otherwise climb to the workspace's, not after changing into
// the workspace, and not with GIT_DIR taken out of its environment. The
// variables that would point git elsewhere are not inherited, whatever
// their case on Windows. Without the lane's environment git does reach the
// workspace's repository, so the test means something.
func TestLaneGitCannotReachTheWorkspace(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	ws := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", ws).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	lane := filepath.Join(ws, ".ritam", "lanes", "TASK-001", "opus")
	if err := os.MkdirAll(lane, 0o700); err != nil {
		t.Fatal(err)
	}
	p := TurnPlace{Lane: lane, Dir: lane}
	r := &OneShotRunner{AgentID: "opus", Executable: "git", WorkingDir: lane, Env: map[string]string{"KEEP": "1"}}
	p.Apply(r)
	if r.Env["KEEP"] != "1" || !samePath(r.Env["GIT_DIR"], filepath.Join(lane, ".git")) ||
		!samePath(r.Env["GIT_CEILING_DIRECTORIES"], filepath.Dir(lane)) {
		t.Fatalf("the lane's environment: %v", r.Env)
	}
	for _, v := range []string{"GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_DIR"} {
		if !slices.Contains(r.Unset, v) {
			t.Errorf("%s is inherited", v)
		}
	}
	// The workspace's repository, inherited from ritam's environment.
	t.Setenv("GIT_DIR", filepath.Join(ws, ".git"))
	t.Setenv("GIT_WORK_TREE", ws)

	gitDir := func(r *OneShotRunner, dir string) (string, error) {
		run := *r
		run.WorkingDir = dir
		res, err := run.Run(context.Background(), []string{"rev-parse", "--absolute-git-dir"}, "")
		if res == nil {
			return "", err
		}
		return strings.TrimSpace(res.Stdout), err
	}
	for _, dir := range []string{lane, ws} {
		if out, err := gitDir(r, dir); err == nil {
			t.Errorf("git run from %s found %s", dir, out)
		}
	}
	noGitDir := *r
	noGitDir.Env = map[string]string{"GIT_CEILING_DIRECTORIES": r.Env["GIT_CEILING_DIRECTORIES"]}
	if out, err := gitDir(&noGitDir, lane); err == nil {
		t.Errorf("git with no GIT_DIR, from the lane, found %s", out)
	}
	bare := &OneShotRunner{AgentID: "opus", Executable: "git", Unset: []string{"GIT_DIR", "GIT_WORK_TREE"}}
	if out, err := gitDir(bare, lane); err != nil || !samePath(out, filepath.Join(ws, ".git")) {
		t.Fatalf("without the lane's environment, git found %q: %v", out, err)
	}

	env := []string{"PATH=x", "Git_Dir=y", "GIT_WORK_TREE=z", "OTHER=1"}
	got := withoutEnv(env, []string{"GIT_DIR", "GIT_WORK_TREE"})
	want := []string{"PATH=x", "OTHER=1"}
	if runtime.GOOS != "windows" {
		want = []string{"PATH=x", "Git_Dir=y", "OTHER=1"}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("withoutEnv: %v, want %v", got, want)
	}
	plain := &OneShotRunner{Env: map[string]string{"A": "1"}}
	TurnPlace{Dir: ws}.Apply(plain)
	if len(plain.Env) != 1 || len(plain.Unset) != 0 {
		t.Fatalf("a turn in the workspace got %v, unset %v", plain.Env, plain.Unset)
	}
}
