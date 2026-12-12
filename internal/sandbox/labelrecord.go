package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"ritam/internal/brand"
	"ritam/internal/fsutil"
)

// A backend that confines writes with integrity labels (windows-lowil)
// changes the labels of folders in the user's workspace. Every label it
// sets is written down first, with the label the path had before, in a
// record in the workspace's hidden folder: labels-<task>-<agent>.json in
// <workspace>/.ritam/sandbox. A crash between the two leaves a record that
// names a label never set, which putting back does no harm; the other
// order could leave a label nobody knows to undo, and every other
// low-integrity process on the machine could write there for good.
//
// A record belongs to one task's agent, and holds one entry per path. Each
// command's wrapper prepares the sandbox again, in a process of its own
// that never releases it; preparing adds only paths the record lacks, so
// the record does not grow with every command, and the release at the
// task's end undoes the whole record, whichever process prepared what.
//
// Two records may label the same folder: two agents whose write root is
// the whole workspace, or two tasks sharing a folder. A label is put back
// only with the last entry for its path, and every entry for a path
// records the label the first one found, never one a sandbox set. All of
// it happens under a lock on the record folder, so processes cannot
// interleave.

// What a label entry set on its path.
const (
	// setLow lets the sandbox write the path and everything below it.
	setLow = "low"
	// setLowBelow lets the sandbox write what is below the folder but not
	// add, remove or rename the folder's own entries: the folders above a
	// path kept read-only get it, since a low-integrity process may delete
	// or rename whatever is in a folder it may write, even a file it may
	// not write.
	setLowBelow = "low-below"
	// setMedium keeps the path, and what is below it, read-only.
	setMedium = "medium"
)

// labelRecordVersion is the only record shape this build reads.
const labelRecordVersion = 1

// labelLockWait bounds the wait for another process preparing or cleaning
// up sandboxes in the same workspace.
const labelLockWait = 30 * time.Second

// labelRecord is one task's agent's record of the labels its sandboxes set
// and the folders made for them.
type labelRecord struct {
	Version   int          `json:"v"`
	Task      string       `json:"task"`
	Agent     string       `json:"agent"`
	Workspace string       `json:"workspace"`
	Labels    []labelEntry `json:"labels"`
	Made      []madeFolder `json:"made"`
}

// labelEntry is one label one preparation set.
type labelEntry struct {
	Path string `json:"path"`
	// Before is the path's own label before any sandbox labelled it, as
	// SDDL; "" when it had none of its own and took its parent's.
	Before string `json:"before"`
	// Set is setLow, setLowBelow or setMedium.
	Set string `json:"set"`
	// By is the preparation that set it: a preparation that fails part way
	// undoes its own entries and no others.
	By string `json:"by"`
}

// madeFolder is a folder a preparation made, the private temp and home
// folders among them.
type madeFolder struct {
	Path string `json:"path"`
	By   string `json:"by"`
}

// labelDir is the folder of a workspace's label records.
func labelDir(workspace string) string {
	return filepath.Join(workspace, brand.HiddenDir(), "sandbox")
}

// recordPart is what a task or agent id may be to name a record file: an
// agent's name has this form, and a task's id is narrower still.
var recordPart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// labelRecordName is the file name of task's agent's record.
func labelRecordName(task, agent string) (string, error) {
	if !recordPart.MatchString(task) || !recordPart.MatchString(agent) {
		return "", fmt.Errorf("sandbox: the task %q or agent %q cannot name a record of labels", task, agent)
	}
	return "labels-" + task + "-" + agent + ".json", nil
}

// newPreparationID names one preparation in the records.
func newPreparationID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// labelStore is a workspace's folder of label records.
type labelStore struct{ dir string }

// lock takes the folder's lock, held across processes. The folder is
// written by ritam alone: through a link, the lock and the records would
// be written wherever it points.
func (s labelStore) lock() (unlock func(), err error) {
	own := func() error {
		info, err := os.Lstat(s.dir)
		if err == nil && (isLink(info) || !info.IsDir()) {
			return fmt.Errorf("sandbox: the record folder %s is not a folder of its own", s.dir)
		}
		return err
	}
	if err := own(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("sandbox: make %s: %w", s.dir, err)
	}
	if err := own(); err != nil {
		return nil, err
	}
	unlock, err = fsutil.Lock(filepath.Join(s.dir, "labels.lock"), labelLockWait)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	return unlock, nil
}

// read reads every record in the folder, by file name; bad holds the ones
// that could not be read, and why.
func (s labelStore) read() (recs map[string]*labelRecord, bad map[string]error, err error) {
	recs, bad = map[string]*labelRecord{}, map[string]error{}
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return recs, bad, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: read %s: %w", s.dir, err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "labels-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		var r labelRecord
		data, err := os.ReadFile(filepath.Join(s.dir, name))
		if err == nil {
			err = json.Unmarshal(data, &r)
		}
		if err == nil && r.Version != labelRecordVersion {
			err = fmt.Errorf("record version %d, this build reads %d", r.Version, labelRecordVersion)
		}
		if err == nil {
			// A record whose name is not its own task's and agent's could
			// be read for the wrong sandbox.
			if want, nerr := labelRecordName(r.Task, r.Agent); nerr != nil || want != name {
				err = fmt.Errorf("it is not the record of %s/%s", r.Task, r.Agent)
			}
		}
		if err == nil {
			err = r.check(filepath.Dir(filepath.Dir(s.dir)))
		}
		if err != nil {
			bad[name] = err
			continue
		}
		recs[name] = &r
	}
	return recs, bad, nil
}

// check refuses a record that names anything outside the workspace whose
// folder holds it. Ritam alone writes the records, in a folder no sandbox
// may write; but whatever else can write the workspace could put one
// there, and undoing it would set labels, and remove folders, wherever it
// says.
func (r *labelRecord) check(ws string) error {
	if !filepath.IsAbs(r.Workspace) || filepath.Clean(r.Workspace) != r.Workspace {
		return fmt.Errorf("its workspace %q is not an absolute, clean path", r.Workspace)
	}
	same, err := sameFolder(r.Workspace, ws)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("it is the record of another workspace, %s", r.Workspace)
	}
	inside := func(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p && within(r.Workspace, p) }
	for _, e := range r.Labels {
		if e.Set != setLow && e.Set != setLowBelow && e.Set != setMedium {
			return fmt.Errorf("it sets %q on %s, which is no label this build sets", e.Set, e.Path)
		}
		if _, err := ownLabelOf(e.Before); err != nil {
			return fmt.Errorf("the label %s had before cannot be read: %w", e.Path, err)
		}
		if !inside(e.Path) {
			return fmt.Errorf("it labels %q, which is not in its workspace", e.Path)
		}
	}
	// A folder made for a sandbox is below the workspace, never the
	// workspace itself.
	for _, m := range r.Made {
		if !inside(m.Path) || samePath(m.Path, r.Workspace) {
			return fmt.Errorf("it made %q, which is not inside its workspace", m.Path)
		}
	}
	return nil
}

// sameFolder reports whether a and b are the same folder, either written
// alike or leading to the same place.
func sameFolder(a, b string) (bool, error) {
	af, err := pathForms(a)
	if err != nil {
		return false, err
	}
	bf, err := pathForms(b)
	if err != nil {
		return false, err
	}
	for _, x := range af {
		if slices.ContainsFunc(bf, func(y string) bool { return samePath(x, y) }) {
			return true, nil
		}
	}
	return false, nil
}

// linkFree checks that path, and every folder between it and the
// workspace ws, is no link. A command may replace a folder in its write
// root with a link to anywhere, which it can then not write through; a
// label put back, or a folder removed, through that link would change
// what it leads to for the command. A path that is gone wraps
// fs.ErrNotExist.
func linkFree(ws, path string) error {
	if !within(ws, path) {
		return fmt.Errorf("sandbox: %s is not inside the workspace %s", path, ws)
	}
	for a := path; !samePath(a, ws); a = filepath.Dir(a) {
		info, err := os.Lstat(a)
		if err != nil {
			return fmt.Errorf("sandbox: check %s: %w", a, err)
		}
		if isLink(info) {
			return fmt.Errorf("sandbox: %s is now a link, so nothing is changed through it", a)
		}
		if filepath.Dir(a) == a {
			break
		}
	}
	return nil
}

// write saves a record, or removes it once it holds nothing.
func (s labelStore) write(name string, r *labelRecord) error {
	path := filepath.Join(s.dir, name)
	if len(r.Labels) == 0 && len(r.Made) == 0 {
		err := fsutil.RetryInUse(func() error { return os.Remove(path) })
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("sandbox: remove %s: %w", path, err)
		}
		return nil
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.WriteAtomic(path, data); err != nil {
		return fmt.Errorf("sandbox: write %s: %w", path, err)
	}
	return nil
}

// samePath reports whether two clean paths name the same file, as the
// platform compares names.
func samePath(a, b string) bool { return fold(a) == fold(b) }

// recorded finds an entry for path in any record.
func recorded(recs map[string]*labelRecord, path string) (labelEntry, bool) {
	for _, r := range recs {
		for _, e := range r.Labels {
			if samePath(e.Path, path) {
				return e, true
			}
		}
	}
	return labelEntry{}, false
}

// held reports whether any record still holds an entry for path.
func held(recs map[string]*labelRecord, path string) bool {
	_, ok := recorded(recs, path)
	return ok
}

// release puts back the labels of rec's entries that pick chooses, the
// last set first, and removes the folders made that drop chooses. recs is
// every record, rec among them. A label another entry still holds stays as
// it is, for that sandbox; it is put back with the last entry. Once the
// labels are back, what is below each folder that was low is cleared of
// low labels of its own: a low-integrity process labels low what it makes,
// and may label its own files explicitly, and those would stay writable to
// any other low-integrity process. An entry whose label could not be put
// back, and a folder that could not be removed, stay in rec for the next
// cleanup to try again. The caller holds the lock, and writes rec.
func release(recs map[string]*labelRecord, rec *labelRecord, pick func(labelEntry) bool,
	drop func(madeFolder) bool) (restored int, removed []string, err error) {
	var gone, kept []labelEntry
	for _, e := range rec.Labels {
		if pick(e) {
			gone = append(gone, e)
		} else {
			kept = append(kept, e)
		}
	}
	rec.Labels = kept
	var errs []error
	var lowRoots []string
	for i := len(gone) - 1; i >= 0; i-- {
		e := gone[i]
		if held(recs, e.Path) {
			continue
		}
		if err := linkFree(rec.Workspace, e.Path); errors.Is(err, fs.ErrNotExist) {
			restored++ // gone, and its label with it
			continue
		} else if err != nil {
			errs = append(errs, err)
			rec.Labels = append(rec.Labels, e)
			continue
		}
		if err := putBackLabel(e.Path, e.Before); err != nil {
			errs = append(errs, err)
			rec.Labels = append(rec.Labels, e)
			continue
		}
		restored++
		if e.Set != setMedium {
			lowRoots = append(lowRoots, e.Path)
		}
	}
	// What is below a folder is cleared once, from the outermost folder,
	// leaving alone the paths an entry named (each has the label it had
	// before) and everything below a path an entry still holds.
	sort.Slice(lowRoots, func(i, j int) bool { return len(lowRoots[i]) < len(lowRoots[j]) })
	var walked []string
	for _, root := range lowRoots {
		if slices.ContainsFunc(walked, func(w string) bool { return within(w, root) }) {
			continue
		}
		walked = append(walked, root)
		keep := func(p string) (self, tree bool) {
			if held(recs, p) {
				return true, true
			}
			return slices.ContainsFunc(gone, func(e labelEntry) bool { return samePath(e.Path, p) }), false
		}
		if err := clearLowLabels(root, keep); err != nil {
			errs = append(errs, err)
		}
	}

	var keptMade []madeFolder
	for i := len(rec.Made) - 1; i >= 0; i-- {
		m := rec.Made[i]
		// A folder that holds a path a label entry still needs stays.
		inUse := false
		for _, r := range recs {
			inUse = inUse || slices.ContainsFunc(r.Labels, func(e labelEntry) bool { return within(m.Path, e.Path) })
		}
		if !drop(m) || inUse {
			keptMade = append(keptMade, m)
			continue
		}
		if err := linkFree(rec.Workspace, m.Path); errors.Is(err, fs.ErrNotExist) {
			continue // gone already
		} else if err != nil {
			errs = append(errs, err)
			keptMade = append(keptMade, m)
			continue
		}
		if err := fsutil.RetryInUse(func() error { return os.RemoveAll(m.Path) }); err != nil {
			errs = append(errs, fmt.Errorf("sandbox: remove %s: %w", m.Path, err))
			keptMade = append(keptMade, m)
			continue
		}
		removed = append(removed, m.Path)
	}
	slices.Reverse(keptMade)
	rec.Made = keptMade
	return restored, removed, errors.Join(errs...)
}

// releaseRecord undoes the record name at its task's end: every label in
// it, whichever preparation recorded it, and every folder made for it.
func releaseRecord(store labelStore, name string) error {
	unlock, err := store.lock()
	if err != nil {
		return err
	}
	defer unlock()
	// A record that cannot be read is another sandbox's, which this one
	// cannot know about; its own entries are still undone.
	recs, _, err := store.read()
	if err != nil {
		return err
	}
	rec, ok := recs[name]
	if !ok {
		return nil
	}
	_, _, err = release(recs, rec, func(labelEntry) bool { return true }, func(madeFolder) bool { return true })
	return errors.Join(err, store.write(name, rec))
}

// CleanupReport is what Cleanup did with one record.
type CleanupReport struct {
	// Record is the record's file.
	Record      string
	Task, Agent string
	// Restored counts the labels put back.
	Restored int
	// Removed are the folders made for the sandbox, removed because its
	// task is over; Kept are the ones kept because it is not.
	Removed, Kept []string
	// Err is what could not be undone. The record keeps it, so the next
	// cleanup tries again.
	Err error
}

// Cleanup undoes what sandboxes left in the workspace, for every task or
// only task: it puts back every label recorded there, and removes the
// folders made for a sandbox whose task finished reports is over. The
// folders of a task that is not over are kept, and recorded still, for a
// later cleanup. It is for when no sandbox runs in the workspace: after a
// crash, or once ritam is closed. A record that cannot be read is left as
// it is, and reported.
func Cleanup(workspace, task string, finished func(task string) bool) ([]CleanupReport, error) {
	store := labelStore{dir: labelDir(workspace)}
	if _, err := os.Lstat(store.dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	unlock, err := store.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	recs, bad, err := store.read()
	if err != nil {
		return nil, err
	}
	var out []CleanupReport
	for _, name := range sortedKeys(recs) {
		rec := recs[name]
		if task != "" && rec.Task != task {
			continue
		}
		over := finished(rec.Task)
		restored, removed, err := release(recs, rec, func(labelEntry) bool { return true },
			func(madeFolder) bool { return over })
		r := CleanupReport{Record: filepath.Join(store.dir, name), Task: rec.Task, Agent: rec.Agent,
			Restored: restored, Removed: removed, Err: err}
		for _, m := range rec.Made {
			r.Kept = append(r.Kept, m.Path)
		}
		if err := store.write(name, rec); err != nil {
			r.Err = errors.Join(r.Err, err)
		}
		out = append(out, r)
	}
	for _, name := range sortedKeys(bad) {
		out = append(out, CleanupReport{Record: filepath.Join(store.dir, name),
			Err: fmt.Errorf("it cannot be read, so it was left as it is: %w", bad[name])})
	}
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// A path's label is read and written as SDDL for the label part of its
// security descriptor: "S:" and its flags, then one "(ML;flags;rights;;;
// level)" entry per label. Windows adds the parent's inheritable label to
// a child as an entry flagged ID. Only the entries without it are the
// path's own; the others come back by themselves once the parent's label
// is back.

// labelEntries splits a label SDDL into its entries, each in parentheses.
func labelEntries(sddl string) ([]string, error) {
	if sddl == "" {
		return nil, nil
	}
	rest, ok := strings.CutPrefix(sddl, "S:")
	if !ok {
		return nil, fmt.Errorf("sandbox: %q is not a label", sddl)
	}
	i := strings.IndexByte(rest, '(')
	if i < 0 {
		return nil, nil // flags only: no label at all
	}
	rest = rest[i:]
	var out []string
	for rest != "" {
		j := strings.IndexByte(rest, ')')
		if rest[0] != '(' || j < 0 {
			return nil, fmt.Errorf("sandbox: cannot read the label %q", sddl)
		}
		out = append(out, rest[:j+1])
		rest = rest[j+1:]
	}
	return out, nil
}

// labelFields are an entry's six fields: type, flags, rights, two object
// types and the level. Anything but a mandatory label is refused: only
// labels were asked for, so anything else is not understood.
func labelFields(entry string) ([]string, error) {
	f := strings.Split(strings.TrimSuffix(strings.TrimPrefix(entry, "("), ")"), ";")
	if len(f) != 6 || f[0] != "ML" {
		return nil, fmt.Errorf("sandbox: %q is not a mandatory label", entry)
	}
	return f, nil
}

// inheritedEntry reports whether an entry's flags, two letters each, say
// it came from the parent (ID).
func inheritedEntry(flags string) bool {
	for k := 0; k+2 <= len(flags); k += 2 {
		if flags[k:k+2] == "ID" {
			return true
		}
	}
	return false
}

// ownLabelOf keeps the entries of a label SDDL that are the path's own,
// as SDDL; "" when there are none.
func ownLabelOf(sddl string) (string, error) {
	entries, err := labelEntries(sddl)
	if err != nil {
		return "", err
	}
	var own []string
	for _, e := range entries {
		f, err := labelFields(e)
		if err != nil {
			return "", err
		}
		if !inheritedEntry(f[1]) {
			own = append(own, e)
		}
	}
	if len(own) == 0 {
		return "", nil
	}
	return "S:" + strings.Join(own, ""), nil
}

// lowLevel reports whether a label's level is below medium: low (LW), or
// any level under medium's RID written as a SID, untrusted among them.
func lowLevel(level string) bool {
	if level == "LW" {
		return true
	}
	rid, ok := strings.CutPrefix(level, "S-1-16-")
	if !ok {
		return false
	}
	n, err := strconv.ParseUint(rid, 10, 32)
	return err == nil && n < 0x2000
}

// withoutLowLabels drops the low entries from a path's own label; changed
// says whether there were any.
func withoutLowLabels(own string) (rest string, changed bool, err error) {
	entries, err := labelEntries(own)
	if err != nil {
		return "", false, err
	}
	var keep []string
	for _, e := range entries {
		f, err := labelFields(e)
		if err != nil {
			return "", false, err
		}
		if lowLevel(f[5]) {
			changed = true
			continue
		}
		keep = append(keep, e)
	}
	if len(keep) == 0 {
		return "", changed, nil
	}
	return "S:" + strings.Join(keep, ""), changed, nil
}
