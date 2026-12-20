package facts

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Env is what the parser knows about the machine and the agent: where the
// workspace, the home folder and the temporary folders are, and which
// files are ritam's or protected. Paths are absolute, as the OS writes them;
// either slash will do.
type Env struct {
	// OS is linux, macos or windows. Paths are resolved the way this OS
	// does, whatever machine the parser runs on, so tests can check any.
	OS        string
	Workspace string
	// Outer is the workspace itself when Workspace is an agent's lane in
	// it, a copy the agent works in; "" otherwise. Ritam's own files there
	// stay ritam's, its protected files protected, and the rules' globs
	// that name the workspace name it too, but only outside the lane: the
	// lane lies inside the workspace's .ritam folder.
	Outer string
	// Build is the agent's build folder, "" when it builds nowhere.
	Build     string
	Home      string
	Temp      []string
	RitamHome string
	// Protected are the files and folders the file guard keeps: absolute,
	// or relative to the workspace; "**" and "*" may be used.
	Protected []string
	// Vars are the well-known environment variables a command may name:
	// HOME, USERPROFILE, APPDATA, LOCALAPPDATA, PROGRAMDATA, WINDIR,
	// PROGRAMFILES, TEMP, TMP, TMPDIR, USER. Others are unknown.
	Vars map[string]string
	// Resolve, if set, resolves symbolic links and junctions on a path's
	// longest existing prefix, keeping the rest as written. A path gets the
	// worse zone of the path as written and as resolved, and the rules see
	// both (Path.Real).
	Resolve func(string) string
	// Scripts lets the parser read the scripts a call runs through npm run,
	// make, just and the like, and check their lines; the zero value
	// follows none.
	Scripts ScriptFiles
	// PowerShell, if set, reads PowerShell a second time, with PowerShell's
	// own parser: what it finds that ritam's parser missed is added (see
	// psMerge), and .ps1 scripts a call runs are followed when Scripts
	// lets the parser follow scripts. Nil reads it with ritam's parser
	// alone.
	PowerShell PowerShellParser
}

// DefaultProtected is the file guard's list: what decides how things run
// later on the human's machine, relative to the workspace.
var DefaultProtected = []string{
	".git/config", ".git/hooks/**", ".claude/settings.json", ".claude/settings.local.json", ".mcp.json",
	".codex/**", ".vscode/*", ".envrc", "CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", ".github/workflows/**",
	".husky/**",
}

// caseless reports whether the OS compares paths without regard to case.
func (e Env) caseless() bool { return e.OS == "windows" || e.OS == "macos" }

// variable returns a well-known variable's value; "" and false if it is
// not one or not set.
func (e Env) variable(name string) (string, bool) {
	if e.OS == "windows" {
		// Windows ignores the case of a name, so Temp and TEMP are one
		// variable. Should Vars spell it more than one way, the exact
		// upper-case name wins, then the other spellings in sorted
		// order, so a name always gives the same value.
		name = strings.ToUpper(name)
		if v := e.Vars[name]; v != "" {
			return slash(v), true
		}
		for _, k := range slices.Sorted(maps.Keys(e.Vars)) {
			if v := e.Vars[k]; strings.ToUpper(k) == name && v != "" {
				return slash(v), true
			}
		}
	} else if v := e.Vars[name]; v != "" {
		return slash(v), true
	}
	switch strings.ToUpper(name) {
	case "HOME", "USERPROFILE":
		if e.Home != "" {
			return slash(e.Home), true
		}
	case "TEMP", "TMP", "TMPDIR":
		if len(e.Temp) > 0 {
			return slash(e.Temp[0]), true
		}
	}
	return "", false
}

// slash turns backslashes into forward slashes.
func slash(p string) string { return strings.ReplaceAll(p, `\`, "/") }

var (
	driveRe     = regexp.MustCompile(`^[A-Za-z]:`)
	msysDriveRe = regexp.MustCompile(`^/([A-Za-z])(/|$)`)
	wslDriveRe  = regexp.MustCompile(`^/mnt/([A-Za-z])(/|$)`)
	regKeyRe    = regexp.MustCompile(`(?i)^(?:(?:microsoft\.powershell\.core\\)?registry::)?(hklm|hkcu|hku|hkcr|hkcc|hkey_local_machine|hkey_current_user|hkey_users|hkey_classes_root|hkey_current_config):?(?:[\\/]+(.*))?$`)
	reservedRe  = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\..*)?$`)
)

var hiveNames = map[string]string{
	"hklm": "HKLM", "hkey_local_machine": "HKLM", "hkcu": "HKCU", "hkey_current_user": "HKCU",
	"hku": "HKU", "hkey_users": "HKU", "hkcr": "HKCR", "hkey_classes_root": "HKCR",
	"hkcc": "HKCC", "hkey_current_config": "HKCC",
}

// registryKey reads a registry key as reg.exe or PowerShell names it, in
// the form the rules use: HKLM/Software/..., with WOW6432Node dropped.
func registryKey(s string) (string, bool) {
	m := regKeyRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	key := hiveNames[strings.ToLower(m[1])]
	rest := strings.Trim(slash(m[2]), "/")
	rest = regexp.MustCompile(`(?i)/wow6432node(/|$)`).ReplaceAllString(rest, "$1")
	if rest != "" {
		key += "/" + rest
	}
	return key, true
}

// isAbs reports whether p (forward slashes) is absolute for the OS.
func (e Env) isAbs(p string) bool {
	if e.OS == "windows" {
		return driveRe.MatchString(p) && (len(p) == 2 || p[2] == '/') || strings.HasPrefix(p, "//")
	}
	return strings.HasPrefix(p, "/")
}

// clean tidies an absolute path: no "." or "..", no doubled slashes, a
// capital drive letter, and on Windows no trailing dots or spaces in a
// name, nor an alternate data stream.
func (e Env) clean(p string) string {
	if e.OS != "windows" {
		return path.Clean(p)
	}
	unc := strings.HasPrefix(p, "//")
	if unc {
		p = "/" + strings.TrimLeft(p, "/")
	}
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if i == 0 && driveRe.MatchString(s) {
			parts[i] = strings.ToUpper(s[:1]) + ":"
			continue
		}
		if j := strings.Index(s, ":"); j > 0 {
			s = s[:j] // file.txt:stream is file.txt
		}
		if s != "." && s != ".." {
			s = strings.TrimRight(s, ". ")
		}
		parts[i] = s
	}
	p = strings.Join(parts, "/")
	if driveRe.MatchString(p) {
		rest := path.Clean("/" + p[2:])
		return p[:2] + rest
	}
	p = path.Clean(p)
	if unc {
		p = "/" + p
	}
	return p
}

// join resolves p against the folder dir.
func (e Env) join(dir, p string) string {
	if p == "" {
		return dir
	}
	if e.isAbs(p) {
		return e.clean(p)
	}
	if e.OS == "windows" && strings.HasPrefix(p, "/") && driveRe.MatchString(dir) {
		return e.clean(dir[:2] + p) // \x is on the current drive
	}
	return e.clean(dir + "/" + p)
}

// within reports whether p is root or under it.
func (e Env) within(root, p string) bool {
	if root == "" {
		return false
	}
	root, p = e.clean(slash(root)), e.clean(slash(p))
	if e.caseless() {
		root, p = strings.ToLower(root), strings.ToLower(p)
	}
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/")
}

// resolved is a path worked out, with what is known of it.
type resolved struct {
	path string
	// real is path with its links followed, when that differs.
	real string
	// pattern is the whole of a glob, when it is known.
	pattern string
	zone    Zone
	glob    bool
	dynamic bool
}

// resolve turns a path as written into an absolute path and a zone.
// prefix is the part known before run time when dynamic is set; glob says
// the text has wildcards. dialect matters on Windows, where Git Bash names
// C:\ as /c and its own folders as /usr, /tmp, ...
func (e Env) resolve(text, prefix string, dynamic, glob bool, cwd, dialect string) resolved {
	known := text
	if dynamic {
		known = prefix
	}
	known = slash(known)
	// wild is the part of a glob from the name with its first wildcard on.
	// The "?" of a \\?\ prefix is no wildcard: with none after it, the path
	// is no glob.
	wild := ""
	if glob {
		head := ""
		if e.OS == "windows" && strings.HasPrefix(known, "//?/") {
			head, known = known[:4], known[4:]
		}
		known, wild = splitGlob(known)
		known = head + known
		glob = wild != ""
	}
	r := resolved{glob: glob, dynamic: dynamic}
	if key, ok := registryKey(text); ok && e.OS == "windows" {
		r.path, r.zone = key, ZoneRegistry
		return r
	}
	full, special := e.locate(known, cwd, dialect)
	// A pattern that climbs with ".." after a wildcard is cleaned as if
	// each wildcard named one folder, so the rules see where it most likely
	// leads, as they would the same path without the wildcard: in an
	// unknown folder too, and when the rest of the path is only known at run
	// time. Its zone is unknown below, since a wildcard may name a link and
	// "**" any depth. Cleaned, no ".." is left after a wildcard.
	climbs := wild != "" && slices.Contains(strings.Split(wild, "/"), "..")
	if climbs {
		folder, rest := splitGlob(e.clean(strings.TrimSuffix(full, "/") + "/" + wild))
		full, wild = e.clean(folder), rest
	}
	r.path = full
	switch {
	case special != "":
		r.zone = special
	case cwd == "" && !e.isAbs(full):
		r.zone = ZoneUnknown
	case dynamic:
		// Only a known prefix that already leaves the workspace decides:
		// rm -rf ~/$X is in the home folder whatever $X is.
		z := e.zoneOf(full)
		if prefix == "" || z == ZoneWorkspace || z == ZoneBuild || z == ZoneProtected || z == ZoneRitam {
			z = ZoneUnknown
		}
		r.zone = z
	default:
		r.zone = e.zoneOf(full)
		if real := e.realPath(known, full, cwd); real != "" {
			r.real = real
			r.zone = worse(r.zone, e.zoneOf(real))
		}
	}
	if climbs {
		r.zone = worse(r.zone, ZoneUnknown)
	}
	if glob && !dynamic && r.zone == ZoneUnknown {
		r.dynamic = true
	}
	// A path known only at run time goes on past its pattern, so it has no
	// whole one.
	if wild != "" && !dynamic {
		r.pattern = strings.TrimSuffix(full, "/") + "/" + wild
	}
	return r
}

// splitGlob cuts a pattern (forward slashes) at the folder before its first
// wildcard, an extglob group's "+(", "@(" or "!(" among them: known ends
// with that folder's "/", or is "" when the first name has a wildcard; wild
// is the rest. A text with no wildcard is all known.
func splitGlob(p string) (known, wild string) {
	i := strings.IndexAny(p, "*?[")
	for _, open := range []string{"+(", "@(", "!("} {
		if k := strings.Index(p, open); k >= 0 && (i < 0 || k < i) {
			i = k
		}
	}
	if i < 0 {
		return p, ""
	}
	cut := strings.LastIndex(p[:i], "/") + 1
	return p[:cut], p[cut:]
}

// realPath is the path full names with every link and junction on it
// followed, or "" when that is full itself or nothing resolves links. known
// is the path as written (its fixed part, for a glob), before cwd is joined.
//
// On Linux and macOS the kernel applies ".." to the folder it has reached,
// links followed: with tl a link to /tmp, tl/../x is /x, where cleaning the
// text gives the workspace's x. A path written with ".." is walked the way
// the kernel walks it. Windows removes ".." from a path before the file
// system sees it, so there the cleaned path is the one resolved.
func (e Env) realPath(known, full, cwd string) string {
	if e.Resolve == nil {
		return ""
	}
	walked := full
	if e.OS != "windows" {
		written := known
		if !e.isAbs(written) {
			written = slash(cwd) + "/" + written
		}
		if strings.Contains("/"+written+"/", "/../") {
			walked = e.physical(written)
		}
	}
	real := e.rooted(e.clean(slash(e.Resolve(walked))))
	if e.samePath(real, full) {
		return ""
	}
	return real
}

// rooted gives the resolved path real back below the root folder that
// holds it, as that root is written. The zones and the rules' globs name the
// workspace, home, ritam and temp folders as given; a root reached through a
// link of its own (a junction, a linked home folder, a subst drive, an 8.3
// short name) would otherwise put every path in it outside, and a
// credential file read through a link to the real home folder would not be
// under ~. The deepest root whose real folder holds the path decides, so a
// workspace inside a linked home folder is still the workspace; of roots
// with the same real folder the first does, the workspace before the others,
// so a file reached through a link to the workspace is the workspace's, and
// a protected file there is protected.
//
// A root inside the workspace, the build folder among them, is left out:
// the agent can put a link in its place, to anywhere, and what the link
// reaches would then pass for that root's.
func (e Env) rooted(real string) string {
	best, depth := "", -1
	for i, root := range append([]string{e.Workspace, e.Outer, e.Home, e.RitamHome}, e.Temp...) {
		if root == "" || i > 0 && e.within(e.Workspace, root) {
			continue
		}
		w := e.clean(slash(root))
		r := e.clean(slash(e.Resolve(w)))
		if d := len(segments(r)); d > depth && e.within(r, real) {
			best, depth = w, d
		}
	}
	if depth < 0 {
		return real
	}
	if rest := segments(e.clean(real))[depth:]; len(rest) > 0 {
		return e.clean(best + "/" + strings.Join(rest, "/"))
	}
	return best
}

// segments are the names in a path, the drive or share included.
func segments(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r == '/' })
}

// physical walks the absolute path p as the kernel does: ".." leaves the
// real folder reached so far, so a link before it counts.
func (e Env) physical(p string) string {
	out := "/"
	for s := range strings.SplitSeq(p, "/") {
		if s == ".." {
			out = path.Dir(e.clean(slash(e.Resolve(out))))
		} else {
			out = path.Join(out, s) // "" and "." leave out as it is
		}
	}
	return out
}

// locate makes p absolute against cwd. special is a zone decided by the
// form of the path alone: a device, the null device, a network share.
func (e Env) locate(p, cwd, dialect string) (full string, special Zone) {
	if p == "" {
		return e.clean(slash(cwd)), ""
	}
	if e.OS == "windows" {
		if strings.HasPrefix(p, "//?/") || strings.HasPrefix(p, "//./") {
			rest := p[4:]
			switch {
			case strings.HasPrefix(strings.ToLower(rest), "unc/"):
				p = "//" + rest[4:] // \\?\UNC\srv\share and \\.\UNC\srv\share are UNC
			case len(rest) > 2 && driveRe.MatchString(rest) && rest[2] == '/':
				p = rest // \\?\C:\x and \\.\C:\x are C:\x
			case e.Resolve != nil && strings.HasPrefix(strings.ToLower(rest), "volume{") && strings.Contains(rest, "/"):
				// This is a file on a volume named by its GUID, and the
				// resolver gives its drive path when the volume is mounted.
				// Nothing else here is put to the resolver: opening a pipe
				// or a port to ask where it leads could pass for a client
				// connecting, and a bare volume is no file. An answer that
				// is no drive or share path leaves the file a device.
				real := slash(e.Resolve(p))
				if !driveRe.MatchString(real) && !strings.HasPrefix(real, "//") ||
					strings.HasPrefix(real, "//?/") || strings.HasPrefix(real, "//./") {
					return p, ZoneDevice
				}
				p = real
			default:
				// The rest names no file on a drive: the volume itself
				// (\\.\C:), a disk (\\.\PhysicalDrive0), a pipe, a port,
				// GLOBALROOT's devices, an unmounted volume, or a drive
				// letter with no folder after it.
				return p, ZoneDevice
			}
		}
		base := p[strings.LastIndex(p, "/")+1:]
		if m := reservedRe.FindStringSubmatch(base); m != nil {
			if n := strings.ToLower(m[1]); n == "nul" || n == "con" {
				return p, ZoneNull
			}
			return p, ZoneDevice
		}
		if dialect == Bash {
			if z, mapped, ok := e.msys(p); ok {
				if z != "" {
					return p, z
				}
				p = mapped
			}
		}
		if strings.HasPrefix(p, "//") {
			return e.clean(p), ZoneUNC
		}
		if m := wslDriveRe.FindStringSubmatch(p); m != nil {
			p = strings.ToUpper(m[1]) + ":/" + p[len(m[0]):]
		}
		// C:foo is relative to drive C's own folder, unknown unless C is
		// the drive of cwd.
		if driveRe.MatchString(p) && (len(p) > 2 && p[2] != '/') {
			if !strings.EqualFold(p[:2], firstN(slash(cwd), 2)) {
				return p, ZoneUnknown
			}
			p = slash(cwd) + "/" + p[2:]
		}
	} else {
		if strings.HasPrefix(p, "//") && dialect != Bash {
			return e.clean(p), ZoneUNC
		}
		switch {
		case p == "/dev/null" || p == "/dev/stdout" || p == "/dev/stderr" || p == "/dev/stdin" || p == "/dev/tty" ||
			p == "/dev/zero" || p == "/dev/urandom" || p == "/dev/random" || strings.HasPrefix(p, "/dev/fd/"):
			return p, ZoneNull
		case strings.HasPrefix(p, "/dev/"):
			return p, ZoneDevice
		}
	}
	if strings.HasPrefix(strings.ToLower(p), "smb://") {
		return p, ZoneUNC
	}
	if cwd == "" && !e.isAbs(p) {
		return p, ""
	}
	return e.join(slash(cwd), p), ""
}

func firstN(s string, n int) string {
	if len(s) < n {
		return s
	}
	return s[:n]
}

// msys maps the paths Git Bash on Windows understands: /c/x is C:\x, /tmp
// is the user's temp folder, /dev/null the null device, and /usr, /etc,
// /bin and / itself are inside Git's install, which counts as system.
func (e Env) msys(p string) (Zone, string, bool) {
	switch {
	case p == "/dev/null" || p == "/dev/stdout" || p == "/dev/stderr" || p == "/dev/stdin" || p == "/dev/tty" ||
		p == "/dev/zero" || p == "/dev/urandom" || p == "/dev/random" || strings.HasPrefix(p, "/dev/fd/"):
		return ZoneNull, "", true
	case strings.HasPrefix(p, "/dev/"):
		return ZoneDevice, "", true
	case strings.HasPrefix(p, "//"):
		return "", p, true
	}
	if m := msysDriveRe.FindStringSubmatch(p); m != nil {
		return "", strings.ToUpper(m[1]) + ":/" + p[len(m[0]):], true
	}
	if p == "/tmp" || strings.HasPrefix(p, "/tmp/") {
		if t, ok := e.variable("TEMP"); ok {
			return "", t + strings.TrimPrefix(p, "/tmp"), true
		}
		return ZoneTemp, "", true
	}
	if strings.HasPrefix(p, "/mnt/") {
		return "", "", false
	}
	if strings.HasPrefix(p, "/") {
		return ZoneSystem, "", true
	}
	return "", "", false
}

// systemDirs are the operating system's folders on Linux and macOS.
var systemDirs = []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/opt", "/boot",
	"/proc", "/sys", "/var", "/System", "/Library", "/Applications", "/private/etc", "/private/var", "/root", "/srv",
	"/snap"}

// zoneOf decides the zone of an absolute path.
func (e Env) zoneOf(p string) Zone {
	if p == "" || !e.isAbs(p) {
		return ZoneUnknown
	}
	ws := slash(e.Workspace)
	switch {
	case e.ritam(p):
		return ZoneRitam
	case e.protected(p):
		return ZoneProtected
	case e.Build != "" && e.within(e.Build, p):
		return ZoneBuild
	case ws != "" && e.within(ws, p):
		return ZoneWorkspace
	}
	for _, t := range e.Temp {
		if e.within(t, p) {
			return ZoneTemp
		}
	}
	if e.OS != "windows" && (p == "/tmp" || strings.HasPrefix(p, "/tmp/") || strings.HasPrefix(p, "/var/tmp/") ||
		strings.HasPrefix(p, "/private/tmp/") || strings.HasPrefix(p, "/private/var/folders/")) {
		return ZoneTemp
	}
	if e.Home != "" && e.within(e.Home, p) {
		return ZoneHome
	}
	if e.system(p) {
		return ZoneSystem
	}
	return ZoneOutside
}

func (e Env) system(p string) bool {
	if e.OS == "windows" {
		if len(p) <= 3 && driveRe.MatchString(p) {
			return true // a drive's root
		}
		for _, v := range []string{"WINDIR", "PROGRAMDATA"} {
			if d, ok := e.variable(v); ok && e.within(d, p) {
				return true
			}
		}
		lower := strings.ToLower(p)
		return len(lower) > 3 && (strings.HasPrefix(lower[3:], "windows") && (len(lower) == 10 || lower[10] == '/') ||
			strings.HasPrefix(lower[3:], "program files") || strings.HasPrefix(lower[3:], "programdata"))
	}
	if p == "/" {
		return true
	}
	for _, d := range systemDirs {
		if e.within(d, p) {
			return true
		}
	}
	return false
}

func (e Env) ritam(p string) bool {
	if ws := slash(e.Workspace); ws != "" {
		if e.within(ws+"/.ritam", p) || e.samePath(ws+"/ritam.yaml", p) {
			return true
		}
	}
	if out := slash(e.Outer); out != "" && !e.within(e.Workspace, p) {
		if e.within(out+"/.ritam", p) || e.samePath(out+"/ritam.yaml", p) {
			return true
		}
	}
	return e.RitamHome != "" && e.within(e.RitamHome, p)
}

// outside reports whether p, a path in the workspace a lane is in, is
// outside the lane: there the workspace's own names apply (Outer).
func (e Env) outside(p string) bool {
	return e.Outer != "" && !e.within(e.Workspace, p)
}

func (e Env) protected(p string) bool {
	list := e.Protected
	if list == nil {
		list = DefaultProtected
	}
	ws := slash(e.Workspace)
	if e.outside(p) {
		ws = slash(e.Outer)
	}
	for _, pat := range list {
		pat = slash(pat)
		if !e.isAbs(pat) {
			if ws == "" {
				continue
			}
			pat = ws + "/" + pat
		}
		if strings.ContainsAny(pat, "*?") {
			if e.globMatch(pat, p) {
				return true
			}
		} else if e.within(pat, p) {
			return true
		}
	}
	return false
}

func (e Env) samePath(a, b string) bool {
	a, b = e.clean(slash(a)), e.clean(slash(b))
	if e.caseless() {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// zoneRank orders zones from harmless to dangerous, for picking the worse
// of two.
var zoneRank = map[Zone]int{ZoneNull: 0, ZoneBuild: 1, ZoneWorkspace: 2, ZoneTemp: 3, ZoneProtected: 4, ZoneRitam: 5,
	ZoneHome: 6, ZoneOutside: 7, ZoneUnknown: 8, ZoneUNC: 9, ZoneSystem: 10, ZoneDevice: 11, ZoneRegistry: 12}

func worse(a, b Zone) Zone {
	if zoneRank[b] > zoneRank[a] {
		return b
	}
	return a
}

// MatchGlob reports whether the path p (as Path.Path holds it) matches the
// rules-file glob pattern: "**" any number of folders, "*" anything within
// one name, "?" one character; "dir/**" matches dir itself too. Pattern
// placeholders: "~" the home folder, "{workspace}", "{build}", and
// %APPDATA%-style variables. A pattern starting with "**/" matches at any
// depth. A placeholder with no value never matches.
func (e Env) MatchGlob(pattern, p string) bool {
	pat, ok := e.expandFor(pattern, p)
	if !ok {
		return false
	}
	return e.globMatch(pat, p)
}

// expandFor expands pattern for the path p: "{workspace}" is the lane for
// a path in it, and the workspace itself for one outside it (Outer).
func (e Env) expandFor(pattern, p string) (string, bool) {
	if e.outside(p) {
		o := e
		o.Workspace = e.Outer
		return o.expandPattern(pattern)
	}
	return e.expandPattern(pattern)
}

var pctVarRe = regexp.MustCompile(`%([A-Za-z_]+)%`)

func (e Env) expandPattern(pattern string) (string, bool) {
	pat := slash(pattern)
	ok := true
	switch {
	case pat == "~" || strings.HasPrefix(pat, "~/"):
		if e.Home == "" {
			return "", false
		}
		pat = slash(e.Home) + pat[1:]
	case strings.HasPrefix(pat, "{workspace}"):
		if e.Workspace == "" {
			return "", false
		}
		pat = slash(e.Workspace) + strings.TrimPrefix(pat, "{workspace}")
	case strings.HasPrefix(pat, "{build}"):
		if e.Build == "" {
			return "", false
		}
		pat = slash(e.Build) + strings.TrimPrefix(pat, "{build}")
	}
	pat = pctVarRe.ReplaceAllStringFunc(pat, func(m string) string {
		v, found := e.variable(strings.Trim(m, "%"))
		if !found {
			ok = false
		}
		return v
	})
	return pat, ok
}

// globMatch matches an expanded pattern against a path.
func (e Env) globMatch(pat, p string) bool {
	p = slash(p)
	if e.caseless() || strings.HasPrefix(p, "HK") {
		pat, p = strings.ToLower(pat), strings.ToLower(p)
	}
	ps := strings.Split(strings.Trim(pat, "/"), "/")
	xs := strings.Split(strings.Trim(p, "/"), "/")
	if strings.HasPrefix(pat, "**/") {
		ps = strings.Split(strings.TrimPrefix(pat, "**/"), "/")
		for i := range xs {
			if matchSegs(ps, xs[i:]) {
				return true
			}
		}
		return false
	}
	return matchSegs(ps, xs)
}

func matchSegs(ps, xs []string) bool {
	for len(ps) > 0 {
		if ps[0] == "**" {
			rest := ps[1:]
			for i := 0; i <= len(xs); i++ {
				if matchSegs(rest, xs[i:]) {
					return true
				}
			}
			return false
		}
		if len(xs) == 0 {
			return false
		}
		if ok, _ := path.Match(ps[0], xs[0]); !ok {
			return false
		}
		ps, xs = ps[1:], xs[1:]
	}
	return len(xs) == 0
}

// OverlapGlob reports whether some path could match both the rules-file
// glob rulePattern, as MatchGlob takes it, and pathPattern, a wildcard
// pattern as Path.Pattern holds it. "**" on either side stands for any
// number of folders. Unsure, it answers yes: a rule that names files must
// not miss one a pattern reaches.
func (e Env) OverlapGlob(rulePattern, pathPattern string) bool {
	if e.outside(pathPattern) {
		o := e
		o.Workspace = e.Outer
		e = o
	}
	rule, p, ok := e.globNames(rulePattern, pathPattern)
	return ok && namesMeet(rule, p, false)
}

// CoversGlob reports whether every path pathPattern could match also
// matches rulePattern. Unsure, it answers no: an exception must not hide a
// file the rule names.
func (e Env) CoversGlob(rulePattern, pathPattern string) bool {
	rule, p, ok := e.globNames(rulePattern, pathPattern)
	return ok && namesMeet(rule, p, true)
}

// globNames expands a rules-file glob and splits it and a path pattern into
// their names, case folded where the OS folds it, as globMatch does.
func (e Env) globNames(rulePattern, pathPattern string) (rule, p []string, ok bool) {
	pat, ok := e.expandPattern(rulePattern)
	if !ok {
		return nil, nil, false
	}
	pp := slash(pathPattern)
	if e.caseless() || strings.HasPrefix(pp, "HK") {
		pat, pp = strings.ToLower(pat), strings.ToLower(pp)
	}
	return strings.Split(strings.Trim(pat, "/"), "/"), strings.Split(strings.Trim(pp, "/"), "/"), true
}

// namesMeet walks a rule's names against a path pattern's. With cover
// unset it reports whether some path matches both; with cover set, whether
// every path the pattern matches also matches the rule. A rule's "**" takes
// any run of the pattern's names, its "**" included. A pattern's "**" meets
// any run of the rule's names, but only a rule's "**" covers it. A name the
// rule gives after its "**" names a file wherever it is (see nameMeets).
func namesMeet(rule, p []string, cover bool) bool {
	type at struct{ i, j int }
	memo := map[at]bool{}
	var meet func(i, j int) bool
	meet = func(i, j int) bool {
		if v, ok := memo[at{i, j}]; ok {
			return v
		}
		var r bool
		switch {
		case i < len(rule) && rule[i] == "**":
			r = meet(i+1, j) || j < len(p) && meet(i, j+1)
		case j < len(p) && p[j] == "**":
			r = !cover && (meet(i, j+1) || i < len(rule) && meet(i+1, j))
		case i == len(rule) || j == len(p):
			r = i == len(rule) && j == len(p)
		default:
			r = nameMeets(rule[i], p[j], cover, slices.Contains(rule[:i], "**")) && meet(i+1, j+1)
		}
		memo[at{i, j}] = r
		return r
	}
	return meet(0, 0)
}

// nameMeets weighs one name of a rule against one of a path pattern, part
// by part (globParts), as namesMeet weighs names: some name matches both,
// or, with cover set, every name the pattern's matches the rule's. A rule's
// "*" takes any run of the pattern's parts, so *.pub covers id_*.pub; a
// pattern's "*" meets any run of the rule's, but only a rule's "*" covers
// it. An extglob group is taken for a "*" that may also stand for a leading
// dot and spells what it may: what it holds is not weighed.
//
// Two limits keep a broad pattern from meeting every name; neither can
// widen an exception, which a wildcard is never covered by unless the rule
// has one there too. A wildcard that starts the pattern's name does not
// stand for a leading dot, as in bash, zsh and ripgrep: a dot file is
// reached by a name that starts with a dot. And a name the rule gives after
// its "**" (anywhere), a file of that name wherever it is, is met only by a
// pattern that spells some of it (see spells): *.pem meets **/*.pem and
// .env* meets **/.env, but build/* does not meet **/CLAUDE.md, the whole of
// which its "*" would have to stand for, nor *.go **/vite.config.*.
func nameMeets(rule, p string, cover, anywhere bool) bool {
	x, y := globParts(rule, false), globParts(p, true)
	if len(x) > 0 && x[0] == "." && len(y) > 0 && wildPart(y[0]) {
		return false
	}
	type at struct {
		i, j    int
		spelled bool
	}
	memo := map[at]bool{}
	var meet func(i, j int, spelled bool) bool
	meet = func(i, j int, spelled bool) bool {
		k := at{i, j, spelled}
		if v, ok := memo[k]; ok {
			return v
		}
		var r bool
		switch {
		case i < len(x) && x[i] == "*":
			r = meet(i+1, j, spelled) || j < len(y) && meet(i, j+1, spelled)
		case j < len(y) && (y[j] == "*" || isGroup(y[j])):
			spelled = spelled || isGroup(y[j])
			r = !cover && (meet(i, j+1, spelled) || i < len(x) && meet(i+1, j, spelled))
		case i == len(x) || j == len(y):
			r = i == len(x) && j == len(y) && spelled
		case cover:
			r = charCovers(x[i], y[j]) && meet(i+1, j+1, spelled)
		default:
			r = charsMeet(x[i], y[j]) && meet(i+1, j+1, spelled || spells(x, i) && x[i] == y[j])
		}
		memo[k] = r
		return r
	}
	// Only a name with something to spell needs spelling.
	needs := false
	for i := range x {
		needs = needs || spells(x, i)
	}
	return meet(0, 0, cover || !anywhere || !needs)
}

// spells reports whether the rule's part x[i], found in the same place in
// a pattern, spells some of the rule's name: a letter or a digit, or the
// name's first character. A "." inside a name is in nearly every file's.
func spells(x []string, i int) bool {
	if wildPart(x[i]) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(x[i])
	return i == 0 || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// wildPart reports whether a part of a name is "*", "?" or a character
// class. An extglob group is not weighed as one (see nameMeets).
func wildPart(part string) bool { return part == "*" || part == "?" || isClass(part) }

// globParts splits one name into "*", "?", a character class "[...]"
// whole, and single characters. A rule's name is read as Go's path.Match
// reads it. A path pattern's (shell set) is read as a shell reads it: a
// class may start with "!" or "^", take "]" as its first member and hold
// "[:alpha:]"-style classes, and an extglob group ("@(a|b)", "!(*.pub)",
// groups nested in it included) is one part. Unclosed, "[" and "(" are
// characters.
func globParts(s string, shell bool) []string {
	var out []string
	for i := 0; i < len(s); {
		end := -1
		switch {
		case shell && i+1 < len(s) && s[i+1] == '(' && strings.IndexByte("?*+@!", s[i]) >= 0:
			end = groupEnd(s, i+1)
		case s[i] == '[' && shell:
			end = classEnd(s, i)
		case s[i] == '[':
			if j := strings.IndexByte(s[i+1:], ']'); j > 0 {
				end = i + j + 2
			}
		}
		if end < 0 {
			_, n := utf8.DecodeRuneInString(s[i:])
			end = i + n
		}
		out = append(out, s[i:end])
		i = end
	}
	return out
}

// groupEnd is the index just past the ")" that closes the "(" at s[i], or
// -1 when none does.
func groupEnd(s string, i int) int {
	depth := 0
	for j := i; j < len(s); j++ {
		switch s[j] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return j + 1
			}
		}
	}
	return -1
}

// classEnd is the index just past the "]" that closes a shell's class
// opening at s[i], or -1 when none does. A "]" first, after any "!" or "^",
// is a member, and so is one that closes a "[:alpha:]", "[=a=]" or "[.a.]"
// inside.
func classEnd(s string, i int) int {
	j := i + 1
	if j < len(s) && (s[j] == '!' || s[j] == '^') {
		j++
	}
	if j < len(s) && s[j] == ']' {
		j++
	}
	for ; j < len(s); j++ {
		switch {
		case s[j] == ']':
			return j + 1
		case s[j] == '[' && j+1 < len(s) && strings.IndexByte(":=.", s[j+1]) >= 0:
			if k := strings.Index(s[j+2:], s[j+1:j+2]+"]"); k >= 0 {
				j += k + 3
			}
		}
	}
	return -1
}

func isClass(part string) bool { return len(part) > 2 && part[0] == '[' }

func isGroup(part string) bool { return len(part) > 2 && part[1] == '(' }

// charsMeet reports whether one character could match both parts: x a
// rule's, y a path pattern's. Two classes, or one that is not well formed,
// are taken to share one: unsure, yes.
func charsMeet(x, y string) bool {
	switch {
	case x == "?" || y == "?" || isClass(x) && isClass(y):
		return true
	case isClass(x):
		ok, err := path.Match(x, y)
		return ok || err != nil
	case isClass(y):
		return classHolds(y, x)
	}
	return x == y
}

// classHolds reports whether a shell's class could match the character c.
// A negated class, or one holding a named class such as "[:alpha:]", is
// not weighed: unsure, yes.
func classHolds(class, c string) bool {
	body := class[1 : len(class)-1]
	if body[0] == '!' || body[0] == '^' || strings.Contains(body, "[") {
		return true
	}
	r, _ := utf8.DecodeRuneInString(c)
	for i := 0; i < len(body); {
		lo, n := utf8.DecodeRuneInString(body[i:])
		i += n
		hi := lo
		if i+1 < len(body) && body[i] == '-' {
			hi, n = utf8.DecodeRuneInString(body[i+1:])
			i += 1 + n
		}
		if lo <= r && r <= hi {
			return true
		}
	}
	return false
}

// charCovers reports whether every character the pattern's part y could be
// matches the rule's part x. A class covers only a character in it or the
// same class.
func charCovers(x, y string) bool {
	switch {
	case x == "?":
		return true
	case y == "?":
		return false
	case isClass(y):
		return x == y
	case isClass(x):
		ok, _ := path.Match(x, y)
		return ok
	}
	return x == y
}
