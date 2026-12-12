package changecheck

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"ritam/internal/domain"
)

// CheckDeps is the id of the check on dependency manifests and lock files.
const CheckDeps = "CC-DEPS"

// manifestKind is how a manifest's dependencies are read.
type manifestKind int

const (
	// manifestOther is read for nothing: "manifest changed".
	manifestOther manifestKind = iota
	manifestGoMod
	manifestPackageJSON
	manifestCargo
	manifestCsproj
	// manifestLock is a lock file, written by a tool from its manifest.
	manifestLock
)

// manifest is one kind of dependency manifest or lock file, by its name.
type manifest struct {
	// name is a glob of the file's name, lower case.
	name string
	kind manifestKind
	// pair is the manifest a lock file is written from, in its folder.
	pair string
}

// manifests are the dependency manifests and lock files, the first that
// matches a name deciding. The lock files the review's rule on hand-edited
// lock files names are among them, so a run without the rules finds them
// too.
var manifests = []manifest{
	{"go.mod", manifestGoMod, ""},
	{"go.sum", manifestLock, "go.mod"},
	{"package.json", manifestPackageJSON, ""},
	{"package-lock.json", manifestLock, "package.json"},
	{"npm-shrinkwrap.json", manifestLock, "package.json"},
	{"yarn.lock", manifestLock, "package.json"},
	{"pnpm-lock.yaml", manifestLock, "package.json"},
	{"bun.lock", manifestLock, "package.json"},
	{"bun.lockb", manifestLock, "package.json"},
	{"requirements*.txt", manifestOther, ""},
	{"pyproject.toml", manifestOther, ""},
	{"poetry.lock", manifestLock, "pyproject.toml"},
	{"uv.lock", manifestLock, "pyproject.toml"},
	{"pdm.lock", manifestLock, "pyproject.toml"},
	{"pipfile.lock", manifestLock, "Pipfile"},
	{"pipfile*", manifestOther, ""},
	{"cargo.toml", manifestCargo, ""},
	{"cargo.lock", manifestLock, "Cargo.toml"},
	{"*.csproj", manifestCsproj, ""},
	{"packages.config", manifestOther, ""},
	{"packages.lock.json", manifestLock, ""},
	{"vcpkg.json", manifestOther, ""},
	{"conanfile.*", manifestOther, ""},
	{"gemfile.lock", manifestLock, "Gemfile"},
	{"gemfile*", manifestOther, ""},
	{"composer.json", manifestOther, ""},
	{"composer.lock", manifestLock, "composer.json"},
	{"gradle.lockfile", manifestLock, ""},
	{"flake.lock", manifestLock, ""},
}

// manifestOf is the manifest a path names, and whether it names one.
func manifestOf(p string) (manifest, bool) {
	name := strings.ToLower(path.Base(p))
	for _, m := range manifests {
		if ok, err := path.Match(m.name, name); err == nil && ok {
			return m, true
		}
	}
	return manifest{}, false
}

// Deps is CC-DEPS: a change to what a project depends on, which a reviewer
// must look at (suspicious): a dependency runs with the project's rights
// on every machine that builds it. Each changed manifest or lock file is a
// finding. The modules go.mod requires and the dependencies Cargo.toml and
// package.json name are compared, and the message lists what was added,
// removed and changed; a package.json, or a .csproj, whose dependencies did
// not change is no finding. A lock file that changed while the manifest it
// is written from did not is said to have.
type Deps struct{}

// ID is CheckDeps.
func (Deps) ID() string { return CheckDeps }

// Run checks each file of the change set that is a manifest or a lock
// file, or that the review's rule on lock files fires on.
func (Deps) Run(ctx context.Context, in Input, _ []Hunk) []domain.ChangeFinding {
	fired := ownedHits(ctx, in, CheckDeps)
	present := map[string]bool{}
	for _, f := range in.CS.Files {
		present[f.Path] = true
	}
	var out []domain.ChangeFinding
	for _, f := range sortedFiles(in.CS.Files) {
		m, isManifest := manifestOf(f.Path)
		at := f.Path
		if !isManifest && f.Op == domain.FileRenamed {
			if m, isManifest = manifestOf(f.OldPath); isManifest {
				at = f.OldPath
			}
		}
		var rule string
		if r := fired[at]; len(r) > 0 {
			rule = r[0].ID
		}
		if !isManifest && rule == "" {
			continue
		}
		if !isManifest {
			m = manifest{kind: manifestLock}
		}
		var msg string
		switch {
		case f.Op == domain.FileRenamed:
			msg = "Moves a dependency manifest or lock file."
		case !contentChanged(f) && rule == "":
			continue
		default:
			msg = depsMessage(in, f, m, present)
		}
		if msg == "" {
			continue
		}
		out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: at, Message: msg, Rule: rule})
	}
	return out
}

// depsMessage says what changed in one manifest or lock file; "" for a
// package.json or a .csproj whose dependencies did not.
func depsMessage(in Input, f domain.FileChange, m manifest, present map[string]bool) string {
	name := path.Base(f.Path)
	switch m.kind {
	case manifestLock:
		dir := path.Dir(f.Path)
		switch {
		case m.pair == "":
			return "A lock file changed."
		case present[path.Join(dir, m.pair)]:
			return fmt.Sprintf("A lock file changed, with %s.", m.pair)
		}
		return fmt.Sprintf("%s changed without %s.", name, m.pair)
	case manifestOther:
		return "A dependency manifest changed."
	}
	old, cur, err := contents(in, f)
	if err != nil {
		return fmt.Sprintf("%s changed, and its dependencies could not be compared: %v.", name, err)
	}
	switch m.kind {
	case manifestGoMod:
		if what := keyChanges(goRequires(old), goRequires(cur)); what != "" {
			return "Changes the modules go.mod requires: " + what + "."
		}
		return "go.mod changed; the modules it requires did not."
	case manifestCargo:
		if what := keyChanges(cargoDeps(old), cargoDeps(cur)); what != "" {
			return "Changes the dependencies of Cargo.toml: " + what + "."
		}
		return "Cargo.toml changed; its dependencies did not."
	case manifestCsproj:
		if what := keyChanges(packageReferences(old), packageReferences(cur)); what != "" {
			return "Changes the packages the project references: " + what + "."
		}
		return ""
	}
	a, errA := packageDeps(old)
	b, errB := packageDeps(cur)
	if errA != nil || errB != nil {
		return "package.json changed, and whether its dependencies did could not be told: it does not read as JSON."
	}
	if what := keyChanges(a, b); what != "" {
		return "Changes the dependencies of package.json: " + what + "."
	}
	return ""
}

// goRequires reads the modules a go.mod requires, each with its version:
// the require lines, one by one or in a block.
func goRequires(data []byte) map[string]string {
	out := map[string]string{}
	block := false
	for line := range strings.SplitSeq(string(data), "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(strings.Replace(line, "(", " ( ", 1))
		switch {
		case block && len(fields) > 0 && fields[0] == ")":
			block = false
		case block && len(fields) >= 2:
			out[unquote(fields[0])] = fields[1]
		case len(fields) >= 2 && fields[0] == "require" && fields[1] == "(":
			block = true
		case len(fields) >= 3 && fields[0] == "require":
			out[unquote(fields[1])] = fields[2]
		}
	}
	return out
}

// unquote is a go.mod path without the quotes it may be written in.
func unquote(s string) string {
	if u, err := strconv.Unquote(s); err == nil {
		return u
	}
	return s
}

// cargoTables are the tables of a Cargo.toml that hold dependencies.
var cargoTables = []string{"dependencies", "dev-dependencies", "build-dependencies", "dev_dependencies",
	"build_dependencies"}

// cargoDeps reads the dependencies a Cargo.toml names, each with the text
// that says which, so a changed one is told apart: the keys of its
// [dependencies], [dev-dependencies] and [build-dependencies] tables,
// also under [target.<cfg>] and [workspace], and tables such as
// [dependencies.serde]. A key is named by its first part, so serde.version
// and serde.features are both serde's.
func cargoDeps(data []byte) map[string]string {
	out := map[string]string{}
	inTable, dep, last := false, "", ""
	for line := range strings.SplitSeq(string(data), "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "#") || l == "" {
			continue
		}
		if strings.HasPrefix(l, "[") {
			parts := tomlKey(strings.Trim(l, "[] \t"))
			inTable, dep, last = false, "", ""
			switch n := len(parts); {
			case n >= 1 && slices.Contains(cargoTables, parts[n-1]):
				inTable = true
			case n >= 2 && slices.Contains(cargoTables, parts[n-2]):
				dep = parts[n-1]
				out[dep] += ""
			}
			continue
		}
		switch {
		case dep != "":
			out[dep] += l + "\n"
		case !inTable:
		case strings.Contains(l, "="):
			key, value, _ := strings.Cut(l, "=")
			if parts := tomlKey(strings.TrimSpace(key)); len(parts) > 0 {
				last = parts[0]
				out[last] += strings.TrimSpace(key) + "=" + strings.TrimSpace(value) + "\n"
			}
		case last != "":
			// A value written over several lines goes on.
			out[last] += l + "\n"
		}
	}
	return out
}

// tomlKey splits a dotted TOML key into its parts, a quoted part whole.
func tomlKey(key string) []string {
	var parts []string
	var b strings.Builder
	var quote byte
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			b.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
		case c == '.':
			parts = append(parts, strings.TrimSpace(b.String()))
			b.Reset()
		default:
			b.WriteByte(c)
		}
	}
	return append(parts, strings.TrimSpace(b.String()))
}

// packageSections are the sections of a package.json that name
// dependencies, each by name; packageOther are those that change them
// otherwise, compared whole.
var (
	packageSections = []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"}
	packageOther    = []string{"bundleDependencies", "bundledDependencies", "overrides", "resolutions"}
)

// packageDeps reads the dependencies a package.json names, each with the
// sections and versions it is named in, and the other sections that
// change dependencies, each under its own name. A package of the same
// name shares the key, which still changes when either does.
func packageDeps(data []byte) (map[string]string, error) {
	out := map[string]string{}
	for _, s := range packageSections {
		section, err := jsonSection(data, s)
		if err != nil {
			return nil, err
		}
		for name, version := range section {
			out[name] += s + "=" + version + ";"
		}
	}
	if data == nil {
		return out, nil
	}
	for _, s := range packageOther {
		raw, err := jsonValue(data, s)
		if err != nil {
			return nil, err
		}
		if raw != "" {
			out[s] += raw
		}
	}
	return out, nil
}

// packageReferenceRe finds a .csproj's package references, a tag closed
// at once or with what it holds, and the package each names.
var packageReferenceRe = regexp.MustCompile(`(?is)<PackageReference\b[^>]*?\b(?:Include|Update)\s*=\s*"([^"]*)"[^>]*?(?:/>|>.*?</PackageReference\s*>)`)

// packageReferences reads the packages a .csproj references, each with the
// tag that references it, its spacing evened out, so a changed version is
// told apart.
func packageReferences(data []byte) map[string]string {
	out := map[string]string{}
	for _, m := range packageReferenceRe.FindAllSubmatch(data, -1) {
		out[string(m[1])] += strings.Join(strings.Fields(string(m[0])), " ")
	}
	return out
}
