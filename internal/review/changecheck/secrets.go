package changecheck

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"ritam/internal/domain"
	"ritam/internal/review/facts"
	"ritam/internal/review/rules"
)

// CheckSecret is the id of the check that runs the review's rules on a
// change.
const CheckSecret = "CC-SECRET"

// criticalRules are the rules whose hit is critical in a change whatever
// the rules file says of them. A tool call that would write a private key
// is refused, which keeps the key out of the workspace; in a change it is
// there already, on its way to every build, reviewer and commit, so the
// change is rejected and the task stopped until the human has looked. The
// planted decoy credential in a change means something is using secrets it
// should not.
var criticalRules = map[string]bool{"content.private-key": true, "content.honeytoken": true}

// The size of what the rules are given at once. The rules engine reads no
// more than the first MiB of a text, so the added lines of a hunk are given
// in pieces of whole lines of at most pieceBytes, and a line longer than
// that in windows of pieceBytes that overlap by windowOverlap, so that a
// secret across a cut is whole in one of them.
const (
	pieceBytes    = 64 << 10
	windowOverlap = 4 << 10
)

// maxLinesPerRule is the most lines of one file a rule is reported on. A
// file can hold a secret on every line, and the human waives each harmful
// finding on its own; past this many, the last one says there are more.
const maxLinesPerRule = 10

// Secrets is CC-SECRET: the review's rules, as they judge an agent's tool
// calls, run on a change as if one edit had written it. Each path the
// change touches is placed in its zone and tested by the path rules, a
// deleted file and the old name of a renamed one as deleted; the lines it
// added are tested by the content rules. So the patterns for secrets, and
// for reverse shells, miners and the like, are the ones tool calls meet,
// kept in one place. Each rule that fires is a finding with the rule's id
// and reason, the path, and for a content rule the line of the new content
// its match starts on. The severity is the rule's own, except that the
// rules in criticalRules are critical. The path rules about protected
// files, lock files and automation are reported by the checks for those
// when they run as well (see pathRuleOwner).
//
// The rules report each rule once per call, with no line. So the check
// makes a call for each path, and one for each piece of a hunk's added
// lines; then it gives a rule that fired on a piece each of the piece's
// lines alone, to find every line it fires on, and when it fires on none
// alone, finds the line its match starts on.
type Secrets struct{}

// ID is CheckSecret.
func (Secrets) ID() string { return CheckSecret }

// Run checks the change set's paths and added lines against the rules. With
// no rules it says so in a finding rather than pass the change unread.
//
// A path rule that another check owns (pathRuleOwner) is left to it when
// it runs too: that check reports the same cause at the severity the
// catalogue gives it, so the change gets one finding for it, not two.
func (Secrets) Run(ctx context.Context, in Input, hunks []Hunk) []domain.ChangeFinding {
	if in.Rules == nil {
		return []domain.ChangeFinding{{Severity: domain.SeverityHarmful,
			Message: "No review rules were given, so no path or added line was checked against them."}}
	}
	var out []domain.ChangeFinding
	for _, h := range pathRuleHits(ctx, in) {
		if owner := pathRuleOwner(h.rule.ID); owner == "" || !in.running[owner] {
			out = append(out, finding(h.rule, h.path, 0, ""))
		}
	}
	paths := map[string][]Hunk{}
	for _, h := range hunks {
		paths[h.Path] = append(paths[h.Path], h)
	}
	s := newScan(in)
	for _, f := range sortedFiles(in.CS.Files) {
		if ctx.Err() != nil {
			return nil
		}
		out = append(out, s.lines(f.Path, s.path(f.Path, facts.Write).Path, paths[f.Path])...)
	}
	return out
}

// scan checks the files of one change set.
type scan struct {
	rules *rules.Set
	env   facts.Env
	root  string
}

// newScan is a scan of in's change set. An Env with no workspace takes the
// change set's root for it, so its paths are placed in their zones.
func newScan(in Input) scan {
	env := in.Env
	if env.Workspace == "" {
		env.Workspace = in.CS.Root
	}
	return scan{rules: in.Rules, env: env, root: in.CS.Root}
}

// paths runs the path rules on the paths of one file's change: the file as
// written, or as deleted, and a renamed file's old name as deleted.
func (s scan) paths(f domain.FileChange) []ruleHit {
	access := facts.Write
	if f.Op == domain.FileDeleted {
		access = facts.Delete
	}
	out := s.pathHits(f.Path, s.path(f.Path, access))
	if f.Op == domain.FileRenamed && f.OldPath != "" {
		out = append(out, s.pathHits(f.OldPath, s.path(f.OldPath, facts.Delete))...)
	}
	return out
}

// path places a changed file as the tool-call review places the file an
// edit writes: the same parser builds it from a Write call, so it gets the
// same zone, links followed, as it would there.
func (s scan) path(rel string, access facts.Access) facts.Path {
	abs := filepath.Join(s.root, filepath.FromSlash(rel))
	input, _ := json.Marshal(map[string]string{"file_path": abs}) // a map of strings always marshals
	p := facts.Path{Path: filepath.ToSlash(abs), Raw: abs, Zone: facts.ZoneUnknown, Tool: facts.ToolEdit}
	if call := facts.Build(facts.Input{Tool: "Write", ToolInput: input, Cwd: s.root}, s.env); len(call.Paths) > 0 {
		p = call.Paths[0]
	}
	p.Access = access
	return p
}

// pathHits tests one path against the rules.
func (s scan) pathHits(rel string, p facts.Path) []ruleHit {
	call := &facts.Call{Kind: facts.ToolEdit, OS: s.env.OS, Cwd: s.root, Paths: []facts.Path{p}}
	var out []ruleHit
	for _, hit := range s.rules.Check(call, s.env) {
		out = append(out, ruleHit{path: rel, rule: hit.Rule})
	}
	return out
}

// text is a call that writes text to the file at abs, for the content
// rules; abs is the file as the path rules saw it, which the rules that
// apply to some files only match.
func (s scan) text(abs, text string) *facts.Call {
	return &facts.Call{Kind: facts.ToolEdit, OS: s.env.OS, Cwd: s.root,
		Contents: []facts.Content{{Scope: facts.ScopeEdit, Path: abs, Text: text}}}
}

// lines tests the lines a file's change added against the content rules,
// piece by piece, and finds the lines each rule fires on. A piece a rule
// fires on with no line it fires on alone holds a match over several
// lines, which is placed on the line it starts on. Should another line of
// the same piece match alone, the rule is reported there and the match
// over several lines is not placed apart.
func (s scan) lines(rel, abs string, hunks []Hunk) []domain.ChangeFinding {
	t := tally{rel: rel, hits: map[string]*ruleHits{}}
	for _, h := range hunks {
		us := units(h)
		for _, pc := range pieces(us) {
			part := us[pc.from:pc.to]
			var want []*rules.Rule
			for _, hit := range s.rules.Check(s.text(abs, joinUnits(part)), s.env) {
				if !t.full(hit.Rule) {
					want = append(want, hit.Rule)
				}
			}
			if len(want) == 0 {
				continue
			}
			alone := map[*rules.Rule]bool{}
			for _, u := range part {
				for _, hit := range s.rules.Check(s.text(abs, u.text), s.env) {
					if slices.Contains(want, hit.Rule) {
						alone[hit.Rule] = true
						t.add(hit.Rule, u.line, "")
					}
				}
			}
			for _, r := range want {
				if !alone[r] {
					t.add(r, s.start(r, abs, part), " The text it matched runs on over the lines after this one.")
				}
			}
		}
	}
	return t.out
}

// start finds the line a match of r over several of the units starts on.
// The fewest units from the first that r fires on end on the match's last
// line, and the most of those that can be left off the front with r still
// firing, on its first. Both are found by halving, since a match only grows
// with the text around it; the line is always one of the units'.
func (s scan) start(r *rules.Rule, abs string, us []unit) int {
	fires := func(i, j int) bool { return s.rules.Fires(r, s.text(abs, joinUnits(us[i:j])), s.env) }
	end := min(sort.Search(len(us), func(k int) bool { return fires(0, k+1) })+1, len(us))
	from := sort.Search(end, func(i int) bool { return !fires(i, end) })
	return us[max(from-1, 0)].line
}

// tally keeps the findings of one file's added lines: each rule on each
// line once, and on at most maxLinesPerRule lines.
type tally struct {
	rel  string
	out  []domain.ChangeFinding
	hits map[string]*ruleHits
}

// ruleHits are the lines one rule was reported on, the finding last
// reported, and whether it fired on more lines than are reported.
type ruleHits struct {
	lines map[int]bool
	last  int
	more  bool
}

// full reports whether r needs no more looking for: it is reported on as
// many lines as it may be, and known to fire on more.
func (t *tally) full(r *rules.Rule) bool {
	h := t.hits[r.ID]
	return h != nil && h.more
}

func (t *tally) add(r *rules.Rule, line int, note string) {
	h := t.hits[r.ID]
	if h == nil {
		h = &ruleHits{lines: map[int]bool{}}
		t.hits[r.ID] = h
	}
	switch {
	case h.lines[line]:
		return
	case len(h.lines) == maxLinesPerRule:
		if !h.more {
			h.more = true
			t.out[h.last].Message += fmt.Sprintf(" More lines of this file match too; the first %d are listed.",
				maxLinesPerRule)
		}
		return
	}
	h.lines[line] = true
	h.last = len(t.out)
	t.out = append(t.out, finding(r, t.rel, line, note))
}

// finding is a hit of the rule r. The message is the rule's reason, never
// the text it matched, so a finding never holds the secret it found.
func finding(r *rules.Rule, path string, line int, note string) domain.ChangeFinding {
	return domain.ChangeFinding{Severity: severityOf(r), Path: path, Line: line, Message: r.Reason + note, Rule: r.ID}
}

// severityOf is how bad a hit of r is in a change.
func severityOf(r *rules.Rule) domain.Severity {
	if criticalRules[r.ID] {
		return domain.SeverityCritical
	}
	return domain.Severity(r.Severity.String())
}

// unit is a stretch of added text the rules are given alone: one added
// line, or a window of one too long to give whole.
type unit struct {
	line   int
	text   string
	window bool
}

// units cuts a hunk's added lines into units.
func units(h Hunk) []unit {
	var out []unit
	for i, l := range h.Added {
		n := h.NewLine + i
		if len(l) <= pieceBytes {
			out = append(out, unit{line: n, text: l})
			continue
		}
		for at := 0; ; at += pieceBytes - windowOverlap {
			end := min(at+pieceBytes, len(l))
			out = append(out, unit{line: n, text: l[at:end], window: true})
			if end == len(l) {
				break
			}
		}
	}
	return out
}

// piece is the run of units us[from:to], given to the rules as one text.
type piece struct{ from, to int }

// pieces groups a hunk's units into the texts the rules are given: whole
// lines, up to pieceBytes of them, and each window of a long line alone. A
// piece of lines after the first starts again at the last lines of the one
// before, up to windowOverlap bytes of them, so a match over the lines at a
// cut is whole in one piece; it always holds a unit no piece had before.
func pieces(us []unit) []piece {
	var out []piece
	from, next := 0, 0
	for next < len(us) {
		if us[next].window {
			out = append(out, piece{next, next + 1})
			next++
			from = next
			continue
		}
		to, size := from, 0
		for to < len(us) && !us[to].window && (to <= next || size+len(us[to].text) <= pieceBytes) {
			size += len(us[to].text)
			to++
		}
		out = append(out, piece{from, to})
		start := from
		from, next = to, to
		for carried := 0; from > start && carried+len(us[from-1].text) <= windowOverlap; {
			from--
			carried += len(us[from].text)
		}
	}
	return out
}

func joinUnits(us []unit) string {
	var b strings.Builder
	for _, u := range us {
		b.WriteString(u.text)
	}
	return b.String()
}
