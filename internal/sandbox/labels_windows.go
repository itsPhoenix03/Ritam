//go:build windows

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"golang.org/x/sys/windows"

	"ritam/internal/brand"
)

// The labels a sandbox sets, as SDDL. NW (no write up) is the policy: a
// process below the level may read and run the path but not write it. LW
// is low, the sandbox's own level, so it may write; ME is medium, a normal
// process's, so it may not. OICI hands a folder's label to what is in it,
// and what is made in it later; IO keeps it off the folder itself.
const (
	sddlLowFolder    = "S:(ML;OICI;NW;;;LW)"
	sddlLowFile      = "S:(ML;;NW;;;LW)"
	sddlLowBelow     = "S:(ML;OICIIO;NW;;;LW)"
	sddlMediumFolder = "S:(ML;OICI;NW;;;ME)"
	sddlMediumFile   = "S:(ML;;NW;;;ME)"
)

// labelFor is the label set on a path for set.
func labelFor(set string, dir bool) string {
	switch {
	case set == setLowBelow:
		return sddlLowBelow
	case set == setLow && dir:
		return sddlLowFolder
	case set == setLow:
		return sddlLowFile
	case dir:
		return sddlMediumFolder
	}
	return sddlMediumFile
}

// ownLabel is the path's own label as SDDL, without what it takes from its
// parent; "" when it has none.
func ownLabel(path string) (string, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION)
	if err != nil {
		return "", fmt.Errorf("sandbox: read the label of %s: %w", path, err)
	}
	return ownLabelOf(sd.String())
}

// setLabel gives path the label sddl as its own, "" for none, so that it
// takes its parent's. Windows hands the change on to what is in a folder.
// It is only ever given a path checked not to be a link, since Windows
// would label what the link points to. A test replaces it to see the
// record is written before each label is set.
var setLabel = func(path, sddl string) error {
	if sddl == "" {
		// An empty list of labels, set with only the label information,
		// removes the path's own; the protected and unprotected flags
		// would need a privilege ordinary users lack.
		sddl = "S:"
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return fmt.Errorf("sandbox: the label %q: %w", sddl, err)
	}
	sacl, _, err := sd.SACL()
	if err != nil {
		return fmt.Errorf("sandbox: the label %q: %w", sddl, err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION,
		nil, nil, nil, sacl); err != nil {
		return fmt.Errorf("sandbox: label %s: %w", path, err)
	}
	return nil
}

// isLink reports whether the file system entry is a link of any kind: a
// symbolic link, a junction or another reparse point. Windows' security
// calls follow it to what it points to.
func isLink(info fs.FileInfo) bool {
	if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		return true
	}
	a, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || a.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// putBackLabel gives path back the label it had before. A path that is
// gone has nothing to put back. One that is now a link is left alone: the
// label would land on what it points to.
func putBackLabel(path, before string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sandbox: check %s: %w", path, err)
	}
	if isLink(info) {
		return fmt.Errorf("sandbox: %s is now a link, so its label was not put back", path)
	}
	return setLabel(path, before)
}

// clearLowLabels removes the low labels of their own from what is below
// root, never following a link. keep says which paths to leave as they
// are, and below which nothing is touched either.
func clearLowLabels(root string, keep func(path string) (self, tree bool)) error {
	var errs []error
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			errs = append(errs, err)
			return nil
		}
		if p == root {
			return nil
		}
		info, err := d.Info()
		if err != nil || isLink(info) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		self, tree := keep(p)
		if tree && d.IsDir() {
			return fs.SkipDir
		}
		if self {
			return nil
		}
		own, err := ownLabel(p)
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		rest, changed, err := withoutLowLabels(own)
		if err != nil {
			errs = append(errs, fmt.Errorf("sandbox: %s: %w", p, err))
			return nil
		}
		if changed {
			if err := setLabel(p, rest); err != nil {
				errs = append(errs, err)
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("sandbox: clear the labels below %s: %w", root, err))
	}
	return errors.Join(errs...)
}

// labelTarget is one path a preparation labels.
type labelTarget struct {
	path, set string
	dir       bool
}

// planLabels decides what to label for p, in the order to label it: the
// write roots and the private folders low; every folder above a path kept
// read-only, up to the outermost write root holding it, low below only;
// and the paths kept read-only medium. Those are p's DenyWrite paths inside
// a write root, and ritam's own folder in the workspace when a write root
// holds it, whatever the profile says: the records of the labels are kept
// there.
//
// Nothing outside the workspace is labelled, as written or where its links
// lead, and no path that is itself a link; a write root must be there
// already. The workspace root is a write root of an agent's command only
// with LabelWorkspace: labelled low, any low-integrity process on the
// machine could write it, not only the sandbox.
func planLabels(p *Profile) ([]labelTarget, error) {
	ws := p.Workspace
	wsForms, err := pathForms(ws)
	if err != nil {
		return nil, err
	}
	inside := func(path string) error {
		forms, err := pathForms(path)
		if err != nil {
			return err
		}
		for _, f := range forms {
			if !slices.ContainsFunc(wsForms, func(w string) bool { return within(w, f) }) {
				return fmt.Errorf("sandbox: %s is outside the workspace %s, so it is not labelled", path, ws)
			}
		}
		return nil
	}
	var targets []labelTarget
	index := map[string]int{}
	add := func(path, set string, mustExist bool) error {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) && !mustExist {
			return nil
		}
		if err != nil {
			return fmt.Errorf("sandbox: check %s: %w", path, err)
		}
		if isLink(info) {
			return fmt.Errorf("sandbox: %s is a link, so it is not labelled", path)
		}
		// Written under the workspace's own name, a path is the workspace
		// only when it reads so, and undoing its label can check that no
		// folder between the two became a link.
		if !within(ws, path) {
			return fmt.Errorf("sandbox: %s is not written under the workspace's name %s, so it is not labelled", path, ws)
		}
		if err := inside(path); err != nil {
			return err
		}
		k := fold(path)
		if i, ok := index[k]; ok {
			switch {
			case targets[i].set == set:
			case targets[i].set == setLow && set == setLowBelow:
				targets[i].set = setLowBelow
			case targets[i].set == setLowBelow && set == setLow:
			default:
				return fmt.Errorf("sandbox: %s is both written and kept read-only", path)
			}
			return nil
		}
		index[k] = len(targets)
		targets = append(targets, labelTarget{path: path, set: set, dir: info.IsDir()})
		return nil
	}

	for _, root := range p.WriteRoots {
		if p.Purpose == PurposeAgentCommand && !p.LabelWorkspace && samePath(root, ws) {
			return nil, fmt.Errorf("sandbox: the write root %s is the whole workspace; labelled for the sandbox, "+
				"any low-integrity process could write it, so it needs sandbox.windows.labelWorkspace", root)
		}
		if err := add(root, setLow, true); err != nil {
			return nil, err
		}
	}
	for _, dir := range []string{p.TempDir, p.HomeDir} {
		if err := add(dir, setLow, true); err != nil {
			return nil, err
		}
	}
	var keep []string
	for _, d := range p.DenyWrite {
		if withinAny(p.WriteRoots, d) {
			keep = append(keep, d)
		}
	}
	if state := filepath.Join(ws, brand.HiddenDir()); withinAny(p.WriteRoots, state) {
		keep = append(keep, state)
	}
	for _, d := range keep {
		for a := filepath.Dir(d); withinAny(p.WriteRoots, a); a = filepath.Dir(a) {
			if err := add(a, setLowBelow, false); err != nil {
				return nil, err
			}
			if filepath.Dir(a) == a {
				break
			}
		}
	}
	for _, d := range keep {
		if err := add(d, setMedium, false); err != nil {
			return nil, err
		}
	}
	return targets, nil
}

// prepareLabels sets up p's labels: it makes the private folders, writes
// down every label it is about to set with the label the path has, and
// only then sets them. The cleanup it returns, for the task's end, undoes
// the record of p's task and agent: every label in it that no other
// record still holds, and the folders made for it, whichever preparation
// recorded them. A preparation that fails part way undoes its own entries
// only.
func prepareLabels(p *Profile) (func(context.Context) error, error) {
	if p.Workspace == "" {
		return nil, errors.New("sandbox: the profile names no workspace, so there is nowhere to record the labels")
	}
	name, err := labelRecordName(p.TaskID, p.AgentID)
	if err != nil {
		return nil, err
	}
	store := labelStore{dir: labelDir(p.Workspace)}
	unlock, err := store.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	home := p.HomeDir
	made, err := makeFolders([]string{p.TempDir, home, filepath.Join(home, "AppData"),
		filepath.Join(home, "AppData", "Roaming"), filepath.Join(home, "AppData", "Local")})
	if err != nil {
		return nil, err
	}
	fail := func(err error) (func(context.Context) error, error) {
		return nil, errors.Join(err, removeFolders(made))
	}
	targets, err := planLabels(p)
	if err != nil {
		return fail(err)
	}
	recs, bad, err := store.read()
	if err != nil {
		return fail(err)
	}
	// Another sandbox's record that cannot be read may hold what a path's
	// label was before it labelled the path; without it, the label it set
	// would be taken for the path's own, and put back after the task.
	for _, n := range sortedKeys(bad) {
		return fail(fmt.Errorf("sandbox: the record %s cannot be read (%v); run `%s sandbox cleanup` once no task runs",
			filepath.Join(store.dir, n), bad[n], brand.Name))
	}
	by, err := newPreparationID()
	if err != nil {
		return fail(err)
	}
	rec, ok := recs[name]
	if !ok {
		rec = &labelRecord{Version: labelRecordVersion, Task: p.TaskID, Agent: p.AgentID, Workspace: p.Workspace}
		recs[name] = rec
	}
	var added []labelEntry
	for _, t := range targets {
		before := ""
		if e, ok := recorded(recs, t.path); ok {
			if e.Set != t.set {
				return fail(fmt.Errorf("sandbox: %s is labelled %s for another sandbox, and this one needs it %s",
					t.path, e.Set, t.set))
			}
			if slices.ContainsFunc(rec.Labels, func(x labelEntry) bool { return samePath(x.Path, t.path) }) {
				continue // this record holds it already
			}
			before = e.Before
		} else if before, err = ownLabel(t.path); err != nil {
			return fail(err)
		}
		added = append(added, labelEntry{Path: t.path, Before: before, Set: t.set, By: by})
	}
	if len(added) > 0 || len(made) > 0 {
		rec.Labels = append(rec.Labels, added...)
		for _, m := range made {
			rec.Made = append(rec.Made, madeFolder{Path: m, By: by})
		}
		if err := store.write(name, rec); err != nil {
			rec.Labels = rec.Labels[:len(rec.Labels)-len(added)]
			rec.Made = rec.Made[:len(rec.Made)-len(made)]
			return fail(err)
		}
	}

	// Every label is set as the plan wants, the ones on record already
	// too, which puts back one a command changed in its own write root.
	for _, t := range targets {
		want := labelFor(t.set, t.dir)
		// A label already as wanted is left alone: setting it again would
		// walk the whole tree below it once more.
		if own, err := ownLabel(t.path); err == nil && own == want {
			continue
		}
		if err := setLabel(t.path, want); err != nil {
			_, _, undoErr := release(recs, rec, func(x labelEntry) bool { return x.By == by },
				func(m madeFolder) bool { return m.By == by })
			return nil, errors.Join(err, undoErr, store.write(name, rec))
		}
	}
	return func(context.Context) error { return releaseRecord(store, name) }, nil
}
