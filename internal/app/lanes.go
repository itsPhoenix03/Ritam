package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"ritam/internal/agents/core"
	"ritam/internal/brand"
	"ritam/internal/changes"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// laneControl gives each agent that writes its lane on a task, with
// lanes.enabled (ports.LaneProvider), and clears away the lanes of tasks
// that ended. The lane manager is made when the first lane is asked for,
// with change capture's blob store: a lane's baseline and the change sets
// taken from it must keep their contents in the same store, and a
// workspace no agent writes in is left as it was.
type laneControl struct {
	capture *changeCapture
	opts    changes.LaneOptions
	guard   *core.FileGuard
	log     *logging.Logger
	// publish is told of each lane made and removed. Build sets it once
	// the orchestrator exists, before any turn runs.
	publish func(domain.Event)

	once sync.Once
	mgr  *changes.LaneManager
	err  error

	mu sync.Mutex
	// guarded are the lanes whose protected files the guard was given, by
	// folder, case folded on Windows.
	guarded map[string]bool
	closing bool
	busy    sync.WaitGroup
}

// newLaneControl returns the workspace's lane control, nil when lanes are
// off. Lanes need change capture (config.Validate refuses lanes.enabled
// without changes.enabled); a workspace agents may not write in has no
// capture, and none of its agents writes, so it has no lanes either.
func newLaneControl(cfg *config.Config, ws config.Workspace, capture *changeCapture, store *ports.Storage,
	team func() []domain.AgentID, guard *core.FileGuard, log *logging.Logger) *laneControl {
	if !cfg.Lanes.Enabled || capture == nil {
		return nil
	}
	l := &laneControl{capture: capture, guard: guard, log: log, guarded: map[string]bool{}}
	l.opts = changes.LaneOptions{
		Root: ws.Root, Enabled: true, Mode: cfg.Lanes.Mode, Share: cfg.Lanes.Share, Keep: cfg.Lanes.Keep,
		Scan: changes.ScanOptions{
			Exclude:          cfg.Changes.Exclude,
			RespectGitignore: cfg.Changes.RespectGitignore,
			MaxFileBytes:     cfg.Changes.MaxFileBytes,
		},
		Agents: team,
		Store:  store,
		Latest: capture.monitor.Latest,
		Publish: func(e domain.Event) {
			if l.publish != nil {
				l.publish(e)
			}
		},
		Retiring: l.retiring,
		Log:      log,
	}
	capture.monitor.UseBaselines(l.baseline)
	// A lane's change lands through the manager that made the lane.
	capture.monitor.UseLanes(l.manager)
	return l
}

// provider is what the adapters are given: a nil interface without lanes,
// so every turn runs in the workspace.
func (l *laneControl) provider() ports.LaneProvider {
	if l == nil {
		return nil
	}
	return l
}

// manager is the lane manager, made the first time it is needed.
func (l *laneControl) manager() (*changes.LaneManager, error) {
	l.once.Do(func() {
		blobs, err := l.capture.monitor.BlobStore()
		if err != nil {
			l.err = err
			return
		}
		o := l.opts
		o.Blobs = blobs
		l.mgr = changes.NewLaneManager(o)
	})
	return l.mgr, l.err
}

// LaneFor gives agent its lane on task (ports.LaneProvider). Before the
// first turn in a lane since this start, the guard is given the lane's
// equivalents of the workspace's sensitive files and folders: what an
// agent writes there, its commands included, is put back after its turn,
// as it is in the workspace.
func (l *laneControl) LaneFor(ctx context.Context, task domain.TaskID, agent domain.AgentID, wants bool) (string, error) {
	mgr, err := l.manager()
	if err != nil {
		return "", err
	}
	lane, err := mgr.LaneFor(ctx, task, agent, wants)
	if err != nil || lane == "" {
		return lane, err
	}
	key := foldPath(lane)
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.guarded[key] && l.guard != nil {
		var files, dirs []string
		for _, f := range sensitiveFiles {
			files = append(files, filepath.Join(lane, filepath.FromSlash(f)))
		}
		for _, d := range sensitiveDirs {
			dirs = append(dirs, filepath.Join(lane, filepath.FromSlash(d)))
		}
		l.guard.Guard(files...)
		l.guard.WatchDirs(dirs...)
	}
	l.guarded[key] = true
	return lane, nil
}

// Mirror copies a file of the task's artifacts into agent's lane
// (ports.LaneProvider).
func (l *laneControl) Mirror(ctx context.Context, task domain.TaskID, agent domain.AgentID, file string) (string, error) {
	mgr, err := l.manager()
	if err != nil {
		return "", err
	}
	return mgr.Mirror(ctx, task, agent, file)
}

// baseline is a lane's baseline, for change capture to compare a turn in
// the lane with.
func (l *laneControl) baseline(task domain.TaskID, agent domain.AgentID) (*changes.Manifest, error) {
	mgr, err := l.manager()
	if err != nil {
		return nil, err
	}
	return mgr.Baseline(task, agent)
}

// retiring has the guard let go of a lane about to be deleted.
func (l *laneControl) retiring(lane *domain.Lane) {
	if l.guard != nil {
		l.guard.Forget(lane.Path)
	}
	l.mu.Lock()
	delete(l.guarded, foldPath(lane.Path))
	l.mu.Unlock()
}

// gc removes the lanes of tasks that ended lanes.keep ago and what removed
// lanes left (changes.LaneManager.GC). A failure is logged: the next GC
// tries again.
func (l *laneControl) gc(ctx context.Context) {
	if l == nil || !l.anyLanes(ctx) {
		return
	}
	mgr, err := l.manager()
	if err == nil {
		var n int
		if n, err = mgr.GC(ctx); n > 0 {
			l.log.Info("lanes of tasks that ended were removed", "lanes", n)
		}
	}
	if err != nil {
		l.log.Warn("clearing away the lanes of tasks that ended", "error", err)
	}
}

// anyLanes reports whether there may be lanes to clear away: one on
// record, or the folder lanes are made in. With neither, GC is not run,
// so a workspace no agent has had a lane in gets no blob store at start.
// A record that cannot be read counts as a lane.
func (l *laneControl) anyLanes(ctx context.Context) bool {
	if all, err := l.opts.Store.Lanes.List(ctx); err != nil || len(all) > 0 {
		return true
	}
	_, err := os.Lstat(filepath.Join(l.opts.Root, brand.HiddenDir(), "lanes"))
	return !errors.Is(err, fs.ErrNotExist)
}

// gcLater runs gc in the background, when a task ends, unless close has
// begun; close waits for it.
func (l *laneControl) gcLater() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing {
		return
	}
	l.busy.Add(1)
	go func() {
		defer l.busy.Done()
		l.gc(context.Background())
	}()
}

// close waits for a GC still running.
func (l *laneControl) close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.closing = true
	l.mu.Unlock()
	l.busy.Wait()
}

// foldPath is a folder as a key: cleaned, and lower-cased on Windows.
func foldPath(p string) string {
	p = filepath.Clean(p)
	if filepath.Separator == '\\' {
		return strings.ToLower(p)
	}
	return p
}
