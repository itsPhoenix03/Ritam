package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"ritam/internal/agents/core"
	"ritam/internal/brand"
	"ritam/internal/changes"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/fsutil"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// changeCapture is the workspace's change monitor. A nil one records
// nothing.
type changeCapture struct {
	monitor *changes.Monitor
	store   *ports.Storage
	// dir is the workspace's .ritam folder, where patches are written.
	dir string
	// announce is told of the change sets no turn reports: those made
	// between turns, and those an interrupted turn left. Build sets it once
	// the orchestrator exists, before any turn runs, as it sets reverted,
	// told of each revert (the orchestrator's ChangeReverted), landed and
	// notLanded, told of each landing (ChangeLanded, ChangeNotLanded), and
	// publish.
	announce  func(*domain.ChangeSet)
	reverted  func(*domain.ChangeSet, ports.RevertReport)
	landed    func(*domain.ChangeSet, ports.LandReport)
	notLanded func(*domain.ChangeSet, ports.LandReport)
	publish   func(domain.Event)
}

// newChangeCapture builds the change monitor of a workspace agents may write
// in, keeping its state and contents in the workspace's .ritam folder,
// which it makes only when the first writing turn starts. It is nil when
// agents may not write there, or when capture is off. team names the
// agents whose build folders snapshots leave out, as the team is at each
// turn.
func newChangeCapture(cfg *config.Config, ws config.Workspace, store *ports.Storage, team func() []domain.AgentID, log *logging.Logger) *changeCapture {
	if !ws.Writable || !cfg.Changes.Enabled {
		return nil
	}
	dir := filepath.Join(ws.Root, brand.HiddenDir())
	c := &changeCapture{store: store, dir: dir}
	c.monitor = changes.NewMonitor(changes.MonitorOptions{
		Root:             ws.Root,
		Enabled:          true,
		SerializeWriters: cfg.Changes.SerializeWriters,
		Scan: changes.ScanOptions{
			Exclude:          cfg.Changes.Exclude,
			RespectGitignore: cfg.Changes.RespectGitignore,
			MaxFileBytes:     cfg.Changes.MaxFileBytes,
		},
		MaxDiffLines: cfg.Changes.MaxDiffLines,
		Agents:       team,
		BlobDir:      filepath.Join(dir, "blobs"),
		Store:        store,
		StateDir:     filepath.Join(dir, "changes"),
		OnCaptured: func(cs *domain.ChangeSet) {
			if c.announce != nil {
				c.announce(cs)
			}
		},
		JournalDir: filepath.Join(dir, "journal"),
		OnReverted: func(cs *domain.ChangeSet, r ports.RevertReport) {
			if c.reverted != nil {
				c.reverted(cs, r)
			}
		},
		OnConflict: c.conflicted,
		OnLanded: func(cs *domain.ChangeSet, r ports.LandReport) {
			if c.landed != nil {
				c.landed(cs, r)
			}
		},
		OnNotLanded: func(cs *domain.ChangeSet, r ports.LandReport) {
			if c.notLanded != nil {
				c.notLanded(cs, r)
			}
		},
		Log: log,
	})
	return c
}

// changeMonitor is what the adapters are given: a nil interface when there
// is no capture, so an adapter can tell.
func (c *changeCapture) changeMonitor() ports.ChangeMonitor {
	if c == nil {
		return nil
	}
	return c.monitor
}

// noteRestored wraps the guard's report of what it put back: a file it put
// back after a turn is no change of the agent's, and the monitor is told
// before the turn's end snapshot is taken (the guard reports from inside
// the turn's run).
func (c *changeCapture) noteRestored(report func(core.Restore)) func(core.Restore) {
	if c == nil {
		return report
	}
	return func(r core.Restore) {
		if r.Err == nil && !r.Folder {
			c.monitor.NoteRestored(r.Path)
		}
		report(r)
	}
}

// recover records what the turns a stop interrupted changed. A failure is
// logged, not fatal: the changes are still found, as external, at the next
// writing turn's start.
func (c *changeCapture) recover(ctx context.Context, log *logging.Logger) {
	if c == nil {
		return
	}
	if err := c.monitor.Recover(ctx); err != nil {
		log.Warn("the changes of a turn the last exit interrupted could not be recorded", "error", err)
	}
}

func (c *changeCapture) close() {
	if c != nil {
		_ = c.monitor.Close()
	}
}

// teamOf lists the agents registered now.
func teamOf(reg *core.Registry) func() []domain.AgentID {
	return func() []domain.AgentID {
		var ids []domain.AgentID
		for _, a := range reg.List() {
			ids = append(ids, a.ID)
		}
		return ids
	}
}

// errNoCapture refuses what needs change capture where there is none.
var errNoCapture = errors.New("change capture is off in this workspace, or agents may not write in it")

// patch makes the unified diff of change set id from the contents the
// snapshots kept, writes it to .ritam/artifacts/<task>/<id>.patch, and
// returns it and the path. The first time, the file is recorded as an
// artifact of the task and the change set's Patch set, both or neither.
// The diff is made again each time: the file is in the workspace, where an
// agent can write, so it is never read back to be shown.
func (c *changeCapture) patch(ctx context.Context, id domain.ChangeSetID) (text, path string, err error) {
	if c == nil {
		return "", "", errNoCapture
	}
	cs, err := c.store.ChangeSets.Get(ctx, id)
	if err != nil {
		return "", "", err
	}
	data, err := c.monitor.Patch(cs)
	if err != nil {
		return "", "", err
	}
	task := string(cs.TaskID)
	if task == "" || strings.ContainsAny(task, `/\:`) || !filepath.IsLocal(task) {
		return "", "", fmt.Errorf("%s's task %q cannot name a folder", id, task)
	}
	path = filepath.Join(c.dir, "artifacts", task, string(cs.ID)+".patch")
	if err := fsutil.WriteAtomic(path, data); err != nil {
		return "", "", err
	}
	// Whether the patch is recorded yet is read inside the transaction, not
	// from cs, so that two callers at once record one artifact between them.
	art := &domain.Artifact{ID: domain.NewArtifactID(), TaskID: cs.TaskID, AgentID: cs.AgentID,
		Type: domain.ArtifactPatch, Location: path, Description: "the unified diff of " + string(cs.ID),
		Timestamp: time.Now()}
	recorded := false
	err = c.store.WithTx(ctx, func(tx *ports.Storage) error {
		cur, err := tx.ChangeSets.Get(ctx, id)
		if err != nil || cur.Patch == path {
			return err
		}
		if err := tx.Artifacts.Create(ctx, art); err != nil {
			return err
		}
		cur.Patch, cur.UpdatedAt = path, art.Timestamp
		recorded = true
		return tx.ChangeSets.Update(ctx, cur)
	})
	if err != nil {
		return "", "", fmt.Errorf("record the patch of %s: %w", id, err)
	}
	if recorded && c.publish != nil {
		c.publish(domain.Event{Type: domain.EvtArtifactRecorded, TaskID: cs.TaskID, AgentID: cs.AgentID,
			Summary: fmt.Sprintf("the patch of %s was written to %s", cs.ID, path),
			Details: map[string]string{"artifactId": string(art.ID), "type": string(art.Type),
				"location": path, "changeSet": string(cs.ID)}})
	}
	return string(data), path, nil
}

// revert reverts change set id (changes.Monitor.Revert).
func (c *changeCapture) revert(ctx context.Context, id domain.ChangeSetID, force bool) (ports.RevertReport, error) {
	if c == nil {
		return ports.RevertReport{}, errNoCapture
	}
	cs, err := c.store.ChangeSets.Get(ctx, id)
	if err != nil {
		return ports.RevertReport{}, err
	}
	return c.monitor.Revert(ctx, cs, force)
}

// LandChange lands change set id, an approved change set of a lane, in
// the workspace (ports.ChangeLander, changes.Monitor.Land).
func (c *changeCapture) LandChange(ctx context.Context, id domain.ChangeSetID) (ports.LandReport, error) {
	if c == nil {
		return ports.LandReport{}, errNoCapture
	}
	cs, err := c.store.ChangeSets.Get(ctx, id)
	if err != nil {
		return ports.LandReport{}, err
	}
	return c.monitor.Land(ctx, cs)
}

// conflicted records a revert that stopped part-way, the steps it did not
// make left in its journal for the human.
func (c *changeCapture) conflicted(cs *domain.ChangeSet, journal string, err error) {
	if c.publish == nil {
		return
	}
	d := map[string]string{"changeSet": string(cs.ID), "journal": journal, "error": err.Error()}
	var sc *changes.StepConflict
	if errors.As(err, &sc) {
		d["path"] = sc.Step.Path
	}
	c.publish(domain.Event{Type: domain.EvtChangeConflicted, TaskID: cs.TaskID, AgentID: domain.HumanAgentID,
		Summary: fmt.Sprintf("the revert of %s stopped: %v; what it did not do is in .%s/journal/%s.json",
			cs.ID, err, brand.Name, journal), Details: d})
}
