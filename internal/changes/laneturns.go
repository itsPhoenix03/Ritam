package changes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"ritam/internal/brand"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// inboxFolder is where, inside a lane's own .ritam folder, the files its
// agent is given to read are copied: <lane>/.ritam/inbox/<task>/. Lane
// snapshots leave .ritam out, so nothing there is ever part of a change.
const inboxFolder = "inbox"

var _ ports.LaneProvider = (*LaneManager)(nil)

// LaneFor places agent's turn on task (ports.LaneProvider). With lanes off
// every turn runs in the workspace. A lane the agent has is its folder for
// the task's life: a turn that does not write runs there too. A lane a
// change is landing from, or whose change has landed, takes no more
// writing turns. A lane whose folder is gone is made again for a writing
// turn, since its work went with the folder, and refuses any other. With
// no lane, one is made only for a turn that writes (wants).
func (m *LaneManager) LaneFor(ctx context.Context, task domain.TaskID, agent domain.AgentID, wants bool) (string, error) {
	if !m.o.Enabled {
		return "", nil
	}
	l, err := m.o.Store.Lanes.Get(ctx, task, agent)
	switch {
	case errors.Is(err, ports.ErrNotFound):
		l = nil
	case err != nil:
		return "", fmt.Errorf("changes: lane %s/%s: %w", task, agent, err)
	}
	if l == nil || l.State == domain.LaneRemoved {
		if !wants {
			return "", nil
		}
		return m.make(ctx, task, agent)
	}
	if wants && (l.State == domain.LaneLanding || l.State == domain.LaneFinished) {
		return "", fmt.Errorf("changes: lane %s/%s is %s, so its agent may not change it any more", task, agent, l.State)
	}
	dir, err := m.present(l)
	if errors.Is(err, fs.ErrNotExist) && wants {
		m.o.Log.Warn("a lane's folder is gone; a new lane is made in its place", "taskId", string(task),
			"agentId", string(agent), "path", dir)
		if err := m.remove(ctx, task, agent, "its folder was gone"); err != nil {
			return "", err
		}
		return m.make(ctx, task, agent)
	}
	return dir, err
}

// make makes agent's lane on task and returns its folder.
func (m *LaneManager) make(ctx context.Context, task domain.TaskID, agent domain.AgentID) (string, error) {
	l, err := m.Create(ctx, task, agent)
	if err != nil {
		return "", err
	}
	return l.Path, nil
}

// present returns the folder of l, a lane recorded and not removed, after
// checking that it is a folder at its place under .ritam/lanes, not a
// link: the record is the database's, and the folder is where an agent's
// CLI will run and write. A folder that is gone is an error wrapping
// fs.ErrNotExist.
func (m *LaneManager) present(l *domain.Lane) (string, error) {
	if err := checkLaneNames(l.TaskID, l.AgentID); err != nil {
		return "", err
	}
	dir, _ := lanePaths(l.TaskID, l.AgentID)
	want := filepath.Join(m.lanesPath(), dir)
	if !sameFolder(l.Path, want) {
		return "", fmt.Errorf("changes: lane %s/%s is recorded at %s, which is not its place %s", l.TaskID,
			l.AgentID, l.Path, want)
	}
	lanes, err := m.openLanes(false)
	if err != nil {
		return want, fmt.Errorf("changes: lane %s/%s: %w", l.TaskID, l.AgentID, err)
	}
	defer lanes.Close()
	fi, err := lanes.Lstat(dir)
	if err != nil {
		return want, fmt.Errorf("changes: lane %s/%s: its folder: %w", l.TaskID, l.AgentID, err)
	}
	if fi.Mode().Type() != fs.ModeDir {
		return want, fmt.Errorf("changes: lane %s/%s: %s is not a folder (%s), and a link is never followed",
			l.TaskID, l.AgentID, want, fi.Mode().Type())
	}
	return want, nil
}

// Mirror copies file into agent's lane on task (ports.LaneProvider), for
// an agent whose reads are held to its lane. Only a file among the task's
// artifacts, under the workspace's .ritam/artifacts/<task>/, is copied, to
// the same place under <lane>/.ritam/inbox/<task>/: nothing else of
// ritam's own is handed to an agent this way. Each folder on the way into
// the lane is checked to be one, never a link, as the agent may have put
// one there.
func (m *LaneManager) Mirror(ctx context.Context, task domain.TaskID, agent domain.AgentID, file string) (string, error) {
	if !m.o.Enabled {
		return file, nil
	}
	if err := checkLaneNames(task, agent); err != nil {
		return "", err
	}
	l, err := m.o.Store.Lanes.Get(ctx, task, agent)
	if errors.Is(err, ports.ErrNotFound) || err == nil && l.State == domain.LaneRemoved {
		return file, nil
	}
	if err != nil {
		return "", fmt.Errorf("changes: lane %s/%s: %w", task, agent, err)
	}
	laneDir, err := m.present(l)
	if err != nil {
		return "", err
	}
	from := filepath.Join(m.root, brand.HiddenDir(), "artifacts", string(task))
	rel, err := filepath.Rel(from, file)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("changes: lane %s/%s: %s is not among the task's artifacts, the only files mirrored "+
			"into a lane", task, agent, file)
	}
	data, err := readArtifact(from, rel)
	if err != nil {
		return "", fmt.Errorf("changes: lane %s/%s: mirror %s: %w", task, agent, file, err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	parts := []string{string(task), string(agent), brand.HiddenDir(), inboxFolder, string(task)}
	parts = append(parts, strings.Split(filepath.Dir(rel), string(filepath.Separator))...)
	if err := m.writeInLane(parts, filepath.Base(rel), data); err != nil {
		return "", fmt.Errorf("changes: lane %s/%s: mirror %s: %w", task, agent, file, err)
	}
	return filepath.Join(laneDir, brand.HiddenDir(), inboxFolder, string(task), rel), nil
}

// readArtifact reads the regular file rel below the folder from, through
// an os.Root, so that no link leads the read outside it.
func readArtifact(from, rel string) ([]byte, error) {
	root, err := os.OpenRoot(from)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", rel)
	}
	return io.ReadAll(f)
}

// writeInLane writes data as name in the folder the parts name below
// .ritam/lanes, making each folder that is missing and refusing one that
// is a link (openFolderIn). The file is written beside its place and
// renamed into it, so a reader never sees half of it.
func (m *LaneManager) writeInLane(parts []string, name string, data []byte) error {
	dir, err := m.openLanes(false)
	if err != nil {
		return err
	}
	for _, p := range parts {
		if p == "." || p == "" {
			continue
		}
		next, err := openFolderIn(dir, p, true)
		_ = dir.Close()
		if err != nil {
			return err
		}
		dir = next
	}
	defer dir.Close()
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	tmp := "." + name + ".tmp-" + hex.EncodeToString(nonce[:])
	if err := dir.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := dir.Rename(tmp, name); err != nil {
		_ = dir.Remove(tmp)
		return err
	}
	return nil
}
