package verify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/sandbox"
)

// fakeBackend claims what it is told to, and runs commands through the
// none backend, keeping every profile it was given. With canned set it
// runs nothing and ends as canned says; with noTimeout it ignores the
// profile's timeout, as a backend that failed to apply it would.
type fakeBackend struct {
	name      string
	claims    []sandbox.Capability
	canned    *sandbox.ExitStatus
	noTimeout bool
	// locked says whether the writer lock is held, asked as each command
	// starts.
	locked func() bool

	mu       sync.Mutex
	profiles []sandbox.Profile
	unlocked int
}

func (b *fakeBackend) Name() string                             { return b.name }
func (b *fakeBackend) Available(context.Context) (bool, string) { return true, "" }
func (b *fakeBackend) Claims() []sandbox.Capability             { return b.claims }
func (b *fakeBackend) Prepare(ctx context.Context, p *sandbox.Profile) (func(context.Context) error, error) {
	return sandbox.None().Prepare(ctx, p)
}

func (b *fakeBackend) Start(ctx context.Context, p *sandbox.Profile, argv []string, stdio sandbox.Stdio) (sandbox.Process, error) {
	b.mu.Lock()
	b.profiles = append(b.profiles, *p)
	if b.locked != nil && !b.locked() {
		b.unlocked++
	}
	b.mu.Unlock()
	if b.canned != nil {
		return cannedProcess{*b.canned}, nil
	}
	q := *p
	if b.noTimeout {
		q.Limits.Timeout = 0
	}
	return sandbox.None().Start(ctx, &q, argv, stdio)
}

// started are the profiles the backend started commands with.
func (b *fakeBackend) started() []sandbox.Profile {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.profiles)
}

type cannedProcess struct{ st sandbox.ExitStatus }

func (c cannedProcess) Wait() (sandbox.ExitStatus, error) { return c.st, nil }
func (cannedProcess) Kill(string) error                   { return nil }
func (cannedProcess) Pid() int                            { return 1 }

// allCaps is every capability, as a backend that confines everything
// claims.
var allCaps = []sandbox.Capability{sandbox.CapWriteConfine, sandbox.CapReadConfine, sandbox.CapNetworkOff,
	sandbox.CapNetworkProxy, sandbox.CapRegistryConfine, sandbox.CapPersistenceConfine, sandbox.CapProcessTree,
	sandbox.CapLimits, sandbox.CapUIConfine, sandbox.CapEnvScrub}

// fakeWriters is the workspace's change monitor as the runner sees it: it
// counts the writer locks taken and given back.
type fakeWriters struct {
	mu     sync.Mutex
	begun  int
	ended  int
	scopes []ports.TurnScope
	err    error
}

func (w *fakeWriters) BeginTurn(_ context.Context, scope ports.TurnScope) (ports.ChangeTurn, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return nil, w.err
	}
	w.begun++
	w.scopes = append(w.scopes, scope)
	return &fakeTurn{w: w}, nil
}

// counts says how many locks were taken and given back.
func (w *fakeWriters) counts() (begun, ended int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.begun, w.ended
}

type fakeTurn struct {
	w    *fakeWriters
	once sync.Once
}

func (t *fakeTurn) End(context.Context) (*domain.ChangeSet, error) {
	t.once.Do(func() {
		t.w.mu.Lock()
		t.w.ended++
		t.w.mu.Unlock()
	})
	return nil, nil
}

// fakeArtifacts keeps the artifacts recorded.
type fakeArtifacts struct {
	mu   sync.Mutex
	list []*domain.Artifact
}

func (a *fakeArtifacts) Create(_ context.Context, art *domain.Artifact) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.list = append(a.list, art.Clone())
	return nil
}

func (a *fakeArtifacts) Get(context.Context, domain.ArtifactID) (*domain.Artifact, error) {
	return nil, errors.New("not kept")
}

func (a *fakeArtifacts) ListByTask(context.Context, domain.TaskID) ([]*domain.Artifact, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.list), nil
}

// harness is a workspace, a runner's options over it, and the fakes they
// use: commands by name (or why each is refused), a backend that claims
// to confine (the default for sandbox: required), the writer lock and the
// artifacts.
type harness struct {
	t        *testing.T
	base     string
	root     string
	guarded  sandbox.Guarded
	commands map[string]config.VerifyCommand
	refused  map[string]error
	backend  *fakeBackend
	writers  *fakeWriters
	arts     *fakeArtifacts
	opts     Options
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	base := t.TempDir()
	if real, err := filepath.EvalSymlinks(base); err == nil {
		base = real
	}
	root := filepath.Join(base, "ws")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, base: base, root: root,
		guarded:  sandbox.Guarded{UserHome: filepath.Join(base, "home"), AppHome: filepath.Join(base, "home", "AppData", "Local", "ritam")},
		commands: map[string]config.VerifyCommand{}, refused: map[string]error{},
		backend: &fakeBackend{name: "confining", claims: allCaps},
		writers: &fakeWriters{}, arts: &fakeArtifacts{}}
	h.backend.locked = func() bool { begun, ended := h.writers.counts(); return begun == ended+1 }
	h.opts = Options{Root: root, Commands: h.lookup, Isolation: "workspace", Network: "off",
		Protect: []string{"**/*_test.go", "**/testdata/**"}, SummaryBytes: 6 << 10,
		Sandbox: h.manager(sandbox.Config{Backend: "confining"}, h.backend, sandbox.None()),
		Writers: h.writers, Artifacts: h.arts}
	return h
}

// manager is a sandbox manager over backends, with the harness's guarded
// folders.
func (h *harness) manager(c sandbox.Config, backends ...sandbox.Backend) *sandbox.Manager {
	c.Guarded = h.guarded
	return sandbox.NewManager(c, nil, nil, backends...)
}

func (h *harness) lookup(name string) (config.VerifyCommand, string, error) {
	if err := h.refused[name]; err != nil {
		return config.VerifyCommand{}, "", err
	}
	cmd, ok := h.commands[name]
	if !ok {
		return config.VerifyCommand{}, "", fmt.Errorf("no verification command is called %q", name)
	}
	return cmd, "fp-" + name, nil
}

func (h *harness) add(cmds ...config.VerifyCommand) {
	for _, c := range cmds {
		h.commands[c.Name] = c
	}
}

func (h *harness) runner() *Runner {
	h.t.Helper()
	r, err := New(h.opts)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

// run runs the command name as run n of TASK-001.
func (h *harness) run(r *Runner, name string, n int) *domain.VerificationRun {
	h.t.Helper()
	return h.runCtx(context.Background(), r, name, n)
}

func (h *harness) runCtx(ctx context.Context, r *Runner, name string, n int) *domain.VerificationRun {
	h.t.Helper()
	run, err := r.Run(ctx, ports.VerifyRequest{ID: domain.FormatVerificationRunID(n), Task: "TASK-001", Name: name,
		ChangeSet: "CS-007", Hash: "sha256:abc"})
	if err != nil {
		h.t.Fatalf("%s: %v", name, err)
	}
	return run
}

// released checks that every writer lock taken was given back, and that
// want were taken.
func (h *harness) released(want int) {
	h.t.Helper()
	if begun, ended := h.writers.counts(); begun != want || ended != want {
		h.t.Errorf("writer locks: %d taken and %d given back, want %d of each", begun, ended, want)
	}
}

// logOf is the run's log file's text.
func logOf(t *testing.T, run *domain.VerificationRun) string {
	t.Helper()
	data, err := os.ReadFile(run.Log)
	if err != nil {
		t.Fatalf("the log of %s: %v", run.ID, err)
	}
	return string(data)
}

// helperCmd is a verification command that runs this test binary as a
// script of steps (see helper).
func helperCmd(t *testing.T, name string, steps ...string) config.VerifyCommand {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate the test binary: %v", err)
	}
	return config.VerifyCommand{Name: name, Run: append([]string{exe, helperArg}, steps...)}
}

func hasNote(run *domain.VerificationRun, part string) bool {
	return slices.ContainsFunc(run.Notes, func(n string) bool { return strings.Contains(n, part) })
}

// TestRunnerPassFail: a scripted command that exits 0 passes and one that
// exits 1 fails, each with its log written and recorded, its summary, the
// backend it ran in and the writer lock taken and given back; a command
// that must have a sandbox runs in the one that confines, under the
// profile verification needs.
func TestRunnerPassFail(t *testing.T) {
	h := newHarness(t)
	h.add(helperCmd(t, "unit", "out=all good"))
	lint := helperCmd(t, "lint", "out=--- checking", "err=it broke", "exit=1")
	lint.Sandbox = config.VerifySandboxOff
	h.add(lint)
	r := h.runner()

	pass := h.run(r, "unit", 1)
	if pass.Status != domain.VerificationPassed || pass.ExitCode != 0 || pass.Backend != "confining" || pass.Attempts != 1 ||
		pass.Flaky || pass.Reason != "" {
		t.Errorf("passed in the confining backend: %+v", pass)
	}
	if pass.Fingerprint != "fp-unit" || !slices.Equal(pass.Argv, h.commands["unit"].Run) || pass.TaskID != "TASK-001" ||
		pass.ChangeSet != "CS-007" || pass.Hash != "sha256:abc" || pass.Isolation != "workspace" {
		t.Errorf("the run records what it ran: %+v", pass)
	}
	if pass.StartedAt.IsZero() || pass.EndedAt.Before(pass.StartedAt) {
		t.Errorf("start and end: %v %v", pass.StartedAt, pass.EndedAt)
	}
	wantLog := filepath.Join(h.root, brand.HiddenDir(), "artifacts", "TASK-001", "VR-001.log")
	if pass.Log != wantLog || !strings.Contains(logOf(t, pass), "all good") || pass.LogCut {
		t.Errorf("the log at %s holds the output: %s", wantLog, pass.Log)
	}
	if !strings.HasPrefix(pass.Summary, "unit passed on CS-007 (VR-001)") || !strings.Contains(pass.Summary, "all good") {
		t.Errorf("summary:\n%s", pass.Summary)
	}
	arts, _ := h.arts.ListByTask(context.Background(), "TASK-001")
	if len(arts) != 1 || arts[0].Type != domain.ArtifactLog || arts[0].Location != wantLog || arts[0].TaskID != "TASK-001" {
		t.Errorf("the log is recorded as a LOG artifact: %+v", arts)
	}
	h.released(1)
	if s := h.writers.scopes[0]; s.Task != "TASK-001" || s.Agent != domain.OrchestratorID || !s.Writes {
		t.Errorf("the lock is taken as ritam's own writing turn: %+v", s)
	}

	profiles := h.backend.started()
	if len(profiles) != 1 {
		t.Fatalf("one command started in the confining backend: %d", len(profiles))
	}
	p := profiles[0]
	sbx := filepath.Join(h.root, brand.HiddenDir(), "sbx", "TASK-001", "_verify-unit")
	build := filepath.Join(h.root, "build", "verify", "unit")
	if p.Purpose != sandbox.PurposeVerification || p.Network != sandbox.NetworkOff || p.WorkDir != h.root ||
		p.Workspace != h.root || !slices.Equal(p.WriteRoots, []string{build, sbx}) || !slices.Equal(p.ReadRoots, []string{h.root}) ||
		p.TempDir != filepath.Join(sbx, "tmp") || p.HomeDir != filepath.Join(sbx, "home") ||
		p.Limits.Timeout != config.DefaultVerifyTimeout || p.AgentID != string(domain.OrchestratorID) || p.TaskID != "TASK-001" {
		t.Errorf("the profile: %+v", p)
	}
	if !slices.Contains(p.Env, brand.Title()+"_SANDBOX=1") || !slices.Contains(p.Env, "TEMP="+p.TempDir) {
		t.Errorf("the environment is the sandbox's: %v", p.Env)
	}
	for _, d := range []string{build, sbx} {
		if info, err := os.Stat(d); err != nil || !info.IsDir() {
			t.Errorf("%s is made: %v", d, err)
		}
	}

	fail := h.run(r, "lint", 2)
	if fail.Status != domain.VerificationFailed || fail.ExitCode != 1 || fail.Backend != sandbox.BackendNone || fail.Attempts != 1 {
		t.Errorf("failed, unconfined: %+v", fail)
	}
	if !hasNote(fail, "sandbox: off") || !strings.HasPrefix(fail.Summary, "lint failed on CS-007 (VR-002): exit code 1") ||
		!strings.Contains(fail.Summary, "it broke") {
		t.Errorf("the failure says why, and that it ran unconfined:\n%s\n%v", fail.Summary, fail.Notes)
	}
	if log := logOf(t, fail); !strings.Contains(log, "it broke") || !strings.Contains(log, "--- checking") ||
		!strings.Contains(log, "attempt 1 of 1") {
		t.Errorf("both streams are logged:\n%s", log)
	}
	h.released(2)

	prefer := helperCmd(t, "prefer")
	prefer.Sandbox = config.VerifySandboxPreferred
	h.add(prefer)
	if run := h.run(r, "prefer", 3); run.Status != domain.VerificationPassed || run.Backend != "confining" || len(run.Notes) != 0 {
		t.Errorf("preferred runs in the sandbox when there is one: %+v", run)
	}
	h.backend.mu.Lock()
	unlocked := h.backend.unlocked
	h.backend.mu.Unlock()
	if unlocked != 0 {
		t.Errorf("%d commands started without the writer lock", unlocked)
	}
}

// TestRunnerRequiredSandboxMissingIsError: with no backend that confines
// writes, or one whose capabilities were not verified here, a command that
// requires the sandbox is not run at all: an error, never a pass, with no
// writer lock taken. One that only prefers the sandbox runs unconfined and
// says so; one that needs no network but whose backend cannot enforce it,
// where the settings ask for that, is not run either.
func TestRunnerRequiredSandboxMissingIsError(t *testing.T) {
	h := newHarness(t)
	ran, ranToo := filepath.Join(h.base, "ran"), filepath.Join(h.base, "ran-too")
	h.add(helperCmd(t, "unit", "write="+ran+"=yes"))
	preferred := helperCmd(t, "lint", "write="+ranToo+"=yes")
	preferred.Sandbox = config.VerifySandboxPreferred
	h.add(preferred)
	h.opts.Sandbox = h.manager(sandbox.Config{Backend: sandbox.Auto, RequireVerified: true}, sandbox.Builtin()...)
	r := h.runner()

	run := h.run(r, "unit", 1)
	if run.Status != domain.VerificationError || !strings.HasPrefix(run.Reason, "no sandbox available for verification") ||
		run.Backend != "" || run.Attempts != 0 || run.Log != "" {
		t.Errorf("not run, an error: %+v", run)
	}
	if !strings.HasPrefix(run.Summary, "unit could not be verified on CS-007 (VR-001): no sandbox available") {
		t.Errorf("summary: %s", run.Summary)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the command ran")
	}
	h.released(0)

	run = h.run(r, "lint", 2)
	if run.Status != domain.VerificationPassed || run.Backend != sandbox.BackendNone || !hasNote(run, "ran unconfined") {
		t.Errorf("preferred runs unconfined and says so: %+v", run)
	}
	if _, err := os.Stat(ranToo); err != nil {
		t.Errorf("the preferred command ran: %v", err)
	}

	noNet := newHarness(t)
	weak := &fakeBackend{name: "weak", claims: []sandbox.Capability{sandbox.CapWriteConfine, sandbox.CapProcessTree, sandbox.CapEnvScrub}}
	noNet.opts.Sandbox = noNet.manager(sandbox.Config{Backend: "weak"}, weak, sandbox.None())
	noNet.add(helperCmd(t, "unit"))
	if run := noNet.run(noNet.runner(), "unit", 1); run.Status != domain.VerificationPassed {
		t.Errorf("a backend that confines writes serves when network isolation is not required: %+v", run)
	}
	noNet.opts.RequireNetworkIsolation = true
	if run := noNet.run(noNet.runner(), "unit", 2); run.Status != domain.VerificationError ||
		!strings.Contains(run.Reason, "network-off") || len(weak.started()) != 1 {
		t.Errorf("with network isolation required, it is not run there: %+v", run)
	}

	// Without verification asked for, the none backend alone still serves
	// no required command: it does not confine writes.
	noneOnly := newHarness(t)
	noneOnly.opts.Sandbox = noneOnly.manager(sandbox.Config{Backend: sandbox.Auto}, sandbox.None())
	noneOnly.add(helperCmd(t, "unit", "write="+ran+"=yes"))
	if run := noneOnly.run(noneOnly.runner(), "unit", 1); run.Status != domain.VerificationError ||
		!strings.HasPrefix(run.Reason, "no sandbox available for verification") {
		t.Errorf("the none backend is no sandbox: %+v", run)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the command ran")
	}
}

// TestRunnerReadsJUnitReports: the report files a run leaves inside the
// workspace are read after it, and a failure there fails a run that exited
// 0; a run that leaves none is an error, and a glob that leaves the root
// runs nothing.
func TestRunnerReadsJUnitReports(t *testing.T) {
	h := newHarness(t)
	report := filepath.Join(h.root, "build", "verify", "junit", "report.xml")
	junit := helperCmd(t, "junit", "write="+report+`=<testsuite><testcase name="a"/><testcase name="b" classname="pkg">`+
		`<failure message="wrong">want 1</failure></testcase><testcase name="c"><skipped/></testcase></testsuite>`)
	junit.Parse = "junit:build/verify/junit/*.xml"
	none := helperCmd(t, "nojunit")
	none.Parse = "junit:build/verify/nojunit/*.xml"
	outside := helperCmd(t, "outside")
	outside.Parse = "junit:../elsewhere/*.xml"
	h.add(junit, none, outside)
	r := h.runner()
	run := h.run(r, "junit", 1)
	if run.Status != domain.VerificationFailed || run.Passed != 1 || run.Failed != 1 || run.Skipped != 1 ||
		len(run.Failures) != 1 || run.Failures[0].Name != "b" || !strings.Contains(run.Failures[0].Output, "want 1") {
		t.Errorf("the report's failure fails the run: %+v", run)
	}
	if run := h.run(r, "nojunit", 2); run.Status != domain.VerificationError ||
		!strings.Contains(run.Reason, "no report file matched junit:build/verify/nojunit/*.xml") {
		t.Errorf("no report is an error: %+v", run)
	}
	if run := h.run(r, "outside", 3); run.Status != domain.VerificationError || run.Attempts != 0 {
		t.Errorf("a glob outside the root runs nothing: %+v", run)
	}
	h.released(2)
}

// TestRunnerRetryFlaky: a command that fails and then passes on a retry
// passed, and is flaky; one that keeps failing is tried retries+1 times
// and fails; a pass needs no retry, and a command that cannot start is not
// retried.
func TestRunnerRetryFlaky(t *testing.T) {
	h := newHarness(t)
	counter := filepath.Join(h.base, "count")
	flaky := helperCmd(t, "flaky", "flaky="+counter+"=1")
	flaky.Retries = 2
	always := helperCmd(t, "always", "exit=1")
	always.Retries = 2
	once := helperCmd(t, "once", "exit=1")
	fine := helperCmd(t, "fine")
	fine.Retries = 3
	missing := config.VerifyCommand{Name: "missing", Run: []string{filepath.Join(h.base, "no-such-program")}, Retries: 2}
	h.add(flaky, always, once, fine, missing)
	r := h.runner()

	run := h.run(r, "flaky", 1)
	if run.Status != domain.VerificationPassed || !run.Flaky || run.Attempts != 2 || !hasNote(run, "flaky") {
		t.Errorf("a pass on the retry is flaky: %+v", run)
	}
	if !strings.Contains(run.Summary, "2 attempts; flaky") {
		t.Errorf("the summary says so: %s", run.Summary)
	}
	if log := logOf(t, run); !strings.Contains(log, "attempt 1 of 3") || !strings.Contains(log, "failing run 1") ||
		!strings.Contains(log, "attempt 2 of 3") || !strings.Contains(log, "passing run 2") || strings.Contains(log, "attempt 3") {
		t.Errorf("both attempts are logged, and no third:\n%s", log)
	}
	if run := h.run(r, "always", 2); run.Status != domain.VerificationFailed || run.Attempts != 3 || run.Flaky {
		t.Errorf("tried three times, failed: %+v", run)
	}
	if run := h.run(r, "once", 3); run.Status != domain.VerificationFailed || run.Attempts != 1 {
		t.Errorf("no retries, one attempt: %+v", run)
	}
	if run := h.run(r, "fine", 4); run.Status != domain.VerificationPassed || run.Attempts != 1 || run.Flaky {
		t.Errorf("a pass needs no retry: %+v", run)
	}
	if run := h.run(r, "missing", 5); run.Status != domain.VerificationError || run.Attempts != 1 ||
		!strings.Contains(run.Reason, "could not be started") {
		t.Errorf("a program that cannot start is an error, not retried: %+v", run)
	}
	h.released(5)
}

// waitForFile waits until path exists.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestRunnerTimeoutAndCancel: a command past its timeout ends as timeout,
// one cancelled by Cancel or by its context as cancelled, and each gives
// the writer lock back.
func TestRunnerTimeoutAndCancel(t *testing.T) {
	h := newHarness(t)
	slow := helperCmd(t, "slow", "out=started", "sleep=30s")
	slow.Timeout = 500 * time.Millisecond
	started := filepath.Join(h.base, "started")
	hang := helperCmd(t, "hang", "write="+started+"=1", "sleep=30s")
	hang.Retries = 2
	h.add(slow, hang)
	r := h.runner()

	begin := time.Now()
	run := h.run(r, "slow", 1)
	if run.Status != domain.VerificationTimeout || !strings.Contains(run.Reason, "timeout of 500ms") || run.Attempts != 1 {
		t.Errorf("timed out: %+v", run)
	}
	if took := time.Since(begin); took > 20*time.Second {
		t.Errorf("the timeout ended it: it took %s", took)
	}
	h.released(1)

	done := make(chan *domain.VerificationRun, 1)
	go func() { done <- h.run(r, "hang", 2) }()
	waitForFile(t, started)
	r.Cancel("VR-002")
	r.Cancel("VR-999")
	if run := <-done; run.Status != domain.VerificationCancelled || run.Attempts != 1 {
		t.Errorf("cancelled, and not retried: %+v", run)
	}
	h.released(2)

	_ = os.Remove(started)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- h.runCtx(ctx, r, "hang", 3) }()
	waitForFile(t, started)
	cancel()
	if run := <-done; run.Status != domain.VerificationCancelled {
		t.Errorf("its context's end cancels it: %+v", run)
	}
	h.released(3)
	r.mu.Lock()
	left := len(r.running)
	r.mu.Unlock()
	if left != 0 {
		t.Errorf("%d runs are still tracked", left)
	}
}

// TestRunnerEndsWhatTheBackendDidNot: a backend that let a command run
// past its timeout has it ended by the runner, as a timeout; a limit, or
// any other kill, is an error, never a pass.
func TestRunnerEndsWhatTheBackendDidNot(t *testing.T) {
	defer func(d time.Duration) { timeoutGrace = d }(timeoutGrace)
	timeoutGrace = 200 * time.Millisecond
	h := newHarness(t)
	h.backend.noTimeout = true
	slow := helperCmd(t, "slow", "sleep=30s")
	slow.Timeout = 300 * time.Millisecond
	h.add(slow, helperCmd(t, "limited"))
	r := h.runner()
	begin := time.Now()
	if run := h.run(r, "slow", 1); run.Status != domain.VerificationTimeout || time.Since(begin) > 20*time.Second {
		t.Errorf("ended by the runner as a timeout: %+v after %s", run, time.Since(begin))
	}
	for i, tc := range []struct {
		killed string
		status domain.VerificationStatus
		reason string
	}{
		{"limit:memory", domain.VerificationError, "the sandbox's memory limit ended it"},
		{sandbox.KilledTimeout, domain.VerificationTimeout, "timeout"},
		{sandbox.KilledCancel, domain.VerificationCancelled, "cancelled"},
		{"something", domain.VerificationError, "it was ended: something"},
	} {
		h.backend.canned = &sandbox.ExitStatus{Killed: tc.killed}
		if run := h.run(r, "limited", 2+i); run.Status != tc.status || !strings.Contains(run.Reason, tc.reason) {
			t.Errorf("killed %q: %+v", tc.killed, run)
		}
	}
}

// TestRunnerRefusesHeldCommands: a command its source refuses (held for
// approval, changed since it was approved) or does not know is not run:
// an error with the source's reason, before any lock, folder or sandbox.
func TestRunnerRefusesHeldCommands(t *testing.T) {
	h := newHarness(t)
	h.add(helperCmd(t, "lint"))
	h.refused["lint"] = errors.New("the verification command lint does not run: waits for your approval on this machine " +
		"(:verify approve lint)")
	r := h.runner()
	for i, name := range []string{"lint", "nothing"} {
		run := h.run(r, name, i+1)
		if run.Status != domain.VerificationError || run.Attempts != 0 || run.Log != "" || run.Fingerprint != "" {
			t.Errorf("%s is refused before anything runs: %+v", name, run)
		}
		if name == "lint" && !strings.Contains(run.Reason, "waits for your approval") {
			t.Errorf("the source's reason is kept: %q", run.Reason)
		}
	}
	if len(h.backend.started()) != 0 {
		t.Error("a refused command was started")
	}
	if _, err := os.Stat(filepath.Join(h.root, "build")); err == nil {
		t.Error("a refused command had its folders made")
	}
	h.released(0)
}

// TestRunnerEnvironment: the command's env is set on top of the sandbox's
// environment, but a name that looks like a secret never reaches it, nor
// does one from ritam's own environment, and a name the sandbox points at
// its own folders keeps the sandbox's value; each is noted.
func TestRunnerEnvironment(t *testing.T) {
	h := newHarness(t)
	t.Setenv("MY_API_TOKEN", "from-the-parent")
	t.Setenv("VERIFY_TEST_PARENT_ONLY", "not-listed")
	cmd := helperCmd(t, "env", "env=MY_SETTING", "env=GITHUB_TOKEN", "env=TEMP", "env=MY_API_TOKEN",
		"env=VERIFY_TEST_PARENT_ONLY", "env=PATH")
	cmd.Env = map[string]string{"MY_SETTING": "on", "GITHUB_TOKEN": "not-a-real-value", "TEMP": filepath.Join(h.base, "elsewhere")}
	h.add(cmd)
	run := h.run(h.runner(), "env", 1)
	if run.Status != domain.VerificationPassed {
		t.Fatalf("ran: %+v", run)
	}
	log := logOf(t, run)
	temp := filepath.Join(h.root, brand.HiddenDir(), "sbx", "TASK-001", "_verify-env", "tmp")
	for _, want := range []string{"MY_SETTING=on", "GITHUB_TOKEN is unset", "TEMP=" + temp, "MY_API_TOKEN is unset",
		"VERIFY_TEST_PARENT_ONLY is unset", "PATH="} {
		if !strings.Contains(log, want) {
			t.Errorf("%q not in the output:\n%s", want, log)
		}
	}
	if strings.Contains(log, "not-a-real-value") || strings.Contains(log, "elsewhere") {
		t.Errorf("a refused value reached the command:\n%s", log)
	}
	if !hasNote(run, "env GITHUB_TOKEN was not set") || !hasNote(run, "env TEMP keeps the sandbox's own value") ||
		hasNote(run, "MY_SETTING") {
		t.Errorf("notes: %v", run.Notes)
	}
}

// writeEvents writes go test events to a file in dir and returns its path.
func writeEvents(t *testing.T, dir, name string, events ...string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(strings.Join(events, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRunnerExitCodeAgainstCounts: a run that exits 0 but whose results
// hold a failure failed; one whose results all passed but that exited 1
// failed; one that exits 0 with a parser that read no result is an error;
// only a run that exits 0 with results that all passed passes.
func TestRunnerExitCodeAgainstCounts(t *testing.T) {
	h := newHarness(t)
	pass := `{"Action":"pass","Package":"p","Test":"TestA"}`
	fail := `{"Action":"fail","Package":"p","Test":"TestB"}`
	mixed := writeEvents(t, h.base, "mixed.json", pass, fail)
	clean := writeEvents(t, h.base, "clean.json", pass, `{"Action":"pass","Package":"p"}`)
	for _, c := range []struct {
		name  string
		steps []string
		parse string
	}{
		{"zero-with-failure", []string{"cat=" + mixed}, "go-test-json"},
		{"one-with-passes", []string{"cat=" + clean, "exit=1"}, "go-test-json"},
		{"zero-with-nothing", []string{"out=hello"}, "go-test-json"},
		{"zero-with-passes", []string{"cat=" + clean}, "go-test-json"},
		{"tap-not-ok", []string{"out=1..1", "out=not ok 1 - broken"}, "tap"},
		{"tap-ok", []string{"out=1..1", "out=ok 1 - fine"}, "tap"},
		{"no-parser-zero", []string{"out=--- FAIL: looks bad but is only text"}, ""},
	} {
		cmd := helperCmd(t, c.name, c.steps...)
		cmd.Parse = c.parse
		h.add(cmd)
	}
	r := h.runner()
	for i, tc := range []struct {
		name   string
		status domain.VerificationStatus
		reason string
	}{
		{"zero-with-failure", domain.VerificationFailed, "exited 0, but its results hold 1 failed test"},
		{"one-with-passes", domain.VerificationFailed, ""},
		{"zero-with-nothing", domain.VerificationError, "held no test result"},
		{"zero-with-passes", domain.VerificationPassed, ""},
		{"tap-not-ok", domain.VerificationFailed, "results hold 1 failed"},
		{"tap-ok", domain.VerificationPassed, ""},
		{"no-parser-zero", domain.VerificationPassed, ""},
	} {
		run := h.run(r, tc.name, i+1)
		if run.Status != tc.status || run.Reason != tc.reason && !strings.Contains(run.Reason, tc.reason) ||
			tc.reason == "" && run.Reason != "" {
			t.Errorf("%s: %s %q, want %s %q", tc.name, run.Status, run.Reason, tc.status, tc.reason)
		}
	}
	if run := h.run(r, "one-with-passes", 20); run.ExitCode != 1 || run.Passed != 1 || run.Failed != 0 ||
		!strings.Contains(run.Summary, "exit code 1; 1 passed, 0 failed, 0 skipped") {
		t.Errorf("the exit code and the counts are both kept: %+v", run)
	}
	if run := h.run(r, "zero-with-failure", 21); run.Passed != 1 || run.Failed != 1 || len(run.Failures) != 1 ||
		run.Failures[0].Name != "TestB" || !strings.Contains(run.Summary, "--- FAIL: TestB (p)") {
		t.Errorf("the failure is named: %+v", run)
	}
}

// TestRunnerLogAndSummaryCaps: the log stops at its limit and says so, the
// summary stays within its cap with the output's end kept, and terminal
// escape codes never reach it.
func TestRunnerLogAndSummaryCaps(t *testing.T) {
	h := newHarness(t)
	h.opts.MaxLogBytes, h.opts.SummaryBytes = 8<<10, 1500
	h.add(helperCmd(t, "noisy", "red=ERROR something broke", "lines=3000", "out=the very end", "exit=1"))
	run := h.run(h.runner(), "noisy", 1)
	if run.Status != domain.VerificationFailed || !run.LogCut || !hasNote(run, "the log was cut at its limit of 8192 bytes") {
		t.Errorf("the log was cut, and the run says so: %+v", run)
	}
	info, err := os.Stat(run.Log)
	if err != nil || info.Size() > 8<<10 {
		t.Errorf("the log is within its limit: %v, %v", info.Size(), err)
	}
	if log := logOf(t, run); !strings.Contains(log, "left out of this log") || strings.Contains(log, "\nthe very end") ||
		!strings.Contains(log, "of a build\n=== ritam: the output past 7680 bytes") {
		t.Errorf("the log says where it was cut, and holds nothing after:\n%s", log[max(len(log)-600, 0):])
	}
	if len(run.Summary) > 1500 || !strings.HasSuffix(run.Summary, "the very end") ||
		!strings.Contains(run.Summary, "ERROR something broke") || strings.Contains(run.Summary, "\x1b") {
		t.Errorf("the summary is capped, ends with the output's end, has no escape codes (%d bytes):\n%s",
			len(run.Summary), run.Summary)
	}
}

// TestCondenseKeepsFailuresAndTail: a summary with failed tests names the
// first ten, with the start of each one's output, counts the rest, and
// ends with the last lines of the output; a cap keeps its start and its
// end; escape codes are taken out. Without failures the whole output,
// condensed, is shown instead.
func TestCondenseKeepsFailuresAndTail(t *testing.T) {
	run := &domain.VerificationRun{ID: "VR-012", Name: "unit", ChangeSet: "CS-007", Status: domain.VerificationFailed,
		ExitCode: 1, Passed: 10, Failed: 12, Attempts: 1}
	for i := range 12 {
		var out strings.Builder
		for l := range 50 {
			fmt.Fprintf(&out, "\x1b[31m    x_test.go:%d: test %d line %d\x1b[0m\n", l, i, l)
		}
		run.Failures = append(run.Failures, domain.TestFailure{Name: fmt.Sprintf("Test%02d", i), Package: "ritam/x", Output: out.String()})
	}
	tail := "ok  \tritam/y\t0.1s\nFAIL\tritam/x\t0.2s"
	got := summarize(run, output{full: "the whole output", tail: tail}, 64<<10)
	if !strings.HasPrefix(got, "unit failed on CS-007 (VR-012): exit code 1; 10 passed, 12 failed, 0 skipped\n") {
		t.Errorf("headline:\n%s", got)
	}
	for i := range 10 {
		if !strings.Contains(got, fmt.Sprintf("--- FAIL: Test%02d (ritam/x)", i)) || !strings.Contains(got, fmt.Sprintf("test %d line 29", i)) ||
			strings.Contains(got, fmt.Sprintf("test %d line 30\n", i)) {
			t.Errorf("failure %d with its first 30 lines", i)
		}
	}
	if strings.Contains(got, "Test10") || !strings.Contains(got, "(and 2 more failed test(s))") ||
		!strings.HasSuffix(got, tail) || strings.Contains(got, "the whole output") || strings.Contains(got, "\x1b") {
		t.Errorf("the rest counted, the tail last, no escape codes:\n%s", got)
	}
	capped := summarize(run, output{tail: tail}, 800)
	if len(capped) > 800 || !strings.HasPrefix(capped, "unit failed on CS-007") || !strings.HasSuffix(capped, "FAIL\tritam/x\t0.2s") {
		t.Errorf("capped, the start and the end are kept (%d bytes):\n%s", len(capped), capped)
	}
	run.Failures, run.Failed = nil, 0
	if got := summarize(run, output{full: "the whole output", tail: "only the tail"}, 6<<10); !strings.HasSuffix(got, "the whole output") ||
		strings.Contains(got, "only the tail") {
		t.Errorf("without failures the whole output is condensed:\n%s", got)
	}
}

// TestRunnerLaneRunsInTheWorkspace: there are no lanes yet, so a run asked
// for in a lane runs in the workspace, under the writer lock, and says so;
// auto chooses the workspace without a word, and an isolation ritam does
// not know runs nothing.
func TestRunnerLaneRunsInTheWorkspace(t *testing.T) {
	h := newHarness(t)
	h.add(helperCmd(t, "unit"))
	h.opts.Isolation = "lane"
	run := h.run(h.runner(), "unit", 1)
	if run.Status != domain.VerificationPassed || run.Isolation != "workspace" || !hasNote(run, "there are no lanes yet") {
		t.Errorf("ran in the workspace and says so: %+v", run)
	}
	if p := h.backend.started(); len(p) != 1 || p[0].WorkDir != h.root {
		t.Errorf("it started in the workspace: %+v", p)
	}
	h.released(1)
	h.opts.Isolation = "auto"
	if run := h.run(h.runner(), "unit", 2); run.Isolation != "workspace" || len(run.Notes) != 0 {
		t.Errorf("auto is the workspace, unremarked: %+v", run)
	}
	h.opts.Isolation = "elsewhere"
	if run := h.run(h.runner(), "unit", 3); run.Status != domain.VerificationError || run.Attempts != 0 {
		t.Errorf("an unknown isolation runs nothing: %+v", run)
	}
}

// TestRunnerRefusesProxyAndWholeRootWrites: network proxy needs an egress
// proxy that is not built, so nothing runs rather than run with the
// network open; a write root that is the whole workspace, or ritam's own
// folder, or outside the root, runs nothing either. A folder it may write
// is made and is a write root.
func TestRunnerRefusesProxyAndWholeRootWrites(t *testing.T) {
	h := newHarness(t)
	h.add(helperCmd(t, "unit"))
	h.opts.Network = "proxy"
	run := h.run(h.runner(), "unit", 1)
	if run.Status != domain.VerificationError || !strings.Contains(run.Reason, "egress proxy") || run.Attempts != 0 {
		t.Errorf("proxy is refused: %+v", run)
	}
	h.opts.Network = "on"
	if run := h.run(h.runner(), "unit", 2); run.Status != domain.VerificationError || run.Attempts != 0 {
		t.Errorf("a network ritam does not know is refused: %+v", run)
	}
	h.opts.Network = "off"
	r := h.runner()
	for i, w := range []string{".", "./", "a/..", brand.HiddenDir(), brand.HiddenDir() + "/out", "../outside", "*"} {
		cmd := helperCmd(t, "unit")
		cmd.Writes = []string{"coverage", w}
		h.add(cmd)
		if run := h.run(r, "unit", 10+i); run.Status != domain.VerificationError || !strings.HasPrefix(run.Reason, "writes:") ||
			run.Attempts != 0 {
			t.Errorf("writes %q is refused: %+v", w, run)
		}
	}
	if len(h.backend.started()) != 0 {
		t.Error("a refused command was started")
	}
	h.released(0)

	cmd := helperCmd(t, "unit")
	cmd.Writes = []string{"coverage", `reports\unit`}
	h.add(cmd)
	run = h.run(r, "unit", 30)
	p := h.backend.started()
	if run.Status != domain.VerificationPassed || len(p) != 1 ||
		!slices.Contains(p[0].WriteRoots, filepath.Join(h.root, "coverage")) || !slices.Contains(p[0].WriteRoots, filepath.Join(h.root, "reports", "unit")) {
		t.Errorf("its write folders are write roots: %+v %+v", run, p)
	}
	if info, err := os.Stat(filepath.Join(h.root, "reports", "unit")); err != nil || !info.IsDir() {
		t.Errorf("its write folder is made: %v", err)
	}

	cmd.Workdir = "missing"
	h.add(cmd)
	if run := h.run(r, "unit", 31); run.Status != domain.VerificationError || !strings.Contains(run.Reason, "working folder") ||
		run.Attempts != 0 {
		t.Errorf("a missing working folder runs nothing: %+v", run)
	}
	cmd.Workdir = "../outside"
	h.add(cmd)
	if run := h.run(r, "unit", 32); run.Status != domain.VerificationError || !strings.HasPrefix(run.Reason, "workdir:") {
		t.Errorf("a working folder outside the root runs nothing: %+v", run)
	}
	h.released(2)
}

// TestRunnerKeepsProtectedFilesReadOnly: a file verify.protect names in a
// folder the command may write is kept read-only in its profile, and a
// write root too large to search runs nothing.
func TestRunnerKeepsProtectedFilesReadOnly(t *testing.T) {
	h := newHarness(t)
	out := filepath.Join(h.root, "out")
	if err := os.MkdirAll(filepath.Join(out, "testdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"a_test.go", "b.go", filepath.Join("testdata", "in.txt")} {
		if err := os.WriteFile(filepath.Join(out, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := helperCmd(t, "unit")
	cmd.Writes = []string{"out"}
	h.add(cmd)
	r := h.runner()
	if run := h.run(r, "unit", 1); run.Status != domain.VerificationPassed {
		t.Fatalf("ran: %+v", run)
	}
	want := []string{filepath.Join(out, "a_test.go"), filepath.Join(out, "testdata", "in.txt")}
	if p := h.backend.started(); len(p) != 1 || !slices.Equal(p[0].DenyWrite, want) {
		t.Errorf("the protected files are kept read-only: %+v", p)
	}
	defer func(n int) { maxProtectWalk = n }(maxProtectWalk)
	maxProtectWalk = 3
	if run := h.run(r, "unit", 2); run.Status != domain.VerificationError || !strings.Contains(run.Reason, "too many") {
		t.Errorf("too many entries to search runs nothing: %+v", run)
	}
}

// TestRunnerPanicGivesTheLockBack: should anything in a run panic, the run
// ends as an error and the writer lock and the log are given back.
func TestRunnerPanicGivesTheLockBack(t *testing.T) {
	h := newHarness(t)
	h.add(helperCmd(t, "unit", "out=fine"))
	r := h.runner()
	afterRun = func() { panic("the parser broke") }
	defer func() { afterRun = nil }()
	run := h.run(r, "unit", 1)
	if run.Status != domain.VerificationError || !strings.Contains(run.Reason, "the parser broke") {
		t.Errorf("a panic is an error: %+v", run)
	}
	h.released(1)
	if err := os.Remove(run.Log); err != nil {
		t.Errorf("the log was closed: %v", err)
	}
	afterRun = nil
	if run := h.run(r, "unit", 2); run.Status != domain.VerificationPassed {
		t.Errorf("the runner goes on: %+v", run)
	}
}

// TestRunnerRequests: a request with no task, a task that cannot name a
// folder, an id not in the VR-n form or one already running is refused;
// a log already at the run's path is never written through.
func TestRunnerRequests(t *testing.T) {
	h := newHarness(t)
	started := filepath.Join(h.base, "started")
	h.add(helperCmd(t, "hang", "write="+started+"=1", "sleep=30s"), helperCmd(t, "unit"))
	r := h.runner()
	ctx := context.Background()
	for _, req := range []ports.VerifyRequest{
		{ID: "VR-001", Name: "unit"},
		{ID: "VR-001", Task: "../TASK", Name: "unit"},
		{ID: "12", Task: "TASK-001", Name: "unit"},
		{ID: "VR-", Task: "TASK-001", Name: "unit"},
		{ID: "VR-1/../x", Task: "TASK-001", Name: "unit"},
	} {
		if run, err := r.Run(ctx, req); err == nil || run != nil {
			t.Errorf("%+v is refused: %+v", req, run)
		}
	}
	done := make(chan *domain.VerificationRun, 1)
	go func() { done <- h.run(r, "hang", 5) }()
	waitForFile(t, started)
	if _, err := r.Run(ctx, ports.VerifyRequest{ID: "VR-005", Task: "TASK-001", Name: "unit"}); err == nil ||
		!strings.Contains(err.Error(), "running already") {
		t.Errorf("an id already running is refused: %v", err)
	}
	r.Cancel("VR-005")
	<-done

	planted := filepath.Join(h.root, "precious.txt")
	if err := os.WriteFile(planted, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(h.root, brand.HiddenDir(), "artifacts", "TASK-001", "VR-006.log")
	if err := os.WriteFile(logPath, []byte("there first"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := h.run(r, "unit", 6)
	if data, _ := os.ReadFile(logPath); run.Status != domain.VerificationError || !strings.Contains(run.Reason, "log") ||
		string(data) != "there first" {
		t.Errorf("a file at the log's path is left alone and the run not made: %+v, %q", run, data)
	}

	for _, o := range []Options{
		{Root: "relative", Commands: h.lookup, Sandbox: h.opts.Sandbox},
		{Root: h.root + string(filepath.Separator) + ".", Commands: h.lookup, Sandbox: h.opts.Sandbox},
		{Root: h.root, Sandbox: h.opts.Sandbox},
		{Root: h.root, Commands: h.lookup},
	} {
		if _, err := New(o); err == nil {
			t.Errorf("New(%+v) is refused", o)
		}
	}
}
