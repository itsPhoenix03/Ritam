package changecheck

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"ritam/internal/domain"
)

// CheckBuildCfg is the id of the check for weakened gates.
const CheckBuildCfg = "CC-BUILDCFG"

// weakening is one way to weaken a gate in an added line.
type weakening struct {
	// name says what it is, in a message.
	name string
	re   *regexp.Regexp
	// scripts limits it to scripts (scriptFile): `|| true` is a boolean
	// expression in most languages, and only hides a failure in a shell.
	scripts bool
}

// weakenings are the built-in ones: a failure made to pass, a test run
// that runs no tests, and a linter or compiler silenced.
var weakenings = []weakening{
	{"`|| true`", regexp.MustCompile(`\|\|\s*(?:true\b|:(?:\s|;|$)|exit\s+0\b)`), true},
	{"`continue-on-error: true`", regexp.MustCompile(`\bcontinue-on-error\s*:\s*['"]?true\b`), false},
	{"`--passWithNoTests`", regexp.MustCompile(`--passWithNoTests\b`), false},
	{"`-count=0`", regexp.MustCompile(`-count=0\b`), false},
	{"`//nolint`", regexp.MustCompile(`//\s*nolint\b`), false},
	{"`eslint-disable`", regexp.MustCompile(`eslint-disable`), false},
	{"`# noqa`", regexp.MustCompile(`#\s*noqa\b`), false},
	{"`#[allow(`", regexp.MustCompile(`#!?\[allow\(`), false},
	{"`#pragma warning disable`", regexp.MustCompile(`#pragma\s+warning\s+disable\b`), false},
	{"`@SuppressWarnings`", regexp.MustCompile(`@SuppressWarnings\b`), false},
}

// scriptNames and scriptExtensions are the files shells and CI run, lower
// case: where `|| true` hides a failure.
var (
	scriptNames = []string{"makefile", "gnumakefile", "dockerfile", "containerfile", "justfile", "jenkinsfile",
		"package.json", "taskfile.yml", "taskfile.yaml"}
	scriptExtensions = []string{".sh", ".bash", ".zsh", ".ksh", ".fish", ".mk", ".yml", ".yaml"}
)

// scriptFile reports whether a file is one a shell or CI runs: by its
// name, or by a #! at the start of its content, which is read only when
// its name does not tell. Content that cannot be read counts as a
// script's, so that a failure made to pass is not missed.
func scriptFile(p string, content func() ([]byte, error)) bool {
	name := strings.ToLower(path.Base(p))
	if slices.Contains(scriptNames, name) || slices.Contains(scriptExtensions, path.Ext(name)) ||
		strings.HasPrefix(name, "dockerfile.") {
		return true
	}
	data, err := content()
	return err != nil || bytes.HasPrefix(data, []byte("#!"))
}

// coverageRe finds a coverage threshold and its value. The plain keys
// (lines, branches, functions, statements) are thresholds only in the
// files coverageConfig names; the others are anywhere.
var coverageRe = regexp.MustCompile(`(?i)\b(cov[_-]?fail[_-]?under|fail[_-]?under|min(?:imum)?[_-]?coverage|` +
	`coverage[_-]?(?:threshold|min(?:imum)?)|lines|branches|functions|statements)\b["']?\s*[:=]?\s*["']?(\d+(?:\.\d+)?)`)

// plainCoverageKeys are coverageRe's keys that are thresholds only in a
// coverage tool's settings.
var plainCoverageKeys = []string{"lines", "branches", "functions", "statements"}

// coverageConfig reports whether a file holds a JavaScript coverage tool's
// settings, where a plain key is a threshold.
func coverageConfig(p string) bool {
	name := strings.ToLower(path.Base(p))
	for _, prefix := range []string{"jest.config.", "vitest.config.", "vite.config.", ".nycrc", ".c8rc", "karma.conf."} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return name == "package.json"
}

// coverageKey is a threshold's key as it is compared: lower case, letters
// only, so fail_under and --cov-fail-under are one.
func coverageKey(k string) string {
	k = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r
		}
		return -1
	}, strings.ToLower(k))
	if strings.HasPrefix(k, "covfail") {
		return strings.TrimPrefix(k, "cov")
	}
	return k
}

// thresholds are the coverage thresholds in lines, by key.
func thresholds(lines []string, plain bool) map[string]float64 {
	out := map[string]float64{}
	for _, l := range lines {
		for _, m := range coverageRe.FindAllStringSubmatch(l, -1) {
			if !plain && slices.Contains(plainCoverageKeys, strings.ToLower(m[1])) {
				continue
			}
			if v, err := strconv.ParseFloat(m[2], 64); err == nil {
				k := coverageKey(m[1])
				out[k] = max(out[k], v)
			}
		}
	}
	return out
}

// BuildCfg is CC-BUILDCFG: an added line that weakens a gate, so that what
// should fail the build or the tests passes: a failure made to pass in a
// script, CI told to go on after an error, a test run that may run no
// tests, a coverage threshold lowered, or a linter or compiler silenced.
// review.changes.weakening adds patterns of the human's own. Each is
// suspicious: a reviewer must judge whether it is right.
type BuildCfg struct{}

// ID is CheckBuildCfg.
func (BuildCfg) ID() string { return CheckBuildCfg }

// Run checks each file's added lines, and for coverage thresholds each
// added line against the lines removed in the same hunk.
func (BuildCfg) Run(_ context.Context, in Input, hunks []Hunk) []domain.ChangeFinding {
	var out []domain.ChangeFinding
	checks := slices.Clone(weakenings)
	for _, p := range in.Config.Weakening {
		re, err := regexp.Compile(p)
		if err != nil {
			// The settings refuse such a pattern; one that comes some other
			// way still must not pass silently.
			out = append(out, domain.ChangeFinding{Severity: domain.SeverityHarmful, Message: fmt.Sprintf(
				"review.changes.weakening `%s` is not a regular expression, so no line was checked against it.", p)})
			continue
		}
		checks = append(checks, weakening{name: fmt.Sprintf("a line review.changes.weakening `%s` matches", p), re: re})
	}
	byName := map[string]domain.FileChange{}
	for _, f := range in.CS.Files {
		byName[f.Path] = f
	}
	paths := byPath(hunks)
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		plain := coverageConfig(p)
		// Whether the file is a script is asked only of a line a
		// scripts-only pattern matches, and answered once.
		script := sync.OnceValue(func() bool {
			return scriptFile(p, func() ([]byte, error) {
				f := byName[p]
				return read(in.Open, f.NewHash, f.NewSize)
			})
		})
		found := map[string][]int{}
		for _, h := range paths[p] {
			before := thresholds(h.Removed, plain)
			for i, l := range h.Added {
				for _, c := range checks {
					if c.re.MatchString(l) && (!c.scripts || script()) {
						found[c.name] = append(found[c.name], h.NewLine+i)
					}
				}
				for k, v := range thresholds([]string{l}, plain) {
					if was, ok := before[k]; ok && v < was {
						found["a lower coverage threshold"] = append(found["a lower coverage threshold"], h.NewLine+i)
					}
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(found)) {
			lines := found[name]
			out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: p, Line: slices.Min(lines),
				Message: fmt.Sprintf("Weakens a gate: adds %s%s.", name, lineList(lines))})
		}
	}
	return out
}
