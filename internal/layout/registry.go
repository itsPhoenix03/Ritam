package layout

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"sync"
	"time"
)

// Registry is the app home's record of known projects, kept in
// projects.json. It is how backups are found again after a project's hidden
// folder is deleted, and how a deleted project is noticed.
type Registry struct {
	path string

	mu      sync.Mutex
	entries []Entry
	// forgotten are ids this process removed, which a merge with the file
	// on disk must not bring back.
	forgotten map[string]bool
	// pendingMigrated are former names already dealt with for folders not
	// registered yet, applied when Touch registers them.
	pendingMigrated map[string][]string
	// recovered says what reading the file had to leave out, for the human.
	recovered []string
}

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
	for i := range r.entries {
		if r.entries[i].ID == id {
			g := g
			r.entries[i].Access = &g
		}
	}
	r.mu.Unlock()
	return r.Save()
}

// Key names the project's folders in the app home.
func (e Entry) Key() string { return projectKey(e.Name, e.ID) }

// LoadRegistry reads the registry, empty when it does not exist yet.
func LoadRegistry(path string) (*Registry, error) {
	r := &Registry{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, fmt.Errorf("projects: %w", err)
	}
	if r.entries, r.recovered, err = readEntries(data); err != nil {
		return nil, fmt.Errorf("projects: %s: %w", path, err)
	}
	return r, nil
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
	r.mu.Lock()
	found := false
	for i := range r.entries {
		if r.entries[i].ID == p.ID {
			r.entries[i].Name, r.entries[i].Path = p.Name, p.Root
			r.entries[i].LastSeen, r.entries[i].MissingSince, r.entries[i].Keep = time.Now(), time.Time{}, false
			found = true
		}
	}
	if !found {
		r.entries = append(r.entries, Entry{ID: p.ID, Name: p.Name, Path: p.Root, LastSeen: time.Now()})
	}
	if names, ok := r.pendingMigrated[filepath.Clean(p.Root)]; ok {
		for i := range r.entries {
			if r.entries[i].ID == p.ID {
				r.entries[i].Migrated = addNames(r.entries[i].Migrated, names...)
			}
		}
		delete(r.pendingMigrated, filepath.Clean(p.Root))
	}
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
	for i := range r.entries {
		if samePath(r.entries[i].Path, path) {
			r.entries[i].Migrated = addNames(r.entries[i].Migrated, oldName)
			return
		}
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
	r.mu.Lock()
	var out []Entry
	changed := false
	for i := range r.entries {
		if _, err := os.Stat(r.entries[i].Path); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !reachable(r.entries[i].Path) {
			continue
		}
		if r.entries[i].MissingSince.IsZero() {
			r.entries[i].MissingSince = time.Now()
			changed = true
		}
		out = append(out, r.entries[i])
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
	for i := range r.entries {
		if r.entries[i].ID == id {
			r.entries[i].Keep = true
		}
	}
	r.mu.Unlock()
	return r.Save()
}

// Remove forgets a project.
func (r *Registry) Remove(id string) error {
	r.mu.Lock()
	out := r.entries[:0]
	for _, e := range r.entries {
		if e.ID != id {
			out = append(out, e)
		}
	}
	r.entries = out
	if r.forgotten == nil {
		r.forgotten = map[string]bool{}
	}
	r.forgotten[id] = true
	r.mu.Unlock()
	return r.Save()
}

// Save writes the registry. Each process re-reads it before writing and
// merges in its own entries, so two projects starting at once do not erase
// each other's record.
func (r *Registry) Save() error {
	if r == nil || r.path == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	mine := map[string]Entry{}
	for _, e := range r.entries {
		mine[e.ID] = e
	}
	if data, err := os.ReadFile(r.path); err == nil {
		// An unsafe id another process wrote is left out here too, so it is
		// never written back.
		if onDisk, _, err := readEntries(data); err == nil {
			for _, e := range onDisk {
				if _, ok := mine[e.ID]; !ok && !r.forgotten[e.ID] {
					mine[e.ID] = e
				}
			}
		}
	}
	list := make([]Entry, 0, len(mine))
	for _, e := range mine {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name+list[i].ID < list[j].Name+list[j].ID })
	r.entries = list
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(r.path, data)
}
