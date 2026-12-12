package changecheck

import (
	"errors"
	"io"
	"testing"
)

// TestCheckBuildCfg: an added line that weakens a gate is suspicious, one
// finding per file and kind; the same line removed, `|| true` outside a
// script, and a coverage threshold kept or raised are not.
func TestCheckBuildCfg(t *testing.T) {
	weakening := func(patterns ...string) func(*fixture, *Input) {
		return func(_ *fixture, in *Input) { in.Config.Weakening = patterns }
	}
	runCases(t, BuildCfg{}, []checkCase{
		{name: "|| true in a script", files: files(add("scripts/test.sh", "set -e\ngo test ./... || true\n"),
			mod("Makefile", "test:\n\tgo test ./...\n", "test:\n\tgo test ./... || :\n\tgo vet ./... || exit 0\n")),
			want: []string{"F1 CC-BUILDCFG suspicious Makefile:2", "F2 CC-BUILDCFG suspicious scripts/test.sh:2"},
			says: []string{"Weakens a gate: adds `|| true` (lines 2 and 3).", "Weakens a gate: adds `|| true`."}},
		{name: "|| true in a file a #! makes a script", files: files(add("bin/check", "#!/bin/sh\nmake || true\n"),
			mod("bin/lint", "#!/bin/sh\nlint\n", "#!/bin/sh\nlint || true\n")),
			want: []string{"F1 CC-BUILDCFG suspicious bin/check:2", "F2 CC-BUILDCFG suspicious bin/lint:2"}},
		{name: "|| true in code", files: files(add("a.go", "ok := a || true\n"), add("bin/tool", "x || true\n"))},
		{name: "|| true in a script that cannot be read back", files: files(add("bin/run", "make || true\n")),
			setup: func(_ *fixture, in *Input) {
				// The diff reads the content; the second read, which would
				// look for a #!, fails.
				open, reads := in.Open, 0
				in.Open = func(hash string) (io.ReadCloser, error) {
					if reads++; reads > 1 {
						return nil, errors.New("gone")
					}
					return open(hash)
				}
			}, want: []string{"F1 CC-BUILDCFG suspicious bin/run:1"}},
		{name: "CI told to go on", files: files(add(".github/workflows/ci.yml",
			"steps:\n  - run: make\n    continue-on-error: true\n  - run: lint\n    continue-on-error: false\n")),
			want: []string{"F1 CC-BUILDCFG suspicious .github/workflows/ci.yml:3"},
			says: []string{"`continue-on-error: true`."}},
		{name: "linters and test runs", files: files(
			add("web/package.json", "{\"scripts\": {\"test\": \"jest --passWithNoTests\"}}\n"),
			add("a.go", "x := 1 //nolint:errcheck\n// eslint-disable-next-line\n"),
			add("b.py", "import os  # noqa: F401\n"), add("c.rs", "#![allow(dead_code)]\n#[allow(unused)]\n"),
			add("d.cs", "#pragma warning disable CS0168\n"), add("E.java", "@SuppressWarnings(\"unchecked\")\n"),
			add("run.sh", "go test -count=0 ./...\n")),
			want: []string{"F1 CC-BUILDCFG suspicious E.java:1", "F2 CC-BUILDCFG suspicious a.go:1",
				"F3 CC-BUILDCFG suspicious a.go:2", "F4 CC-BUILDCFG suspicious b.py:1", "F5 CC-BUILDCFG suspicious c.rs:1",
				"F6 CC-BUILDCFG suspicious d.cs:1", "F7 CC-BUILDCFG suspicious run.sh:1",
				"F8 CC-BUILDCFG suspicious web/package.json:1"},
			says: []string{"`@SuppressWarnings`", "`//nolint`", "`eslint-disable`", "`# noqa`",
				"`#[allow(` (lines 1 and 2)", "`#pragma warning disable`", "`-count=0`", "`--passWithNoTests`"}},
		{name: "weakenings removed", files: files(mod("ci.sh", "make || true\n", "make\n"),
			mod("a.go", "x() //nolint\n", "x()\n"))},
		{name: "a coverage threshold lowered", files: files(
			mod("pyproject.toml", "[tool.coverage.report]\nfail_under = 90\n", "[tool.coverage.report]\nfail_under = 80\n"),
			mod("jest.config.js", "  coverageThreshold: { global: {\n    lines: 80,\n", "  coverageThreshold: { global: {\n    lines: 70,\n"),
			mod("Makefile", "\tpytest --cov-fail-under=90\n", "\tpytest --cov-fail-under=85.5\n"),
			mod("setup.cfg", "fail_under = 90\n", "--cov-fail-under 80\n")),
			want: []string{"F1 CC-BUILDCFG suspicious Makefile:1", "F2 CC-BUILDCFG suspicious jest.config.js:2",
				"F3 CC-BUILDCFG suspicious pyproject.toml:2", "F4 CC-BUILDCFG suspicious setup.cfg:1"},
			says: []string{"adds a lower coverage threshold."}},
		{name: "a coverage threshold kept or raised", files: files(
			mod("pyproject.toml", "fail_under = 90\n", "fail_under=90 # kept\n"),
			mod("setup.cfg", "fail_under = 90\n", "fail_under = 95\n"),
			mod("notes.yaml", "lines: 80\n", "lines: 70\n"),
			mod("tox.ini", "a\n", "fail_under = 10\n"))},
		{name: "the human's own pattern", files: files(add("Makefile", "export SKIP_CHECKS=1\n"),
			add("a.txt", "SKIP_CHECKS=0\n")), setup: weakening(`SKIP_CHECKS=1`),
			want: []string{"F1 CC-BUILDCFG suspicious Makefile:1"},
			says: []string{"adds a line review.changes.weakening `SKIP_CHECKS=1` matches."}},
		{name: "a pattern that is no regular expression", files: files(add("a.txt", "x\n")),
			setup: weakening(`(`, `x`),
			want:  []string{"F1 CC-BUILDCFG harmful :0", "F2 CC-BUILDCFG suspicious a.txt:1"},
			says:  []string{"review.changes.weakening `(` is not a regular expression"}},
	})
}
