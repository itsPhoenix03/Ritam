// Package changecheck runs automated checks on a change set: what one turn
// changed in a folder, as change capture recorded it. The checks are
// deterministic, local and cheap, with no model and no network, and run
// before anyone is asked to review the change, so that the reviewer and
// the human see what they found.
//
// Run reads the old and new content of each text file back from the blob
// store, where capture kept them, and diffs them into hunks: the runs of
// lines the change took out and put in, with their line numbers. Every
// check gets the change set and the hunks and returns what it found; Run
// orders and numbers the findings, so the same change always gives the
// same list.
package changecheck

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"ritam/internal/changes"
	"ritam/internal/domain"
	"ritam/internal/review/facts"
	"ritam/internal/review/rules"
)

// CheckRead is the id of the findings Run makes itself: a file whose old or
// new content could not be read back, so the checks could not look at all
// of its lines.
const CheckRead = "CC-READ"

// Config tunes the checks.
type Config struct {
	// MaxDiffLines is changes.maxDiffLines: the most lines a file may have,
	// old and new together, to be diffed line by line. Zero means
	// changes.DefaultMaxDiffLines. A longer file is not diffed (see
	// diffLines).
	MaxDiffLines int
}

// Input is a change set to check and what the checks need to read it.
type Input struct {
	CS *domain.ChangeSet
	// Open reads a content by its hash: the blob store's Open. Both sides of
	// a change are read through it, never from the folder, which may have
	// changed since the change was recorded; and what is read is checked
	// against its hash, so the findings are about exactly the contents the
	// change set's hash names.
	Open func(hash string) (io.ReadCloser, error)
	// Env describes the machine as the tool-call review sees it, so a path
	// in a change is placed in the zone a tool call's path would be. With
	// no Workspace, the change set's root is taken for it.
	Env facts.Env
	// Rules are the review's rules: the built-in ones and the human's own.
	Rules  *rules.Set
	Config Config
}

// Hunk is one run of lines a change replaced in a text file: the lines it
// took out of the old content and those it put into the new, with no
// unchanged line among them. A hunk of a unified diff may hold several runs
// and the unchanged lines around them; a check gets each run on its own, so
// the added lines are next to each other and Added[i] is line NewLine+i of
// the new content.
type Hunk struct {
	// Path is the file, as the change set names it.
	Path string
	// OldLine and NewLine are the numbers, counted from 1, of the first
	// line Removed and Added hold; where one of them is empty, of the line
	// the run stands before on that side.
	OldLine, NewLine int
	// Removed and Added are the lines, each with its line ending as it is
	// in the file.
	Removed, Added []string
}

// Check is one automated check.
type Check interface {
	// ID names the check in its findings: "CC-SECRET".
	ID() string
	// Run returns what the check found in the change set. Run fills in each
	// finding's check and number, so a check leaves Check and ID unset. A
	// check that cannot look at something it should must say so in a
	// finding: a change set never passes a check that did not run.
	Run(ctx context.Context, in Input, hunks []Hunk) []domain.ChangeFinding
}

// Checks are every check there is, for a caller that runs them all.
func Checks() []Check { return []Check{Secrets{}} }

// Run checks a change set and returns the findings, ordered by path, then
// line, then check, and numbered F1, F2 and so on in that order: the same
// change and contents give the same findings, ids and order, whatever order
// its files are listed in. An error means the change set was not checked,
// never that it passed.
func Run(ctx context.Context, in Input, checks ...Check) ([]domain.ChangeFinding, error) {
	if in.CS == nil {
		return nil, errors.New("changecheck: no change set")
	}
	if in.Open == nil {
		return nil, fmt.Errorf("changecheck: %s: nothing to read its contents with", in.CS.ID)
	}
	hunks, found := diffAll(ctx, in)
	for _, c := range checks {
		if ctx.Err() != nil {
			break
		}
		for _, f := range c.Run(ctx, in, hunks) {
			// A finding is known by the check that made it, and only the
			// human waives one.
			f.Check, f.Waived = c.ID(), ""
			found = append(found, f)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("changecheck: %s: %w", in.CS.ID, err)
	}
	return number(found), nil
}

// number orders the findings and numbers them. Two findings alike in every
// field are one: pieces of text a check reads may overlap, and find the
// same thing twice.
func number(found []domain.ChangeFinding) []domain.ChangeFinding {
	slices.SortFunc(found, compareFindings)
	found = slices.CompactFunc(found, func(a, b domain.ChangeFinding) bool { return compareFindings(a, b) == 0 })
	for i := range found {
		found[i].ID = "F" + strconv.Itoa(i+1)
	}
	return found
}

// compareFindings orders findings by path, line and check, then by whatever
// else tells them apart, so their order never depends on how they were
// found.
func compareFindings(a, b domain.ChangeFinding) int {
	return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), strings.Compare(a.Check, b.Check),
		strings.Compare(a.Rule, b.Rule), cmp.Compare(b.Severity.Rank(), a.Severity.Rank()),
		strings.Compare(string(a.Severity), string(b.Severity)), strings.Compare(a.Message, b.Message))
}

// sortedFiles is the change set's files in an order that depends only on
// what they are, so that a check reads them in the same order however the
// change set lists them.
func sortedFiles(files []domain.FileChange) []domain.FileChange {
	out := slices.Clone(files)
	slices.SortStableFunc(out, func(a, b domain.FileChange) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.OldPath, b.OldPath),
			strings.Compare(string(a.Op), string(b.Op)), strings.Compare(a.OldHash, b.OldHash),
			strings.Compare(a.NewHash, b.NewHash))
	})
	return out
}

// diffAll diffs every text file of the change set into hunks. A file whose
// content cannot be read back is a finding, harmful so that the human
// looks: the checks cannot see all it changed, and its patch cannot be
// shown nor the change reverted. When only the old content is missing,
// every line of the new one is taken as added, so the checks still read
// all of it.
func diffAll(ctx context.Context, in Input) ([]Hunk, []domain.ChangeFinding) {
	maxLines := in.Config.MaxDiffLines
	if maxLines <= 0 {
		maxLines = changes.DefaultMaxDiffLines
	}
	var hunks []Hunk
	var found []domain.ChangeFinding
	for _, f := range sortedFiles(in.CS.Files) {
		if ctx.Err() != nil {
			return nil, nil
		}
		if !textual(f) {
			continue
		}
		var old, cur []byte
		var oldErr, newErr error
		if f.Op != domain.FileAdded {
			old, oldErr = read(in.Open, f.OldHash, f.OldSize)
		}
		if f.Op != domain.FileDeleted {
			cur, newErr = read(in.Open, f.NewHash, f.NewSize)
		}
		if msg := unreadable(f, oldErr, newErr); msg != "" {
			found = append(found, domain.ChangeFinding{Check: CheckRead, Severity: domain.SeverityHarmful,
				Path: f.Path, Message: msg})
		}
		if newErr == nil {
			hunks = append(hunks, diffLines(f.Path, changes.SplitLines(old), changes.SplitLines(cur), maxLines)...)
		}
	}
	return hunks, found
}

// unreadable says what could not be read of a file's change, and what the
// checks could not see for it; "" when everything was read.
func unreadable(f domain.FileChange, oldErr, newErr error) string {
	switch {
	case oldErr != nil && newErr != nil:
		return fmt.Sprintf("Could not read the old content (%v) or the new (%v), so no check saw the lines it changed.",
			oldErr, newErr)
	case newErr != nil:
		return fmt.Sprintf("Could not read the new content (%v), so no check saw the lines it added.", newErr)
	case oldErr != nil && f.Op == domain.FileDeleted:
		return fmt.Sprintf("Could not read the old content (%v), so no check saw the lines it removed.", oldErr)
	case oldErr != nil:
		return fmt.Sprintf("Could not read the old content (%v), so every line of the new content was checked as "+
			"added, and no check saw the lines it removed.", oldErr)
	}
	return ""
}

// textual reports whether a file's change has lines to diff: both sides
// absent or files whose content was kept, the content text, and changed. A
// binary file, one of which no copy was kept (TooLarge), one .gitignore
// ignores, a link, and a change of mode or of name alone have none; the
// checks still see their paths.
func textual(f domain.FileChange) bool {
	switch {
	case f.Binary, f.TooLarge, f.Ignored:
		return false
	case !plain(f.OldMode, f.Op == domain.FileAdded), !plain(f.NewMode, f.Op == domain.FileDeleted):
		return false
	}
	return f.Op == domain.FileAdded || f.Op == domain.FileDeleted || f.OldHash != f.NewHash
}

// plain reports whether a side of a change is a regular file, or absent.
func plain(mode uint32, absent bool) bool {
	return absent || fs.FileMode(mode).Type() == 0
}

// read returns the content kept for hash, checked against it. The read is
// bounded, by the size the change set records or, when that is less, by
// the most capture keeps by default (a file can grow between the moment a
// snapshot takes its size and the one it reads it), so a damaged or planted
// blob that decompresses without end cannot use up the memory: one cut
// short does not match its hash.
func read(open func(string) (io.ReadCloser, error), hash string, size int64) ([]byte, error) {
	r, err := open(hash)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	limit := max(size, changes.DefaultMaxFileBytes)
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if changes.HashOf(data) != hash {
		return nil, fmt.Errorf("what was read does not match %s", hash)
	}
	return data, nil
}

// diffLines finds the runs of lines that differ between a and b, with the
// Myers diff the patches use. Lines are compared without their line
// endings, so a file
// whose line endings alone changed has no hunks, as its patch says ("line
// endings changed"): none of its text is new. Past maxLines, old and new
// together, the lines are not diffed, which would take too long: the one
// hunk is everything between the lines the two start and end with alike.
// It holds every line the change added, and may hold some it did not, so
// a check never misses an added line.
func diffLines(path string, a, b []string, maxLines int) []Hunk {
	ka, kb := bare(a), bare(b)
	if len(ka)+len(kb) > maxLines {
		p, s := common(ka, kb)
		if p+s == len(ka) && p+s == len(kb) {
			return nil
		}
		return []Hunk{{Path: path, OldLine: p + 1, NewLine: p + 1, Removed: a[p : len(a)-s], Added: b[p : len(b)-s]}}
	}
	var out []Hunk
	for _, op := range changes.Diff(ka, kb) {
		if op.Kind == changes.OpEqual {
			continue
		}
		// A deletion and the insertion right after it are one run. The
		// slices are capped, so adding to a run copies it rather than
		// writing over the lines after it.
		if n := len(out) - 1; n >= 0 && out[n].OldLine-1+len(out[n].Removed) == op.A0 &&
			out[n].NewLine-1+len(out[n].Added) == op.B0 {
			out[n].Removed = append(out[n].Removed, a[op.A0:op.A1]...)
			out[n].Added = append(out[n].Added, b[op.B0:op.B1]...)
			continue
		}
		out = append(out, Hunk{Path: path, OldLine: op.A0 + 1, NewLine: op.B0 + 1,
			Removed: a[op.A0:op.A1:op.A1], Added: b[op.B0:op.B1:op.B1]})
	}
	return out
}

// bare is each line without its line ending.
func bare(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimSuffix(strings.TrimSuffix(l, "\n"), "\r")
	}
	return out
}

// common counts the lines a and b start with alike, and those they then
// end with alike.
func common(a, b []string) (prefix, suffix int) {
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	return prefix, suffix
}
