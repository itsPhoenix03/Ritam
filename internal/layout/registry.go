package layout

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"sync"
	"time"

	"ritam/internal/fsutil"
)

// Registry is the app home's record of known projects, kept in
// projects.json. It is how backups are found again after a project's hidden
// folder is deleted, and how a deleted project is noticed.
//
// Every ritam on the machine writes it. Each change is applied to this
// process's copy at once and kept until Save applies it again to the file
// as it is on disk then, under the lock every ritam takes for the app
// home's shared files (fsutil.SharedWrites). So a copy loaded earlier never
// undoes another process's change: a grant lowered in one ritam is not
// raised again by another that loaded the record before.
type Registry struct {
	path string

	mu      sync.Mutex
	entries []Entry
	// pending are this process's changes not written yet, in order.
	pending []func([]Entry) []Entry
	// pendingMigrated are former names already dealt with for folders not
	// registered yet, applied when Touch registers them.
	pendingMigrated map[string][]string
	// recovered says what reading the file had to leave out, for the human.
	recovered []string
}

// recordMu keeps this process's loads and saves of the file apart, also
// those of two Registry values: the lock that keeps other processes out is
// shared by every caller in this one, and on Windows a file that is being
// replaced cannot be opened.
var recordMu sync.Mutex

// safeEntryID is the looser check for ids already recorded in the
// registry: no separator and no dot, so an id can only ever name one
// folder inside the app home. Ids ritam makes are 8 hex digits (ValidID);
// this also keeps the shorter ids older records and tests hold.
var safeEntryID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// readEntries parses projects.json, leaving out entries whose id could name
// anything but one folder in the app home: an earlier version recorded
// whatever id a project's hidden folder held, and the key built from it
// reaches os.RemoveAll. It returns what it left out, for the human.
func readEntries(data []byte) ([]Entry, []string, error) {
	var all []Entry
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, nil, err
	}
	kept := all[:0]
	var dropped []string
	for _, e := range all {
		if !safeEntryID.MatchString(e.ID) {
			dropped = append(dropped, fmt.Sprintf("the record of project %q (%s) had the id %q, which ritam does not make; it was dropped", e.Name, e.Path, e.ID))
			continue
		}
		kept = append(kept, e)
	}
	return kept, dropped, nil
}

// Recovered says what reading the registry had to leave out, for a
// start-up notice; nil when nothing was.
func (r *Registry) Recovered() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.recovered...)
}

// Entry is one known project.
type Entry struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	LastSeen time.Time `json:"lastSeen"`
	// MissingSince is when the project's folder was first found gone.
	MissingSince time.Time `json:"missingSince,omitzero"`
	// Keep records the human's choice to keep a missing project's backups.
	Keep bool `json:"keep,omitempty"`
	// Access is the access level the human approved for the project on
	// this machine. A project's own settings files travel with it (a clone,
	// a copy), so what they ask for is granted only up to what was approved
	// here, for this project in this folder.
	Access *AccessGrant `json:"access,omitempty"`
	// Migrated lists the former app names whose hidden folder was already
	// looked for in this project and renamed (or found absent or not ours),
	// so the start-up migration does not run again here.
	Migrated []string `json:"migrated,omitempty"`
}

// AccessGrant is an access level approved for one project folder.
type AccessGrant struct {
	// Path is the folder it was approved for: a copy elsewhere is not
	// covered.
	Path     string    `json:"path"`
	Level    int       `json:"level"`
	Commands []string  `json:"commands,omitempty"`
	At       time.Time `json:"at"`
}

// Grant returns the access approved for project id in folder path.
func (r *Registry) Grant(id, path string) (AccessGrant, bool) {
	if r == nil {
		return AccessGrant{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries {
		if e.ID == id && e.Access != nil && samePath(e.Access.Path, path) {
			return *e.Access, true
		}
	}
	return AccessGrant{}, false
}

// SetGrant records the access approved for project id.
func (r *Registry) SetGrant(id string, g AccessGrant) error {
	r.mu.Lock()
	r.change(func(list []Entry) []Entry {
		for i := range list {
			if list[i].ID == id {
				g := g
				list[i].Access = &g
			}
		}
		return list
	})
	r.mu.Unlock()
	return r.Save()
}

// change applies fn to this process's copy now, and keeps it for Save to
// apply to the file as it is then. The caller holds r.mu.
func (r *Registry) change(fn func([]Entry) []Entry) {
	r.entries = fn(r.entries)
	r.pending = append(r.pending, fn)
}

// Key names the project's folders in the app home.
func (e Entry) Key() string { return projectKey(e.Name, e.ID) }

// LoadRegistry reads the registry, empty when it does not exist yet. A file
// that cannot be read as a record is kept aside, and Recovered says so:
// every command reads the registry, so a torn one would stop them all.
func LoadRegistry(path string) (*Registry, error) {
	r := &Registry{path: path}
	recordMu.Lock()
	defer recordMu.Unlock()
	err := r.shared().Write(path, func() error {
		r.mu.Lock()
		defer r.mu.Unlock()
		var err error
		r.entries, err = r.read()
		return err
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

// shared is the lock and record every ritam keeps for the app home's
// shared files; the registry is one of them, in the app home.
func (r *Registry) shared() fsutil.SharedWrites {
	return fsutil.SharedWrites{Home: filepath.Dir(r.path)}
}

// read reads the file as it is now, under the shared lock and r.mu: no
// entries when there is none, and none from a torn one, which is kept
// aside for the human. Unsafe ids are left out (see readEntries).
func (r *Registry) read() ([]Entry, error) {
	data, err := os.ReadFile(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("projects: %w", err)
	}
	list, dropped, err := readEntries(data)
	if err != nil {
		kept, mvErr := fsutil.SetAside(r.path)
		if mvErr != nil {
			return nil, fmt.Errorf("projects: %s: %w", r.path, err)
		}
		dropped = []string{fmt.Sprintf("the record of known projects %s could not be read (%v); it was kept as %s. "+
			"Projects are recorded again as they are opened; their backups are still in %s",
			r.path, err, kept, Home{Root: filepath.Dir(r.path)}.BackupsDir())}
	}
	for _, n := range dropped {
		if !slices.Contains(r.recovered, n) {
			r.recovered = append(r.recovered, n)
		}
	}
	return list, nil
}

// Entries lists the known projects.
func (r *Registry) Entries() []Entry {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Entry(nil), r.entries...)
}

// ByPath finds a project by its folder.
func (r *Registry) ByPath(path string) (Entry, bool) {
	if r == nil {
		return Entry{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries {
		if samePath(e.Path, path) {
			return e, true
		}
	}
	return Entry{}, false
}

// Find looks a project up by id, folder name, key or path.
func (r *Registry) Find(what string) (Entry, bool) {
	if r == nil {
		return Entry{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries {
		if e.ID == what || e.Key() == what || e.Name == what || samePath(e.Path, what) {
			return e, true
		}
	}
	return Entry{}, false
}

// Touch records that the project was opened now, from where it is now.
func (r *Registry) Touch(p Project) error {
	now := time.Now()
	r.mu.Lock()
	key := filepath.Clean(p.Root)
	names := r.pendingMigrated[key]
	delete(r.pendingMigrated, key)
	r.change(func(list []Entry) []Entry {
		found := false
		for i := range list {
			if list[i].ID == p.ID {
				list[i].Name, list[i].Path = p.Name, p.Root
				list[i].LastSeen, list[i].MissingSince, list[i].Keep = now, time.Time{}, false
				list[i].Migrated = addNames(list[i].Migrated, names...)
				found = true
			}
		}
		if !found {
			list = append(list, Entry{ID: p.ID, Name: p.Name, Path: p.Root, LastSeen: now, Migrated: addNames(nil, names...)})
		}
		return list
	})
	r.mu.Unlock()
	return r.Save()
}

// migrated reports whether the start-up rename from oldName was already
// done for the project in folder path.
func (r *Registry) migrated(path, oldName string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries {
		if samePath(e.Path, path) {
			return slices.Contains(e.Migrated, oldName)
		}
	}
	return false
}

// markMigrated records that the start-up rename from oldName is done for
// the project in folder path. A folder not registered yet keeps the mark
// until Touch registers it. The caller saves.
func (r *Registry) markMigrated(path, oldName string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.ContainsFunc(r.entries, func(e Entry) bool { return samePath(e.Path, path) }) {
		r.change(func(list []Entry) []Entry {
			for i := range list {
				if samePath(list[i].Path, path) {
					list[i].Migrated = addNames(list[i].Migrated, oldName)
					break
				}
			}
			return list
		})
		return
	}
	if r.pendingMigrated == nil {
		r.pendingMigrated = map[string][]string{}
	}
	key := filepath.Clean(path)
	r.pendingMigrated[key] = addNames(r.pendingMigrated[key], oldName)
}

// addNames adds the names list lacks.
func addNames(list []string, names ...string) []string {
	for _, n := range names {
		if !slices.Contains(list, n) {
			list = append(list, n)
		}
	}
	return list
}

// Missing lists the known projects whose folder no longer exists, noting
// when each was first found gone. A project on a drive or share that cannot
// be reached is not missing: deleting its backups because a USB drive is
// unplugged would lose them for nothing.
func (r *Registry) Missing() []Entry {
	now := time.Now()
	r.mu.Lock()
	var gone []string
	changed := false
	for _, e := range r.entries {
		if _, err := os.Stat(e.Path); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !reachable(e.Path) {
			continue
		}
		gone = append(gone, e.ID)
		changed = changed || e.MissingSince.IsZero()
	}
	if changed {
		r.change(func(list []Entry) []Entry {
			for i := range list {
				if slices.Contains(gone, list[i].ID) && list[i].MissingSince.IsZero() {
					list[i].MissingSince = now
				}
			}
			return list
		})
	}
	var out []Entry
	for _, e := range r.entries {
		if slices.Contains(gone, e.ID) {
			out = append(out, e)
		}
	}
	r.mu.Unlock()
	if changed {
		_ = r.Save()
	}
	return out
}

// reachable reports whether the place a project folder lives can be seen
// at all, so its absence means it was deleted rather than that its drive is
// not plugged in: the volume (a drive letter or network share on Windows)
// and the folder holding the project must both exist. An unmounted drive
// usually takes its mount point away, or leaves it empty, without the
// project's parent folder; a share that is offline has no root to stat.
// When in doubt the project is not "missing", and its backups are kept.
func reachable(path string) bool {
	if vol := filepath.VolumeName(path); vol != "" {
		if _, err := os.Stat(vol + string(filepath.Separator)); err != nil {
			return false
		}
	}
	parent := filepath.Dir(filepath.Clean(path))
	info, err := os.Stat(parent)
	return err == nil && info.IsDir()
}

// SetKeep records that a missing project's backups are to be kept.
func (r *Registry) SetKeep(id string) error {
	r.mu.Lock()
	r.change(func(list []Entry) []Entry {
		for i := range list {
			if list[i].ID == id {
				list[i].Keep = true
			}
		}
		return list
	})
	r.mu.Unlock()
	return r.Save()
}

// Remove forgets a project.
func (r *Registry) Remove(id string) error {
	r.mu.Lock()
	r.change(func(list []Entry) []Entry {
		return slices.DeleteFunc(list, func(e Entry) bool { return e.ID == id })
	})
	r.mu.Unlock()
	return r.Save()
}

// Save writes this process's changes on top of the file as it is now, and
// takes the result as this process's copy. It reads and writes under the
// lock every ritam takes for the app home's shared files, so two saves
// never interleave, and another ritam's file guard knows the write for a
// ritam's. An unsafe id another process wrote is left out here too, so it
// is never written back. When the write fails, the changes are kept for the
// next Save.
func (r *Registry) Save() error {
	if r == nil || r.path == "" {
		return nil
	}
	recordMu.Lock()
	defer recordMu.Unlock()
	return r.shared().Write(r.path, func() error {
		r.mu.Lock()
		defer r.mu.Unlock()
		list, err := r.read()
		if err != nil {
			return err
		}
		for _, fn := range r.pending {
			list = fn(list)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Name+list[i].ID < list[j].Name+list[j].ID })
		data, err := json.MarshalIndent(list, "", "  ")
		if err != nil {
			return err
		}
		if err := fsutil.WriteAtomic(r.path, data); err != nil {
			return err
		}
		r.entries, r.pending = list, nil
		return nil
	})
}
