package core

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// TurnPlace is where one turn of an agent's CLI runs: in the workspace, or
// in the agent's lane on the task (lanes.enabled).
type TurnPlace struct {
	// Lane is the agent's lane, "" when the turn runs in the workspace.
	Lane string
	// Dir is the CLI's working folder: the agent's own, or the same folder
	// in its lane.
	Dir string
	// Protected are the paths the agent's file tools may not edit
	// (config.AgentConfig.Protected), mapped into the lane (LaneProtected).
	Protected []string
}

// WantsLane reports whether agent id, configured as cfg, is to work in a
// lane of its own on task t when lanes are on: it may write (allowWrites,
// which a workspace agents may not write in takes away), and its role on t
// is not a read-only one. A turn with no task has no lane.
func WantsLane(t *domain.Task, id domain.AgentID, cfg config.AgentConfig) bool {
	return t != nil && TurnWrites(t, id, cfg)
}

// PlaceTurn decides where agent id's turn on task t runs. With no lanes
// (nil), or no task, it is the agent's working folder in the workspace, as
// before lanes. Otherwise lanes says whether the agent has a lane there,
// or makes one (WantsLane). In a lane the working folder is the same
// folder inside it, and the protected paths are mapped into it. A lane
// that cannot be given, or a working folder the lane does not hold,
// refuses the turn: a turn meant for a lane never runs in the workspace.
func PlaceTurn(ctx context.Context, lanes ports.LaneProvider, t *domain.Task, id domain.AgentID, cfg config.AgentConfig) (TurnPlace, *domain.AgentFailure) {
	p := TurnPlace{Dir: ResolveWorkingDir(cfg.WorkingDir), Protected: cfg.Protected}
	if lanes == nil || t == nil {
		return p, nil
	}
	lane, err := lanes.LaneFor(ctx, t.ID, id, WantsLane(t, id, cfg))
	if err != nil {
		return p, domain.NewFailure(domain.FailureCrash, "the agent's lane could not be given to it, so the turn "+
			"did not run: "+err.Error(), err)
	}
	if lane == "" {
		return p, nil
	}
	refuse := func(why string) (TurnPlace, *domain.AgentFailure) {
		return p, domain.NewFailure(domain.FailureCrash, "the turn did not run: "+why, nil)
	}
	root := WorkspaceRoot(cfg)
	rel, err := filepath.Rel(root, p.Dir)
	if root == "" || err != nil || !filepath.IsLocal(rel) {
		return refuse(fmt.Sprintf("the agent's working folder %s is not inside the workspace %s, so it has no "+
			"place in the lane", p.Dir, root))
	}
	dir := filepath.Join(lane, rel)
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return refuse(fmt.Sprintf("the agent's lane holds no folder %s for its working folder", dir))
	}
	return TurnPlace{Lane: lane, Dir: dir, Protected: LaneProtected(root, lane, cfg.Protected)}, nil
}

// LaneProtected maps paths protected in the workspace at ws into lane: each
// absolute path inside the workspace gets its equivalent in the lane, so a
// file protected in the workspace stays protected in the lane. The
// workspace's own paths stay protected too, save one that holds the lane
// (the workspace's .ritam folder): protecting it would protect the whole
// lane. Paths outside the workspace, and relative ones, which whoever reads
// them joins with the workspace the turn runs in, are kept as they are.
func LaneProtected(ws, lane string, paths []string) []string {
	var out []string
	add := func(p string) {
		if !slices.ContainsFunc(out, func(o string) bool { return samePath(o, p) }) {
			out = append(out, p)
		}
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			add(p)
			continue
		}
		switch rel, err := filepath.Rel(ws, p); {
		case err != nil || !filepath.IsLocal(rel):
			add(p) // outside the workspace
		case rel == ".":
			// The workspace itself: in the lane, that would be all of it.
		default:
			add(filepath.Join(lane, rel))
			if !inside(p, lane) {
				add(p)
			}
		}
	}
	return out
}

// samePath compares two paths the way the file system does here.
func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// laneGitUnset are the variables that point git at a repository wherever
// a command runs: a process in a lane never inherits them from ritam. The
// two laneGitEnv sets are among them, so that no spelling of their names
// that differs in case is inherited beside them on Windows.
var laneGitUnset = []string{"GIT_DIR", "GIT_CEILING_DIRECTORIES", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE"}

// laneGitEnv keeps git, run by any process of a turn in lane, away from the
// workspace's repository. A lane holds no .git (it is never copied), so
// git would climb from the lane to the workspace's. GIT_DIR names the
// lane's own .git, absolute, so git finds no repository there wherever the
// command changes to, the workspace included; and should a command unset
// it, GIT_CEILING_DIRECTORIES stops git's search at the lane, its parent
// being the first folder git may not look in.
func laneGitEnv(lane string) map[string]string {
	return map[string]string{
		"GIT_DIR":                 filepath.Join(lane, ".git"),
		"GIT_CEILING_DIRECTORIES": filepath.Dir(lane),
	}
}

// Apply sets r up for a turn placed at p: a turn in a lane gets laneGitEnv
// and none of laneGitUnset. A turn in the workspace is left as it was. r
// is the adapter's copy of its runner; its Env map is shared, so it is
// replaced rather than written to.
func (p TurnPlace) Apply(r *OneShotRunner) {
	if p.Lane == "" {
		return
	}
	env := maps.Clone(r.Env)
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, laneGitEnv(p.Lane))
	r.Env = env
	r.Unset = append(slices.Clip(r.Unset), laneGitUnset...)
}

// FitsPlace reports whether s may be resumed for a turn placed at p in the
// workspace at root. Both CLIs resume a session in the folder it was made
// in, and Claude files its sessions by that folder. In a lane, only a
// session made in the turn's very folder fits: one made in the workspace,
// before the lane, would run the agent there. In the workspace, a session
// made in a lane does not fit either, as when lanes were turned off, nor
// does one made outside the workspace (ResumableIn).
func (s Session) FitsPlace(root string, p TurnPlace) bool {
	if p.Lane != "" {
		return s.WorkingDir != "" && samePath(s.WorkingDir, p.Dir)
	}
	if !s.ResumableIn(root) {
		return false
	}
	return root == "" || s.WorkingDir == "" ||
		!config.Within(filepath.Join(root, brand.HiddenDir(), "lanes"), s.WorkingDir)
}

// LaneRules tell an agent working in a lane what that means, after its
// write rules.
func LaneRules(p TurnPlace) string {
	if p.Lane == "" {
		return ""
	}
	return "- That folder is your own copy of the project for this task: no other agent sees your\n" +
		"  edits there, nor you theirs, until the change is landed. It has no git repository:\n" +
		"  git commands find none, and there is no history to commit to.\n"
}
