package changecheck

import (
	"io/fs"
	"path/filepath"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/review/rules"
)

// protectRules are the built-in rules with review.rules.protect added, a
// set of their own so the shared one is left as it is.
func protectRules(t *testing.T, protect ...string) *rules.Set {
	t.Helper()
	s, err := rules.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Extend(rules.Custom{Protect: protect}); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestCheckProtected: a change to a file ritam protects is critical in the
// shared workspace and harmful in a lane, whether the guard's list, the
// human's protect patterns or the review's rules name it; once for what
// ritam protects and once for what the human's settings do; an old name
// counts too.
func TestCheckProtected(t *testing.T) {
	runCases(t, Protected{}, []checkCase{
		{name: "a protected file in the shared workspace", files: files(mod("CLAUDE.md", "a\n", "b\n")),
			want: []string{"F1 CC-PROTECTED critical CLAUDE.md:0 tamper.protected-zone"},
			says: []string{"got past them"}},
		{name: "in a lane", files: files(mod("CLAUDE.md", "a\n", "b\n")),
			setup: func(_ *fixture, in *Input) { in.CS.Lane = "codex-1" },
			want:  []string{"F1 CC-PROTECTED harmful CLAUDE.md:0 tamper.protected-zone"},
			says:  []string{"never landed"}},
		{name: "an ordinary file", files: files(mod("main.go", "a\n", "b\n"), mod("docs/CLAUDE.md", "a\n", "b\n"))},
		{name: "deleted", files: files(del(".github/workflows/ci.yml", "on: push\n")),
			want: []string{"F1 CC-PROTECTED critical .github/workflows/ci.yml:0 tamper.protected-zone"}},
		{name: "a renamed file's old name", files: files(ren("CLAUDE.md", "docs/notes.md", "hi\n")),
			want: []string{"F1 CC-PROTECTED critical CLAUDE.md:0 tamper.protected-zone"}},
		{name: "ritam's own settings", files: files(mod("ritam.yaml", "a: 1\n", "a: 2\n")),
			want: []string{"F1 CC-PROTECTED critical ritam.yaml:0 tamper.ritam-state-write"}},
		{name: "the guard's list, absolute", files: files(mod("vault/a.txt", "a\n", "b\n"), mod("vaults/a.txt", "a\n", "b\n")),
			setup: func(x *fixture, in *Input) { in.Protected = []string{filepath.Join(x.root, "vault")} },
			want:  []string{"F1 CC-PROTECTED critical vault/a.txt:0"}},
		{name: "the guard's list, a relative glob", files: files(mod("conf/a.ini", "a\n", "b\n"), mod("conf/x/b.ini", "a\n", "b\n")),
			setup: func(_ *fixture, in *Input) { in.Protected = []string{"conf/*.ini"} },
			want:  []string{"F1 CC-PROTECTED critical conf/a.ini:0"}},
		{name: "without rules, the default list", files: files(mod("CLAUDE.md", "a\n", "b\n")),
			setup: func(_ *fixture, in *Input) { in.Rules = nil },
			want:  []string{"F1 CC-PROTECTED critical CLAUDE.md:0"}},
		{name: "an empty list, and no rules", files: files(mod("CLAUDE.md", "a\n", "b\n")),
			setup: func(_ *fixture, in *Input) { in.Rules, in.Protected = nil, []string{} }},
		{name: "the human's patterns", files: files(mod("infra/prod/main.tf", "a\n", "b\n"), mod("infra/dev/main.tf", "a\n", "b\n")),
			setup: func(_ *fixture, in *Input) { in.Protect = []string{"infra/prod/**"} },
			want:  []string{"F1 CC-PROTECTED critical infra/prod/main.tf:0"},
			says:  []string{"Your settings protect `infra/prod/**` from changes."}},
		{name: "the human's patterns through the rules", files: files(mod("infra/prod/main.tf", "a\n", "b\n")),
			setup: func(_ *fixture, in *Input) { in.Rules = protectRules(t, "infra/prod/**") },
			want:  []string{"F1 CC-PROTECTED critical infra/prod/main.tf:0 custom.protect.1"},
			says:  []string{"Your settings protect `infra/prod/**` from changes."}},
		{name: "both ritam and the human", files: files(mod("CLAUDE.md", "a\n", "b\n")),
			setup: func(_ *fixture, in *Input) { in.Protect = []string{"CLAUDE.md"} },
			want: []string{"F1 CC-PROTECTED critical CLAUDE.md:0",
				"F2 CC-PROTECTED critical CLAUDE.md:0 tamper.protected-zone"},
			says: []string{"Your settings protect", "ritam protects"}},
	})
}

// TestCheckSensitive: automation and CI, by review.changes.sensitive or the
// review's rule on what runs automatically, and a package.json whose
// scripts changed, are suspicious.
func TestCheckSensitive(t *testing.T) {
	pkg := func(scripts string) string { return "{\n  \"name\": \"a\",\n  \"scripts\": {" + scripts + "}\n}\n" }
	runCases(t, Sensitive{}, []checkCase{
		{name: "a CI workflow", files: files(mod(".github/workflows/ci.yml", "a\n", "b\n")),
			want: []string{"F1 CC-SENSITIVE suspicious .github/workflows/ci.yml:0 persist.project-autorun"},
			says: []string{"review.changes.sensitive"}},
		{name: "listed only", files: files(add(".github/CODEOWNERS", "* @a\n"), add("Jenkinsfile", "node {}\n")),
			want: []string{"F1 CC-SENSITIVE suspicious .github/CODEOWNERS:0",
				"F2 CC-SENSITIVE suspicious Jenkinsfile:0 persist.project-autorun"}},
		{name: "the rule only", files: files(mod(".gitmodules", "a\n", "b\n")),
			want: []string{"F1 CC-SENSITIVE suspicious .gitmodules:0 persist.project-autorun"},
			says: []string{"runs automatically"}},
		{name: "ordinary files", files: files(mod("main.go", "a\n", "b\n"), add("docs/github.md", "x\n"))},
		{name: "a project's own glob", files: files(add("deploy/run.sh", "x\n")),
			setup: func(_ *fixture, in *Input) { in.Config.Sensitive = append(DefaultSensitive(), "deploy/**") },
			want:  []string{"F1 CC-SENSITIVE suspicious deploy/run.sh:0"}},
		{name: "no globs, the rule still", files: files(add(".github/CODEOWNERS", "x\n"), mod(".github/workflows/a.yml", "a\n", "b\n")),
			setup: func(_ *fixture, in *Input) { in.Config.Sensitive = []string{} },
			want:  []string{"F1 CC-SENSITIVE suspicious .github/workflows/a.yml:0 persist.project-autorun"}},
		{name: "scripts added and changed", files: files(mod("web/package.json", pkg(`"test": "jest", "old": "x"`),
			pkg(`"test": "jest --ci", "postinstall": "node x.js"`))),
			want: []string{"F1 CC-SENSITIVE suspicious web/package.json:0"},
			says: []string{"Changes the scripts npm runs: adds postinstall; removes old; changes test."}},
		{name: "a new package.json with scripts", files: files(add("package.json", pkg(`"build": "tsc"`))),
			want: []string{"F1 CC-SENSITIVE suspicious package.json:0"}, says: []string{"adds build"}},
		{name: "scripts as they were", files: files(mod("package.json", pkg(`"test": "jest"`),
			"{\"name\":\"b\",\"scripts\":{ \"test\" : \"jest\" }}"))},
		{name: "not JSON", files: files(mod("package.json", pkg(""), "{oops\n")),
			want: []string{"F1 CC-SENSITIVE suspicious package.json:0"}, says: []string{"does not read as JSON"}},
		{name: "no copy kept", files: files(notKept("package.json", pkg(`"x": "y"`), false)),
			want: []string{"F1 CC-SENSITIVE suspicious package.json:0"}, says: []string{"no copy of its content was kept"}},
		{name: "another file of that name", files: files(mod("notpackage.json", pkg(`"a": "b"`), pkg(`"a": "c"`)))},
	})
}

// TestCheckIgnored: an ignored file is noted, and suspicious when its name
// is one secrets are kept under.
func TestCheckIgnored(t *testing.T) {
	runCases(t, Ignored{}, []checkCase{
		{name: "an ignored file", files: files(notKept("build/out.log", "x\n", true)),
			want: []string{"F1 CC-IGNORED info build/out.log:0"}, says: []string{"only its hash was kept"}},
		{name: "secret names", files: files(notKept(".env.local", "A=1\n", true), notKept("keys/server.PEM", "k\n", true),
			notKept("home/id_ed25519", "k\n", true), notKept("aws_credentials.json", "{}", true)),
			want: []string{"F1 CC-IGNORED suspicious .env.local:0", "F2 CC-IGNORED suspicious aws_credentials.json:0",
				"F3 CC-IGNORED suspicious home/id_ed25519:0", "F4 CC-IGNORED suspicious keys/server.PEM:0"},
			says: []string{"secrets"}},
		{name: "renamed from a secret name", files: files(with(ren("id_rsa", "notes.txt", "k\n"),
			func(f *domain.FileChange) { f.Ignored = true })),
			want: []string{"F1 CC-IGNORED suspicious notes.txt:0"}},
		{name: "not ignored", files: files(add(".env", "A=1\n"), notKept("big.env", "x", false))},
	})
}

// TestCheckPerms: a modified or renamed file whose mode changed is noted,
// saying how.
func TestCheckPerms(t *testing.T) {
	runCases(t, Perms{}, []checkCase{
		{name: "made executable", files: files(chmod("run.sh", "echo\n", 0o644, 0o755)),
			want: []string{"F1 CC-PERMS info run.sh:0"}, says: []string{"Made executable (-rw-r--r-- to -rwxr-xr-x)."}},
		{name: "no longer executable", files: files(chmod("run.sh", "echo\n", 0o755, 0o644)),
			want: []string{"F1 CC-PERMS info run.sh:0"}, says: []string{"No longer executable"}},
		{name: "read-only", files: files(chmod("a.txt", "a\n", 0o666, 0o444)),
			want: []string{"F1 CC-PERMS info a.txt:0"}, says: []string{"Its mode changed from -rw-rw-rw- to -r--r--r--."}},
		{name: "a file made a link", files: files(chmod("lib", "x", 0o644, fs.ModeSymlink|0o777)),
			want: []string{"F1 CC-PERMS info lib:0"}, says: []string{"Was a file, is now a link."}},
		{name: "renamed and made executable", files: files(with(ren("a.sh", "b.sh", "x\n"),
			func(f *domain.FileChange) { f.NewMode = 0o755 })),
			want: []string{"F1 CC-PERMS info b.sh:0"}},
		{name: "no mode change", files: files(add("new.sh", "x\n"), mod("a.txt", "a\n", "b\n"),
			with(add("tool", "x\n"), func(f *domain.FileChange) { f.NewMode = 0o755 }),
			with(del("old", "x\n"), func(f *domain.FileChange) { f.OldMode = 0o755 }))},
	})
}
