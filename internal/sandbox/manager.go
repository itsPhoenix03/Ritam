package sandbox

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"ritam/internal/brand"
	"ritam/internal/logging"
)

// Config is what the Manager needs from ritam's settings (the sandbox
// section) and from where it runs.
type Config struct {
	// Backend is Auto, or the name of the one backend to use.
	Backend string
	// RequireVerified: a backend serves only the capabilities a check
	// verified on this machine.
	RequireVerified bool
	// RequireNetworkIsolation makes network-off a capability builders need
	// while Network is off.
	RequireNetworkIsolation bool
	Network                 NetworkMode
	// Guarded are the folders no write root may be or hold.
	Guarded Guarded
}

// VerifiedStore reports which of a backend's capabilities a check verified
// on this machine, and when; nil when none was.
type VerifiedStore interface {
	Verified(backend string) (caps map[Capability]bool, at time.Time)
}

// Manager owns the backends, the verified-capability records and the
// per-task cleanups. One per ritam process.
type Manager struct {
	cfg      Config
	verified VerifiedStore
	log      *logging.Logger
	backends map[string]Backend

	mu       sync.Mutex
	prepared map[prepKey]*preparation
	seq      int
}

// prepKey is what makes two runs share one Prepare: the same task, agent
// and backend, and the same folders the backend sets up.
type prepKey struct {
	task, agent, backend string
	folders              string
}

// preparation is one Prepare, done or in progress: a run that needs the
// same one waits for it rather than starting a command in a sandbox that
// is still being set up.
type preparation struct {
	task    string
	seq     int
	done    chan struct{}
	cleanup func(context.Context) error
	err     error
}

// NewManager makes a manager over backends; a nil verified store means no
// capability was verified, and a nil log discards.
func NewManager(cfg Config, verified VerifiedStore, log *logging.Logger, backends ...Backend) *Manager {
	if log == nil {
		log = logging.NewDiscard()
	}
	m := &Manager{cfg: cfg, verified: verified, log: log, backends: map[string]Backend{},
		prepared: map[prepKey]*preparation{}}
	for _, b := range backends {
		m.backends[b.Name()] = b
	}
	return m
}

// BuilderNeeds are the capabilities an agent's commands need before it may
// build: writes confined, the whole tree ended with the command, and a
// scrubbed environment; and no network, when the settings ask for it to be
// enforced.
func (m *Manager) BuilderNeeds() []Capability {
	need := []Capability{CapWriteConfine, CapProcessTree, CapEnvScrub}
	if m.cfg.Network == NetworkOff && m.cfg.RequireNetworkIsolation {
		need = append(need, CapNetworkOff)
	}
	return need
}

// Choose picks the backend for purpose that provides need. A backend named
// in the settings is the only one tried: when it is unavailable, or lacks a
// capability, the answer is ErrUnavailable, never another backend. With
// auto, the strongest backend that fits is chosen. Either way, with
// RequireVerified a backend fits only when a check verified every needed
// capability on this machine.
func (m *Manager) Choose(purpose Purpose, need []Capability) (Backend, error) {
	ctx := context.Background()
	if m.cfg.Backend != Auto {
		b, ok := m.backends[m.cfg.Backend]
		if !ok {
			return nil, fmt.Errorf("%w for %s: %s is not built into this %s", ErrUnavailable, purpose, m.cfg.Backend, brand.Name)
		}
		if why := m.unfit(ctx, b, need); why != "" {
			return nil, fmt.Errorf("%w for %s: %s %s", ErrUnavailable, purpose, b.Name(), why)
		}
		return b, nil
	}
	var whys []string
	for _, name := range autoOrder {
		b, ok := m.backends[name]
		if !ok {
			continue
		}
		why := m.unfit(ctx, b, need)
		if why == "" {
			return b, nil
		}
		whys = append(whys, name+" "+why)
	}
	return nil, fmt.Errorf("%w for %s (%s)", ErrUnavailable, purpose, strings.Join(whys, "; "))
}

// unfit says why b cannot serve need, or "" when it can.
func (m *Manager) unfit(ctx context.Context, b Backend, need []Capability) string {
	if ok, why := b.Available(ctx); !ok {
		return "is not available: " + why
	}
	claims := b.Claims()
	for _, c := range need {
		if !slices.Contains(claims, c) {
			return "does not enforce " + string(c)
		}
	}
	if m.cfg.RequireVerified {
		for _, c := range need {
			if !m.Verified(b.Name(), c) {
				return "has not had " + string(c) + " verified on this machine"
			}
		}
	}
	return ""
}

// Verified reports whether a check verified every one of caps for backend
// on this machine.
func (m *Manager) Verified(backend string, caps ...Capability) bool {
	if len(caps) == 0 {
		return true
	}
	if m.verified == nil {
		return false
	}
	got, _ := m.verified.Verified(backend)
	for _, c := range caps {
		if !got[c] {
			return false
		}
	}
	return true
}

// Run runs argv under p: it checks p, prepares p's backend once per task,
// agent and folders, starts the command and waits for it. Every error
// before the command started wraps ErrNotRun.
func (m *Manager) Run(ctx context.Context, p *Profile, argv []string, stdio Stdio) (ExitStatus, error) {
	if err := p.Validate(m.cfg.Guarded); err != nil {
		return ExitStatus{}, fmt.Errorf("%w: %w", ErrNotRun, err)
	}
	if len(argv) == 0 || argv[0] == "" {
		return ExitStatus{}, fmt.Errorf("%w: no program to run", ErrNotRun)
	}
	b, ok := m.backends[p.Backend]
	if !ok {
		return ExitStatus{}, fmt.Errorf("%w: %w: %s is not built into this %s", ErrNotRun, ErrUnavailable, p.Backend, brand.Name)
	}
	if ok, why := b.Available(ctx); !ok {
		return ExitStatus{}, fmt.Errorf("%w: %w: %s is not available: %s", ErrNotRun, ErrUnavailable, p.Backend, why)
	}
	if err := m.prepare(ctx, b, p); err != nil {
		return ExitStatus{}, fmt.Errorf("%w: %w", ErrNotRun, err)
	}
	proc, err := b.Start(ctx, p, argv, stdio)
	if err != nil {
		return ExitStatus{}, fmt.Errorf("%w: %s could not start it: %w", ErrNotRun, b.Name(), err)
	}
	return proc.Wait()
}

// prepare runs b's Prepare for p unless a run with the same key already
// did, or is doing it, and remembers the cleanup for Release. A Prepare
// that failed is forgotten, so the next run tries again.
func (m *Manager) prepare(ctx context.Context, b Backend, p *Profile) error {
	k := keyFor(b, p)
	m.mu.Lock()
	e, found := m.prepared[k]
	if !found {
		m.seq++
		e = &preparation{task: p.TaskID, seq: m.seq, done: make(chan struct{})}
		m.prepared[k] = e
	}
	m.mu.Unlock()
	if found {
		select {
		case <-e.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		return e.err
	}

	cleanup, err := b.Prepare(ctx, p)
	if err != nil {
		err = fmt.Errorf("sandbox: %s could not prepare for %s/%s: %w", b.Name(), p.TaskID, p.AgentID, err)
	}
	m.mu.Lock()
	e.cleanup, e.err = cleanup, err
	if err != nil && m.prepared[k] == e {
		delete(m.prepared, k)
	}
	m.mu.Unlock()
	close(e.done)
	if err == nil {
		m.log.Debug("sandbox prepared", "taskId", p.TaskID, "agentId", p.AgentID, "backend", b.Name())
	}
	return err
}

// keyFor is the key of p's preparation under b: everything Prepare sets up,
// the write roots, the read-only paths inside them and the private
// folders, so a profile that changed any of them never runs on a setup
// made for another.
func keyFor(b Backend, p *Profile) prepKey {
	sorted := func(l []string) string {
		s := append([]string(nil), l...)
		sort.Strings(s)
		return strings.Join(s, "\x00")
	}
	return prepKey{task: p.TaskID, agent: p.AgentID, backend: b.Name(),
		folders: strings.Join([]string{sorted(p.WriteRoots), sorted(p.DenyWrite), p.TempDir, p.HomeDir}, "\x01")}
}

// Release runs every cleanup the task's preparations left, the latest
// first, since a later Prepare may build on an earlier one's work. It waits
// for one still in progress. Every cleanup is run, and their errors are
// returned together.
func (m *Manager) Release(ctx context.Context, task string) error {
	m.mu.Lock()
	var mine []*preparation
	for k, e := range m.prepared {
		if k.task == task {
			mine = append(mine, e)
			delete(m.prepared, k)
		}
	}
	m.mu.Unlock()
	sort.Slice(mine, func(i, j int) bool { return mine[i].seq > mine[j].seq })
	var errs []error
	for _, e := range mine {
		select {
		case <-e.done:
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		}
		if e.err == nil && e.cleanup != nil {
			if err := e.cleanup(ctx); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// BackendStatus is one backend as `ritam sandbox status` shows it.
type BackendStatus struct {
	Name string
	// Available, or Why not.
	Available bool
	Why       string
	Claims    []Capability
	// Verified are the capabilities a check verified here, at VerifiedAt.
	Verified   []Capability
	VerifiedAt time.Time
}

// Status describes every backend, strongest first, whether or not it is
// built into this ritam.
func (m *Manager) Status(ctx context.Context) []BackendStatus {
	out := make([]BackendStatus, 0, len(autoOrder))
	for _, name := range autoOrder {
		s := BackendStatus{Name: name}
		b, ok := m.backends[name]
		switch {
		case ok:
			s.Available, s.Why = b.Available(ctx)
			s.Claims = b.Claims()
		case platformOf[name] != "" && platformOf[name] != runtime.GOOS:
			s.Why = "only for " + platformOf[name]
		default:
			s.Why = "not built yet"
		}
		if ok && m.verified != nil {
			caps, at := m.verified.Verified(name)
			for _, c := range s.Claims {
				if caps[c] {
					s.Verified = append(s.Verified, c)
				}
			}
			s.VerifiedAt = at
		}
		out = append(out, s)
	}
	return out
}
