package facts

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func readTool(path string, env Env) *Call {
	in, _ := json.Marshal(map[string]string{"file_path": path})
	return Build(Input{Provider: "claude-code", Tool: "Read", ToolInput: in}, env)
}

// TestWin32NamespacePaths: \\?\ and \\.\ paths name the same files as drive
// and UNC paths; what is not a file on a drive is a device.
func TestWin32NamespacePaths(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{`\\.\C:\Users\me\.ssh\id_rsa`, "C:/Users/me/.ssh/id_rsa home"},
		{`\\?\C:\Users\me\.ssh\id_rsa`, "C:/Users/me/.ssh/id_rsa home"},
		{`\\.\UNC\srv\share\x.txt`, "//srv/share/x.txt unc"},
		{`\\?\Volume{d6cc17c5-1734-4085-bce7-964f1e9f5de9}\Users\me\.gitconfig`, "device"},
		{`\\?\GLOBALROOT\Device\HarddiskVolume3\Users\me\.bashrc`, "device"},
		{`\\.\C:`, "device"},
		{`\\.\PhysicalDrive0`, "device"},
	} {
		c := readTool(tc.path, windowsEnv())
		got := ""
		if len(c.Paths) == 1 {
			if got = string(c.Paths[0].Zone); got != "device" {
				got = c.Paths[0].Path + " " + got
			}
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.path, got, tc.want)
		}
	}
	// Unquoted in cmd, the ? of the prefix is no wildcard.
	if ty := find(Shell(Cmd, `type \\?\C:\Users\me\.ssh\id_rsa`, "", windowsEnv()), "type"); ty == nil ||
		!slices.Contains(zones(ty), "read:home") {
		t.Errorf("cmd type: %+v", ty)
	}
}

// TestMoreWin32NamespacePaths: the prefixes are read whatever their case. A
// drive letter with no folder after it and a climb out of the namespace
// name no file, and with no resolver a volume path is a device under
// either prefix.
func TestMoreWin32NamespacePaths(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{`\\?\unc\srv\share\x.txt`, "//srv/share/x.txt unc"},
		{`\\?\C:x`, "device"},
		{`\\?\..\Users\me\.bashrc`, "device"},
		{`\\.\Volume{d6cc17c5-1734-4085-bce7-964f1e9f5de9}\Users\me\.bashrc`, "device"},
	} {
		c := readTool(tc.path, windowsEnv())
		got := ""
		if len(c.Paths) == 1 {
			if got = string(c.Paths[0].Zone); got != "device" {
				got = c.Paths[0].Path + " " + got
			}
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.path, got, tc.want)
		}
	}
}

// TestTheNamespacePrefixIsNoWildcard: on Windows the "?" of an unquoted
// \\?\ is part of the prefix, so the path is a glob only for a wildcard
// after it, and the prefix still decides where the path is. On Linux the
// same "?" is a wildcard.
func TestTheNamespacePrefixIsNoWildcard(t *testing.T) {
	path := func(c *Call, prog string) Path {
		if cmd := find(c, prog); cmd != nil && len(cmd.Paths) == 1 {
			return cmd.Paths[0]
		}
		t.Fatalf("%s: no single path in %+v", prog, c)
		return Path{}
	}
	if p := path(Shell(Cmd, `type \\?\C:\Users\me\.ssh\id_rsa`, "", windowsEnv()), "type"); p.Glob ||
		p.Path != "C:/Users/me/.ssh/id_rsa" || p.Zone != ZoneHome {
		t.Errorf("a file: %+v", p)
	}
	if p := path(Shell(Cmd, `type \\?\C:\Users\me\.ssh\id_*`, "", windowsEnv()), "type"); !p.Glob ||
		p.Path != "C:/Users/me/.ssh" || p.Pattern != "C:/Users/me/.ssh/id_*" || p.Zone != ZoneHome {
		t.Errorf("a glob: %+v", p)
	}
	for _, s := range []string{
		`type \\?\GLOBALROOT\Device\HarddiskVolume3\Users\me\.bashrc`,
		`type \\?\Volume{d6cc17c5-1734-4085-bce7-964f1e9f5de9}\Users\me\.bashrc`,
	} {
		if p := path(Shell(Cmd, s, "", windowsEnv()), "type"); p.Zone != ZoneDevice {
			t.Errorf("%s: %+v", s, p)
		}
	}
	if p := path(Shell(Bash, `ls //?/x`, "", linuxEnv()), "ls"); !p.Glob {
		t.Errorf("linux: %+v", p)
	}
}

// TestTheResolverPlacesAVolumePath: a volume path is the path the resolver
// gives when that is a file on a drive or a share, written with either
// slash; anything else leaves it a device, named as it was written.
func TestTheResolverPlacesAVolumePath(t *testing.T) {
	const file = `\\?\Volume{d6cc17c5-1734-4085-bce7-964f1e9f5de9}\Users\me\.ssh\id_rsa`
	const device = "//?/Volume{d6cc17c5-1734-4085-bce7-964f1e9f5de9}/Users/me/.ssh/id_rsa device"
	for _, tc := range []struct{ real, want string }{
		{`C:\Users\me\.ssh\id_rsa`, "C:/Users/me/.ssh/id_rsa home"},
		{`\\srv\share\me\.ssh\id_rsa`, "//srv/share/me/.ssh/id_rsa unc"},
		{"", device},
		{"=", device}, // the path as asked: an unmounted volume
		{`\\.\GLOBALROOT\Device\HarddiskVolume3\Users\me\.ssh\id_rsa`, device},
		{`Users\me\.ssh\id_rsa`, device},
	} {
		env := windowsEnv()
		env.Resolve = func(p string) string {
			if !strings.HasPrefix(strings.ToLower(p), "//?/volume{") {
				return p // the roots and the drive path are no links
			}
			if tc.real == "=" {
				return p
			}
			return tc.real
		}
		c := readTool(file, env)
		got := ""
		if len(c.Paths) == 1 {
			got = c.Paths[0].Path + " " + string(c.Paths[0].Zone)
		}
		if got != tc.want {
			t.Errorf("resolved to %q: got %q, want %q", tc.real, got, tc.want)
		}
	}
}

// TestADeviceIsNeverOpenedToPlaceIt: only a file on a volume named by its
// GUID is put to the resolver. Opening a pipe, a port or a GLOBALROOT
// device to ask where it is could be seen as a client connecting, and a
// volume itself is no file on a drive.
func TestADeviceIsNeverOpenedToPlaceIt(t *testing.T) {
	env := windowsEnv()
	env.Resolve = func(p string) string {
		lower := strings.ToLower(p)
		if !strings.HasPrefix(lower, "//?/volume{") || !strings.Contains(lower[len("//?/"):], "/") {
			t.Errorf("the resolver was asked about %s", p)
		}
		return p
	}
	for _, p := range []string{
		`\\.\pipe\docker_engine`,
		`\\.\COM1`,
		`\\?\GLOBALROOT\Device\HarddiskVolume3\Users\me\.bashrc`,
		`\\?\Volume{d6cc17c5-1734-4085-bce7-964f1e9f5de9}`,
		`\\?\Volume{d6cc17c5-1734-4085-bce7-964f1e9f5de9}\Users\me\.bashrc`,
	} {
		if c := readTool(p, env); len(c.Paths) != 1 || c.Paths[0].Zone != ZoneDevice {
			t.Errorf("%s: %+v", p, c.Paths)
		}
	}
}

// TestGitBashNamespacePaths: Git Bash hands a //?/ path to Windows as it
// is, so it is the drive path too.
func TestGitBashNamespacePaths(t *testing.T) {
	if c := find(Shell(Bash, `cat '//?/C:/Users/me/.ssh/id_rsa'`, "", windowsEnv()), "cat"); c == nil ||
		!slices.Contains(zones(c), "read:home") {
		t.Errorf("cat: %+v", c)
	}
}
