package changes

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"ritam/internal/brand"
	"ritam/internal/domain"
	"ritam/internal/fsutil"
)

// A journal is a set of file changes ritam makes in the workspace as one,
// written down before the first is made, so that a crash part-way through
// is finished at the next start rather than leaving the workspace half
// changed: a revert here, a landing from a lane later.

// The states of a journal.
const (
	// JournalPlanned is written before anything is staged.
	JournalPlanned = "planned"
	// JournalApplying has every new content staged beside its file; the
	// changes are being made.
	JournalApplying = "applying"
	// JournalDone made every change.
	JournalDone = "done"
	// JournalFailed stopped at a file that was not as expected. The steps
	// not done are left for the human, and a start does not replay it.
	JournalFailed = "failed"
	// JournalUndoing is a landing taking back the steps it made, last
	// first, after one could not be made: a landing changes the workspace
	// whole or not at all.
	JournalUndoing = "undoing"
)

// JournalStep is one file a journal changes.
type JournalStep struct {
	Path string `json:"path"` // slash-separated, relative to the workspace
	// Expect is the hash the file must have before the step is made; ""
	// means it must not exist.
	Expect string `json:"expect"`
	// Write is the hash of the content the file gets, read from the blob
	// store; "" deletes the file.
	Write string `json:"write"`
	// Mode is the permission bits a written file gets.
	Mode uint32 `json:"mode,omitempty"`
	// Was is the permission bits of the file the step expects, which a
	// landing that is undone gives it back with its content.
	Was  uint32 `json:"was,omitempty"`
	Done bool   `json:"done"`
}

// Journal is the record of one set of changes: "REVERT-CS-007" undoes a
// change set, "LAND-CS-007" lands one from its lane. Steps are in the
// order they are made, every deletion after every write, so a file a
// rename moved back exists in its old place before it goes from the new
// one.
type Journal struct {
	ID        string             `json:"id"`
	ChangeSet domain.ChangeSetID `json:"changeSet"`
	Steps     []JournalStep      `json:"steps"`
	State     string             `json:"state"`
	// Skipped are the files the plan left out, and why.
	Skipped map[string]string `json:"skipped,omitempty"`
	// LaneWas is the state a landing's lane goes back to once the landing
	// is over.
	LaneWas domain.LaneState `json:"laneWas,omitempty"`
}

// journalEvery is how many steps are made between two writes of the
// journal, which records the steps done.
const journalEvery = 50

// maxJournalBytes bounds what a journal file may hold: it sits in the
// workspace, where an agent's command can write.
const maxJournalBytes = 64 << 20

// StepConflict is a step whose file was neither as the step expects nor
// as it leaves it: someone else changed it.
type StepConflict struct {
	Step JournalStep
	// Found says what the file is now.
	Found string
}

func (c *StepConflict) Error() string {
	return fmt.Sprintf("%s is not as expected: it is %s", c.Step.Path, c.Found)
}

// journaler makes a journal's changes in a workspace. Every file is reached
// through an os.Root on the workspace, and a step whose folder is a link,
// or is not a folder, fails rather than follow it.
type journaler struct {
	dir   string // where journals are kept
	root  *os.Root
	blobs *BlobStore
}

func (j *journaler) file(id string) string { return filepath.Join(j.dir, id+".json") }

func (j *journaler) save(jn *Journal) error {
	data, err := json.MarshalIndent(jn, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(j.file(jn.ID), data)
}

func loadJournal(file string) (*Journal, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var jn Journal
	if err := json.NewDecoder(io.LimitReader(f, maxJournalBytes)).Decode(&jn); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return &jn, nil
}

// run makes jn's changes: it writes the journal, stages every content it
// writes beside its file, then makes the steps not done in order, writing
// the journal again every journalEvery steps, and at the end removes the
// staged files and the journal. A step whose file already is as the step
// leaves it is done; one whose file is as the step expects is made; any
// other stops the journal as failed with a *StepConflict. Staged files are
// removed whatever happens, as the workspace's next snapshot would take
// them for files someone added.
func (j *journaler) run(jn *Journal) (err error) {
	defer j.unstage(jn)
	fail := func(err error) error {
		jn.State = JournalFailed
		if serr := j.save(jn); serr != nil {
			return errors.Join(err, serr)
		}
		return err
	}
	if jn.State != JournalApplying {
		jn.State = JournalPlanned
		if err := j.save(jn); err != nil {
			return err
		}
	}
	if err := j.stage(jn); err != nil {
		return fail(err)
	}
	jn.State = JournalApplying
	if err := j.save(jn); err != nil {
		return err
	}
	made := 0
	for i := range jn.Steps {
		s := &jn.Steps[i]
		if s.Done {
			continue
		}
		if err := j.step(jn.ID, s); err != nil {
			return fail(err)
		}
		s.Done = true
		if made++; made%journalEvery == 0 {
			if err := j.save(jn); err != nil {
				return err
			}
		}
	}
	jn.State = JournalDone
	if err := os.Remove(j.file(jn.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		// A journal marked done is not replayed.
		return j.save(jn)
	}
	return nil
}

// step makes one step, unless its file is already as it leaves it.
func (j *journaler) step(id string, s *JournalStep) error {
	if err := safeParents(j.root, s.Path); err != nil {
		return err
	}
	st, err := stateAt(j.root, s.Path)
	if err != nil {
		return err
	}
	switch {
	case st.ends(*s):
		return nil
	case !st.holds(s.Expect):
		return &StepConflict{Step: *s, Found: st.String()}
	}
	name := filepath.FromSlash(s.Path)
	// Windows will neither replace nor remove a read-only file; the step
	// may change it, as it is what the step expects.
	if st.file && st.perm&0o200 == 0 {
		if err := j.root.Chmod(name, st.perm|0o200); err != nil {
			return err
		}
	}
	if s.Write == "" {
		return fsutil.RetryInUse(func() error { return j.root.Remove(name) })
	}
	staged := filepath.FromSlash(stagedName(s.Path, id))
	return fsutil.RetryInUse(func() error { return j.root.Rename(staged, name) })
}

// stage writes the content of every write not done beside its file, read
// from the blob store, which checks it against its hash.
func (j *journaler) stage(jn *Journal) error {
	for _, s := range jn.Steps {
		if s.Done || s.Write == "" {
			continue
		}
		if err := j.stageOne(jn.ID, s); err != nil {
			return fmt.Errorf("changes: stage %s: %w", s.Path, err)
		}
	}
	return nil
}

func (j *journaler) stageOne(id string, s JournalStep) (err error) {
	if err := safeParents(j.root, s.Path); err != nil {
		return err
	}
	if dir := path.Dir(s.Path); dir != "." {
		if err := j.root.MkdirAll(filepath.FromSlash(dir), 0o755); err != nil {
			return err
		}
	}
	staged := filepath.FromSlash(stagedName(s.Path, id))
	// A file already there, left by an attempt that stopped, or a link put
	// there to send the content elsewhere, is removed, and the new one made
	// where nothing is.
	if err := j.root.Remove(staged); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	r, err := j.blobs.Open(s.Write)
	if err != nil {
		return err
	}
	defer r.Close()
	perm := fs.FileMode(s.Mode).Perm()
	if perm == 0 {
		perm = 0o644
	}
	f, err := j.root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm|0o200)
	if err != nil {
		return err
	}
	if _, err = io.Copy(f, r); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		// Made writable to be written, and whatever the umask took off:
		// the file gets exactly the bits it had.
		err = j.root.Chmod(staged, perm)
	}
	return err
}

// unstage removes the staged files of jn's writes.
func (j *journaler) unstage(jn *Journal) {
	for _, s := range jn.Steps {
		if s.Write != "" {
			_ = j.root.Remove(filepath.FromSlash(stagedName(s.Path, jn.ID)))
		}
	}
}

// stagedName is where a journal stages a file's new content: beside it, so
// the rename that puts it in place stays on one volume.
func stagedName(rel, id string) string { return rel + "." + brand.Name + "-" + id + ".tmp" }

// fileState is what a path holds now.
type fileState struct {
	exists bool
	// file is a regular file, whose hash and permission bits are read.
	file bool
	hash string
	perm fs.FileMode
	size int64
}

// holds reports whether the path holds hash, "" being nothing at all.
func (st fileState) holds(hash string) bool {
	if hash == "" {
		return !st.exists
	}
	return st.file && st.hash == hash
}

// ends reports whether the path is already as step s leaves it: a deleted
// file gone, a written one with the content and permission bits it gets.
func (st fileState) ends(s JournalStep) bool {
	return st.holds(s.Write) && (s.Write == "" || st.perm == fs.FileMode(s.Mode).Perm())
}

func (st fileState) String() string {
	switch {
	case !st.exists:
		return "missing"
	case !st.file:
		return "not a file"
	}
	return st.hash
}

// stateAt reads what rel is now, without following a link at it.
func stateAt(root *os.Root, rel string) (fileState, error) {
	name := filepath.FromSlash(rel)
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fileState{}, nil
	}
	if err != nil {
		return fileState{}, err
	}
	if !fi.Mode().IsRegular() {
		return fileState{exists: true}, nil
	}
	f, err := root.Open(name)
	if err != nil {
		return fileState{}, err
	}
	defer f.Close()
	h, err := hashReader(f)
	if err != nil {
		return fileState{}, err
	}
	return fileState{exists: true, file: true, hash: h, perm: fi.Mode().Perm(), size: fi.Size()}, nil
}

// safeParents fails when a folder on the way to rel is a link, or is not a
// folder: os.Root follows a link inside the workspace, and a link put in
// place of a folder would send a write into .git or anywhere else in it.
// Folders that do not exist yet are fine; they are made.
func safeParents(root *os.Root, rel string) error {
	dir := path.Dir(rel)
	if dir == "." {
		return nil
	}
	parts := strings.Split(dir, "/")
	for i := range parts {
		p := strings.Join(parts[:i+1], "/")
		fi, err := root.Lstat(filepath.FromSlash(p))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode().Type() != fs.ModeDir {
			return fmt.Errorf("%s is a link, or not a folder", p)
		}
	}
	return nil
}

// writablePath reports whether a journal may change the file at rel: a
// clean path inside the workspace, outside ritam's own folder and every
// .git folder, which snapshots never look into, and on Windows without a
// colon, which names a stream of a file rather than a file.
func writablePath(rel string) bool {
	if rel == "" || path.Clean(rel) != rel || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return false
	}
	if runtime.GOOS == "windows" && strings.ContainsAny(rel, `:\`) {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if strings.EqualFold(part, brand.HiddenDir()) || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}
