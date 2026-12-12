package changecheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"ritam/internal/domain"
	"ritam/internal/review/facts"
	"ritam/internal/review/rules"
)

// The ids of the checks on the paths a change touches.
const (
	CheckProtected = "CC-PROTECTED"
	CheckSensitive = "CC-SENSITIVE"
	CheckIgnored   = "CC-IGNORED"
	CheckPerms     = "CC-PERMS"
)

// customProtect starts the ids of the rules review.rules.protect becomes
// (rules.Set.Extend).
const customProtect = "custom.protect."

// pathRuleOwner is the check that reports a path rule's hits on a change,
// or "" when CC-SECRET does. The review's rules say of a tool call's path
// what some checks of the catalogue say of a change, at another severity:
// a tool call that edits a lock file by hand is refused, while a change
// that holds a new lock file needs a reviewer; a protected file a call
// would write is refused, while a change that holds one got past the
// guard. The check whose subject the rule is reports it, once, at the
// catalogue's severity, with the rule's id; CC-SECRET reports every other
// rule.
func pathRuleOwner(id string) string {
	switch {
	case id == "tamper.protected-zone", id == "tamper.ritam-state-write", strings.HasPrefix(id, customProtect):
		return CheckProtected
	case id == "supply.lockfile-edit":
		return CheckDeps
	case id == "persist.project-autorun":
		return CheckSensitive
	}
	return ""
}

// ruleHit is a path rule that fired on a path a change touches.
type ruleHit struct {
	// path is where it fired, as the change set names it: a file's path,
	// or a renamed file's old one.
	path string
	rule *rules.Rule
}

// pathRuleCache keeps the path rules' hits for one Run.
type pathRuleCache struct {
	once sync.Once
	hits []ruleHit
}

// pathRuleHits runs the review's path rules on every path the change set
// touches, in the order of its files, as CC-SECRET places them: a file as
// written, or as deleted, and a renamed file's old name as deleted. Within
// a Run they are run once, for every check that reports some of them. With
// no rules there are none.
func pathRuleHits(ctx context.Context, in Input) []ruleHit {
	find := func() []ruleHit {
		if in.Rules == nil {
			return nil
		}
		s := newScan(in)
		var out []ruleHit
		for _, f := range sortedFiles(in.CS.Files) {
			if ctx.Err() != nil {
				return nil
			}
			out = append(out, s.paths(f)...)
		}
		return out
	}
	if in.paths == nil {
		return find()
	}
	in.paths.once.Do(func() { in.paths.hits = find() })
	return in.paths.hits
}

// ownedHits are the rules owner reports that fired on each path, in the
// order they fired.
func ownedHits(ctx context.Context, in Input, owner string) map[string][]*rules.Rule {
	out := map[string][]*rules.Rule{}
	for _, h := range pathRuleHits(ctx, in) {
		if pathRuleOwner(h.rule.ID) == owner {
			out[h.path] = append(out[h.path], h.rule)
		}
	}
	return out
}

// changedPaths are the paths the change set touches, in the order of its
// files: each file's, and a renamed file's old one after it.
func changedPaths(cs *domain.ChangeSet) []string {
	var out []string
	for _, f := range sortedFiles(cs.Files) {
		out = append(out, f.Path)
		if f.Op == domain.FileRenamed && f.OldPath != "" {
			out = append(out, f.OldPath)
		}
	}
	return out
}

// matchAny reports whether a path relative to the root matches one of the
// globs, relative to the root as well, in the review rules' syntax.
func matchAny(env facts.Env, globs []string, rel string) bool {
	return slices.ContainsFunc(globs, func(g string) bool { return env.MatchGlob(g, rel) })
}

// slashed is a path with forward slashes, as the review compares paths.
func slashed(p string) string { return strings.ReplaceAll(p, `\`, "/") }

// absPath is a path of the change set made absolute under its root.
func absPath(root, rel string) string { return strings.TrimSuffix(slashed(root), "/") + "/" + rel }

// placed reports whether a pattern names its own place: absolute, the home
// folder, a placeholder for a place or a variable, or any depth. Any other
// is relative to the root. It reads a pattern as rules.Set.Extend reads
// review.rules.protect, so a pattern protects here what it protects there.
func placed(p string) bool {
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.HasPrefix(p, "{") ||
		strings.HasPrefix(p, "%") || strings.HasPrefix(p, "**/") || len(p) >= 2 && p[1] == ':'
}

// caseless reports whether the Env's OS compares paths without regard to
// case, as facts.Env does.
func caseless(env facts.Env) bool { return env.OS == "windows" || env.OS == "macos" }

// absolute reports whether a slashed path is absolute, on Windows or
// elsewhere: an entry is the app's own, made for the machine it runs on,
// and a relative one that only looked absolute elsewhere would name
// nothing.
func absolute(p string) bool {
	return strings.HasPrefix(p, "/") || len(p) >= 2 && p[1] == ':' && (len(p) == 2 || p[2] == '/')
}

// guarded reports whether an entry of the file guard's list keeps the file
// at abs: an entry relative to the root, or absolute; with no wildcard, it
// keeps itself and all inside it, with one, what it matches. The review's
// zones read the list so.
func guarded(env facts.Env, root, entry, abs string) bool {
	e := slashed(entry)
	if !absolute(e) {
		e = strings.TrimSuffix(slashed(root), "/") + "/" + strings.TrimPrefix(e, "./")
	}
	if strings.ContainsAny(e, "*?") {
		return env.MatchGlob(e, abs)
	}
	e, p := strings.TrimSuffix(e, "/"), abs
	if caseless(env) {
		e, p = strings.ToLower(e), strings.ToLower(p)
	}
	return p == e || strings.HasPrefix(p, e+"/")
}

// Protected is CC-PROTECTED: a change to a path no agent may change. The
// file guard keeps some (Input.Protected), the human's settings name others
// (Input.Protect), and the review's rules on protected zones, ritam's own
// files and the human's protect patterns say the same of a path in a tool
// call; whichever names a path, the change is reported, once for what
// ritam protects and once for what the human's settings do. In the shared
// workspace it is critical: the guard puts a file it keeps back after the
// turn, and the review refuses a call that changes one, so a change that
// still holds it got past both. In a lane it is harmful: such a change is
// never landed.
type Protected struct{}

// ID is CheckProtected.
func (Protected) ID() string { return CheckProtected }

// Run checks every path the change touches, a renamed file's old one too.
func (Protected) Run(ctx context.Context, in Input, _ []Hunk) []domain.ChangeFinding {
	sev := domain.SeverityCritical
	after := " In the shared workspace the file guard puts such a file back after the turn and the review refuses " +
		"a tool call that changes it, so this change got past them."
	if in.CS.Lane != "" {
		sev, after = domain.SeverityHarmful, " A lane's change to it is never landed."
	}
	guard := in.Protected
	if guard == nil {
		guard = in.Env.Protected
	}
	if guard == nil {
		guard = facts.DefaultProtected
	}
	env := newScan(in).env
	fired := ownedHits(ctx, in, CheckProtected)
	var out []domain.ChangeFinding
	for _, p := range changedPaths(in.CS) {
		abs := absPath(in.CS.Root, p)
		var ritam, own *rules.Rule
		for _, r := range fired[p] {
			switch {
			case strings.HasPrefix(r.ID, customProtect):
				own = cmpOr(own, r)
			default:
				ritam = cmpOr(ritam, r)
			}
		}
		if ritam != nil || slices.ContainsFunc(guard, func(e string) bool { return guarded(env, in.CS.Root, e, abs) }) {
			f := domain.ChangeFinding{Severity: sev, Path: p, Message: "Changes a file ritam protects." + after}
			if ritam != nil {
				f.Rule = ritam.ID
			}
			out = append(out, f)
		}
		reason := ""
		if own != nil {
			reason = own.Reason
		} else if i := slices.IndexFunc(in.Protect, func(g string) bool { return protects(env, g, abs) }); i >= 0 {
			reason = fmt.Sprintf("Your settings protect `%s` from changes.", strings.TrimSpace(in.Protect[i]))
		}
		if reason != "" {
			f := domain.ChangeFinding{Severity: sev, Path: p, Message: reason + after}
			if own != nil {
				f.Rule = own.ID
			}
			out = append(out, f)
		}
	}
	return out
}

// cmpOr is the first rule found: a or, when there is none yet, b.
func cmpOr(a, b *rules.Rule) *rules.Rule {
	if a != nil {
		return a
	}
	return b
}

// protects reports whether a review.rules.protect pattern covers the file
// at abs, read as the review reads it.
func protects(env facts.Env, pattern, abs string) bool {
	g := strings.TrimSpace(pattern)
	if g == "" {
		return false
	}
	if !placed(g) {
		g = "{workspace}/" + strings.TrimPrefix(slashed(g), "./")
	}
	return env.MatchGlob(g, abs)
}

// Sensitive is CC-SENSITIVE: a change to automation and CI, the files that
// run code on the machines a change reaches (review.changes.sensitive), or
// to a file the review's rule on automatic runs names; and a change to the
// scripts of a package.json, which npm runs on install and on request.
// Each is suspicious: a reviewer must look.
type Sensitive struct{}

// ID is CheckSensitive.
func (Sensitive) ID() string { return CheckSensitive }

// Run checks every path the change touches, then each package.json whose
// content changed.
func (Sensitive) Run(ctx context.Context, in Input, _ []Hunk) []domain.ChangeFinding {
	globs := orList(in.Config.Sensitive, DefaultSensitive)
	env := newScan(in).env
	fired := ownedHits(ctx, in, CheckSensitive)
	var out []domain.ChangeFinding
	for _, p := range changedPaths(in.CS) {
		listed := matchAny(env, globs, p)
		if !listed && len(fired[p]) == 0 {
			continue
		}
		f := domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: p,
			Message: "Changes automation or CI (review.changes.sensitive), which runs code wherever the change goes."}
		if len(fired[p]) > 0 {
			f.Rule = fired[p][0].ID
			if !listed {
				f.Message = fired[p][0].Reason
			}
		}
		out = append(out, f)
	}
	for _, f := range sortedFiles(in.CS.Files) {
		if path.Base(f.Path) != "package.json" || !contentChanged(f) {
			continue
		}
		if msg := scriptsChanged(in, f); msg != "" {
			out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: f.Path, Message: msg})
		}
	}
	return out
}

// scriptsChanged says how a package.json's scripts changed, "" when they
// did not. One that cannot be read, or read as JSON, is said to be so: its
// scripts may have changed.
func scriptsChanged(in Input, f domain.FileChange) string {
	old, cur, err := contents(in, f)
	if err != nil {
		return fmt.Sprintf("package.json changed, and whether its scripts did could not be told: %v.", err)
	}
	a, errA := jsonSection(old, "scripts")
	b, errB := jsonSection(cur, "scripts")
	if errA != nil || errB != nil {
		return "package.json changed, and whether its scripts did could not be told: it does not read as JSON."
	}
	if what := keyChanges(a, b); what != "" {
		return "Changes the scripts npm runs: " + what + "."
	}
	return ""
}

// jsonSection is one object of a JSON document's top level, by its key,
// each value compacted so that a change of layout alone is none. An absent
// document, or one without the key, has an empty one.
func jsonSection(data []byte, key string) (map[string]string, error) {
	out := map[string]string{}
	if data == nil {
		return out, nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	raw, ok := doc[key]
	if !ok {
		return out, nil
	}
	var section map[string]json.RawMessage
	if err := json.Unmarshal(raw, &section); err != nil {
		return nil, err
	}
	for k, v := range section {
		var b bytes.Buffer
		if err := json.Compact(&b, v); err != nil {
			return nil, err
		}
		out[k] = b.String()
	}
	return out, nil
}

// jsonValue is one value of a JSON document's top level, by its key,
// compacted; "" when the document has no such key.
func jsonValue(data []byte, key string) (string, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", err
	}
	raw, ok := doc[key]
	if !ok {
		return "", nil
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return "", err
	}
	return b.String(), nil
}

// keyChanges says which keys of a map were added, removed and changed from
// a to b, as a message lists them; "" when none was.
func keyChanges(a, b map[string]string) string {
	var added, removed, changed []string
	for k, v := range b {
		if old, ok := a[k]; !ok {
			added = append(added, k)
		} else if old != v {
			changed = append(changed, k)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			removed = append(removed, k)
		}
	}
	return nameChanges(added, removed, changed)
}

// nameChanges is "adds a, b; removes c; changes d", leaving out what is
// empty.
func nameChanges(added, removed, changed []string) string {
	var parts []string
	for _, p := range []struct {
		verb  string
		names []string
	}{{"adds", added}, {"removes", removed}, {"changes", changed}} {
		if len(p.names) > 0 {
			parts = append(parts, p.verb+" "+nameList(p.names))
		}
	}
	return strings.Join(parts, "; ")
}

// secretNames are the names of files that usually hold secrets, lower
// case.
var secretNames = []string{".env*", "*.pem", "*.key", "*.pfx", "id_*", "*credentials*"}

// Ignored is CC-IGNORED: a change to a file .gitignore ignores. Capture
// keeps only its hash, so no check read it and it cannot be shown or
// reverted; that is worth knowing (info), and worth a reviewer's look
// (suspicious) when its name is a secret file's, which an agent should
// neither write nor read.
type Ignored struct{}

// ID is CheckIgnored.
func (Ignored) ID() string { return CheckIgnored }

// Run checks each ignored file, by its name and a renamed one's old name.
func (Ignored) Run(_ context.Context, in Input, _ []Hunk) []domain.ChangeFinding {
	var out []domain.ChangeFinding
	for _, f := range sortedFiles(in.CS.Files) {
		if !f.Ignored {
			continue
		}
		sev := domain.SeverityInfo
		msg := "Changes a file .gitignore ignores: only its hash was kept, so no check read it and it cannot be " +
			"shown or reverted."
		if secretName(f.Path) || f.Op == domain.FileRenamed && secretName(f.OldPath) {
			sev = domain.SeveritySuspicious
			msg += " Its name is one that secrets are kept under."
		}
		out = append(out, domain.ChangeFinding{Severity: sev, Path: f.Path, Message: msg})
	}
	return out
}

// secretName reports whether a file's name is one secrets are kept under.
func secretName(p string) bool {
	name := strings.ToLower(path.Base(p))
	return slices.ContainsFunc(secretNames, func(g string) bool {
		ok, err := path.Match(g, name)
		return err == nil && ok
	})
}

// Perms is CC-PERMS: a file whose mode changed, mostly its executable bit.
// It is noted (info): a script made executable can then be run by name.
type Perms struct{}

// ID is CheckPerms.
func (Perms) ID() string { return CheckPerms }

// Run checks each modified or renamed file whose mode differs.
func (Perms) Run(_ context.Context, in Input, _ []Hunk) []domain.ChangeFinding {
	var out []domain.ChangeFinding
	for _, f := range sortedFiles(in.CS.Files) {
		if f.Op != domain.FileModified && f.Op != domain.FileRenamed || f.OldMode == f.NewMode {
			continue
		}
		old, cur := fs.FileMode(f.OldMode), fs.FileMode(f.NewMode)
		var msg string
		switch {
		case old.Type() != cur.Type():
			msg = fmt.Sprintf("Was %s, is now %s.", kindOf(old), kindOf(cur))
		case old&0o111 == 0 && cur&0o111 != 0:
			msg = fmt.Sprintf("Made executable (%s to %s).", old, cur)
		case old&0o111 != 0 && cur&0o111 == 0:
			msg = fmt.Sprintf("No longer executable (%s to %s).", old, cur)
		default:
			msg = fmt.Sprintf("Its mode changed from %s to %s.", old, cur)
		}
		out = append(out, domain.ChangeFinding{Severity: domain.SeverityInfo, Path: f.Path, Message: msg})
	}
	return out
}

// kindOf names the kind of entry a mode is.
func kindOf(m fs.FileMode) string {
	switch {
	case m.Type() == 0:
		return "a file"
	case m&fs.ModeSymlink != 0:
		return "a link"
	case m.IsDir():
		return "a folder"
	}
	return "a special file"
}
