package facts

import "testing"

func TestGlobOverlapAndCover(t *testing.T) {
	env := linuxEnv()
	for _, tc := range []struct {
		rule, pattern  string
		overlap, cover bool
	}{
		{"~/.ssh/id_*", "/home/me/.ssh/id_*", true, true},
		{"~/.ssh/id_*", "/home/me/.ssh/*", true, false},
		{"~/.ssh/id_*", "/home/me/.ssh/i?_rsa", true, false},
		{"~/.ssh/*.pub", "/home/me/.ssh/*.pub", true, true},
		{"~/.ssh/id_*", "/home/me/.ssh/*.pub", true, false}, // id_rsa.pub
		{"~/.ssh/*.pem", "/home/me/.ssh/*.pub", false, false},
		{"~/.aws/sso/cache/**", "/home/me/.aws/*/cache/x", true, false},
		{"~/.aws/credentials", "/home/me/.aws/cred*", true, false},
	} {
		if got := env.OverlapGlob(tc.rule, tc.pattern); got != tc.overlap {
			t.Errorf("OverlapGlob(%q, %q) = %v", tc.rule, tc.pattern, got)
		}
		if got := env.CoversGlob(tc.rule, tc.pattern); got != tc.cover {
			t.Errorf("CoversGlob(%q, %q) = %v", tc.rule, tc.pattern, got)
		}
	}
}

// TestGlobOverlapAndCoverByName: a name's wildcards are weighed part by
// part. A rule's "*" takes any run of the pattern's parts, wildcards
// included, so *.pub covers id_*.pub; a pattern's "*" or "?" is covered only
// by a rule's wildcard; "**" on either side stands for any number of
// folders, and only a rule's "**" covers a pattern's.
func TestGlobOverlapAndCoverByName(t *testing.T) {
	env := linuxEnv()
	for _, tc := range []struct {
		rule, pattern  string
		overlap, cover bool
	}{
		{"~/.ssh/*.pub", "/home/me/.ssh/id_*.pub", true, true},
		{"~/.ssh/*.pub", "/home/me/.ssh/id_*", true, false},
		{"~/.ssh/id_?sa", "/home/me/.ssh/id_[rd]sa", true, true},
		{"~/.ssh/id_[rd]sa", "/home/me/.ssh/id_?sa", true, false},
		{"~/.ssh/id_[rd]sa", "/home/me/.ssh/id_esa", false, false},
		{"~/.ssh/id_[rd]sa", "/home/me/.ssh/id_[xy]sa", true, false},
		{"~/.ssh/id_rsa", "/home/me/.ssh/id_rsa?", false, false},
		// A negated class is not weighed: unsure, it may meet the name. A
		// shell reads "[a-]" as "a" or "-".
		{"~/.ssh/id_rsa", "/home/me/.ssh/id_[!r]sa", true, false},
		{"~/.ssh/id_rsa", "/home/me/.ssh/id_[a-]sa", false, false},
		{"~/.ssh/id_*", "/home/me/**", true, false},
		{"~/.ssh/**", "/home/me/.ssh/**", true, true},
		{"~/.ssh/**", "/home/me/.ssh", true, true},
		{"~/.ssh", "/home/me/.ssh/*", false, false},
		{"**/.env", "/home/me/proj/*/.env", true, true},
		{"**/.env", "/home/me/proj/**/.e*", true, false},
		{"{workspace}/.git/hooks/**", "/home/me/proj/.git/*/pre-*", true, false},
		{"%APPDATA%/x", "/home/me/x*", false, false}, // no APPDATA on this machine
	} {
		if got := env.OverlapGlob(tc.rule, tc.pattern); got != tc.overlap {
			t.Errorf("OverlapGlob(%q, %q) = %v", tc.rule, tc.pattern, got)
		}
		if got := env.CoversGlob(tc.rule, tc.pattern); got != tc.cover {
			t.Errorf("CoversGlob(%q, %q) = %v", tc.rule, tc.pattern, got)
		}
	}
	// Two limits on meeting, not on covering. A wildcard that starts a
	// name does not stand for a leading dot; and a name a rule gives after
	// its "**", a file of that name anywhere, is met only by a pattern that
	// spells some of it.
	for _, tc := range []struct {
		rule, pattern  string
		overlap, cover bool
	}{
		{"~/.npmrc", "/home/me/*", false, false},
		{"~/.npmrc", "/home/me/.*", true, false},
		{"~/.npmrc", "/home/me/.npm?c", true, false},
		{"**/.env", "/home/me/proj/*env*", false, false},
		{"**/.env.*", "/home/me/proj/*.go", false, false},
		{"**/.env.*", "/home/me/.ssh/*.pub", false, false},
		{"**/.env", "/home/me/proj/.env*", true, false},
		{"**/CLAUDE.md", "/home/me/proj/build/*", false, false},
		{"**/CLAUDE.md", "/home/me/proj/docs/*.md", true, false},
		{"**/CLAUDE.md", "/home/me/proj/*/CLAUDE.md", true, true},
		{"**/*.pem", "/home/me/proj/*.pem", true, true},
		{"**/*.pem", "/home/me/proj/*", false, false},
		{"**/*", "/home/me/proj/*", true, true},
		{"**/a?", "/home/me/proj/*?", false, false},
		// Spelling is a letter or a digit, or the name's first character:
		// a "." inside the name is in nearly every file's.
		{"**/vite.config.*", "/home/me/proj/src/*.go", false, false},
		{"**/ab", "/home/me/proj/??", false, false},
		{"**/*.p12", "/home/me/proj/*12", true, false},
		{"**/package.json", "/home/me/proj/*.json", true, false},
		{"**/.env", "/home/me/proj/.???", true, false},
		{"**/*.*", "/home/me/proj/*.go", true, true},
		{"~/.ssh/id_*", "/home/me/.ssh/*", true, false},
	} {
		if got := env.OverlapGlob(tc.rule, tc.pattern); got != tc.overlap {
			t.Errorf("OverlapGlob(%q, %q) = %v", tc.rule, tc.pattern, got)
		}
		if got := env.CoversGlob(tc.rule, tc.pattern); got != tc.cover {
			t.Errorf("CoversGlob(%q, %q) = %v", tc.rule, tc.pattern, got)
		}
	}
	// Windows and macOS compare names without regard to case.
	win := windowsEnv()
	if !win.OverlapGlob("~/.ssh/id_*", "C:/Users/me/.SSH/ID_*") || !win.CoversGlob("~/.ssh/id_*", "C:/Users/me/.SSH/ID_*") {
		t.Error("windows: case is folded")
	}
	if linuxEnv().OverlapGlob("~/.ssh/id_*", "/home/me/.SSH/ID_*") {
		t.Error("linux: case counts")
	}
	if !linuxEnv().CoversGlob("HKCU/Software/Microsoft/Windows/CurrentVersion/Run/**", "HKCU/SOFTWARE/Microsoft/Windows/CurrentVersion/Run/*") {
		t.Error("registry keys are compared without regard to case on every OS")
	}
}

// TestAPatternIsReadAsTheShellReadsIt: a class may be negated ("[!x]",
// "[^x]"), take "]" as its first member and hold a named class
// ("[[:alpha:]]"). Unsure which characters such a class holds, it may meet
// any, and it covers only itself. An extglob group ("@(a|b)", "!(*.pub)")
// may stand for any run of characters, a leading dot included, and only a
// rule's "*" covers it. Unclosed, "[" and "(" are characters.
func TestAPatternIsReadAsTheShellReadsIt(t *testing.T) {
	env := linuxEnv()
	for _, tc := range []struct {
		rule, pattern  string
		overlap, cover bool
	}{
		{"~/.aws/credentials", "/home/me/.aws/[!x]redentials", true, false},
		{"~/.aws/credentials", "/home/me/.aws/[^x]redentials", true, false},
		{"~/.aws/credentials", "/home/me/.aws/[[:alpha:]]redentials", true, false},
		{"~/.aws/credentials", "/home/me/.aws/[]c]redentials", true, false},
		{"~/.aws/credentials", "/home/me/.aws/[a-d]redentials", true, false},
		{"~/.aws/credentials", "/home/me/.aws/[]a-b]redentials", false, false},
		{"~/.aws/credentials", "/home/me/.aws/[credentials", false, false},
		{"~/.ssh/id_?sa", "/home/me/.ssh/id_[!x]sa", true, true},
		{"~/.ssh/id_*", "/home/me/.ssh/!(*.pub)", true, false},
		{"~/.ssh/id_*", "/home/me/.ssh/@(id_rsa|x)", true, false},
		{"~/.ssh/id_rsa", "/home/me/.ssh/+(id_rsa)", true, false},
		{"~/.ssh/id_rsa", "/home/me/.ssh/*(id_rsa)", true, false},
		{"~/.ssh/id_rsa", "/home/me/.ssh/?(id_rsa)", true, false},
		{"~/.ssh/id_rsa", "/home/me/.ssh/@(x|@(id_rsa))", true, false},
		{"~/.aws/credentials", "/home/me/.aws/[!]]redentials", true, false},
		{"~/.aws/credentials", "/home/me/.aws/[^]]redentials", true, false},
		// Only a "." matches a leading dot, not a class or "?".
		{"~/.npmrc", "/home/me/[.]npmrc", false, false},
		{"~/.npmrc", "/home/me/?npmrc", false, false},
		{"~/.aws/credentials", "/home/me/.aws/[[=c=]]redentials", true, false},
		{"~/.aws/credentials", "/home/me/.aws/[[.c.]]redentials", true, false},
		{"~/.ssh/*", "/home/me/.ssh/@(id_rsa|x)", true, true},
		{"~/.ssh/*.pub", "/home/me/.ssh/!(*.pub)", true, false},
		{"**/.env", "/home/me/proj/@(.env|x)", true, false},
		{"~/.npmrc", "/home/me/!(x)", true, false},
		{"~/.ssh/id_rsa", "/home/me/.ssh/id_@(rsa", false, false},
	} {
		if got := env.OverlapGlob(tc.rule, tc.pattern); got != tc.overlap {
			t.Errorf("OverlapGlob(%q, %q) = %v", tc.rule, tc.pattern, got)
		}
		if got := env.CoversGlob(tc.rule, tc.pattern); got != tc.cover {
			t.Errorf("CoversGlob(%q, %q) = %v", tc.rule, tc.pattern, got)
		}
	}
}

// TestAGlobKeepsItsPattern: a glob's path is its fixed folder, which decides
// the zone, and its pattern is the whole of it. A pattern whose wildcard
// part climbs with ".." is cleaned as if each wildcard named one folder,
// and its zone is unknown: a wildcard may name a link, and "**" any depth.
func TestAGlobKeepsItsPattern(t *testing.T) {
	for _, tc := range []struct {
		env              Env
		dialect, code    string
		path, pattern    string
		zone             Zone
		dynamic, globbed bool
	}{
		{linuxEnv(), Bash, "cat ~/.ssh/id_*", "/home/me/.ssh", "/home/me/.ssh/id_*", ZoneHome, false, true},
		{linuxEnv(), Bash, "cat ~/.ssh/id_rsa", "/home/me/.ssh/id_rsa", "", ZoneHome, false, false},
		{linuxEnv(), Bash, "cat ~/.ssh/*/x", "/home/me/.ssh", "/home/me/.ssh/*/x", ZoneHome, false, true},
		{linuxEnv(), Bash, "cat src/*.go", "/home/me/proj/src", "/home/me/proj/src/*.go", ZoneWorkspace, false, true},
		{linuxEnv(), Bash, "rm -f *", "/home/me/proj", "/home/me/proj/*", ZoneWorkspace, false, true},
		{linuxEnv(), Bash, "cat /*", "/", "/*", ZoneSystem, false, true},
		{linuxEnv(), Bash, "cat ~/.ssh/*/../id_rsa", "/home/me/.ssh/id_rsa", "", ZoneUnknown, true, true},
		{linuxEnv(), Bash, "cat src/*/../../../.ssh/id_*", "/home/me/.ssh", "/home/me/.ssh/id_*", ZoneUnknown, true, true},
		// A path known only at run time has no whole pattern, but one that
		// climbs is still cleaned, and so is one in an unknown folder.
		{linuxEnv(), Bash, "cat ~/.ssh/*/$X", "/home/me/.ssh", "", ZoneHome, true, true},
		{linuxEnv(), Bash, "cat ~/proj/*/../../.ssh/$X", "/home/me/.ssh", "", ZoneUnknown, true, true},
		{linuxEnv(), Bash, "cd $X && cat */../.env", ".env", "", ZoneUnknown, true, true},
		{linuxEnv(), Bash, "shopt -s extglob\ncat ~/.ssh/@(id_rsa|x)", "/home/me/.ssh", "/home/me/.ssh/@(id_rsa|x)", ZoneHome, false, true},
		{linuxEnv(), Bash, "shopt -s extglob\ncat ~/.ssh/x/!(*.pub)", "/home/me/.ssh/x", "/home/me/.ssh/x/!(*.pub)", ZoneHome, false, true},
		{linuxEnv(), Bash, "shopt -s extglob\ncat ~/.ssh/!(known_hosts)", "/home/me/.ssh", "/home/me/.ssh/!(known_hosts)", ZoneHome, false, true},
		{windowsEnv(), PowerShell, `Get-Content C:\Users\me\.SSH\ID_*`, "C:/Users/me/.SSH", "C:/Users/me/.SSH/ID_*", ZoneHome, false, true},
		{windowsEnv(), PowerShell, `Get-Content C:\*`, "C:/", "C:/*", ZoneSystem, false, true},
	} {
		c := Shell(tc.dialect, tc.code, "", tc.env)
		if len(c.Paths) != 1 {
			t.Errorf("%s: %+v", tc.code, c.Paths)
			continue
		}
		p := c.Paths[0]
		if p.Path != tc.path || p.Pattern != tc.pattern || p.Zone != tc.zone || p.Dynamic != tc.dynamic || p.Glob != tc.globbed {
			t.Errorf("%s: %+v, want %s %q %s dynamic=%v glob=%v", tc.code, p, tc.path, tc.pattern, tc.zone, tc.dynamic, tc.globbed)
		}
	}
}
