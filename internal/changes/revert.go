package changes

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"ritam/internal/domain"
	"ritam/internal/fsutil"
	"ritam/internal/ports"
)

// ErrBusy refuses a revert while an agent that may write is on its turn:
// the revert and the turn would change the same files, and the turn's
// change set would hold the revert's work.
var ErrBusy = errors.New("a turn of an agent that may write is running in the workspace: " +
	"pause the task, or wait for the turn to end, and try again")

// errOff refuses what needs capture when it is off.
var errOff = errors.New("changes: change capture is off in this workspace")

// Patch is the change set's unified diff (see the function Patch), made
// from the contents the snapshots kept.
func (m *Monitor) Patch(cs *domain.ChangeSet) ([]byte, error) {
	if m == nil || !m.o.Enabled {
		return nil, errOff
	}
	if err := intact(cs); err != nil {
		return nil, err
	}
	blobs, err := m.blobStore()
	if err != nil {
		return nil, err
	}
	return Patch(cs, blobs, m.o.MaxDiffLines)
}

// intact checks that a change set's files are those its hash names: what a
// review approved, or what a revert undoes, is what was recorded.
func intact(cs *domain.ChangeSet) error {
	if domain.ChangeSetHash(cs.Files) != cs.Hash {
		return fmt.Errorf("changes: %s's files do not match its hash: its record was changed", cs.ID)
	}
	return nil
}

// Revert puts the files of cs back as they were before it, through a
// journal (journal.go), and returns what it did. A file is reverted when it
// is still as cs left it; one changed since is skipped as "changed since
// CS-n", unless force is set. A file of which no copy was kept, one
// .gitignore ignores and anything that is not a file are always skipped.
//
// It runs only while no turn of an agent that may write does (ErrBusy).
// What changed in the workspace since the last snapshot is first stored as
// an external change set, as at a turn's start; what the revert changed is
// stored after it as another, noted as the human's revert, so every change
// to the workspace stays recorded. cs is then reverted, or conflicted when
// a file was skipped or the revert stopped part-way.
func (m *Monitor) Revert(ctx context.Context, cs *domain.ChangeSet, force bool) (ports.RevertReport, error) {
	rep := ports.RevertReport{Reason: map[string]string{}}
	switch {
	case m == nil || !m.o.Enabled:
		return rep, errOff
	case !sameFolder(cs.Root, m.o.Root):
		return rep, fmt.Errorf("changes: %s was recorded in %s, not in this workspace", cs.ID, cs.Root)
	case cs.State == domain.ChangeReverted:
		return rep, fmt.Errorf("changes: %s was already reverted", cs.ID)
	}
	if err := intact(cs); err != nil {
		return rep, err
	}
	release, err := m.exclusive()
	if err != nil {
		return rep, err
	}
	defer release()
	root, err := os.OpenRoot(m.o.Root)
	if err != nil {
		return rep, err
	}
	defer root.Close()
	blobs, err := m.blobStore()
	if err != nil {
		return rep, err
	}
	opts, before, err := m.look(ctx, cs.TaskID)
	if err != nil {
		return rep, err
	}
	m.mu.Lock()
	m.last, m.fromDisk = before, false
	// Saved before anything changes, so a crash part-way leaves the
	// snapshot the revert started from, and the next start stores what
	// the revert changed (Recover).
	err = m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		return rep, fmt.Errorf("changes: save the snapshot before the revert: %w", err)
	}

	jn := planRevert(cs)
	var steps []JournalStep
	for _, s := range jn.Steps {
		st, err := stateAt(root, s.Path)
		switch {
		case err != nil:
			jn.Skipped[s.Path] = "cannot be read: " + err.Error()
		case st.ends(s):
			// Already as it was before the change: nothing to do.
			done(&rep, s)
		case st.holds(s.Expect):
			steps = append(steps, s)
		case !force:
			jn.Skipped[s.Path] = "changed since " + string(cs.ID)
		case st.exists && !st.file:
			jn.Skipped[s.Path] = "not a file now"
		default:
			// Forced: whatever the file holds now is what the step expects.
			s.Expect = st.hash
			steps = append(steps, s)
		}
	}
	jn.Steps = steps
	var runErr error
	if len(steps) > 0 {
		j := &journaler{dir: m.o.JournalDir, root: root, blobs: blobs}
		runErr = j.run(jn)
		for _, s := range jn.Steps {
			if s.Done {
				done(&rep, s)
			}
		}
	}
	for p, why := range jn.Skipped {
		rep.Skipped = append(rep.Skipped, p)
		rep.Reason[p] = why
	}
	slices.Sort(rep.Skipped)
	slices.Sort(rep.Restored)
	slices.Sort(rep.Removed)

	m.recordRevert(ctx, cs, opts, before)
	return rep, m.settle(ctx, cs, jn.ID, rep, runErr)
}

// done counts a step made, or found already made, in the report.
func done(rep *ports.RevertReport, s JournalStep) {
	if s.Write == "" {
		rep.Removed = append(rep.Removed, s.Path)
	} else {
		rep.Restored = append(rep.Restored, s.Path)
	}
}

// recordRevert stores what the revert of cs changed as an external change
// set, from the snapshot before it, and makes the snapshot after it the
// last. When that cannot be done the last snapshot stays the one before,
// and the next turn's start stores the revert's changes, noted.
func (m *Monitor) recordRevert(ctx context.Context, cs *domain.ChangeSet, opts ScanOptions, before *Manifest) {
	note := "the human's revert of " + string(cs.ID)
	so := opts
	so.Prev, so.RulesOf = before, before
	after, err := Scan(ctx, m.o.Root, so)
	if err == nil {
		if files := Compare(before, after); len(files) > 0 {
			set := m.newChangeSet(cs.TaskID, "", "", files, note, before)
			if err = m.store(ctx, set); err == nil {
				m.captured(set)
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.o.Log.Warn("record what a revert changed", "taskId", string(cs.TaskID), "error", err)
		m.note = "includes " + note
		return
	}
	m.last, m.fromDisk = after, false
	if err := m.saveLocked(); err != nil {
		m.o.Log.Warn("save the snapshot after a revert", "taskId", string(cs.TaskID), "error", err)
	}
}

// settle moves cs on after a revert: reverted when every file was put back,
// conflicted when some were and others were skipped or the journal
// stopped, unchanged when nothing was. The hooks are told.
func (m *Monitor) settle(ctx context.Context, cs *domain.ChangeSet, journal string, rep ports.RevertReport, runErr error) error {
	state := cs.State
	switch {
	case runErr == nil && len(rep.Skipped) == 0:
		state = domain.ChangeReverted
	case runErr != nil || rep.Reverted() > 0:
		state = domain.ChangeConflicted
	}
	var err error
	if state != cs.State {
		var now *domain.ChangeSet
		if now, err = m.setState(ctx, cs.ID, state); err == nil {
			*cs = *now
		}
	}
	if runErr != nil && m.o.OnConflict != nil {
		m.o.OnConflict(cs.Clone(), journal, runErr)
	}
	if rep.Reverted() > 0 && m.o.OnReverted != nil {
		m.o.OnReverted(cs.Clone(), rep)
	}
	if runErr != nil {
		return fmt.Errorf("changes: the revert of %s stopped: %w", cs.ID, runErr)
	}
	if err != nil {
		return fmt.Errorf("changes: record the revert of %s: %w", cs.ID, err)
	}
	return nil
}

// setState writes a change set's new state, reading it again when another
// writer moved it on between the read and the write.
func (m *Monitor) setState(ctx context.Context, id domain.ChangeSetID, state domain.ChangeState) (*domain.ChangeSet, error) {
	for try := 0; ; try++ {
		cs, err := m.o.Store.ChangeSets.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		cs.State, cs.UpdatedAt = state, time.Now()
		err = m.o.Store.ChangeSets.Update(ctx, cs)
		if !errors.Is(err, ports.ErrConflict) || try == 2 {
			return cs, err
		}
	}
}

// exclusive takes the writer lock for a revert, at once or not at all: a
// turn holding it, or starting, or running without it (SerializeWriters
// off), is ErrBusy.
func (m *Monitor) exclusive() (release func(), err error) {
	select {
	case m.lock <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	m.mu.Lock()
	busy := len(m.open) > 0
	m.mu.Unlock()
	if busy {
		<-m.lock
		return nil, ErrBusy
	}
	return func() { <-m.lock }, nil
}

// planRevert is the journal that undoes cs's files, before it is checked
// against the workspace: an added file is deleted, a modified or deleted
// one written back from its copy, a renamed one moved back. The writes
// come first, the deletions after them.
func planRevert(cs *domain.ChangeSet) *Journal {
	jn := &Journal{ID: revertJournal(cs.ID), ChangeSet: cs.ID, Skipped: map[string]string{}}
	var writes, deletes []JournalStep
	for _, f := range cs.Files {
		switch {
		case f.Ignored:
			jn.Skipped[f.Path] = ".gitignore ignores it: no copy kept"
			continue
		case f.TooLarge:
			jn.Skipped[f.Path] = "no copy kept"
			continue
		case !plain(f.OldMode, f.Op == domain.FileAdded) || !plain(f.NewMode, f.Op == domain.FileDeleted):
			jn.Skipped[f.Path] = "not a file"
			continue
		case !writablePath(f.Path) || f.Op == domain.FileRenamed && !writablePath(f.OldPath):
			jn.Skipped[f.Path] = "not a path ritam writes to"
			continue
		}
		back := JournalStep{Path: f.Path, Expect: "", Write: f.OldHash, Mode: uint32(fs.FileMode(f.OldMode).Perm())}
		gone := JournalStep{Path: f.Path, Expect: f.NewHash, Write: ""}
		switch f.Op {
		case domain.FileAdded:
			deletes = append(deletes, gone)
		case domain.FileDeleted:
			writes = append(writes, back)
		case domain.FileModified:
			back.Expect = f.NewHash
			writes = append(writes, back)
		case domain.FileRenamed:
			back.Path = f.OldPath
			writes = append(writes, back)
			deletes = append(deletes, gone)
		}
	}
	jn.Steps = append(writes, deletes...)
	return jn
}

func revertJournal(id domain.ChangeSetID) string { return "REVERT-" + string(id) }

// matchesRevert checks a journal read back from the workspace, where an
// agent can write, against the change set it says it reverts: each step
// must be one planRevert makes of it, or a forced form of one (any
// Expect). A journal that does not is not replayed, so a forged one cannot
// have ritam write anything but what a revert of a recorded change would.
func matchesRevert(jn *Journal, cs *domain.ChangeSet) error {
	if jn.ID != revertJournal(cs.ID) || jn.ChangeSet != cs.ID {
		return fmt.Errorf("journal %s is not a revert of %s", jn.ID, cs.ID)
	}
	if err := intact(cs); err != nil {
		return err
	}
	type key struct {
		path, write string
		mode        uint32
	}
	allowed := map[key]bool{}
	for _, s := range planRevert(cs).Steps {
		allowed[key{s.Path, s.Write, s.Mode}] = true
	}
	for _, s := range jn.Steps {
		if !allowed[key{s.Path, s.Write, s.Mode}] {
			return fmt.Errorf("journal %s changes %s in a way a revert of %s does not", jn.ID, s.Path, cs.ID)
		}
	}
	return nil
}

// journals lists the journal files a stop may have left.
func (m *Monitor) journals() []string {
	if m.o.JournalDir == "" {
		return nil
	}
	files, err := filepath.Glob(filepath.Join(m.o.JournalDir, "*.json"))
	if err != nil {
		return nil
	}
	return files
}

// replay finishes a revert a stop interrupted, the lock held, and returns
// its change set, or nil when there was nothing to finish. A journal that
// failed is left for the human; one that is not a revert of a recorded
// change set (matchesRevert) is set aside, unread.
func (m *Monitor) replay(ctx context.Context, file string) *domain.ChangeSet {
	jn, err := loadJournal(file)
	if err != nil {
		m.setAside(file, err)
		return nil
	}
	switch jn.State {
	case JournalDone:
		_ = os.Remove(file)
		return nil
	case JournalFailed:
		m.o.Log.Warn("a revert stopped at a file someone changed; the steps it did not make are in its journal",
			"changeSet", string(jn.ChangeSet), "journal", file)
		return nil
	}
	cs, err := m.o.Store.ChangeSets.Get(ctx, jn.ChangeSet)
	if err == nil {
		err = matchesRevert(jn, cs)
	}
	if err != nil {
		m.setAside(file, err)
		return nil
	}
	root, err := os.OpenRoot(m.o.Root)
	if err != nil {
		m.o.Log.Warn("finish an interrupted revert", "changeSet", string(cs.ID), "error", err)
		return nil
	}
	defer root.Close()
	blobs, err := m.blobStore()
	if err != nil {
		m.o.Log.Warn("finish an interrupted revert", "changeSet", string(cs.ID), "error", err)
		return nil
	}
	j := &journaler{dir: m.o.JournalDir, root: root, blobs: blobs}
	runErr := j.run(jn)
	rep := ports.RevertReport{Reason: map[string]string{}}
	for _, s := range jn.Steps {
		if s.Done {
			done(&rep, s)
		}
	}
	for p, why := range jn.Skipped {
		rep.Skipped = append(rep.Skipped, p)
		rep.Reason[p] = why
	}
	slices.Sort(rep.Skipped)
	if err := m.settle(ctx, cs, jn.ID, rep, runErr); err != nil {
		m.o.Log.Warn("finish an interrupted revert", "changeSet", string(cs.ID), "error", err)
	}
	return cs
}

// setAside moves a journal ritam will not replay out of the way, kept for
// the human to look at.
func (m *Monitor) setAside(file string, why error) {
	aside, err := fsutil.SetAside(file)
	if err != nil {
		aside = file
	}
	m.o.Log.Warn("a revert journal that does not match its change set was not replayed", "journal", aside, "error", why)
}

// sameFolder reports whether two absolute paths name one folder: equal
// once cleaned, and on Windows whatever their case.
func sameFolder(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
