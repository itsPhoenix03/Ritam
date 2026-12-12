package app

import (
	"context"
	"path/filepath"

	"ritam/internal/agents/core"
	"ritam/internal/brand"
	"ritam/internal/changes"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// changeCapture is the workspace's change monitor. A nil one records
// nothing.
type changeCapture struct {
	monitor *changes.Monitor
	// announce is told of the change sets no turn reports: those made
	// between turns, and those an interrupted turn left. Build sets it once
	// the orchestrator exists, before any turn runs.
	announce func(*domain.ChangeSet)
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
	c := &changeCapture{}
	c.monitor = changes.NewMonitor(changes.MonitorOptions{
		Root:             ws.Root,
		Enabled:          true,
		SerializeWriters: cfg.Changes.SerializeWriters,
		Scan: changes.ScanOptions{
			Exclude:          cfg.Changes.Exclude,
			RespectGitignore: cfg.Changes.RespectGitignore,
			MaxFileBytes:     cfg.Changes.MaxFileBytes,
		},
		Agents:   team,
		BlobDir:  filepath.Join(dir, "blobs"),
		Store:    store,
		StateDir: filepath.Join(dir, "changes"),
		OnCaptured: func(cs *domain.ChangeSet) {
			if c.announce != nil {
				c.announce(cs)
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
