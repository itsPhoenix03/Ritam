package sandbox

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBackend claims what it is told, and counts its preparations.
type fakeBackend struct {
	name      string
	available bool
	claims    []Capability
	prepErr   error
	startErr  error
	// prepWait, when set, holds Prepare until it is closed.
	prepWait chan struct{}

	mu       sync.Mutex
	prepared int
	cleaned  []string // the key of each cleanup run, in order
	started  int
	log      *[]string // shared between backends, to see the order of cleanups
}

func (f *fakeBackend) Name() string { return f.name }
func (f *fakeBackend) Available(context.Context) (bool, string) {
	if f.available {
		return true, ""
	}
	return false, "the fake says no"
}
func (f *fakeBackend) Claims() []Capability { return f.claims }
func (f *fakeBackend) Prepare(_ context.Context, p *Profile) (func(context.Context) error, error) {
	if f.prepWait != nil {
		<-f.prepWait
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prepared++
	if f.prepErr != nil {
		return nil, f.prepErr
	}
	n := f.prepared
	return func(context.Context) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		tag := fmt.Sprintf("%s/%s#%d", p.TaskID, p.AgentID, n)
		f.cleaned = append(f.cleaned, tag)
		if f.log != nil {
			*f.log = append(*f.log, tag)
		}
		return nil
	}, nil
}
func (f *fakeBackend) Start(context.Context, *Profile, []string, Stdio) (Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started++
	if f.startErr != nil {
		return nil, f.startErr
	}
	return fakeProcess{}, nil
}
func (f *fakeBackend) counts() (prepared, started int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prepared, f.started
}

type fakeProcess struct{}

func (fakeProcess) Wait() (ExitStatus, error) { return ExitStatus{Code: 7}, nil }
func (fakeProcess) Kill(string) error         { return nil }
func (fakeProcess) Pid() int                  { return 1 }

// verifiedMap is a VerifiedStore from a literal.
type verifiedMap map[string]map[Capability]bool

func (v verifiedMap) Verified(backend string) (map[Capability]bool, time.Time) {
	return v[backend], time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
}

var builder = []Capability{CapWriteConfine, CapProcessTree, CapEnvScrub}

// TestManagerChoose: a named backend is the only one tried; auto takes the
// strongest that fits; and with RequireVerified, a capability counts only
// once a check verified it here.
func TestManagerChoose(t *testing.T) {
	lowil := &fakeBackend{name: BackendLowIL, available: true, claims: []Capability{CapWriteConfine, CapProcessTree, CapEnvScrub, CapLimits}}
	appc := &fakeBackend{name: BackendAppContainer, available: true, claims: []Capability{CapWriteConfine, CapProcessTree, CapEnvScrub, CapNetworkOff}}
	off := &fakeBackend{name: BackendAppContainer, available: false, claims: appc.claims}
	none := &fakeBackend{name: BackendNone, available: true, claims: []Capability{CapEnvScrub, CapProcessTree}}
	all := verifiedMap{
		BackendLowIL:        {CapWriteConfine: true, CapProcessTree: true, CapEnvScrub: true},
		BackendAppContainer: {CapWriteConfine: true, CapProcessTree: true, CapEnvScrub: true, CapNetworkOff: true},
		BackendNone:         {CapEnvScrub: true, CapProcessTree: true},
	}
	for _, tc := range []struct {
		name     string
		cfg      Config
		verified VerifiedStore
		backends []Backend
		need     []Capability
		want     string // a backend's name, or the start of why none fits
	}{
		{"auto takes the strongest", Config{Backend: Auto, RequireVerified: true}, all, []Backend{none, lowil, appc}, builder, BackendAppContainer},
		{"auto skips one that is not available", Config{Backend: Auto, RequireVerified: true}, all, []Backend{none, lowil, off}, builder, BackendLowIL},
		{"auto skips one that does not claim a need", Config{Backend: Auto, RequireVerified: true}, all, []Backend{none, lowil, appc},
			[]Capability{CapLimits}, BackendLowIL},
		{"auto never falls to a backend that confines nothing", Config{Backend: Auto, RequireVerified: true}, all, []Backend{none}, builder,
			"none does not enforce write-confine"},
		{"auto skips one whose claim was not verified", Config{Backend: Auto, RequireVerified: true},
			verifiedMap{BackendLowIL: all[BackendLowIL], BackendAppContainer: {CapWriteConfine: true}},
			[]Backend{none, lowil, appc}, builder, BackendLowIL},
		{"nothing verified, nothing chosen", Config{Backend: Auto, RequireVerified: true}, nil, []Backend{lowil, appc}, builder,
			"windows-appcontainer has not had write-confine verified"},
		{"unverified is fine when not required", Config{Backend: Auto}, nil, []Backend{lowil, appc}, builder, BackendAppContainer},
		{"a named backend is used", Config{Backend: BackendLowIL, RequireVerified: true}, all, []Backend{none, lowil, appc}, builder, BackendLowIL},
		{"a named backend that is not available is never replaced", Config{Backend: BackendAppContainer, RequireVerified: true}, all,
			[]Backend{none, lowil, off}, builder, "windows-appcontainer is not available"},
		{"a named backend that lacks a need is never replaced", Config{Backend: BackendNone, RequireVerified: true}, all,
			[]Backend{none, lowil, appc}, builder, "none does not enforce write-confine"},
		{"a named backend must be verified too", Config{Backend: BackendLowIL, RequireVerified: true}, nil,
			[]Backend{none, lowil, appc}, builder, "windows-lowil has not had write-confine verified"},
		{"a named backend that is not built", Config{Backend: BackendSeatbelt}, all, []Backend{none, lowil}, builder,
			"macos-seatbelt is not built"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(tc.cfg, tc.verified, nil, tc.backends...)
			b, err := m.Choose(PurposeAgentCommand, tc.need)
			switch {
			case err == nil && b.Name() == tc.want:
			case err == nil:
				t.Errorf("chose %s, want %s", b.Name(), tc.want)
			case !errors.Is(err, ErrUnavailable):
				t.Errorf("an error that is not ErrUnavailable: %v", err)
			case !strings.Contains(err.Error(), tc.want):
				t.Errorf("refused with %v, want %q", err, tc.want)
			}
		})
	}
}

// TestBuilderNeeds: no network is needed only when the settings ask for it
// to be enforced, and the network is meant to be off.
func TestBuilderNeeds(t *testing.T) {
	for _, tc := range []struct {
		cfg  Config
		want bool
	}{
		{Config{Network: NetworkOff, RequireNetworkIsolation: true}, true},
		{Config{Network: NetworkOff}, false},
		{Config{Network: NetworkOn, RequireNetworkIsolation: true}, false},
		{Config{Network: NetworkProxy, RequireNetworkIsolation: true}, false},
	} {
		need := NewManager(tc.cfg, nil, nil).BuilderNeeds()
		if slices.Contains(need, CapNetworkOff) != tc.want {
			t.Errorf("%+v: needs %v", tc.cfg, need)
		}
		for _, c := range builder {
			if !slices.Contains(need, c) {
				t.Errorf("%+v: a builder always needs %s: %v", tc.cfg, c, need)
			}
		}
	}
}

// TestManagerVerified: every capability asked about must be verified.
func TestManagerVerified(t *testing.T) {
	m := NewManager(Config{}, verifiedMap{BackendLowIL: {CapWriteConfine: true, CapProcessTree: false}}, nil)
	if !m.Verified(BackendLowIL, CapWriteConfine) || m.Verified(BackendLowIL, CapWriteConfine, CapProcessTree) ||
		m.Verified(BackendNone, CapEnvScrub) {
		t.Error("verified means verified, every one")
	}
	if NewManager(Config{}, nil, nil).Verified(BackendLowIL, CapWriteConfine) {
		t.Error("with no record nothing is verified")
	}
}

// TestManagerPreparesOncePerTaskAgentAndFolders: commands of one agent in
// one task share a preparation; another task, agent, write root, protected
// path or private folder gets its own.
func TestManagerPreparesOncePerTaskAgentAndFolders(t *testing.T) {
	pl := newPlace(t)
	fb := &fakeBackend{name: BackendNone, available: true}
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, fb)
	run := func(edit func(p *Profile)) {
		t.Helper()
		p := pl.profile()
		if edit != nil {
			edit(p)
		}
		st, err := m.Run(context.Background(), p, []string{"x"}, Stdio{})
		if err != nil || st.Code != 7 {
			t.Fatalf("run: %+v, %v", st, err)
		}
	}
	run(nil)
	run(func(p *Profile) { p.WriteRoots = []string{p.WriteRoots[1], p.WriteRoots[0]} }) // the same roots in another order
	run(func(p *Profile) { p.Env = []string{"A=1"} })                                   // not something Prepare sets up
	if n, s := fb.counts(); n != 1 || s != 3 {
		t.Fatalf("three runs, one preparation: prepared %d, started %d", n, s)
	}
	run(func(p *Profile) { p.TaskID = "TASK-002" })
	run(func(p *Profile) { p.AgentID = "sonnet" })
	run(func(p *Profile) { p.WriteRoots = p.WriteRoots[1:]; p.WorkDir = p.WriteRoots[0] })
	run(func(p *Profile) { p.DenyWrite = nil })
	run(func(p *Profile) { p.TempDir = filepath.Join(pl.sbx, "tmp2") })
	run(func(p *Profile) { p.HomeDir = filepath.Join(pl.sbx, "home2") })
	if n, _ := fb.counts(); n != 7 {
		t.Errorf("each change is a preparation of its own: %d, want 7", n)
	}
}

// TestManagerPreparesOnceUnderConcurrentRuns: a run that needs a
// preparation already under way waits for it rather than starting its
// command in a sandbox that is still being set up.
func TestManagerPreparesOnceUnderConcurrentRuns(t *testing.T) {
	pl := newPlace(t)
	fb := &fakeBackend{name: BackendNone, available: true, prepWait: make(chan struct{})}
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, fb)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = m.Run(context.Background(), pl.profile(), []string{"x"}, Stdio{})
		}()
	}
	time.Sleep(200 * time.Millisecond)
	if _, s := fb.counts(); s != 0 {
		t.Errorf("%d commands started before their sandbox was prepared", s)
	}
	close(fb.prepWait)
	wg.Wait()
	if n, s := fb.counts(); n != 1 || s != 4 {
		t.Errorf("one preparation for four runs: prepared %d, started %d", n, s)
	}
}

// TestManagerWaitersShareAFailedPreparation: runs that waited for a
// preparation that then failed do not start either, and each says why.
func TestManagerWaitersShareAFailedPreparation(t *testing.T) {
	pl := newPlace(t)
	fb := &fakeBackend{name: BackendNone, available: true, prepWait: make(chan struct{}),
		prepErr: errors.New("label refused")}
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, fb)
	errs := make(chan error, 3)
	for range 3 {
		go func() {
			_, err := m.Run(context.Background(), pl.profile(), []string{"x"}, Stdio{})
			errs <- err
		}()
	}
	time.Sleep(200 * time.Millisecond)
	close(fb.prepWait)
	for range 3 {
		if err := <-errs; !errors.Is(err, ErrNotRun) || !strings.Contains(err.Error(), "label refused") {
			t.Errorf("a run that waited for a failed preparation is not run, saying why: %v", err)
		}
	}
	if _, s := fb.counts(); s != 0 {
		t.Errorf("%d commands started without a sandbox", s)
	}
}

// TestManagerForgetsAFailedPreparation: a run whose Prepare failed does not
// start, and the next run tries again.
func TestManagerForgetsAFailedPreparation(t *testing.T) {
	pl := newPlace(t)
	fb := &fakeBackend{name: BackendNone, available: true, prepErr: errors.New("label refused")}
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, fb)
	for range 2 {
		_, err := m.Run(context.Background(), pl.profile(), []string{"x"}, Stdio{})
		if !errors.Is(err, ErrNotRun) || !strings.Contains(err.Error(), "label refused") {
			t.Errorf("a failed preparation is a command not run, saying why: %v", err)
		}
	}
	if n, s := fb.counts(); n != 2 || s != 0 {
		t.Errorf("tried again, started nothing: prepared %d, started %d", n, s)
	}
	if err := m.Release(context.Background(), "TASK-001"); err != nil {
		t.Errorf("nothing to clean up: %v", err)
	}
}

// TestManagerRunRefusesBeforeStarting: an invalid profile, an unknown or
// unavailable backend, or a start that fails: the command does not run,
// and the error says it was not run.
func TestManagerRunRefusesBeforeStarting(t *testing.T) {
	pl := newPlace(t)
	ok := &fakeBackend{name: BackendNone, available: true}
	down := &fakeBackend{name: BackendLowIL, available: false}
	broken := &fakeBackend{name: BackendAppContainer, available: true, startErr: errors.New("no token")}
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, ok, down, broken)
	for _, tc := range []struct {
		name string
		edit func(p *Profile)
		argv []string
		want string
	}{
		{"an invalid profile", func(p *Profile) { p.WriteRoots = append(p.WriteRoots, pl.guarded.UserHome) }, []string{"x"}, "user's home"},
		{"no program", nil, nil, "no program"},
		{"an empty program", nil, []string{""}, "no program"},
		{"a backend not built in", func(p *Profile) { p.Backend = BackendSeatbelt }, []string{"x"}, "not built"},
		{"a backend not available", func(p *Profile) { p.Backend = BackendLowIL }, []string{"x"}, "not available"},
		{"a start that fails", func(p *Profile) { p.Backend = BackendAppContainer }, []string{"x"}, "no token"},
	} {
		p := pl.profile()
		if tc.edit != nil {
			tc.edit(p)
		}
		_, err := m.Run(context.Background(), p, tc.argv, Stdio{})
		if !errors.Is(err, ErrNotRun) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want ErrNotRun saying %q, got %v", tc.name, tc.want, err)
		}
	}
	if _, s := ok.counts(); s != 0 {
		t.Errorf("the refused runs started %d commands", s)
	}
	if n, _ := down.counts(); n != 0 {
		t.Error("an unavailable backend was prepared")
	}
}

// TestManagerReleaseCleansUpTheTaskLatestFirst: Release runs every cleanup
// of the task's preparations, the latest first, once, and leaves other
// tasks' alone.
func TestManagerReleaseCleansUpTheTaskLatestFirst(t *testing.T) {
	pl := newPlace(t)
	var order []string
	fb := &fakeBackend{name: BackendNone, available: true, log: &order}
	m := NewManager(Config{Guarded: pl.guarded}, nil, nil, fb)
	for _, edit := range []func(p *Profile){
		nil,
		func(p *Profile) { p.AgentID = "sonnet" },
		func(p *Profile) { p.TaskID = "TASK-002" },
		func(p *Profile) { p.DenyWrite = nil },
	} {
		p := pl.profile()
		if edit != nil {
			edit(p)
		}
		if _, err := m.Run(context.Background(), p, []string{"x"}, Stdio{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Release(context.Background(), "TASK-001"); err != nil {
		t.Fatal(err)
	}
	want := []string{"TASK-001/opus#4", "TASK-001/sonnet#2", "TASK-001/opus#1"}
	if !slices.Equal(order, want) {
		t.Errorf("cleanups %v, want %v", order, want)
	}
	if err := m.Release(context.Background(), "TASK-001"); err != nil || len(order) != 3 {
		t.Errorf("a second release has nothing left to clean: %v %v", order, err)
	}
	if _, err := m.Run(context.Background(), pl.profile(), []string{"x"}, Stdio{}); err != nil {
		t.Fatal(err)
	}
	if n, _ := fb.counts(); n != 5 {
		t.Errorf("after a release the task is prepared again: %d preparations", n)
	}
	_ = m.Release(context.Background(), "TASK-002")
	if len(order) != 4 || order[3] != "TASK-002/opus#3" {
		t.Errorf("the other task is released on its own: %v", order)
	}
}

// TestManagerStatusListsEveryBackend: every backend is listed, strongest
// first, with what is built and what is not.
func TestManagerStatusListsEveryBackend(t *testing.T) {
	fb := &fakeBackend{name: BackendNone, available: true, claims: []Capability{CapEnvScrub, CapProcessTree}}
	m := NewManager(Config{}, verifiedMap{BackendNone: {CapEnvScrub: true}}, nil, fb)
	st := m.Status(context.Background())
	var names []string
	for _, s := range st {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, Names()) {
		t.Fatalf("listed %v, want %v", names, Names())
	}
	last := st[len(st)-1]
	if !last.Available || !slices.Equal(last.Verified, []Capability{CapEnvScrub}) || last.VerifiedAt.IsZero() {
		t.Errorf("none: %+v", last)
	}
	for _, s := range st[:len(st)-1] {
		if s.Available || s.Why == "" {
			t.Errorf("%s is not built, and says why: %+v", s.Name, s)
		}
	}
}
