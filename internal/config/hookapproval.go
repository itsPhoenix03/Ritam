package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"ritam/internal/brand"
)

// A project's review hooks are programs its settings would have ritam run,
// so each runs only once the human approved it on this machine, for that
// project. The approval is of the hook as it stood: its entry, the content
// of the files it names, and everything in the project's hooks folder
// (.ritam/hooks), where a project hook's code belongs: a script there may
// import the rest, so a change to any of it holds the hook again. Code a
// hook loads from anywhere else is not covered.
//
// Approvals are kept in the app home (hook-approvals.json), which agents
// cannot write: the guard puts back a change made during a turn. The
// recruits a project's team.json brings are approved in the same file, by
// fingerprints of their own (internal/app).

// HookApprovalsFile names the approvals file in the app home.
const HookApprovalsFile = "hook-approvals.json"

// The hooks folder is read again before every tool call a project hook
// runs on, so it is bounded: past either bound, no hook of the project can
// be approved, and an approved one refuses every call.
const (
	hookDirMaxEntries = 1000     // files, folders and links
	hookDirMaxBytes   = 16 << 20 // in its files
)

// HookApprovals are the approved hooks, by project folder.
type HookApprovals map[string][]string

// HookDir is the project's folder for its review hooks' code.
func HookDir(root string) string { return filepath.Join(root, brand.HiddenDir(), "hooks") }

// hookDirName is how the hooks folder is named to the human.
func hookDirName() string { return brand.HiddenDir() + "/hooks" }

// HookFingerprint identifies a hook as it stands (see PinHook). It is ""
// when the hook cannot be approved as it stands, and no approval matches "".
func HookFingerprint(h ReviewHook, root string) string {
	fp, _ := PinHook(h, root)
	return fp
}

// PinHook fingerprints a hook as it stands: its entry, the content of every
// file among its program and arguments (relative ones are taken from the
// project's folder, root), and what the project's hooks folder holds, so an
// edited script, or a helper it imports, makes a different hook. It says
// why the hook cannot be approved instead: a file it names cannot be read,
// or the hooks folder cannot be read, is past its bounds or is a link.
func PinHook(h ReviewHook, root string) (string, error) {
	sum := sha256.New()
	entry, _ := json.Marshal(h)
	sum.Write(entry)
	for _, f := range namedFiles(h.Run, root) {
		data, err := readPinned(f, -1)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(sum, "\x00%s\x00%d\x00", filepath.ToSlash(f), len(data))
		sum.Write(data)
	}
	if root == "" {
		return hex.EncodeToString(sum.Sum(nil)), nil
	}
	entries, err := readHookDir(HookDir(root), true)
	if err != nil {
		return "", err
	}
	// Each entry is written with its kind, which no named file's absolute
	// path can be mistaken for. A missing or empty folder adds nothing, so
	// an approval given before the folder counted still holds for a
	// project that has none.
	for _, e := range entries {
		fmt.Fprintf(sum, "\x00%c\x00%s\x00%d\x00", e.kind, e.rel, len(e.data))
		sum.Write(e.data)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// HookFiles are the files a hook's approval pins, as they are now: those it
// names (its script, its program when given by path; relative ones are
// taken from root) and those in the project's hooks folder, links included.
func HookFiles(h ReviewHook, root string) []string {
	out := namedFiles(h.Run, root)
	if root == "" {
		return out
	}
	entries, _ := readHookDir(HookDir(root), false)
	for _, e := range entries {
		if e.kind != 'd' && !slices.Contains(out, e.path) {
			out = append(out, e.path)
		}
	}
	return out
}

// namedFiles are the files among args that exist: an argument that holds a
// path separator or has an extension. Relative ones are taken from root.
func namedFiles(args []string, root string) []string {
	var out []string
	for _, a := range args {
		if !strings.ContainsAny(a, `/\`) && !strings.Contains(filepath.Ext(a), ".") {
			continue
		}
		p := a
		if !filepath.IsAbs(p) {
			if root == "" {
				continue
			}
			p = filepath.Join(root, p)
		}
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// interpreters are programs that run code they find for themselves: the
// modules a script imports, a package's manifest, a makefile.
var interpreters = []string{"python", "py", "node", "npm", "npx", "yarn", "pnpm", "bun", "deno", "pwsh",
	"powershell", "cmd", "bash", "sh", "zsh", "ruby", "perl", "php", "go", "make", "uv"}

// HookCodeElsewhere reports whether h runs an interpreter or a build tool
// on code that is not all in the project's hooks folder: none of its
// arguments is a file there, one is a file outside it, or the folder holds
// a link. What that code loads from elsewhere is not pinned.
func HookCodeElsewhere(h ReviewHook, root string) bool {
	if len(h.Run) == 0 || !slices.Contains(interpreters, programName(h.Run[0])) {
		return false
	}
	code := namedFiles(h.Run[1:], root)
	if len(code) == 0 || root == "" {
		return true
	}
	dir := HookDir(root)
	for _, f := range code {
		if !within(dir, f) {
			return true
		}
	}
	entries, err := readHookDir(dir, false)
	return err != nil || slices.ContainsFunc(entries, func(e hookEntry) bool { return e.kind == 'l' })
}

// programName is a program's name without its folder, extension or
// version: C:\Python312\python3.12.exe is python.
func programName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		p = p[i+1:]
	}
	p = strings.ToLower(p)
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
		p = strings.TrimSuffix(p, ext)
	}
	return strings.TrimRight(p, "0123456789.")
}

// hookEntry is one thing in the hooks folder: a file ('f') with its
// content, a link ('l') with where it points, or a folder ('d').
type hookEntry struct {
	kind byte
	rel  string // its path in the folder, with forward slashes
	path string
	data []byte
}

// errPastBound is a file read for a pin that is larger than the room left.
var errPastBound = errors.New("past the bound")

// readHookDir lists what the hooks folder dir holds, sorted by path, with
// each file's content when read is set (the bound on bytes applies only
// then). A folder that does not exist holds nothing: most projects have
// none. A link in it, a junction on Windows included, is listed with where
// it points and never followed. The folder being a link itself is refused:
// nothing behind it would be pinned.
func readHookDir(dir string, read bool) ([]hookEntry, error) {
	name := hookDirName()
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	}
	if _, link, _ := readLink(dir, fi.Mode()); link {
		return nil, fmt.Errorf("%s is a link: make it a folder, so that what it holds can be pinned", name)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", name)
	}
	var out []hookEntry
	room := int64(hookDirMaxBytes)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		if len(out) == hookDirMaxEntries {
			return fmt.Errorf("%s holds more than %d files, folders and links", name, hookDirMaxEntries)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		e := hookEntry{rel: filepath.ToSlash(rel), path: p}
		target, link, err := readLink(p, d.Type())
		switch {
		case err != nil:
			return err
		case link:
			e.kind, e.data = 'l', []byte(target)
		case d.IsDir():
			e.kind = 'd'
		case !fileLike(d.Type()):
			return fmt.Errorf("%s is not a file, folder or link", p)
		default:
			e.kind = 'f'
			if read {
				e.data, err = readPinned(p, room)
				if errors.Is(err, errPastBound) {
					return fmt.Errorf("%s holds more than %d MiB", name, hookDirMaxBytes>>20)
				}
				if err != nil {
					return err
				}
				room -= int64(len(e.data))
			}
		}
		out = append(out, e)
		if link && d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b hookEntry) int { return strings.Compare(a.rel, b.rel) })
	return out, nil
}

// readLink reports where the link at path, of type mode, points: a symbolic
// link, or a junction on Windows, which reads as irregular. Another
// irregular entry (a cloud file's placeholder) is no link: it has no target
// to read. A symbolic link whose target cannot be read is an error.
func readLink(path string, mode fs.FileMode) (target string, link bool, err error) {
	if mode&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
		return "", false, nil
	}
	target, err = os.Readlink(path)
	switch {
	case err == nil:
		return target, true, nil
	case mode&fs.ModeSymlink != 0:
		return "", true, err
	}
	return "", false, nil
}

// readPinned reads the file at path for a pin: at most room bytes, any
// number when room is negative. It opens without waiting, as a pipe put in
// a file's place would wait for a writer and the tool call with it, and
// reads only what is a file once open.
func readPinned(path string, room int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fileLike(fi.Mode()) {
		return nil, fmt.Errorf("%s is not a file", path)
	}
	var r io.Reader = f
	if room >= 0 {
		r = io.LimitReader(f, room+1)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if room >= 0 && int64(len(data)) > room {
		return nil, errPastBound
	}
	return data, nil
}

func approvalKey(root string) string {
	return strings.ToLower(filepath.ToSlash(filepath.Clean(root)))
}

// LoadHookApprovals reads the approvals file; a missing one approves none.
func LoadHookApprovals(path string) (HookApprovals, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return HookApprovals{}, nil
	}
	if err != nil {
		return nil, err
	}
	a := HookApprovals{}
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return a, nil
}

// Has reports whether fingerprint fp was approved for the project at root.
// An empty fingerprint is never approved: a hook that cannot be pinned has
// one.
func (a HookApprovals) Has(root, fp string) bool {
	return fp != "" && slices.Contains(a[approvalKey(root)], fp)
}

// Approved reports whether h, as it stands now, was approved for root.
func (a HookApprovals) Approved(h ReviewHook, root string) bool {
	return a.Has(root, HookFingerprint(h, root))
}

// SaveHookApproval records the approval of h, as it stands now, for root.
// A hook that cannot be pinned (PinHook) cannot be approved.
func SaveHookApproval(path string, h ReviewHook, root string) error {
	fp, err := PinHook(h, root)
	if err != nil {
		return fmt.Errorf("the hook %s cannot be approved: %w", h.Name, err)
	}
	return SaveApproval(path, root, fp)
}

// SaveApproval records fingerprint fp as approved for the project at root.
// A project's hooks and the recruits its team.json brings share the one
// file. An empty fingerprint is refused, whatever it would stand for.
func SaveApproval(path, root, fp string) error {
	if fp == "" {
		return errors.New("an empty fingerprint cannot be approved")
	}
	a, err := LoadHookApprovals(path)
	if err != nil {
		return err
	}
	key := approvalKey(root)
	if !slices.Contains(a[key], fp) {
		a[key] = append(a[key], fp)
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
