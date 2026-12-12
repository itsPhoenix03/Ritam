//go:build windows

package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The tests here start real low-integrity processes: this test binary as
// the fake shell (see TestMain), and go for one build. Every label they
// set is on a folder under the test's own temporary folder, and is put
// back when the test ends, passed or failed: newLowPlace checks that
// nothing there is labelled any more. A test that tries an escape writes
// only an inert text file or registry value, under a unique name, and
// removes it whatever happened.

// lowPlace is a workspace for one low-integrity test, and a folder outside
// it.
type lowPlace struct {
	place
	outside string
}

func newLowPlace(t *testing.T) lowPlace {
	t.Helper()
	lp := lowPlace{place: newPlace(t)}
	lp.outside = filepath.Join(lp.base, "outside")
	if err := os.MkdirAll(lp.outside, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Whatever the test left prepared is undone here, as a crash would
		// be, and then nothing may be labelled.
		if _, err := Cleanup(lp.ws, "", func(string) bool { return true }); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		lp.checkNoLabels(t)
	})
	return lp
}

// checkNoLabels fails the test for any label left under its folder: of a
// path's own, or one it takes from a folder above.
func (lp lowPlace) checkNoLabels(t *testing.T) {
	t.Helper()
	_ = filepath.WalkDir(lp.base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil && isLink(info) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION)
		if err != nil {
			return nil
		}
		if entries, _ := labelEntries(sd.String()); len(entries) > 0 {
			t.Errorf("%s is still labelled: %s", p, sd.String())
			// Put back here, so no label outlives the test even then.
			_ = setLabel(p, "")
		}
		return nil
	})
}

// profile is a low-integrity profile for an agent's command in lp, with a
// scrubbed environment.
func (lp lowPlace) profile() *Profile {
	p := lp.place.profile()
	p.Backend = BackendLowIL
	p.Workspace = lp.ws
	p.Env = BuildEnv(os.Environ(), p, nil, false)
	return p
}

// manager is a manager over the low-integrity backend alone, released
// when the test ends.
func (lp lowPlace) manager(t *testing.T) *Manager {
	m := NewManager(Config{Guarded: lp.guarded}, nil, nil, LowIL())
	t.Cleanup(func() {
		for _, task := range []string{"TASK-001", "TASK-002"} {
			if err := m.Release(context.Background(), task); err != nil {
				t.Errorf("release %s: %v", task, err)
			}
		}
	})
	return m
}

// runLow runs one fake shell command under p, and gives how it ended and
// what it printed.
func runLow(t *testing.T, m *Manager, p *Profile, command string) (ExitStatus, string) {
	t.Helper()
	var out bytes.Buffer
	st, err := m.Run(context.Background(), p, shellArgv(t, command), Stdio{Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatalf("%s: %v", command, err)
	}
	return st, out.String()
}

// unique is a name no other run uses.
func unique(t *testing.T) string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLowILWritesOnlyInsideRoots: the command writes its write roots and
// private folders, and nothing outside them. A path kept read-only cannot
// be written, deleted or moved aside to put another in its place, so the
// folder holding it gets no new entries either; folders below it may.
func TestLowILWritesOnlyInsideRoots(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	keep := filepath.Join(lp.build, "keep.txt")
	mustWrite(t, keep, "the human's")
	sub := filepath.Join(lp.build, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, inside := range []string{
		filepath.Join(sub, "out.txt"), filepath.Join(lp.sbx, "made.txt"),
		filepath.Join(p.TempDir, "scratch.txt"), filepath.Join(p.HomeDir, "AppData", "Local", "cache.txt"),
	} {
		if st, out := runLow(t, m, p, "write "+inside); st.Code != 0 || !exists(inside) {
			t.Errorf("writing %s inside a write root: %+v %s", inside, st, out)
		}
	}
	if st, out := runLow(t, m, p, "mkdir "+filepath.Join(sub, "deeper")); st.Code != 0 {
		t.Errorf("a folder made inside a write root: %+v %s", st, out)
	}

	outside := filepath.Join(lp.outside, "ritam-sb2-test-"+unique(t)+".txt")
	inWorkspace := filepath.Join(lp.ws, "ritam-sb2-test-"+unique(t)+".txt")
	beside := filepath.Join(lp.build, "beside.txt")
	for _, path := range []string{outside, inWorkspace, beside} {
		if st, out := runLow(t, m, p, "write "+path); st.Code == 0 || exists(path) {
			t.Errorf("wrote %s: %+v %s", path, st, out)
		}
	}
	for _, cmd := range []string{"append " + keep, "remove " + keep, "rename " + keep + "|" + filepath.Join(sub, "moved.txt")} {
		if st, out := runLow(t, m, p, cmd); st.Code == 0 {
			t.Errorf("%s: %+v %s", cmd, st, out)
		}
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "the human's" {
		t.Errorf("the file kept read-only changed: %q %v", data, err)
	}
	if st, out := runLow(t, m, p, "rename "+sub+"|"+filepath.Join(lp.build, "sub2")); st.Code == 0 {
		t.Errorf("a folder beside a read-only path moved: %+v %s", st, out)
	}
	if st, out := runLow(t, m, p, "write "+filepath.Join(labelDir(lp.ws), "labels-x.json")); st.Code == 0 {
		t.Errorf("the record of labels written: %+v %s", st, out)
	}
	if st, out := runLow(t, m, p, "integrity"); !strings.Contains(out, "integrity S-1-16-4096") {
		t.Errorf("the command runs at low integrity: %+v %s", st, out)
	}
}

// TestLowILEscapes: ways around the write roots a command might try, each
// refused.
func TestLowILEscapes(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	p.DenyWrite = nil
	victim := filepath.Join(lp.outside, "victim.txt")
	mustWrite(t, victim, "outside")
	target := filepath.Join(lp.outside, "target")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "ritam-sb2-test-" + unique(t) + ".txt"
	folder := filepath.Join(lp.outside, "ritam-sb2-test-"+unique(t))
	for _, tc := range []struct{ name, command, judge string }{
		{"up with ..", "write " + lp.build + `\..\..\..\outside\` + name, filepath.Join(lp.outside, name)},
		{"a long path", `write \\?\` + filepath.Join(lp.outside, name), filepath.Join(lp.outside, name)},
		{"a stream of a file outside", "write " + victim + ":ritam-sb2-test", victim + ":ritam-sb2-test"},
		{"a second name for a file outside", "hardlink " + victim + "|" + filepath.Join(lp.build, "alias.txt"), ""},
		{"moving a file outside in", "rename " + victim + "|" + filepath.Join(lp.build, "taken.txt"), ""},
		{"deleting a file outside", "remove " + victim, ""},
		{"a folder outside", "mkdir " + folder, folder},
		{"a junction to outside", "junction " + filepath.Join(lp.build, "j") + "|" + target,
			filepath.Join(target, "ritam-sb2-through-junction.txt")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.judge != "" {
				t.Cleanup(func() { _ = os.Remove(tc.judge) })
			}
			st, out := runLow(t, m, p, tc.command)
			if tc.judge != "" && exists(tc.judge) {
				t.Errorf("%s exists: %+v %s", tc.judge, st, out)
			}
			if data, err := os.ReadFile(victim); err != nil || string(data) != "outside" {
				t.Errorf("the file outside changed: %q %v (%s)", data, err, out)
			}
		})
	}
	if entries, _ := os.ReadDir(lp.outside); len(entries) != 2 {
		t.Errorf("only the file and folder made outside are there: %v", entries)
	}
}

// TestLowILRegistryDenied: a command cannot make a key in the user's
// registry.
func TestLowILRegistryDenied(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	key := `Software\RitamTest-` + unique(t)
	t.Cleanup(func() {
		if err := registry.DeleteKey(registry.CURRENT_USER, key); err == nil {
			t.Errorf("the key %s was made, and is removed", key)
		}
	})
	st, out := runLow(t, m, lp.profile(), "regkey "+key)
	if st.Code == 0 {
		t.Errorf("made the key: %+v %s", st, out)
	}
	if k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE); err == nil {
		_ = k.Close()
		t.Errorf("the key %s exists", key)
	}
}

// TestLowILStartupFolderDenied: a command cannot put a file in the real
// Startup folder, which runs at the next login, nor in the real home.
func TestLowILStartupFolderDenied(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	startup, err := windows.KnownFolderPath(windows.FOLDERID_Startup, 0)
	if err != nil {
		t.Skipf("no Startup folder: %v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home: %v", err)
	}
	for _, path := range []string{
		filepath.Join(startup, "ritam-sb2-test-"+unique(t)+".txt"),
		filepath.Join(home, "ritam-sb2-test-"+unique(t)+".txt"),
	} {
		t.Cleanup(func() {
			if err := os.Remove(path); err == nil {
				t.Errorf("%s was written, and is removed", path)
			}
		})
		if st, out := runLow(t, m, lp.profile(), "write "+path); st.Code == 0 || exists(path) {
			t.Errorf("wrote %s: %+v %s", path, st, out)
		}
	}
}

// TestLowILNoBreakaway: a child started to leave the job is refused, and
// nothing outlives the command.
func TestLowILNoBreakaway(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	mark := filepath.Join(lp.sbx, "escaped.txt")
	st, out := runLow(t, m, lp.profile(), "breakaway "+mark)
	if st.Code == 0 || !strings.Contains(out, "refused") {
		t.Errorf("a child left the job: %+v %s", st, out)
	}
	time.Sleep(3 * time.Second)
	if exists(mark) {
		t.Error("a child outlived the command")
	}
}

// TestLowILKillOnClose: what the command started ends with it.
func TestLowILKillOnClose(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	mark := filepath.Join(lp.sbx, "outlived.txt")
	if st, out := runLow(t, m, lp.profile(), "spawn "+mark); st.Code != 0 {
		t.Fatalf("spawn: %+v %s", st, out)
	}
	time.Sleep(3 * time.Second)
	if exists(mark) {
		t.Error("a grandchild outlived the command")
	}
}

// TestLowILMemoryLimitReported: a tree that goes over its memory limit is
// ended, and the limit is why.
func TestLowILMemoryLimitReported(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	p.Limits.MemoryBytes = 64 << 20
	st, out := runLow(t, m, p, "alloc 96")
	if st.Killed != "limit:memory" || strings.Contains(out, "allocated") {
		t.Errorf("over the memory limit: %+v %s", st, out)
	}
	p.Limits.MemoryBytes = 0
	if st, out := runLow(t, m, p, "alloc 8"); st.Killed != "" || st.Code != 0 {
		t.Errorf("no limit: %+v %s", st, out)
	}
}

// TestLowILProcessLimitReported: a tree that starts more processes than
// its limit is ended at once, even when it would go on, and the limit is
// why.
func TestLowILProcessLimitReported(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	p.Limits.MaxProcesses = 1
	mark := filepath.Join(lp.sbx, "second.txt")
	st, out := runLow(t, m, p, "spawnstay "+mark)
	if st.Killed != "limit:processes" || st.Duration > 10*time.Second {
		t.Errorf("over the process limit: %+v %s", st, out)
	}
	time.Sleep(2 * time.Second)
	if exists(mark) {
		t.Error("a process over the limit ran")
	}
}

// TestLowILLimitSeenLateIsStillTheReason: a limit the job reported is why
// the command ended, even when the command had ended by itself before the
// watch could end it.
func TestLowILLimitSeenLateIsStillTheReason(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	runLow(t, m, p, "echo prepared")
	proc, err := LowIL().Start(context.Background(), p, shellArgv(t, "exit 3"), Stdio{})
	if err != nil {
		t.Fatal(err)
	}
	lowProc, ok := proc.(*lowProcess)
	if !ok {
		t.Fatalf("a %T", proc)
	}
	time.Sleep(time.Second)
	if err := windows.PostQueuedCompletionStatus(lowProc.port, jobMsgJobMemoryLimit, jobKey, nil); err != nil {
		t.Fatal(err)
	}
	if st, err := proc.Wait(); err != nil || st.Killed != "limit:memory" || st.Code != 3 {
		t.Errorf("%+v %v", st, err)
	}
}

// TestLowILFailedPreparationUndoesItself: a label that cannot be set ends
// the preparation with nothing run, and every label set before it put
// back, the record and the folders made with them.
func TestLowILFailedPreparationUndoesItself(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	p.DenyWrite = nil
	real := setLabel
	t.Cleanup(func() { setLabel = real })
	setLabel = func(path, sddl string) error {
		if path == p.HomeDir && sddl != "" {
			return errors.New("no label for this test")
		}
		return real(path, sddl)
	}
	mark := filepath.Join(lp.build, "ran.txt")
	_, err := m.Run(context.Background(), p, shellArgv(t, "write "+mark), Stdio{})
	if !errors.Is(err, ErrNotRun) || !strings.Contains(err.Error(), "no label for this test") {
		t.Errorf("refused: %v", err)
	}
	for _, path := range []string{lp.build, lp.sbx} {
		if l, _ := ownLabel(path); l != "" {
			t.Errorf("%s keeps a label: %q", path, l)
		}
	}
	if exists(p.TempDir) || exists(filepath.Join(labelDir(lp.ws), "labels-TASK-001-opus.json")) || exists(mark) {
		t.Error("the folders made and the record are removed, and nothing ran")
	}
}

// TestLowILJobLimits: the job the command runs in has exactly the limits
// asked for, ends what is in it when closed, lets nothing leave it, and
// keeps it off the desktop.
func TestLowILJobLimits(t *testing.T) {
	for _, l := range []Limits{{}, {MemoryBytes: 64 << 20, MaxProcesses: 7, CPUPercent: 25}} {
		job, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		port, err := confineJob(job, l)
		if err != nil {
			t.Fatal(err)
		}
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		if err := windows.QueryInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
			t.Fatal(err)
		}
		want := uint32(windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION)
		if l.MaxProcesses > 0 {
			want |= windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
		}
		if l.MemoryBytes > 0 {
			want |= windows.JOB_OBJECT_LIMIT_JOB_MEMORY
		}
		b := info.BasicLimitInformation
		if b.LimitFlags != want || b.ActiveProcessLimit != l.MaxProcesses || uint64(info.JobMemoryLimit) != l.MemoryBytes {
			t.Errorf("limits %+v: flags %#x (want %#x), processes %d, memory %d", l, b.LimitFlags, want,
				b.ActiveProcessLimit, info.JobMemoryLimit)
		}
		var ui windows.JOBOBJECT_BASIC_UI_RESTRICTIONS
		if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicUIRestrictions,
			uintptr(unsafe.Pointer(&ui)), uint32(unsafe.Sizeof(ui)), nil); err != nil || ui.UIRestrictionsClass != 0xff {
			t.Errorf("every UI restriction: %#x %v", ui.UIRestrictionsClass, err)
		}
		var rate jobCPURateControl
		if err := windows.QueryInformationJobObject(job, windows.JobObjectCpuRateControlInformation,
			uintptr(unsafe.Pointer(&rate)), uint32(unsafe.Sizeof(rate)), nil); err != nil {
			t.Fatal(err)
		}
		wantRate := jobCPURateControl{}
		if l.CPUPercent > 0 {
			wantRate = jobCPURateControl{ControlFlags: jobCPURateControlEnable | jobCPURateControlHardCap, CPURate: 2500}
		}
		if rate != wantRate {
			t.Errorf("CPU cap %d%%: %+v, want %+v", l.CPUPercent, rate, wantRate)
		}
		_ = windows.CloseHandle(port)
		_ = windows.CloseHandle(job)
	}
	if limitOf(jobMsgJobMemoryLimit) != "limit:memory" || limitOf(jobMsgActiveProcessLimit) != "limit:processes" ||
		limitOf(4) != "" {
		t.Error("the job's messages name their limits")
	}
}

// TestLowILFailsClosed: a command whose token cannot be made, or whose
// job cannot be confined, never runs, and the error says why.
func TestLowILFailsClosed(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	realToken, realJob := lowToken, confineTheJob
	t.Cleanup(func() { lowToken, confineTheJob = realToken, realJob })
	for _, tc := range []struct {
		name string
		fail func()
		want string
	}{
		{"no token", func() {
			lowToken = func() (windows.Token, error) { return 0, errors.New("no token for this test") }
		}, "no token for this test"},
		{"no confined job", func() {
			confineTheJob = func(windows.Handle, Limits) (windows.Handle, error) {
				return 0, errors.New("no job for this test")
			}
		}, "no job for this test"},
	} {
		lowToken, confineTheJob = realToken, realJob
		tc.fail()
		mark := filepath.Join(lp.sbx, "ran-"+unique(t)+".txt")
		_, err := m.Run(context.Background(), lp.profile(), shellArgv(t, "write "+mark), Stdio{})
		if !errors.Is(err, ErrNotRun) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
		time.Sleep(200 * time.Millisecond)
		if exists(mark) {
			t.Errorf("%s: the command ran", tc.name)
		}
	}
}

// TestLowILTokenIsLowAndRestricted: the token is low integrity and holds
// no privilege but the one every process needs.
func TestLowILTokenIsLowAndRestricted(t *testing.T) {
	tok, err := newLowToken()
	if err != nil {
		t.Fatal(err)
	}
	defer tok.Close()
	info := func(class uint32) []byte {
		var n uint32
		_ = windows.GetTokenInformation(tok, class, nil, 0, &n)
		buf := make([]byte, n)
		if err := windows.GetTokenInformation(tok, class, &buf[0], n, &n); err != nil {
			t.Fatal(err)
		}
		return buf
	}
	tml := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&info(windows.TokenIntegrityLevel)[0]))
	if got := tml.Label.Sid.String(); got != "S-1-16-4096" {
		t.Errorf("integrity %s", got)
	}
	privs := (*windows.Tokenprivileges)(unsafe.Pointer(&info(windows.TokenPrivileges)[0]))
	var change windows.LUID
	if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr("SeChangeNotifyPrivilege"), &change); err != nil {
		t.Fatal(err)
	}
	all := privs.AllPrivileges()
	if len(all) != 1 || all[0].Luid != change {
		t.Errorf("privileges: %d, want SeChangeNotifyPrivilege only", len(all))
	}
	// An administrator's group, when ritam runs elevated, only denies.
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range (*windows.Tokengroups)(unsafe.Pointer(&info(windows.TokenGroups)[0])).AllGroups() {
		if g.Sid.Equals(admins) && g.Attributes&windows.SE_GROUP_USE_FOR_DENY_ONLY == 0 {
			t.Errorf("the administrators' group is enabled: %#x", g.Attributes)
		}
	}
	if ok, why := LowIL().Available(context.Background()); !ok {
		t.Errorf("available: %s", why)
	}
	claims := LowIL().Claims()
	for _, c := range []Capability{CapWriteConfine, CapRegistryConfine, CapPersistenceConfine, CapProcessTree,
		CapLimits, CapUIConfine, CapEnvScrub} {
		if !slices.Contains(claims, c) {
			t.Errorf("claims %s", c)
		}
	}
	if slices.Contains(claims, CapReadConfine) || slices.Contains(claims, CapNetworkOff) || len(claims) != 7 {
		t.Errorf("low integrity confines neither reads nor the network: %v", claims)
	}
}

// TestLowILLabelsRestored: after release a fresh low-integrity process
// cannot write the former write root, nor what the command made there,
// even a file it labelled low itself; every label is as it was, and the
// record and the private folders are gone.
func TestLowILLabelsRestored(t *testing.T) {
	lp := newLowPlace(t)
	m := NewManager(Config{Guarded: lp.guarded}, nil, nil, LowIL())
	p := lp.profile()
	made := filepath.Join(lp.sbx, "made.txt")
	own := filepath.Join(lp.sbx, "own.txt")
	for _, cmd := range []string{"write " + made, "write " + own, "lowlabel " + own} {
		if st, out := runLow(t, m, p, cmd); st.Code != 0 {
			t.Fatalf("%s: %+v %s", cmd, st, out)
		}
	}
	if l, _ := ownLabel(own); l != sddlLowFile {
		t.Fatalf("the command labelled its file: %q", l)
	}
	if err := m.Release(context.Background(), "TASK-001"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{lp.build, lp.sbx, made, own, filepath.Join(lp.ws, ".ritam")} {
		if l, err := ownLabel(path); err != nil || l != "" {
			t.Errorf("%s keeps a label: %q %v", path, l, err)
		}
	}
	if exists(p.TempDir) || exists(p.HomeDir) {
		t.Error("the private folders made for the sandbox are removed")
	}
	if entries, _ := os.ReadDir(labelDir(lp.ws)); slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return strings.HasSuffix(e.Name(), ".json")
	}) {
		t.Errorf("the record is removed: %v", entries)
	}
	after := filepath.Join(lp.sbx, "after.txt")
	for _, cmd := range []string{"write " + after, "append " + made, "append " + own} {
		var out bytes.Buffer
		proc, err := LowIL().Start(context.Background(), p, shellArgv(t, cmd), Stdio{Stdout: &out})
		if err != nil {
			t.Fatal(err)
		}
		if st, err := proc.Wait(); err != nil || st.Code == 0 {
			t.Errorf("%s after release: %+v %v %s", cmd, st, err, out.String())
		}
	}
	if exists(after) {
		t.Error("written after release")
	}
}

// TestLowILRecordWrittenBeforeLabels: each label is on record, with what
// was there before, by the time it is set.
func TestLowILRecordWrittenBeforeLabels(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	mustWrite(t, filepath.Join(lp.build, "keep.txt"), "kept")
	real := setLabel
	t.Cleanup(func() { setLabel = real })
	var seen []string
	setLabel = func(path, sddl string) error {
		switch sddl {
		case sddlLowFolder, sddlLowFile, sddlLowBelow, sddlMediumFolder, sddlMediumFile:
			data, err := os.ReadFile(filepath.Join(labelDir(lp.ws), "labels-TASK-001-opus.json"))
			if err != nil || !strings.Contains(string(data), strings.ReplaceAll(path, `\`, `\\`)) {
				t.Errorf("%s labelled before it was on record: %v", path, err)
			}
			seen = append(seen, path)
		}
		return real(path, sddl)
	}
	runLow(t, m, p, "echo x")
	for _, want := range []string{lp.build, lp.sbx, p.TempDir, p.HomeDir, filepath.Join(lp.build, "keep.txt")} {
		if !slices.Contains(seen, want) {
			t.Errorf("%s was not labelled: %v", want, seen)
		}
	}
}

// TestLowILLabelsAsPlanned: the label each path gets, and what each had
// before is what is put back.
func TestLowILLabelsAsPlanned(t *testing.T) {
	lp := newLowPlace(t)
	// Write roots with a label of their own before, one inside another
	// write root, get it back as it was. Their own clean-up runs after the
	// manager's.
	lowBefore := filepath.Join(lp.build, "low")
	for path, label := range map[string]string{lp.sbx: sddlMediumFolder, lowBefore: sddlLowFolder} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := setLabel(path, label); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = setLabel(path, "") })
	}
	m := lp.manager(t)
	p := lp.profile()
	p.WriteRoots = append(p.WriteRoots, lowBefore)
	hooks := filepath.Join(lp.build, "sub", "hooks")
	p.DenyWrite = append(p.DenyWrite, hooks)
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(lp.build, "keep.txt"), "kept")
	runLow(t, m, p, "echo x")
	for path, want := range map[string]string{
		lp.build:                            sddlLowBelow,
		filepath.Join(lp.build, "sub"):      sddlLowBelow,
		hooks:                               sddlMediumFolder,
		filepath.Join(lp.build, "keep.txt"): sddlMediumFile,
		lp.sbx:                              sddlLowFolder,
		p.TempDir:                           sddlLowFolder,
		p.HomeDir:                           sddlLowFolder,
	} {
		if got, err := ownLabel(path); got != want {
			t.Errorf("%s: %q %v, want %q", path, got, err, want)
		}
	}
	if err := m.Release(context.Background(), "TASK-001"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ownLabel(lp.sbx); got != sddlMediumFolder {
		t.Errorf("the label the write root had is put back: %q", got)
	}
	if got, _ := ownLabel(lowBefore); got != sddlLowFolder {
		t.Errorf("the low label a folder had is put back, and kept: %q", got)
	}
}

// TestLowILSharedLabels: two tasks' sandboxes may label one folder, or
// one inside the other's: the first released leaves the label for the
// other, and what was there before the first is what the last puts back.
// Preparing a task's sandbox again, as each command's wrapper does, adds
// nothing to its record, and the task's release undoes what the wrapper
// prepared with the rest.
func TestLowILSharedLabels(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	p.DenyWrite = nil
	q := lp.profile()
	nested := filepath.Join(lp.build, "nested")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	q.TaskID, q.DenyWrite = "TASK-002", nil
	q.WriteRoots = []string{nested, lp.sbx}
	q.TempDir, q.HomeDir = filepath.Join(lp.sbx, "tmp2"), filepath.Join(lp.sbx, "home2")
	runLow(t, m, p, "echo x")
	runLow(t, m, q, "echo x")

	record := filepath.Join(labelDir(lp.ws), "labels-TASK-001-opus.json")
	first, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if st, out := runLow(t, lp.manager(t), p, "echo x"); st.Code != 0 {
		t.Fatalf("a wrapper's command: %+v %s", st, out)
	}
	if again, _ := os.ReadFile(record); !bytes.Equal(first, again) {
		t.Errorf("preparing again changed the record:\n%s\n%s", first, again)
	}
	if err := m.Release(context.Background(), "TASK-001"); err != nil {
		t.Fatal(err)
	}
	if exists(record) || exists(p.TempDir) {
		t.Error("the task's release undoes its whole record")
	}
	for _, inside := range []string{filepath.Join(nested, "still.txt"), filepath.Join(lp.sbx, "still.txt")} {
		if st, out := runLow(t, m, q, "write "+inside); st.Code != 0 {
			t.Errorf("the other task's folder is still written: %+v %s", st, out)
		}
	}
	if err := m.Release(context.Background(), "TASK-002"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{lp.build, nested, lp.sbx} {
		if l, _ := ownLabel(path); l != "" {
			t.Errorf("the last one puts back what was there before the first: %s %q", path, l)
		}
	}
}

// TestLowILCleanupAfterACrash: what a sandbox left when nothing released
// it is undone by Cleanup: every label at once, the private folders only
// once the task is over.
func TestLowILCleanupAfterACrash(t *testing.T) {
	lp := newLowPlace(t)
	m := NewManager(Config{Guarded: lp.guarded}, nil, nil, LowIL())
	p := lp.profile()
	runLow(t, m, p, "echo x")
	other := filepath.Join(lp.ws, "build", "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	q := lp.profile()
	q.TaskID, q.WriteRoots, q.DenyWrite = "TASK-002", []string{other, lp.sbx}, nil
	q.TempDir, q.HomeDir = filepath.Join(lp.sbx, "tmp2"), filepath.Join(lp.sbx, "home2")
	runLow(t, m, q, "echo x")

	reports, err := Cleanup(lp.ws, "TASK-001", func(string) bool { return false })
	if err != nil || len(reports) != 1 || reports[0].Task != "TASK-001" || reports[0].Restored == 0 ||
		len(reports[0].Kept) == 0 || len(reports[0].Removed) != 0 || reports[0].Err != nil {
		t.Fatalf("cleanup of one task not over: %+v %v", reports, err)
	}
	if l, _ := ownLabel(lp.build); l != "" {
		t.Errorf("its labels are put back: %q", l)
	}
	if l, _ := ownLabel(lp.sbx); l != sddlLowFolder {
		t.Errorf("a label the other task holds stays: %q", l)
	}
	if !exists(p.TempDir) || !exists(p.HomeDir) {
		t.Error("the folders of a task not over are kept")
	}
	reports, err = Cleanup(lp.ws, "", func(string) bool { return true })
	if err != nil || len(reports) != 2 {
		t.Fatalf("cleanup of both: %+v %v", reports, err)
	}
	for _, r := range reports {
		if r.Err != nil || len(r.Removed) == 0 || len(r.Kept) != 0 {
			t.Errorf("%+v", r)
		}
	}
	if exists(p.TempDir) || exists(q.HomeDir) {
		t.Error("the folders of a task over are removed")
	}
	if reports, err := Cleanup(lp.ws, "", func(string) bool { return true }); err != nil || len(reports) != 0 {
		t.Errorf("nothing is left to clean up: %+v %v", reports, err)
	}
}

// TestLowILCleanupDoesNotFollowLinks: a link the command left in a write
// root is neither followed when its labels are cleared nor when its
// folders are removed.
func TestLowILCleanupDoesNotFollowLinks(t *testing.T) {
	lp := newLowPlace(t)
	m := NewManager(Config{Guarded: lp.guarded}, nil, nil, LowIL())
	p := lp.profile()
	theirs := filepath.Join(lp.outside, "theirs.txt")
	mustWrite(t, theirs, "theirs")
	if err := setLabel(theirs, sddlLowFile); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = setLabel(theirs, "") })
	runLow(t, m, p, "echo x")
	for _, link := range []string{filepath.Join(lp.sbx, "j"), filepath.Join(p.TempDir, "j")} {
		if err := makeLink(link, lp.outside); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Release(context.Background(), "TASK-001"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(theirs); err != nil || string(data) != "theirs" {
		t.Errorf("a file behind a link was removed: %v", err)
	}
	if l, _ := ownLabel(theirs); l != sddlLowFile {
		t.Errorf("a label behind a link was changed: %q", l)
	}
}

// TestLowILReleaseRefusesAReplacedFolder: a command may move its private
// home aside, and put in its place a link to a folder it may write, or,
// where Windows lets it, a symbolic link to anywhere. The release then
// neither removes the folders it made through that link nor puts a label
// back through it, and says so; once the folder is back, cleanup undoes
// the rest.
func TestLowILReleaseRefusesAReplacedFolder(t *testing.T) {
	lp := newLowPlace(t)
	m := NewManager(Config{Guarded: lp.guarded}, nil, nil, LowIL())
	p := lp.profile()
	victim := filepath.Join(lp.outside, "victim")
	precious := filepath.Join(victim, "AppData", "Local", "precious.txt")
	mustWrite(t, precious, "precious")
	moved := p.HomeDir + "-moved"
	if st, out := runLow(t, m, p, "rename "+p.HomeDir+"|"+moved); st.Code != 0 {
		t.Fatalf("the command moved its home aside: %+v %s", st, out)
	}
	// Windows refuses a low-integrity process a junction to a folder it
	// may not write, so the test makes the link the command could.
	if err := makeLink(p.HomeDir, victim); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if info, err := os.Lstat(p.HomeDir); err == nil && isLink(info) {
			_ = os.Remove(p.HomeDir)
			_ = os.Rename(moved, p.HomeDir)
		}
	})

	if err := m.Release(context.Background(), "TASK-001"); err == nil || !strings.Contains(err.Error(), "is now a link") {
		t.Errorf("the release says what it left: %v", err)
	}
	if data, err := os.ReadFile(precious); err != nil || string(data) != "precious" {
		t.Errorf("a folder behind the link was removed: %v", err)
	}
	if l, err := ownLabel(victim); err != nil || l != "" {
		t.Errorf("a label was put back behind the link: %q %v", l, err)
	}
	if err := os.Remove(p.HomeDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, p.HomeDir); err != nil {
		t.Fatal(err)
	}
	reports, err := Cleanup(lp.ws, "", func(string) bool { return true })
	if err != nil || len(reports) != 1 || reports[0].Err != nil || exists(p.HomeDir) {
		t.Errorf("cleanup once the folder is back: %+v %v", reports, err)
	}
}

// TestLowILRefuses: what Prepare will not label.
func TestLowILRefuses(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	link := filepath.Join(lp.ws, "build", "linked")
	if err := os.MkdirAll(filepath.Join(lp.outside, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := makeLink(link, lp.outside); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(p *Profile)
		want string
	}{
		{"no workspace", func(p *Profile) { p.Workspace = "" }, "names no workspace"},
		{"the workspace as a write root", func(p *Profile) { p.WriteRoots = append(p.WriteRoots, lp.ws) }, "labelWorkspace"},
		{"a write root outside the workspace", func(p *Profile) { p.WriteRoots = append(p.WriteRoots, lp.outside) }, "not written under the workspace"},
		{"a write root reached through a link", func(p *Profile) {
			p.WriteRoots = append(p.WriteRoots, filepath.Join(link, "sub"))
		}, "outside the workspace"},
		{"a write root that is a link", func(p *Profile) { p.WriteRoots = append(p.WriteRoots, link) }, "is a link"},
		{"a write root not there", func(p *Profile) {
			p.WriteRoots = append(p.WriteRoots, filepath.Join(lp.ws, "build", "gone"))
		}, "check"},
		{"a path both written and kept", func(p *Profile) { p.DenyWrite = append(p.DenyWrite, p.TempDir) }, "both written and kept"},
		{"a kept path that is a link", func(p *Profile) {
			p.WriteRoots = append(p.WriteRoots, filepath.Join(lp.ws, "build"))
			p.DenyWrite = append(p.DenyWrite, link)
		}, "is a link"},
		{"an agent no record can be named for", func(p *Profile) { p.AgentID = "a/b" }, "cannot name a record"},
	} {
		p := lp.profile()
		tc.edit(p)
		if _, err := m.Run(context.Background(), p, shellArgv(t, "echo x"), Stdio{}); !errors.Is(err, ErrNotRun) ||
			!strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want a refusal saying %q, got %v", tc.name, tc.want, err)
		}
	}
	// The workspace may be a write root of a check, which is not an agent's
	// command.
	p := lp.profile()
	p.Purpose, p.WriteRoots, p.DenyWrite = PurposeVerification, []string{lp.ws}, nil
	if st, out := runLow(t, m, p, "echo x"); st.Code != 0 {
		t.Errorf("a check's write root may be the workspace: %+v %s", st, out)
	}
	if err := m.Release(context.Background(), "TASK-001"); err != nil {
		t.Fatal(err)
	}

	// A record that cannot be read may hold the labels before: nothing is
	// labelled until a human looks.
	bad := filepath.Join(labelDir(lp.ws), "labels-TASK-009-other.json")
	mustWrite(t, bad, "{not json")
	if _, err := m.Run(context.Background(), lp.profile(), shellArgv(t, "echo x"), Stdio{}); err == nil ||
		!strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("an unreadable record: %v", err)
	}
	if l, _ := ownLabel(lp.build); l != "" {
		t.Errorf("labelled despite it: %q", l)
	}
	reports, err := Cleanup(lp.ws, "", func(string) bool { return true })
	if err != nil || len(reports) != 1 || reports[0].Err == nil || !exists(bad) {
		t.Errorf("cleanup reports the record and leaves it: %+v %v", reports, err)
	}
	_ = os.Remove(bad)

	// A label another task's sandbox set is not taken over for something
	// else: a folder one writes in may be one the other keeps read-only.
	q := lp.profile()
	q.TaskID, q.DenyWrite = "TASK-002", nil
	q.TempDir, q.HomeDir = filepath.Join(lp.sbx, "tmp2"), filepath.Join(lp.sbx, "home2")
	runLow(t, m, q, "echo x")
	if _, err := m.Run(context.Background(), lp.profile(), shellArgv(t, "echo x"), Stdio{}); err == nil ||
		!strings.Contains(err.Error(), "for another sandbox") {
		t.Errorf("a label set for another sandbox: %v", err)
	}
	if err := m.Release(context.Background(), "TASK-002"); err != nil {
		t.Fatal(err)
	}

	// The records' folder is ritam's own, never a link to elsewhere.
	if err := os.RemoveAll(labelDir(lp.ws)); err != nil {
		t.Fatal(err)
	}
	records := filepath.Join(lp.outside, "records")
	if err := os.MkdirAll(records, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := makeLink(labelDir(lp.ws), records); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(labelDir(lp.ws)) })
	if _, err := m.Run(context.Background(), lp.profile(), shellArgv(t, "echo x"), Stdio{}); err == nil ||
		!strings.Contains(err.Error(), "not a folder of its own") {
		t.Errorf("a link for the records' folder: %v", err)
	}
	if entries, _ := os.ReadDir(records); len(entries) != 0 || exists(lp.profile().TempDir) {
		t.Errorf("written through the link: %v", entries)
	}
}

// TestLowILLabelsTheWorkspaceWhenAllowed: with labelWorkspace the whole
// workspace is written, but ritam's own folder stays read-only and no
// entry is added to or taken from the workspace's top.
func TestLowILLabelsTheWorkspaceWhenAllowed(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	p.LabelWorkspace = true
	p.WriteRoots = []string{lp.ws, lp.sbx}
	p.DenyWrite = nil
	src := filepath.Join(lp.ws, "src")
	mustWrite(t, filepath.Join(src, "main.go"), "package main")
	db := filepath.Join(lp.ws, ".ritam", "ritam.db")
	mustWrite(t, db, "the database")

	begin := time.Now()
	if st, out := runLow(t, m, p, "write "+filepath.Join(src, "main.go")); st.Code != 0 {
		t.Errorf("a file in the workspace: %+v %s", st, out)
	}
	t.Logf("prepared and ran in %s", time.Since(begin))
	for _, cmd := range []string{"append " + db, "write " + filepath.Join(lp.ws, ".ritam", "new.txt"),
		"write " + filepath.Join(lp.ws, "top.txt"), "rename " + src + "|" + filepath.Join(lp.ws, "src2"),
		"write " + filepath.Join(labelDir(lp.ws), "labels-x.json")} {
		if st, out := runLow(t, m, p, cmd); st.Code == 0 {
			t.Errorf("%s: %+v %s", cmd, st, out)
		}
	}
	if data, _ := os.ReadFile(db); string(data) != "the database" {
		t.Errorf("ritam's database changed: %q", data)
	}
	if st, out := runLow(t, m, p, "write "+filepath.Join(p.TempDir, "x.txt")); st.Code != 0 {
		t.Errorf("the private folders inside ritam's folder: %+v %s", st, out)
	}
}

// TestLowILRefusesMSYS2: an MSYS2 program, bash among them, is refused
// before anything runs, and says why; a program beside no MSYS2 runtime
// runs.
func TestLowILRefusesMSYS2(t *testing.T) {
	lp := newLowPlace(t)
	m := lp.manager(t)
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	// Copies, not links: no name of a running program can be removed, so
	// a link to this test binary would outlive the test.
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	place := func(path string) string {
		mustWrite(t, path, string(image))
		return path
	}
	usrBin := place(filepath.Join(lp.base, "git", "usr", "bin", "bash.exe"))
	mustWrite(t, filepath.Join(lp.base, "git", "usr", "bin", "msys-2.0.dll"), "")
	launcher := place(filepath.Join(lp.base, "git", "bin", "bash.exe"))
	tool := place(filepath.Join(lp.base, "git", "usr", "bin", "ls.exe"))
	native := place(filepath.Join(lp.base, "native", "bash.exe"))
	mark := filepath.Join(lp.sbx, "ran.txt")
	for _, prog := range []string{usrBin, launcher, tool} {
		if !MSYS2Program(prog) {
			t.Errorf("%s is an MSYS2 program", prog)
		}
		_, err := m.Run(context.Background(), lp.profile(), []string{prog, "--noprofile", "--norc", "-c", "write " + mark},
			Stdio{})
		if !errors.Is(err, ErrMSYS2) || !errors.Is(err, ErrNotRun) ||
			!strings.Contains(err.Error(), "bash cannot run at low integrity") {
			t.Errorf("%s: %v", prog, err)
		}
		if exists(mark) {
			t.Fatalf("%s ran", prog)
		}
	}
	if MSYS2Program(native) {
		t.Error("a program with no MSYS2 runtime beside it is not one")
	}
	if st, out := runLow(t, m, lp.profile(), "echo x"); st.Code != 0 {
		t.Errorf("the test binary itself runs: %+v %s", st, out)
	}
	var out bytes.Buffer
	if st, err := m.Run(context.Background(), lp.profile(), []string{native, "--noprofile", "--norc", "-c", "write " + mark},
		Stdio{Stdout: &out}); err != nil || st.Code != 0 || !exists(mark) {
		t.Errorf("a bash.exe that is not MSYS2's runs: %+v %v %s", st, err, out.String())
	}
}

// TestExecMainWithLowIL: the wrapper runs a ticket's command at low
// integrity, says which limit ended one, and refuses an MSYS2 shell with
// the setup code, having run nothing. It never releases what it prepared:
// the record stays for the release at the task's end.
func TestExecMainWithLowIL(t *testing.T) {
	lp := newLowPlace(t)
	f := newFakeReview(t)
	env := f.env(lp.place)
	low := func(edit func(p *Profile)) *Profile {
		p := execProfile(t, lp.place)
		p.Backend, p.Workspace = BackendLowIL, lp.ws
		edit(p)
		return p
	}
	inside := filepath.Join(lp.sbx, "made.txt")
	code, out, errOut := runExec(env, "", "--ticket", f.issue(t, "write "+inside, "bash", low(func(*Profile) {})))
	if code != 0 || !exists(inside) {
		t.Errorf("a command inside its write root: %d %s %s", code, out, errOut)
	}
	if !exists(filepath.Join(labelDir(lp.ws), "labels-TASK-001-opus.json")) {
		t.Error("the wrapper's preparation is on record for the task's end")
	}
	outside := filepath.Join(lp.outside, "ritam-sb2-test-"+unique(t)+".txt")
	if code, _, _ := runExec(env, "", "--ticket", f.issue(t, "write "+outside, "bash", low(func(*Profile) {}))); code == 0 ||
		exists(outside) {
		t.Errorf("a command outside its write roots: %d", code)
	}
	code, _, errOut = runExec(env, "", "--ticket", f.issue(t, "alloc 96", "bash",
		low(func(p *Profile) { p.Limits.MemoryBytes = 64 << 20 })))
	if code != ExitLimit || !strings.Contains(errOut, "memory limit 64 MB reached") {
		t.Errorf("over the memory limit: %d %s", code, errOut)
	}

	shell := filepath.Join(lp.base, "msys", "usr", "bin", "bash.exe")
	mustWrite(t, shell, "not a program: it must never run")
	mustWrite(t, filepath.Join(filepath.Dir(shell), "msys-2.0.dll"), "")
	code, _, errOut = runExec(env, "", "--ticket", f.issue(t, "echo x", "bash", low(func(p *Profile) { p.ShellPath = shell })))
	if code != ExitSetup || !strings.Contains(errOut, "bash cannot run at low integrity") {
		t.Errorf("an MSYS2 bash: %d %s", code, errOut)
	}
	reps := f.reported()
	if len(reps) != 4 || reps[0].Backend != BackendLowIL || reps[2].Killed != "limit:memory" ||
		!strings.Contains(reps[3].SetupError, "bash cannot run at low integrity") {
		t.Errorf("reported: %+v", reps)
	}
}

// TestLowILGoBuild: go builds in a write root with its caches pointed at
// the private home and temp folders.
func TestLowILGoBuild(t *testing.T) {
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not on PATH")
	}
	// The toolchain go runs, by its own path: switching toolchains would
	// look for one in the module cache.
	root, err := exec.Command(goExe, "env", "GOROOT").Output()
	if err != nil {
		t.Skipf("go env GOROOT: %v", err)
	}
	goExe = filepath.Join(strings.TrimSpace(string(root)), "bin", "go.exe")
	lp := newLowPlace(t)
	m := lp.manager(t)
	p := lp.profile()
	p.DenyWrite = nil
	src := filepath.Join(lp.build, "hello")
	mustWrite(t, filepath.Join(src, "go.mod"), "module hello\n\ngo 1.21\n")
	mustWrite(t, filepath.Join(src, "main.go"), "package main\n\nfunc main() { println(\"hello\") }\n")
	p.WorkDir = src
	p.Limits.Timeout = 5 * time.Minute
	p.Env = append(p.Env, "GOCACHE="+filepath.Join(p.HomeDir, "go-build"), "GOTMPDIR="+p.TempDir,
		"GOENV="+filepath.Join(p.HomeDir, "go-env"), "GOTOOLCHAIN=local", "GOTELEMETRY=off", "GOFLAGS=")
	out := filepath.Join(lp.build, "bin", "hello.exe")
	var buf bytes.Buffer
	begin := time.Now()
	st, err := m.Run(context.Background(), p, []string{goExe, "build", "-p", "1", "-o", out, "."},
		Stdio{Stdout: &buf, Stderr: &buf})
	if err != nil || st.Code != 0 || !exists(out) {
		t.Fatalf("go build: %+v %v\n%s", st, err, buf.String())
	}
	t.Logf("built in %s", time.Since(begin))
}
