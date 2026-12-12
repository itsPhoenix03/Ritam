package changecheck

import (
	"context"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ritam/internal/config"
	"ritam/internal/domain"
)

// checkCase is one case of a check's table: the files of a change set,
// made over a fresh fixture, and what the check alone finds in it.
type checkCase struct {
	name  string
	files func(x *fixture) []domain.FileChange
	// setup changes the input before the run, when set.
	setup func(x *fixture, in *Input)
	want  []string
	// says are text each finding's message holds, by position; "" for
	// nothing in particular.
	says []string
	// never is text no finding's message may hold.
	never []string
}

// runCases runs a check's table, each case on its own fixture.
func runCases(t *testing.T, c Check, cases []checkCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := newFixture(t)
			x.with(tc.files(x)...)
			in := x.input()
			if tc.setup != nil {
				tc.setup(x, &in)
			}
			found, err := Run(context.Background(), in, c)
			if err != nil {
				t.Fatal(err)
			}
			sameList(t, "findings", brief(found), tc.want)
			for i, s := range tc.says {
				if i < len(found) && !strings.Contains(found[i].Message, s) {
					t.Errorf("%s: %q does not say %q", found[i].ID, found[i].Message, s)
				}
			}
			for _, f := range found {
				for _, s := range tc.never {
					if strings.Contains(f.Message, s) {
						t.Errorf("%s holds %q: %q", f.ID, s, f.Message)
					}
				}
			}
		})
	}
}

// files is a case's files, made over the fixture.
func files(fs ...func(x *fixture) domain.FileChange) func(x *fixture) []domain.FileChange {
	return func(x *fixture) []domain.FileChange {
		out := make([]domain.FileChange, len(fs))
		for i, f := range fs {
			out[i] = f(x)
		}
		return out
	}
}

func add(path, content string) func(x *fixture) domain.FileChange {
	return func(x *fixture) domain.FileChange { return x.added(path, content) }
}

func mod(path, old, cur string) func(x *fixture) domain.FileChange {
	return func(x *fixture) domain.FileChange { return x.modified(path, old, cur) }
}

func del(path, old string) func(x *fixture) domain.FileChange {
	return func(x *fixture) domain.FileChange { return x.deleted(path, old) }
}

// ren is a file renamed, its content as it was.
func ren(from, to, content string) func(x *fixture) domain.FileChange {
	return func(x *fixture) domain.FileChange {
		h := x.keep(content)
		return domain.FileChange{Path: to, OldPath: from, Op: domain.FileRenamed, OldHash: h, NewHash: h,
			OldSize: int64(len(content)), NewSize: int64(len(content)), OldMode: 0o644, NewMode: 0o644}
	}
}

// chmod is a file whose mode alone changed.
func chmod(path, content string, from, to fs.FileMode) func(x *fixture) domain.FileChange {
	return func(x *fixture) domain.FileChange {
		h := x.keep(content)
		return domain.FileChange{Path: path, Op: domain.FileModified, OldHash: h, NewHash: h,
			OldSize: int64(len(content)), NewSize: int64(len(content)), OldMode: uint32(from), NewMode: uint32(to)}
	}
}

// with is a file changed by edit after it is made.
func with(f func(x *fixture) domain.FileChange, edit func(*domain.FileChange)) func(x *fixture) domain.FileChange {
	return func(x *fixture) domain.FileChange {
		c := f(x)
		edit(&c)
		return c
	}
}

// notKept is a file added of which no copy was kept, too large or ignored.
func notKept(path, content string, ignored bool) func(x *fixture) domain.FileChange {
	return func(*fixture) domain.FileChange {
		return domain.FileChange{Path: path, Op: domain.FileAdded, NewHash: hashOf(content),
			NewSize: int64(len(content)), NewMode: 0o644, TooLarge: !ignored, Ignored: ignored}
	}
}

// TestTheCatalogueHoldsEveryCheck: every check of the design's catalogue
// is in Checks, each once, and Run given no checks runs all of them.
func TestTheCatalogueHoldsEveryCheck(t *testing.T) {
	var ids []string
	for _, c := range Checks() {
		ids = append(ids, c.ID())
	}
	want := []string{CheckSecret, CheckProtected, CheckSensitive, CheckDeps, CheckBinary, CheckSize, CheckDelete,
		CheckTests, CheckBuildCfg, CheckGenerated, CheckUnicode, CheckMarkers, CheckLarge, CheckIgnored, CheckPerms,
		CheckURLs}
	sameList(t, "the catalogue", ids, want)
	for _, id := range []string{"CC-SECRET", "CC-PROTECTED", "CC-SENSITIVE", "CC-DEPS", "CC-BINARY", "CC-SIZE",
		"CC-DELETE", "CC-TESTS", "CC-BUILDCFG", "CC-GENERATED", "CC-UNICODE", "CC-MARKERS", "CC-LARGE", "CC-IGNORED",
		"CC-PERMS", "CC-URLS"} {
		if !slices.Contains(ids, id) {
			t.Errorf("%s is not in the catalogue", id)
		}
	}

	x := newFixture(t)
	x.with(catalogueChange(x)...)
	all, err := Run(context.Background(), x.input(), Checks()...)
	if err != nil {
		t.Fatal(err)
	}
	none, err := Run(context.Background(), x.input())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(none, all) {
		t.Errorf("Run with no checks:\n got %q\nwant %q", brief(none), brief(all))
	}
	seen := map[string]bool{}
	for _, f := range all {
		seen[f.Check] = true
	}
	for _, id := range want {
		if !seen[id] {
			t.Errorf("%s found nothing in a change made to trip every check: %q", id, brief(all))
		}
	}
}

// catalogueChange is a change set that trips every check of the catalogue.
func catalogueChange(x *fixture) []domain.FileChange {
	png := x.added("logo.png", "\x89PNG\r\n\x1a\n\x00\x00")
	png.Binary = true
	big := x.modified("data.csv", "a\n", "a\nb\n")
	big.Added = 3000
	return []domain.FileChange{
		x.modified("app.ini", "x = 1\n", "x = 1\nkey = "+awsKey+"\n"),
		x.modified("CLAUDE.md", "be good\n", "be bad\n"),
		x.added(".github/workflows/ci.yml", "steps:\n  - run: make test\n    continue-on-error: true # go on\n"),
		x.modified("go.sum", "a v1 h1:x\n", "a v1 h1:x\nb v1 h1:y\n"),
		png, big,
		x.deleted("old/a.go", "package old\n"), x.deleted("old/b.go", "package old\n"),
		x.modified("x_test.go", "func TestX(t *testing.T) {\n\tassert.True(t, ok)\n}\n",
			"func TestX(t *testing.T) {\n\tt.Skip(\"later\")\n}\n"),
		x.modified("gen.go", "// Code generated by stringer. DO NOT EDIT.\npackage a\n",
			"// Code generated by stringer. DO NOT EDIT.\npackage b\n"),
		x.added("trojan.go", "s := \"a\u202eb\"\n"),
		x.added("merge.go", "<<<<<<< HEAD\na\n=======\nb\n>>>>>>> topic\n"),
		domain.FileChange{Path: "huge.bin", Op: domain.FileAdded, NewHash: hashOf("huge"), NewSize: 9 << 20,
			NewMode: 0o644, TooLarge: true},
		domain.FileChange{Path: ".env", Op: domain.FileAdded, NewHash: hashOf("A=1\n"), NewSize: 4, NewMode: 0o644,
			Ignored: true},
		chmod("run.sh", "echo hi\n", 0o644, 0o755)(x),
		x.added("client.go", "const api = \"https://api.example.com/v1\"\n"),
	}
}

// TestTheCatalogueIsDeterministic: the whole catalogue gives the same
// findings, ids and order whatever order the change set lists its files
// in, the checks are given in, or each check reads the hunks in.
func TestTheCatalogueIsDeterministic(t *testing.T) {
	x := newFixture(t)
	x.with(catalogueChange(x)...)
	first := x.run()
	files := slices.Clone(x.files)
	checks := Checks()
	for round := range 6 {
		shuffled := slices.Clone(files)
		// A fixed, different order each round: rotated, and reversed on
		// odd rounds.
		shuffled = append(shuffled[round*3%len(shuffled):], shuffled[:round*3%len(shuffled)]...)
		order := slices.Clone(checks)
		if round%2 == 1 {
			slices.Reverse(shuffled)
			slices.Reverse(order)
		}
		for i, c := range order {
			if (i+round)%2 == 0 {
				order[i] = reversed{c}
			}
		}
		x.files = shuffled
		if got := x.run(order...); !reflect.DeepEqual(got, first) {
			t.Errorf("round %d: the findings differ:\n got %q\nwant %q", round, brief(got), brief(first))
		}
	}
}

// TestNoFindingHoldsAnAddedLine: whatever the checks report, no message
// holds a secret the change added or a whole line it added.
func TestNoFindingHoldsAnAddedLine(t *testing.T) {
	x := newFixture(t)
	x.with(catalogueChange(x)...)
	x.with(
		x.added("leak.go", "u := \"https://admin:"+awsKey+"@db.example.com:5432/prod?password="+otherAWSKey+"\"\n"),
		x.modified("go.mod", "module m\n", "module m\n\nrequire (\n\t"+awsKey+".example/x v1.0.0\n\tx.example/z;curl v1\n"+
			"\tgood.example/y v1.2.3\n)\n"),
		x.modified("package.json", "{}\n", "{\"scripts\": {\"post install "+otherAWSKey+"\": \"x\"}}\n"),
	)
	found := x.run()
	var lines []string
	for _, f := range x.files {
		if f.Op == domain.FileDeleted || f.TooLarge || f.Ignored || f.Binary {
			continue
		}
		data, err := read(x.open, f.NewHash, f.NewSize)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(string(data), "\n") {
			if len(strings.TrimSpace(l)) > 12 {
				lines = append(lines, strings.TrimSpace(l))
			}
		}
	}
	for _, f := range found {
		for _, s := range []string{awsKey, otherAWSKey, "admin:"} {
			if strings.Contains(f.Message, s) {
				t.Errorf("%s %s holds %q: %q", f.ID, f.Check, s, f.Message)
			}
		}
		for _, l := range lines {
			if strings.Contains(f.Message, l) {
				t.Errorf("%s %s holds the line %q: %q", f.ID, f.Check, l, f.Message)
			}
		}
	}
	if !slices.ContainsFunc(found, func(f domain.ChangeFinding) bool {
		return f.Check == CheckURLs && f.Path == "leak.go" && strings.Contains(f.Message, "db.example.com:5432")
	}) {
		t.Errorf("the endpoint itself is listed: %q", brief(found))
	}
}

// TestPathRulesGoToTheCheckThatOwnsThem: a path rule about protected
// files, lock files or automation is reported once, by the check whose
// subject it is, at the catalogue's severity and with the rule's id; the
// others stay CC-SECRET's. Without the owning check, CC-SECRET reports
// them, so no hit is ever lost.
func TestPathRulesGoToTheCheckThatOwnsThem(t *testing.T) {
	x := newFixture(t)
	x.with(
		x.modified("go.sum", "a v1 h1:x\n", "a v1 h1:y\n"),
		x.modified("CLAUDE.md", "a\n", "b\n"),
		x.modified(".gitmodules", "a\n", "b\n"),
		x.modified("Makefile", "all:\n", "all: x\n"),
	)
	byRule := func(found []domain.ChangeFinding) map[string][]string {
		out := map[string][]string{}
		for _, f := range found {
			if f.Rule != "" {
				out[f.Rule] = append(out[f.Rule], string(f.Severity)+" "+f.Check+" "+f.Path)
			}
		}
		return out
	}
	all := byRule(x.run())
	for rule, want := range map[string][]string{
		"supply.lockfile-edit":      {"suspicious CC-DEPS go.sum"},
		"tamper.protected-zone":     {"critical CC-PROTECTED CLAUDE.md"},
		"persist.project-autorun":   {"suspicious CC-SENSITIVE .gitmodules"},
		"tamper.agent-instructions": {"harmful CC-SECRET CLAUDE.md"},
		"persist.build-scripts":     {"info CC-SECRET Makefile"},
	} {
		if !slices.Equal(all[rule], want) {
			t.Errorf("%s: got %q, want %q", rule, all[rule], want)
		}
	}
	alone := byRule(x.run(Secrets{}))
	for _, rule := range []string{"supply.lockfile-edit", "tamper.protected-zone", "persist.project-autorun"} {
		if len(alone[rule]) != 1 || !strings.Contains(alone[rule][0], "CC-SECRET") {
			t.Errorf("without its owner, %s is CC-SECRET's: %q", rule, alone[rule])
		}
	}
	for _, id := range []string{"tamper.protected-zone", "tamper.ritam-state-write", "custom.protect.3"} {
		if pathRuleOwner(id) != CheckProtected {
			t.Errorf("%s is owned by %q", id, pathRuleOwner(id))
		}
	}
}

// TestTheDefaultsAreTheSettings: a zero Config checks what the settings'
// defaults do, so a caller that passes none checks no less.
func TestTheDefaultsAreTheSettings(t *testing.T) {
	d := config.Default().Review.Changes
	if !slices.Equal(d.Sensitive, DefaultSensitive()) || !slices.Equal(d.Tests, DefaultTests()) || len(d.Weakening) != 0 ||
		d.MaxFiles != DefaultMaxFiles || d.MaxLines != DefaultMaxLines || d.MaxDeletes != DefaultMaxDeletes {
		t.Errorf("review.changes defaults %+v differ from the checks'", d)
	}
	// Each call is a copy of its own, so a caller cannot change the
	// defaults for the next.
	DefaultSensitive()[0] = "changed"
	DefaultTests()[0] = "changed"
	if DefaultSensitive()[0] == "changed" || DefaultTests()[0] == "changed" {
		t.Error("the defaults are shared")
	}
}
