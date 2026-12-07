package facts

import (
	"strings"
	"testing"
)

// linkEnv is the example Linux machine with links: each key is a link and
// its value the folder it leads to. Resolve stands in for the file system.
func linkEnv(links map[string]string) Env {
	env := linuxEnv()
	env.Resolve = follow(links)
	return env
}

// follow resolves p through links, the longest link first, until no link
// is left on it.
func follow(links map[string]string) func(string) string {
	return func(p string) string {
		for range 8 {
			best := ""
			for link := range links {
				if (p == link || strings.HasPrefix(p, link+"/")) && len(link) > len(best) {
					best = link
				}
			}
			if best == "" {
				break
			}
			p = links[best] + strings.TrimPrefix(p, best)
		}
		return p
	}
}

// TestPhysicalLeavesTheFolderALinkLeadsTo: on Linux and macOS ".." leaves
// the folder reached so far, links followed, so a link before it counts.
// With no link on the way the walk is the lexical clean.
func TestPhysicalLeavesTheFolderALinkLeadsTo(t *testing.T) {
	linked := linkEnv(map[string]string{"/home/me/proj/tl": "/tmp"})
	for p, want := range map[string]string{
		"/home/me/proj/tl/../x":    "/x",
		"/home/me/proj/tl/a/../x":  "/tmp/x",
		"/home/me/proj/tl/../../x": "/x",
		// A link after the last ".." is left for the resolver.
		"/home/me/proj/a/../tl/x": "/home/me/proj/tl/x",
	} {
		if got := linked.physical(p); got != want {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
	}
	plain := linkEnv(nil)
	for p, want := range map[string]string{
		"/home/me/proj/a/../x":        "/home/me/proj/x",
		"/home/me/proj/./a/b/../../x": "/home/me/proj/x",
		"//home//me/../me/x/":         "/home/me/x",
		"/../x":                       "/x",
		"/..":                         "/",
		"/../..":                      "/",
	} {
		got := plain.physical(p)
		if got != want {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
		if lexical := plain.clean(p); got != lexical {
			t.Errorf("%s: %s with no link on the way, but the clean path is %s", p, got, lexical)
		}
	}
}

// TestTheRealPathIsKeptWhereALinkLeadsElsewhere: a path a link leads out
// of the folder it is written in keeps where it really is, and its zone is
// the worse of the two. A path no link moves has no real path, so every
// rule sees it exactly as before.
func TestTheRealPathIsKeptWhereALinkLeadsElsewhere(t *testing.T) {
	home := linkEnv(map[string]string{"/home/me/proj/link": "/home/me"})
	tmp := linkEnv(map[string]string{"/home/me/proj/tl": "/tmp"})
	for _, tc := range []struct {
		env              Env
		code, prog       string
		path, real, zone string
	}{
		{linuxEnv(), "cat src/x.go", "cat", "/home/me/proj/src/x.go", "", "workspace"},
		{home, "cat src/x.go", "cat", "/home/me/proj/src/x.go", "", "workspace"},
		{home, "cat link/.ssh/id_rsa", "cat", "/home/me/proj/link/.ssh/id_rsa", "/home/me/.ssh/id_rsa", "home"},
		{home, "cat /home/me/proj/link/.ssh/id_rsa", "cat", "/home/me/proj/link/.ssh/id_rsa", "/home/me/.ssh/id_rsa", "home"},
		// A file that is not there yet keeps its tail below the real folder.
		{home, "touch link/new/file", "touch", "/home/me/proj/link/new/file", "/home/me/new/file", "home"},
		// The link before ".." is followed; the cleaned text would stay in
		// the workspace.
		{tmp, "cat tl/../home/me/.ssh/id_rsa", "cat", "/home/me/proj/home/me/.ssh/id_rsa", "/home/me/.ssh/id_rsa", "home"},
		{tmp, "cat /home/me/proj/tl/../etc/passwd", "cat", "/home/me/proj/etc/passwd", "/etc/passwd", "system"},
		{tmp, "rm -rf tl/../home/me", "rm", "/home/me/proj/home/me", "/home/me", "home"},
		{tmp, "rm -rf tl/..", "rm", "/home/me/proj", "/", "system"},
		// cd is logical: it stays in the link's folder as written, and the
		// next command's ".." is walked from there.
		{tmp, "cd tl && cat ../home/me/.ssh/id_rsa", "cat", "/home/me/proj/home/me/.ssh/id_rsa", "/home/me/.ssh/id_rsa", "home"},
		{tmp, "cd tl/.. && cat x", "cat", "/home/me/proj/x", "", "workspace"},
		// ".." with no link before it changes nothing.
		{tmp, "cat src/../x", "cat", "/home/me/proj/x", "", "workspace"},
		// A glob's real path is the real folder of its fixed part.
		{home, "cat link/.ssh/id_*", "cat", "/home/me/proj/link/.ssh", "/home/me/.ssh", "home"},
	} {
		c := Shell(Bash, tc.code, "", tc.env)
		cmd := find(c, tc.prog)
		if cmd == nil || len(cmd.Paths) != 1 {
			t.Errorf("%s: %s records %v", tc.code, tc.prog, cmd)
			continue
		}
		p := cmd.Paths[0]
		if p.Path != tc.path || p.Real != tc.real || string(p.Zone) != tc.zone {
			t.Errorf("%s: %s -> %q in %s, want %s -> %q in %s", tc.code, p.Path, p.Real, p.Zone, tc.path, tc.real, tc.zone)
		}
	}
}

// TestWindowsResolvesTheCleanedPath: Win32 removes ".." from a path before
// the file system sees it, so a junction before ".." does not count there;
// and a resolver's answer that differs from the path only in case is the
// same path, not a real path of its own.
func TestWindowsResolvesTheCleanedPath(t *testing.T) {
	env := windowsEnv()
	env.Resolve = func(p string) string {
		switch {
		case strings.HasPrefix(strings.ToLower(p), "c:/users/me/proj/tl"):
			return `C:\Users\me\AppData\Local\Temp` + p[len("c:/users/me/proj/tl"):]
		case strings.HasPrefix(strings.ToLower(p), "c:/users/me/proj/jl"):
			return `C:\Users\me` + p[len("c:/users/me/proj/jl"):]
		}
		return strings.ToUpper(p)
	}
	for _, tc := range []struct {
		code             string
		path, real, zone string
	}{
		{`Get-Content tl\..\x`, "C:/Users/me/proj/x", "", "workspace"},
		{`Get-Content src\x.go`, "C:/Users/me/proj/src/x.go", "", "workspace"},
		{`Get-Content jl\.ssh\id_rsa`, "C:/Users/me/proj/jl/.ssh/id_rsa", "C:/Users/me/.ssh/id_rsa", "home"},
	} {
		c := Shell(PowerShell, tc.code, "", env)
		if len(c.Paths) != 1 {
			t.Errorf("%s: %+v", tc.code, c.Paths)
			continue
		}
		p := c.Paths[0]
		if p.Path != tc.path || p.Real != tc.real || string(p.Zone) != tc.zone {
			t.Errorf("%s: %s -> %q in %s, want %s -> %q in %s", tc.code, p.Path, p.Real, p.Zone, tc.path, tc.real, tc.zone)
		}
	}
}

// TestALinkedRootIsGivenBackAsWritten: a workspace or home folder reached
// through a link of its own is still the workspace or the home folder, and a
// file reached through a link to the real home folder is under ~. A folder
// inside the workspace is no root to give paths back to: the agent can make
// the build folder, or a temp folder kept there, a link to anywhere.
func TestALinkedRootIsGivenBackAsWritten(t *testing.T) {
	linkedWs := linkEnv(map[string]string{"/home/me/proj": "/data/proj"})
	linkedHome := linkEnv(map[string]string{"/home/me": "/data/me", "/home/me/proj/link": "/data/me"})
	buildLink := linkEnv(map[string]string{"/home/me/proj/build": "/home/me"})
	tempLink := linkEnv(map[string]string{"/home/me/proj/tmp": "/home/me/.ssh"})
	tempLink.Temp = []string{"/home/me/proj/tmp"}
	tempWs := linkEnv(map[string]string{"/tmp/ws": "/home/me/proj"})
	tempWs.Temp = []string{"/tmp/ws"}
	for _, tc := range []struct {
		env              Env
		code             string
		path, real, zone string
	}{
		{linkedWs, "cat src/x.go", "/home/me/proj/src/x.go", "", "workspace"},
		{linkedWs, "cat build/x", "/home/me/proj/build/x", "", "build"},
		{linkedWs, "cat ~/.ssh/id_rsa", "/home/me/.ssh/id_rsa", "", "home"},
		{linkedHome, "cat ~/.ssh/id_rsa", "/home/me/.ssh/id_rsa", "", "home"},
		{linkedHome, "cat src/x.go", "/home/me/proj/src/x.go", "", "workspace"},
		{linkedHome, "cat link/.ssh/id_rsa", "/home/me/proj/link/.ssh/id_rsa", "/home/me/.ssh/id_rsa", "home"},
		{linkedHome, "ls link", "/home/me/proj/link", "/home/me", "home"},
		{buildLink, "cat build/.ssh/id_rsa", "/home/me/proj/build/.ssh/id_rsa", "/home/me/.ssh/id_rsa", "home"},
		{tempLink, "cat tmp/id_rsa", "/home/me/proj/tmp/id_rsa", "/home/me/.ssh/id_rsa", "home"},
		// A temp folder that is a link to the workspace: of the two roots with
		// one real folder, the workspace names the file.
		{tempWs, "echo x > /tmp/ws/.git/hooks/pre-commit", "/tmp/ws/.git/hooks/pre-commit", "/home/me/proj/.git/hooks/pre-commit", "protected"},
	} {
		c := Shell(Bash, tc.code, "", tc.env)
		if len(c.Paths) != 1 {
			t.Errorf("%s: %+v", tc.code, c.Paths)
			continue
		}
		p := c.Paths[0]
		if p.Path != tc.path || p.Real != tc.real || string(p.Zone) != tc.zone {
			t.Errorf("%s: %s -> %q in %s, want %s -> %q in %s", tc.code, p.Path, p.Real, p.Zone, tc.path, tc.real, tc.zone)
		}
	}
	// A drive or share mapped onto the workspace: the drive's paths are
	// given back on it.
	win := windowsEnv()
	win.Resolve = func(p string) string {
		if rest, ok := strings.CutPrefix(p, "C:/Users/me/proj"); ok {
			return `\server\share\proj` + rest
		}
		return p
	}
	c := Shell(PowerShell, `Get-Content src\x.go`, "", win)
	if len(c.Paths) != 1 || c.Paths[0].Real != "" || c.Paths[0].Zone != ZoneWorkspace {
		t.Errorf("a workspace on a share: %+v", c.Paths)
	}
	// The temp folder named by its 8.3 short name, as on some CI machines:
	// a path written so stays in the temp folder, the deeper of the two roots
	// whose real folders hold it, not in the home folder above it.
	short := windowsEnv()
	short.Temp = []string{`C:\Users\ME~1\AppData\Local\Temp`}
	short.Resolve = func(p string) string {
		if rest, ok := strings.CutPrefix(p, "C:/Users/ME~1"); ok {
			return "C:/Users/me" + rest
		}
		return p
	}
	c = Shell(PowerShell, `Get-Content C:\Users\ME~1\AppData\Local\Temp\x.txt`, "", short)
	if len(c.Paths) != 1 || c.Paths[0].Real != "" || c.Paths[0].Zone != ZoneTemp {
		t.Errorf("a short name for the temp folder: %+v", c.Paths)
	}
}
