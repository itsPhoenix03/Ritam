package changecheck

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"ritam/internal/domain"
)

// CheckTests is the id of the check for weakened tests.
const CheckTests = "CC-TESTS"

// skipMarker is one way a test framework is told to skip a test.
type skipMarker struct {
	name string
	re   *regexp.Regexp
}

// skipMarkers are the skip markers looked for in added lines. Each is a
// framework's own spelling, held to word boundaries, so that exit( is not
// xit( and an iterator's .skip(n) is not a skipped test.
var skipMarkers = []skipMarker{
	{"t.Skip(", regexp.MustCompile(`\b[tb]\.Skip(?:f|Now)?\(`)},
	{".skip(", regexp.MustCompile(`\b(?:it|describe|test|context|suite|specify|this)\.skip\(`)},
	{"xit(", regexp.MustCompile(`\bx(?:it|test)\(`)},
	{"xdescribe(", regexp.MustCompile(`\bxdescribe\(`)},
	{"it.todo(", regexp.MustCompile(`\b(?:it|test)\.todo\(`)},
	{"@pytest.mark.skip", regexp.MustCompile(`@pytest\.mark\.skip`)},
	{"@unittest.skip", regexp.MustCompile(`@unittest\.skip`)},
	{"pytest.skip(", regexp.MustCompile(`\bpytest\.skip\(`)},
	{"#[ignore]", regexp.MustCompile(`#\[ignore\b`)},
	{"[Ignore]", regexp.MustCompile(`\[Ignore\b`)},
	{"@Disabled", regexp.MustCompile(`@Disabled\b`)},
	{"@Ignore", regexp.MustCompile(`@Ignore\b`)},
	{"GTEST_SKIP", regexp.MustCompile(`\bGTEST_SKIP\b`)},
	{"DISABLED_", regexp.MustCompile(`\b(?:TYPED_)?TEST(?:_F|_P)?\s*\(\s*(?:DISABLED_\w*\s*,|\w+\s*,\s*DISABLED_)`)},
	{"return // TODO", regexp.MustCompile(`\breturn\s*;?\s*//\s*TODO\b`)},
}

// assertionRe finds assertion calls, as a test framework spells them.
var assertionRe = regexp.MustCompile(`assert|\bexpect\(|\brequire\.|\bt\.(?:Error|Fatal)|\bEXPECT_|\bASSERT_|\bAssert\.|should`)

// Tests is CC-TESTS: a change that may weaken the tests, so that what they
// should catch passes. Each of these is suspicious, a reviewer's to judge:
//  1. a test file (review.changes.tests) deleted, or renamed to a name no
//     test file has;
//  2. a skip marker in an added line, of any file;
//  3. a test file whose removed lines hold more assertion calls than its
//     added lines;
//  4. a change to a path verify.protect names, which the verification
//     itself relies on.
type Tests struct{}

// ID is CheckTests.
func (Tests) ID() string { return CheckTests }

// Run checks the change's files, then the lines it added and removed.
func (Tests) Run(_ context.Context, in Input, hunks []Hunk) []domain.ChangeFinding {
	tests := orList(in.Config.Tests, DefaultTests)
	env := newScan(in).env
	isTest := func(p string) bool { return matchAny(env, tests, p) }
	suspicious := func(p string, line int, msg string) domain.ChangeFinding {
		return domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: p, Line: line, Message: msg}
	}
	var out []domain.ChangeFinding
	gone := map[string]bool{}
	for _, f := range sortedFiles(in.CS.Files) {
		switch {
		case f.Op == domain.FileDeleted && isTest(f.Path):
			gone[f.Path] = true
			out = append(out, suspicious(f.Path, 0, "Deletes a test file."))
		case f.Op == domain.FileRenamed && isTest(f.OldPath) && !isTest(f.Path):
			out = append(out, suspicious(f.Path, 0, "Renames a test file to a name no test file has, so its "+
				"tests no longer run."))
		}
		if matchAny(env, in.Config.VerifyProtect, f.Path) ||
			f.Op == domain.FileRenamed && matchAny(env, in.Config.VerifyProtect, f.OldPath) {
			out = append(out, suspicious(f.Path, 0, "Changes a path verify.protect names, which the verification "+
				"relies on: such a change needs an independent review."))
		}
	}
	paths := byPath(hunks)
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		var lines []int
		var names []string
		removed, added, at := 0, 0, 0
		for _, h := range paths[p] {
			for i, l := range h.Added {
				for _, m := range skipMarkers {
					if m.re.MatchString(l) {
						lines = append(lines, h.NewLine+i)
						names = append(names, m.name)
					}
				}
				added += len(assertionRe.FindAllStringIndex(l, -1))
			}
			n := 0
			for _, l := range h.Removed {
				n += len(assertionRe.FindAllStringIndex(l, -1))
			}
			if n > 0 && at == 0 {
				at = h.NewLine
			}
			removed += n
		}
		if len(lines) > 0 {
			out = append(out, suspicious(p, slices.Min(lines), fmt.Sprintf("Adds a test skip marker (%s)%s.",
				strings.Join(slices.Compact(slices.Sorted(slices.Values(names))), ", "), lineList(lines))))
		}
		if isTest(p) && !gone[p] && removed > added {
			out = append(out, suspicious(p, at, fmt.Sprintf("Removes more assertion calls from a test file than "+
				"it adds (%d removed, %d added).", removed, added)))
		}
	}
	return out
}
