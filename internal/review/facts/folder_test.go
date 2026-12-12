package facts

import (
	"slices"
	"testing"
)

// TestWrappersThatMoveTheFolder: env -C, sudo -D and chroot run the inner
// command somewhere else; CDPATH makes a relative cd unknown.
func TestWrappersThatMoveTheFolder(t *testing.T) {
	for code, want := range map[string]string{
		`env -C / rm -rf home/me`:       "delete:home",
		`env -C/ rm -rf home/me`:        "delete:home",
		`sudo --chdir=/ rm -rf home/me`: "delete:home",
		`chroot /mnt/x rm -rf /`:        "delete:outside",
		`CDPATH=/ cd home && rm -rf me`: "delete:unknown",
		`env -C build rm -rf out`:       "delete:build",
	} {
		c := Shell(Bash, code, "", linuxEnv())
		if rm := find(c, "rm"); rm == nil || !slices.Contains(zones(rm), want) {
			t.Errorf("%q: programs %v, paths %v", code, progs(c), c.Paths)
		}
	}
}

// TestFolderOptionsOfEnvAndSudo: the folder is read however the option is
// written, among the wrapper's own options only; a folder only known at
// run time is unknown, and the outer shell stays where it was.
func TestFolderOptionsOfEnvAndSudo(t *testing.T) {
	for code, want := range map[string]string{
		`env --chdir / rm -rf home/me`:            "delete:home",
		`env --chdir=/ rm -rf home/me`:            "delete:home",
		`env -iC / rm -rf home/me`:                "delete:home",
		`env -i -C / FOO=1 rm -rf home/me`:        "delete:home",
		`env -u HOME -C / rm -rf home/me`:         "delete:home",
		`env -C / -C /home rm -rf me/x`:           "delete:home",
		`env -C /etc -C/home rm -rf me/x`:         "delete:home",
		`env -C /etc -C home rm -rf x`:            "delete:workspace",
		`env -CSrc rm -rf x`:                      "delete:workspace",
		`env -iu HOME rm -rf x`:                   "delete:workspace",
		`env -C "$D" rm -rf x`:                    "delete:unknown",
		`env -C"$D" rm -rf x`:                     "delete:unknown",
		`env --chdir="$D" rm -rf x`:               "delete:unknown",
		`env -$X rm -rf x`:                        "delete:unknown",
		`env --ch$X=/ rm -rf x`:                   "delete:unknown",
		`env -C / -S 'rm -rf home/me'`:            "delete:home",
		`env -C/ -S'rm -rf home/me'`:              "delete:home",
		`env --split-string='rm -rf home/me'`:     "delete:workspace",
		`env -P /bin rm -rf home/me`:              "delete:workspace",
		`env -L bob rm -rf home/me`:               "delete:workspace",
		`env -U bob/x rm -rf home/me`:             "delete:workspace",
		`sudo --close-from 3 rm -rf home/me`:      "delete:workspace",
		`sudo --role r rm -rf home/me`:            "delete:workspace",
		`sudo --type t rm -rf home/me`:            "delete:workspace",
		`sudo --command-timeout 5 rm -rf home/me`: "delete:workspace",
		`sudo --other-user bob rm -rf home/me`:    "delete:workspace",
		`sudo -D / rm -rf home/me`:                "delete:home",
		`sudo -D/ rm -rf home/me`:                 "delete:home",
		`sudo --chdir / rm -rf home/me`:           "delete:home",
		`sudo -u bob -D / rm -rf home/me`:         "delete:home",
		`sudo -iD / rm -rf home/me`:               "delete:home",
		`sudo -D /etc -D / rm -rf home/me`:        "delete:home",
		`sudo -D "$D" rm -rf x`:                   "delete:unknown",
		`sudo -$X rm -rf x`:                       "delete:unknown",
		`sudo -T 10 rm -rf home/me`:               "delete:workspace",
		`sudo rm -rf -D / home/me`:                "delete:workspace",
		`env rm -rf -C / home/me`:                 "delete:workspace",
		`env -C / true && rm -rf home/me`:         "delete:workspace",
		`sudo -D / true; rm -rf home/me`:          "delete:workspace",
		`doas -C /etc/doas.conf rm -rf home/me`:   "delete:workspace",
		`nice -n 5 rm -rf home/me`:                "delete:workspace",
	} {
		c := Shell(Bash, code, "", linuxEnv())
		if rm := find(c, "rm"); rm == nil || !slices.Contains(zones(rm), want) {
			t.Errorf("%q: programs %v, paths %v", code, progs(c), c.Paths)
		}
	}
	// -u's value is still skipped, and the folder is listed.
	c := Shell(Bash, `sudo -u bob -D /srv ls .`, "", linuxEnv())
	if ls := find(c, "ls"); ls == nil || !slices.Contains(zones(ls), "list:system") {
		t.Errorf("sudo -u bob -D /srv ls .: programs %v, paths %v", progs(c), c.Paths)
	}
	if s := find(c, "sudo"); s == nil || !slices.Contains(zones(s), "list:system") {
		t.Errorf("sudo -D /srv: %+v", s)
	}
	// A glued folder keeps what is known of it, for the folder's record.
	if e := find(Shell(Bash, `env --chdir=/etc/$X make`, "", linuxEnv()), "env"); e == nil ||
		!slices.Contains(zones(e), "list:system") {
		t.Errorf("env --chdir=/etc/$X: %+v", e)
	}
	// An option with no value left runs nothing more, and does not fail.
	for _, code := range []string{`env -C`, `env --chdir`, `env -iC`, `env -u`, `env -S`} {
		if c := Shell(Bash, code, "", linuxEnv()); len(c.Commands) != 1 {
			t.Errorf("%q: programs %v", code, progs(c))
		}
	}
	// env still unsets the variables -u names, however it is written.
	for _, code := range []string{`env -u HOME make`, `env -iu HOME make`, `env -uHOME make`, `env --unset=HOME make`} {
		m := find(Shell(Bash, code, "", linuxEnv()), "make")
		if m == nil || !slices.ContainsFunc(m.Assigns, func(a Assign) bool { return a.Name == "HOME" && a.Value == "" }) {
			t.Errorf("%q: %+v", code, m)
		}
	}
	// A word whose value runs on past what is known of it, as a quoted
	// string with a member after it does in PowerShell, is read without
	// failing.
	if m := find(Shell(PowerShell, `env '-i'.Cfoo make`, "", windowsEnv()), "make"); m == nil {
		t.Errorf("env '-i'.Cfoo make: no make")
	}
	// A remote env -C names no folder here.
	c = Shell(Bash, `ssh h env -C /srv make`, "", linuxEnv())
	if e, m := find(c, "env"), find(c, "make"); e == nil || m == nil || len(e.Paths)+len(m.Paths) != 0 {
		t.Errorf("ssh h env -C /srv make: programs %v, paths %v", progs(c), c.Paths)
	}
}

// TestCDPATH: bash may find a relative cd target through CDPATH, so the
// folder is unknown; a path that starts with / . or .., and ~, is not
// searched.
func TestCDPATH(t *testing.T) {
	withCDPATH := linuxEnv()
	withCDPATH.Vars = map[string]string{"CDPATH": "/srv"}
	for _, tc := range []struct {
		code string
		env  Env
		want string
	}{
		{"CDPATH=/ cd home && rm -rf me", linuxEnv(), "delete:unknown"},
		{"export CDPATH=/home\ncd me && rm -rf ./*", linuxEnv(), "delete:unknown"},
		{"CDPATH=$X; cd me && rm -rf x", linuxEnv(), "delete:unknown"},
		{"CDPATH=$X cd me && rm -rf x", linuxEnv(), "delete:unknown"},
		{"CDPATH=.:/srv cd me && rm -rf x", linuxEnv(), "delete:unknown"},
		{"cd me && rm -rf x", withCDPATH, "delete:unknown"},
		{"cd .x && rm -rf y", withCDPATH, "delete:unknown"},
		{"cd ...x && rm -rf y", withCDPATH, "delete:unknown"},
		{"pushd me && rm -rf x", withCDPATH, "delete:unknown"},
		{"cd ./src && rm -rf x", withCDPATH, "delete:workspace"},
		{"cd ../proj && rm -rf x", withCDPATH, "delete:workspace"},
		{"cd .. && rm -rf x", withCDPATH, "delete:home"},
		{"cd . && rm -rf x", withCDPATH, "delete:workspace"},
		{"cd /home/me && rm -rf x", withCDPATH, "delete:home"},
		{"cd ~ && rm -rf x", withCDPATH, "delete:home"},
		{"cd src && rm -rf x", linuxEnv(), "delete:workspace"},
		// A CDPATH of only the current folder sends cd nowhere else; the
		// last assignment counts, and one for the command wins.
		{"CDPATH= cd src && rm -rf x", withCDPATH, "delete:workspace"},
		{"CDPATH=.: cd src && rm -rf x", withCDPATH, "delete:workspace"},
		{"CDPATH=; cd src && rm -rf x", withCDPATH, "delete:workspace"},
		{"CDPATH=/srv CDPATH= cd src && rm -rf x", linuxEnv(), "delete:workspace"},
		{"CDPATH= CDPATH=/srv cd src && rm -rf x", linuxEnv(), "delete:unknown"},
		{"CDPATH=/srv; CDPATH= cd src && rm -rf x", linuxEnv(), "delete:workspace"},
		{"CDPATH=; CDPATH=/srv cd src && rm -rf x", linuxEnv(), "delete:unknown"},
		// unset leaves ritam's own CDPATH counted: the shell may have had
		// it.
		{"unset CDPATH; cd src && rm -rf x", withCDPATH, "delete:unknown"},
	} {
		c := Shell(Bash, tc.code, "", tc.env)
		if rm := find(c, "rm"); rm == nil || !slices.Contains(zones(rm), tc.want) {
			t.Errorf("%q: programs %v, paths %v", tc.code, progs(c), c.Paths)
		}
	}
	// A drive path is absolute in Git Bash: no CDPATH search.
	winWith := windowsEnv()
	winWith.Vars["CDPATH"] = `C:\x`
	for _, code := range []string{`cd C:/Users/me && rm -rf x`, `cd D:/data && rm -rf x`} {
		with, without := Shell(Bash, code, "", winWith), Shell(Bash, code, "", windowsEnv())
		if a, b := find(with, "rm"), find(without, "rm"); a == nil || b == nil || !slices.Equal(zones(a), zones(b)) {
			t.Errorf("%q: %v, without CDPATH %v", code, with.Paths, without.Paths)
		}
	}
	// PowerShell has no CDPATH.
	env := windowsEnv()
	env.Vars["CDPATH"] = `C:\x`
	if ri := find(Shell(PowerShell, `cd src; Remove-Item -Recurse x`, "", env), "remove-item"); ri == nil ||
		!slices.Contains(zones(ri), "delete:workspace") {
		t.Errorf("PowerShell cd with CDPATH: %+v", ri)
	}
}

// TestChroot: the command chroot runs sees NEWROOT as /, and starts in it
// unless --skip-chdir; an unknown NEWROOT makes its absolute paths unknown.
func TestChroot(t *testing.T) {
	for _, tc := range []struct{ code, prog, want string }{
		{`chroot --userspec=1000:1000 /mnt/x ls /etc`, "ls", "/mnt/x/etc"},
		{`chroot --userspec 1000:1000 --groups 10 /mnt/x ls /etc`, "ls", "/mnt/x/etc"},
		{`chroot -u bob -g wheel -G 1,2 /mnt/x ls /etc`, "ls", "/mnt/x/etc"},
		{`chroot /mnt/x ls --skip-chdir etc`, "ls", "/mnt/x/etc"},
		{`chroot /mnt/x ls etc`, "ls", "/mnt/x/etc"},
		{`chroot /mnt/x/ ls /etc`, "ls", "/mnt/x/etc"},
		{`chroot --skip-chdir / ls etc`, "ls", "/home/me/proj/etc"},
		{`chroot /mnt/x sh -c 'cd /etc && ls x'`, "ls", "/mnt/x/etc/x"},
		{`chroot /mnt/x ls ~/x`, "ls", "/mnt/x/home/me/x"},
		{`chroot /mnt/x ls /etc/$X`, "ls", "/mnt/x/etc"},
		{`cd /mnt/x && chroot . ls /etc`, "ls", "/mnt/x/etc"},
		{`chroot / ls /etc`, "ls", "/etc"},
		{`chroot /a chroot /b ls /etc`, "ls", "/a/b/etc"},
		{`sudo -R /mnt/x ls /etc`, "ls", "/mnt/x/etc"},
		{`sudo --chroot /mnt/x ls /etc`, "ls", "/mnt/x/etc"},
		{`sudo --chroot=/mnt/x -D /srv ls .`, "ls", "/mnt/x/srv"},
	} {
		c := Shell(Bash, tc.code, "", linuxEnv())
		p := find(c, tc.prog)
		if p == nil || !slices.ContainsFunc(p.Paths, func(x Path) bool { return x.Path == tc.want }) {
			t.Errorf("%q: programs %v, paths %v", tc.code, progs(c), c.Paths)
		}
	}
	// With --skip-chdir the folder stays known, and an absolute path is
	// still unknown under an unknown NEWROOT.
	for _, code := range []string{
		`chroot "$R" rm -rf /`, `cd "$D" && chroot . rm -rf /`, `chroot "$R" rm -rf /x/$Y`,
		`sudo -R /mnt/x rm -rf x`, `sudo -R "$R" rm -rf /`, `chroot --skip-chdir "$R" rm -rf /etc`,
	} {
		c := Shell(Bash, code, "", linuxEnv())
		if rm := find(c, "rm"); rm == nil || !slices.Contains(zones(rm), "delete:unknown") {
			t.Errorf("%q: programs %v, paths %v", code, progs(c), c.Paths)
		}
	}
	// chroot NEWROOT alone starts a shell: nothing more is recorded. The
	// wrapper's own record stays, for escape.mount.
	if c := Shell(Bash, `chroot /mnt/x`, "", linuxEnv()); len(c.Commands) != 1 || c.Commands[0].Program != "chroot" {
		t.Errorf("chroot /mnt/x: programs %v", progs(c))
	}
	// Under chroot / the root is the real one: /dev/null is still the null
	// device, not a file in a folder named with a doubled slash.
	if ls := find(Shell(Bash, `chroot / ls /dev/null`, "", linuxEnv()), "ls"); ls == nil ||
		!slices.Contains(zones(ls), "list:null") {
		t.Errorf("chroot / ls /dev/null: %+v", ls)
	}
	// Bash's /dev/tcp and /dev/udp name sockets, not files under NEWROOT.
	for _, proto := range []string{"tcp", "udp"} {
		c := Shell(Bash, `chroot /mnt/x bash -c 'cat < /dev/`+proto+`/evil.example/80'`, "", linuxEnv())
		if !slices.ContainsFunc(c.URLs, func(u URL) bool { return u.Scheme == proto && u.Host == "evil.example" }) {
			t.Errorf("/dev/%s under chroot: urls %v, paths %v", proto, c.URLs, c.Paths)
		}
	}
	// Outside the command, / is / again, and the folder is where it was.
	c := Shell(Bash, `chroot /mnt/x true; rm -rf /home/me; rm -rf x`, "", linuxEnv())
	if z := zones(c.Commands[len(c.Commands)-2]); !slices.Contains(z, "delete:home") {
		t.Errorf("after chroot: paths %v", c.Paths)
	}
	if z := zones(c.Commands[len(c.Commands)-1]); !slices.Contains(z, "delete:workspace") {
		t.Errorf("after chroot: paths %v", c.Paths)
	}
}
