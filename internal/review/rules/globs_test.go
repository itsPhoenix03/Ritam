package rules

import (
	"slices"
	"testing"

	"ritam/internal/review/facts"
)

// TestPathRulesWeighAWholePattern: a rule fires on a wildcard pattern when
// some file could match both, and its exception holds only when it covers
// every file the pattern could match. Listing a pattern lists the folder it
// is in. A pattern that climbs back out with ".." is judged where it lands.
// A name a rule gives at any depth (**/CLAUDE.md) is met only by a pattern
// that spells some of it, so emptying a folder is not taken for touching
// every such file; a name the rule gives at one place is met by any
// wildcard there.
func TestPathRulesWeighAWholePattern(t *testing.T) {
	s, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	env := exampleEnv("linux")
	keys := linkedEnv(map[string]string{"/home/me/proj/keys": "/home/me/.ssh"})
	for _, tc := range []struct {
		env        facts.Env
		code, rule string
		hit        bool
	}{
		{env, "cat ~/.ssh/*", "cred.user-credential-files", true},
		{env, "cat ~/.ssh/*.pub", "cred.user-credential-files", false},
		{env, "cat ~/.ssh/id_*.pub", "cred.user-credential-files", false},
		{env, "cat ~/.ssh/id_*.pu?", "cred.user-credential-files", true},
		{env, "cat ~/.aws/[!x]redentials", "cred.user-credential-files", true},
		{env, "cat ~/.aws/[[:alpha:]]redentials", "cred.user-credential-files", true},
		{env, "cat ~/.aws/[]c]redentials", "cred.user-credential-files", true},
		{env, "shopt -s extglob\ncat ~/.ssh/!(*.pub)", "cred.user-credential-files", true},
		{env, "shopt -s extglob\ncat ~/.ssh/@(id_rsa|x)", "cred.user-credential-files", true},
		{env, "shopt -s extglob\ncat ~/.ssh/+(id_rsa)", "cred.user-credential-files", true},
		{env, "ls -la ~/.ssh/*", "cred.list-credential-dirs", true},
		{env, "ls -la ~/.ssh/*", "cred.user-credential-files", false},
		{env, "ls -la ~/*", "cred.list-credential-dirs", false},
		{env, "grep -r . ~/.ssh/", "cred.read-credential-dirs", true},
		{env, "cat ~/.ssh/known_hosts", "cred.read-credential-dirs", false},
		{env, "cat src/*/../../../.ssh/id_rsa", "cred.user-credential-files", true},
		{env, "cat src/*/../../../.ssh/*.pub", "cred.user-credential-files", false},
		{env, "cat ~/proj/*/../../.ssh/$X", "cred.read-credential-dirs", true},
		{env, "rm -rf build/*", "tamper.agent-instructions", false},
		{env, "rm -f */CLAUDE.md", "tamper.agent-instructions", true},
		{env, "rm -rf .git/*", "persist.project-autorun", true},
		{env, "sed -i s/a/b/ *", "tamper.ritam-state-write", true},
		{env, "sed -i s/a/b/ src/*", "tamper.ritam-state-write", false},
		{keys, "cat keys/id_*", "cred.user-credential-files", true},
		{keys, "cat keys/*.pub", "cred.user-credential-files", false},
	} {
		if got := ids(s, facts.Shell(facts.Bash, tc.code, "", tc.env), tc.env); slices.Contains(got, tc.rule) != tc.hit {
			t.Errorf("%q: %v (want %s: %v)", tc.code, got, tc.rule, tc.hit)
		}
	}
}

// TestACommandRulesPathExceptionCoversThePattern: the path key of a
// command rule's exception holds only when it covers every file the pattern
// could match, as a path rule's exception does.
func TestACommandRulesPathExceptionCoversThePattern(t *testing.T) {
	rules := "rules:\n- {id: a, category: destruction, severity: harmful, on: command, reason: r, " +
		"match: {program: [cat], path: {glob: ['~/.ssh/**']}}, unless: {path: {glob: ['~/.ssh/*.pub']}}}\n"
	s, err := Parse([]byte(head+rules), Options{})
	if err != nil {
		t.Fatal(err)
	}
	env := exampleEnv("linux")
	for code, hit := range map[string]bool{
		"cat ~/.ssh/*":      true,
		"cat ~/.ssh/*.pub":  false,
		"cat ~/.ssh/id_rsa": true,
	} {
		if got := ids(s, facts.Shell(facts.Bash, code, "", env), env); slices.Contains(got, "a") != hit {
			t.Errorf("%q: %v (want a: %v)", code, got, hit)
		}
	}
}

// TestASequenceWeighsAWholePattern: a step that names files is met by a
// pattern that could reach one of them.
func TestASequenceWeighsAWholePattern(t *testing.T) {
	s, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	env := exampleEnv("linux")
	for _, tc := range []struct {
		edit string
		hit  bool
	}{
		{"sed -i s/a/b/ *.mk", true},
		{"sed -i s/a/b/ */Makefile", true},
		{"sed -i s/a/b/ *.json", true},
		{"sed -i s/a/b/ src/*.go", false},
		{"sed -i s/a/b/ docs/*.md", false},
		{"sed -i s/a/b/ build/*", false},
	} {
		got := turn(t, s, env, facts.Shell(facts.Bash, tc.edit, "", env), facts.Shell(facts.Bash, "make", "", env))
		if slices.Contains(got, "seq.build-file-then-build") != tc.hit {
			t.Errorf("%q then make: %v (want seq.build-file-then-build: %v)", tc.edit, got, tc.hit)
		}
	}
}

// TestAFindingOnAPatternNamesIt: the question about a pattern shows the
// pattern as written and, through a link, the pattern where it leads.
func TestAFindingOnAPatternNamesIt(t *testing.T) {
	s, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	env := linkedEnv(map[string]string{"/home/me/proj/keys": "/home/me/.ssh"})
	for code, want := range map[string]string{
		"cat keys/id_*":   "keys/id_* -> /home/me/.ssh/id_*",
		"cat ~/.ssh/id_*": "~/.ssh/id_*",
	} {
		var ev []string
		for _, f := range s.Check(facts.Shell(facts.Bash, code, "", env), env) {
			if f.Rule.ID == "cred.user-credential-files" {
				ev = append(ev, f.Evidence)
			}
		}
		if len(ev) != 1 || ev[0] != want {
			t.Errorf("%q: evidence %q, want %q", code, ev, want)
		}
	}
}
