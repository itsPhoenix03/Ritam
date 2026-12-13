// Package verify runs the verification commands the settings configure:
// one command against one target, in the sandbox, with its output kept in
// a log, its results parsed (go test's JSON, JUnit XML, TAP) and condensed
// into a summary for the agents and the human.
//
// A verification command runs code the agents wrote, so everything it
// produces is bounded here: the log has a size limit, the summary is built
// from bounded input and capped, and the result files are read only inside
// the target, each with a size limit. A run passes only when it ran to the
// end, exited 0, and its results, when it has a parser, were read and hold
// no failure. Whatever else happens, it does not pass: a command that
// cannot be run as configured is not run, and its run says why.
package verify

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/sandbox"
	"ritam/internal/textutil"
)

// Commands gives the verification command called name as it may run now,
// with the fingerprint it runs at, or why it may not run: held for the
// human's approval, or changed since it was approved. The runner takes its
// commands from here and from nowhere else.
type Commands func(name string) (config.VerifyCommand, string, error)

// Sandbox is what the runner needs of the sandbox manager.
type Sandbox interface {
	Choose(purpose sandbox.Purpose, need []sandbox.Capability) (sandbox.Backend, error)
	Run(ctx context.Context, p *sandbox.Profile, argv []string, stdio sandbox.Stdio) (sandbox.ExitStatus, error)
}

// Options configure a Runner.
type Options struct {
	// Root is the workspace, absolute and clean: the target of a run in
	// the workspace, and where its folders and log are kept.
	Root string
	// Commands is where the commands come from.
	Commands Commands
	// Isolation, Network and Protect are verify.isolation, verify.network
	// and verify.protect; SummaryBytes is verify.summaryBytes.
	Isolation    string
	Network      string
	Protect      []string
	SummaryBytes int
	// Sandbox runs the commands. RequireNetworkIsolation, RealHome and
	// Limits are sandbox.requireNetworkIsolation, sandbox.env.realHome
	// and sandbox.limits; each command's own timeout replaces the limits'.
	Sandbox                 Sandbox
	RequireNetworkIsolation bool
	RealHome                bool
	Limits                  sandbox.Limits
	// Environ is the environment the commands' own is built from;
	// nil is this process's.
	Environ func() []string
	// Writers holds the writer lock of the workspace while a run is in it:
	// no write-enabled turn runs meanwhile (changes.serializeWriters), and
	// what the run itself writes there is recorded as a change of ritam's
	// own. nil when the workspace has no change capture.
	Writers ports.ChangeMonitor
	// Artifacts records each run's log as a LOG artifact; nil records none.
	Artifacts ports.ArtifactRepository
	// MaxLogBytes caps a run's log file; 0 is DefaultMaxLogBytes.
	MaxLogBytes int64
	Log         *logging.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// DefaultSummaryBytes caps a summary when Options does not say, as
// verify.summaryBytes does by default.
const DefaultSummaryBytes = config.DefaultVerifySummaryBytes

// Runner runs verification commands (ports.Verifier).
type Runner struct {
	o Options

	mu      sync.Mutex
	running map[domain.VerificationRunID]context.CancelFunc
}

var _ ports.Verifier = (*Runner)(nil)

// New makes a runner with o.
func New(o Options) (*Runner, error) {
	switch {
	case o.Root == "" || !filepath.IsAbs(o.Root) || filepath.Clean(o.Root) != o.Root:
		return nil, fmt.Errorf("verify: the root %q is not an absolute, clean path", o.Root)
	case o.Commands == nil:
		return nil, errors.New("verify: no commands to take the verification commands from")
	case o.Sandbox == nil:
		return nil, errors.New("verify: no sandbox to run the verification commands in")
	}
	if o.SummaryBytes <= 0 {
		o.SummaryBytes = DefaultSummaryBytes
	}
	if o.MaxLogBytes <= 0 {
		o.MaxLogBytes = DefaultMaxLogBytes
	}
	if o.Environ == nil {
		o.Environ = os.Environ
	}
	if o.Log == nil {
		o.Log = logging.NewDiscard()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Runner{o: o, running: map[domain.VerificationRunID]context.CancelFunc{}}, nil
}

// safeName is what a task id may be to name the run's folders.
var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Run runs the command req names (ports.Verifier).
func (r *Runner) Run(ctx context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
	switch {
	case !safeName.MatchString(string(req.Task)):
		return nil, fmt.Errorf("verify: the task %q cannot name a run's folders", req.Task)
	case !req.ID.Valid():
		return nil, fmt.Errorf("verify: %q is not a verification run's id (VR-n)", req.ID)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.mu.Lock()
	if _, busy := r.running[req.ID]; busy {
		r.mu.Unlock()
		return nil, fmt.Errorf("verify: %s is running already", req.ID)
	}
	r.running[req.ID] = cancel
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.running, req.ID)
		r.mu.Unlock()
	}()

	run := &domain.VerificationRun{ID: req.ID, TaskID: req.Task, ChangeSet: req.ChangeSet, Hash: req.Hash,
		Name: req.Name, Status: domain.VerificationRunning, StartedAt: r.o.Now()}
	var out output
	func() {
		// A bug in the runner, or a parser given what it never expected,
		// must not take ritam down with it, nor pass the run: it ends as an
		// error, once everything the run took (the writer lock above all)
		// has been given back by the deferred calls below this one.
		defer func() {
			if p := recover(); p != nil {
				r.o.Log.Error("verification runner failed", "taskId", string(req.Task), "run", string(req.ID),
					"panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				run.Status, run.Reason = domain.VerificationError, fmt.Sprintf("the verification runner failed: %v", p)
			}
		}()
		r.run(ctx, req, run, &out)
	}()
	run.EndedAt = r.o.Now()
	run.Summary = summarize(run, out, r.o.SummaryBytes)
	return run, nil
}

// Cancel ends the run id if it is running (ports.Verifier).
func (r *Runner) Cancel(id domain.VerificationRunID) {
	r.mu.Lock()
	cancel := r.running[id]
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// afterRun, when a test sets it, is called once each attempt's command has
// ended, before its results are read.
var afterRun func()

// output is what the summary is made from besides the run: the last
// attempt's output condensed whole (full) and its last lines (tail).
type output struct{ full, tail string }

// run makes the run: it takes the command, refuses what cannot run as
// configured, chooses the sandbox, takes the writer lock, prepares the
// target, and runs the attempts.
func (r *Runner) run(ctx context.Context, req ports.VerifyRequest, run *domain.VerificationRun, out *output) {
	fail := func(status domain.VerificationStatus, reason string) { run.Status, run.Reason = status, reason }
	cmd, fp, err := r.o.Commands(req.Name)
	if err != nil {
		fail(domain.VerificationError, err.Error())
		return
	}
	run.Fingerprint, run.Argv = fp, slices.Clone(cmd.Run)
	if len(cmd.Run) == 0 || strings.TrimSpace(cmd.Run[0]) == "" {
		fail(domain.VerificationError, "it names no program to run")
		return
	}
	if why := r.refusal(cmd); why != "" {
		fail(domain.VerificationError, why)
		return
	}
	if _, err := newParser(cmd.Parse); err != nil {
		fail(domain.VerificationError, err.Error())
		return
	}
	isolation, note, err := r.isolation()
	if err != nil {
		fail(domain.VerificationError, err.Error())
		return
	}
	run.Isolation = isolation
	run.Notes = append(run.Notes, note...)
	backend, note, why := r.choose(cmd)
	if why != "" {
		fail(domain.VerificationError, why)
		return
	}
	run.Notes = append(run.Notes, note...)

	if r.o.Writers != nil {
		turn, err := r.o.Writers.BeginTurn(ctx, ports.TurnScope{Task: req.Task, Agent: domain.OrchestratorID, Writes: true})
		if err != nil {
			if ctx.Err() != nil {
				fail(domain.VerificationCancelled, "it was cancelled while it waited for the workspace's writer lock")
			} else {
				fail(domain.VerificationError, "the workspace's writer lock could not be taken: "+err.Error())
			}
			return
		}
		defer func() {
			if _, err := turn.End(context.WithoutCancel(ctx)); err != nil {
				r.o.Log.Warn("record what a verification run changed", "taskId", string(req.Task), "run",
					string(req.ID), "error", err)
			}
		}()
	}

	t, err := r.target(req, cmd)
	if err != nil {
		fail(domain.VerificationError, err.Error())
		return
	}
	defer t.close()
	p := r.profile(req, cmd, t, backend)
	env, note := r.environment(cmd, p)
	p.Env = env
	run.Notes = append(run.Notes, note...)

	lg, err := r.openLog(t, req)
	if err != nil {
		fail(domain.VerificationError, "its log could not be made: "+err.Error())
		return
	}
	run.Log = lg.path
	defer func() {
		lg.close()
		run.LogCut = lg.cutAny
		if lg.cutAny {
			run.Notes = append(run.Notes, fmt.Sprintf("the log was cut at its limit of %d bytes", r.o.MaxLogBytes))
		}
		if lg.err != nil {
			run.Notes = append(run.Notes, "the log could not be written in full: "+lg.err.Error())
		}
		r.record(ctx, run)
	}()

	attempts := 1 + min(max(cmd.Retries, 0), config.MaxVerifyRetries)
	share := r.o.MaxLogBytes/int64(attempts) - logOverhead
	run.Backend = backend
	var last attempt
	for n := 1; n <= attempts; n++ {
		lg.begin(share, "attempt %d of %d: %s, in %s, backend %s", n, attempts, strings.Join(cmd.Run, " "), p.WorkDir, backend)
		last = r.attempt(ctx, cmd, p, t, lg)
		lg.end(share)
		run.Attempts = n
		if last.status != domain.VerificationFailed {
			break
		}
	}
	run.Status, run.Reason, run.ExitCode = last.status, last.reason, last.exit
	run.Passed, run.Failed, run.Skipped, run.Failures = last.res.passed, last.res.failed, last.res.skipped, last.res.failures
	run.Notes = append(run.Notes, last.notes...)
	if run.Status == domain.VerificationPassed && run.Attempts > 1 {
		run.Flaky = true
		run.Notes = append(run.Notes, fmt.Sprintf("flaky: it failed %d time(s) before it passed on attempt %d",
			run.Attempts-1, run.Attempts))
	}
	out.full, out.tail = last.full, last.tail
}

// refusal says why cmd cannot run as the settings configure it, before
// anything is prepared, "" when it can.
func (r *Runner) refusal(cmd config.VerifyCommand) string {
	switch r.o.Network {
	case "off":
	case "proxy":
		return "verify.network: proxy needs ritam's egress proxy, which this build does not have yet; the " +
			"command was not run, rather than run with the network open (set verify.network: off)"
	default:
		return fmt.Sprintf("verify.network %q is not off or proxy", r.o.Network)
	}
	if _, err := relFolder(cmd.Workdir, true); err != nil {
		return "workdir: " + err.Error()
	}
	for _, w := range cmd.Writes {
		rel, err := relFolder(w, false)
		switch {
		case err != nil:
			return "writes: " + err.Error()
		case rel == ".":
			return fmt.Sprintf("writes: %q is the whole workspace, which would let the command change any file "+
				"in it; name the folders it writes", w)
		case inside(rel, brand.HiddenDir()):
			return fmt.Sprintf("writes: %q is in %s, ritam's own folder", w, brand.HiddenDir())
		}
	}
	return ""
}

// relFolder is p, a folder relative to the root, cleaned and
// slash-separated: "." for the root, which only a workdir may be.
func relFolder(p string, rootOK bool) (string, error) {
	if strings.TrimSpace(p) == "" {
		if rootOK {
			return ".", nil
		}
		return "", fmt.Errorf("an empty folder")
	}
	s := strings.ReplaceAll(p, `\`, "/")
	if !relativeGlob(s) || strings.ContainsAny(s, "*?[") {
		return "", fmt.Errorf("%q is not a folder inside the root", p)
	}
	return path.Clean(s), nil
}

// inside reports whether rel, a cleaned slash-separated path, is dir or
// in it, names compared as the file system compares them.
func inside(rel, dir string) bool {
	if caseless() {
		rel, dir = strings.ToLower(rel), strings.ToLower(dir)
	}
	return rel == dir || strings.HasPrefix(rel, dir+"/")
}

// isolation is where a run goes: always the workspace for now, as there
// are no lanes yet. A run asked for in a lane says that it ran in the
// workspace instead; auto chooses the workspace when there are no lanes,
// as it is meant to.
func (r *Runner) isolation() (string, []string, error) {
	switch r.o.Isolation {
	case "workspace", "auto":
		return "workspace", nil, nil
	case "lane":
		return "workspace", []string{"verify.isolation is lane, but there are no lanes yet: it ran in the " +
			"workspace itself, holding the writer lock"}, nil
	}
	return "", nil, fmt.Errorf("verify.isolation %q is not auto, workspace or lane", r.o.Isolation)
}

// choose picks the backend the command runs in. sandbox: required runs
// only in a backend that confines writes and the process tree, with every
// capability verified where the settings ask for that, and is not run
// when there is none. preferred runs unconfined when there is none, and
// off always does; either says so.
func (r *Runner) choose(cmd config.VerifyCommand) (backend string, notes []string, why string) {
	need := []sandbox.Capability{sandbox.CapWriteConfine, sandbox.CapProcessTree, sandbox.CapEnvScrub}
	if r.o.RequireNetworkIsolation {
		need = append(need, sandbox.CapNetworkOff)
	}
	switch mode := cmd.SandboxMode(); mode {
	case config.VerifySandboxRequired:
		b, err := r.o.Sandbox.Choose(sandbox.PurposeVerification, need)
		if err != nil {
			return "", nil, "no sandbox available for verification: " + err.Error()
		}
		return b.Name(), nil, ""
	case config.VerifySandboxPreferred:
		b, err := r.o.Sandbox.Choose(sandbox.PurposeVerification, need)
		if err == nil {
			return b.Name(), nil, ""
		}
		return sandbox.BackendNone, []string{"no sandbox was available (" + err.Error() + "), so it ran " +
			"unconfined, in the none backend, as sandbox: preferred allows"}, ""
	case config.VerifySandboxOff:
		return sandbox.BackendNone, []string{"sandbox: off: it ran unconfined, in the none backend"}, ""
	default:
		return "", nil, fmt.Sprintf("sandbox %q is not required, preferred or off", mode)
	}
}

// target is a run's folders, prepared.
type target struct {
	root    string
	fs      *os.Root
	workDir string
	// writeRoots are the folders the command may write: its build folder,
	// its writes, and its private folder (sbx), which holds its temp and
	// home folders.
	writeRoots []string
	sbx        string
	denyWrite  []string
}

func (t *target) close() { _ = t.fs.Close() }

// maxProtectWalk bounds the search for protected files in a command's
// write roots; a variable so that a test can reach it.
var maxProtectWalk = 20000

// target prepares the run's folders in the workspace: the working folder
// must be there, and the build folder, the write roots and the private
// folder are made, each through the root so that no link leads one out
// of it. The files verify.protect names inside the write roots stay
// read-only.
func (r *Runner) target(req ports.VerifyRequest, cmd config.VerifyCommand) (*target, error) {
	fsys, err := os.OpenRoot(r.o.Root)
	if err != nil {
		return nil, fmt.Errorf("the workspace %s cannot be opened: %w", r.o.Root, err)
	}
	t := &target{root: r.o.Root, fs: fsys}
	ok := false
	defer func() {
		if !ok {
			t.close()
		}
	}()
	native := func(rel string) string { return filepath.Join(t.root, filepath.FromSlash(rel)) }

	work, err := relFolder(cmd.Workdir, true)
	if err != nil {
		return nil, fmt.Errorf("workdir: %w", err)
	}
	if info, err := fsys.Stat(work); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("its working folder %s is not a folder inside the workspace", native(work))
	}
	t.workDir = native(work)

	build := path.Join("build", "verify", cmd.Name)
	writes := []string{build}
	for _, w := range cmd.Writes {
		rel, _ := relFolder(w, false)
		writes = append(writes, rel)
	}
	t.sbx = native(path.Join(brand.HiddenDir(), "sbx", string(req.Task), "_verify-"+cmd.Name))
	for _, rel := range writes {
		if err := fsys.MkdirAll(rel, 0o700); err != nil {
			return nil, fmt.Errorf("its write folder %s cannot be made inside the workspace: %w", native(rel), err)
		}
		t.writeRoots = append(t.writeRoots, native(rel))
	}
	sbxRel, _ := filepath.Rel(t.root, t.sbx)
	if err := fsys.MkdirAll(filepath.ToSlash(sbxRel), 0o700); err != nil {
		return nil, fmt.Errorf("its private folder %s cannot be made: %w", t.sbx, err)
	}
	t.writeRoots = append(t.writeRoots, t.sbx)
	if t.denyWrite, err = r.protected(fsys, writes); err != nil {
		return nil, err
	}
	ok = true
	return t, nil
}

// protected lists the files under the write roots (relative, slash
// separated) that verify.protect names, as absolute paths. A write root
// with more entries than the search looks through is refused: the files
// that guard the work could not all be kept read-only.
func (r *Runner) protected(fsys *os.Root, roots []string) ([]string, error) {
	if len(r.o.Protect) == 0 {
		return nil, nil
	}
	var out []string
	seen := 0
	for _, root := range roots {
		err := fsWalk(fsys, root, func(rel string, regular bool) error {
			if seen++; seen > maxProtectWalk {
				return fmt.Errorf("its write folders hold more than %d entries, too many to keep the files "+
					"verify.protect names read-only", maxProtectWalk)
			}
			if regular && slices.ContainsFunc(r.o.Protect, func(g string) bool { return matchGlob(g, rel) }) {
				out = append(out, filepath.Join(r.o.Root, filepath.FromSlash(rel)))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(out)
	return slices.Compact(out), nil
}

// profile is the sandbox profile of a run: it starts in the working
// folder, may read the workspace and write only its write roots, with the
// files verify.protect names kept read-only, no network, and the
// command's timeout with the sandbox's limits.
func (r *Runner) profile(req ports.VerifyRequest, cmd config.VerifyCommand, t *target, backend string) *sandbox.Profile {
	limits := r.o.Limits
	// The sandbox's output limit would drop the end of the output, and with
	// it results the parser must see; the runner bounds what it keeps of the
	// output itself, and the timeout bounds how long it may go on.
	limits.Timeout, limits.OutputBytes = cmd.Wait(), 0
	return &sandbox.Profile{
		Version: sandbox.ProfileVersion, Purpose: sandbox.PurposeVerification, Backend: backend,
		// A run is ritam's own doing, not an agent's; the orchestrator's
		// id is one no agent can have.
		TaskID: string(req.Task), AgentID: string(domain.OrchestratorID),
		Workspace: t.root, WorkDir: t.workDir,
		WriteRoots: t.writeRoots, DenyWrite: t.denyWrite, ReadRoots: []string{t.root},
		TempDir: filepath.Join(t.sbx, "tmp"), HomeDir: filepath.Join(t.sbx, "home"),
		Network: sandbox.NetworkOff,
		Limits:  limits,
	}
}

// environment is the command's environment: the sandbox's (BuildEnv), with
// the command's env set on top of it as if the parent had those values and
// they were on the list of names to pass. So the sandbox's rules win: a
// name that looks like a secret is never set, whatever the command says,
// and a name the sandbox points at its own folders (TEMP, HOME, the
// caches) keeps the sandbox's value. Each such name is noted.
func (r *Runner) environment(cmd config.VerifyCommand, p *sandbox.Profile) ([]string, []string) {
	names := slices.Sorted(maps.Keys(cmd.Env))
	var parent []string
	for _, kv := range r.o.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(names, func(n string) bool { return sameName(n, name) }) {
			parent = append(parent, kv)
		}
	}
	for _, k := range names {
		parent = append(parent, k+"="+cmd.Env[k])
	}
	env := sandbox.BuildEnv(parent, p, names, r.o.RealHome)
	own := sandbox.BuildEnv(nil, p, nil, r.o.RealHome)
	var notes []string
	for _, k := range names {
		switch {
		case slices.Contains(env, k+"="+cmd.Env[k]):
		case slices.ContainsFunc(own, func(kv string) bool { n, _, _ := strings.Cut(kv, "="); return sameName(n, k) }):
			notes = append(notes, fmt.Sprintf("env %s keeps the sandbox's own value: the command cannot change it", k))
		default:
			notes = append(notes, fmt.Sprintf("env %s was not set: a name that looks like a secret never "+
				"reaches a sandboxed command", k))
		}
	}
	return env, notes
}

// sameName reports whether two variable names are the same variable:
// Windows ignores case.
func sameName(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// openLog makes the run's log file, .ritam/artifacts/<task>/<VR-id>.log in
// the workspace, through the root. A file already there is refused, never
// written through: it may be a link an agent left to a file of its
// choosing.
func (r *Runner) openLog(t *target, req ports.VerifyRequest) (*runLog, error) {
	dir := path.Join(brand.HiddenDir(), "artifacts", string(req.Task))
	if err := t.fs.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	rel := path.Join(dir, string(req.ID)+".log")
	f, err := t.fs.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &runLog{f: f, path: filepath.Join(t.root, filepath.FromSlash(rel))}, nil
}

// record records the run's log as a LOG artifact of its task.
func (r *Runner) record(ctx context.Context, run *domain.VerificationRun) {
	if r.o.Artifacts == nil || run.Log == "" {
		return
	}
	art := &domain.Artifact{ID: domain.NewArtifactID(), TaskID: run.TaskID, AgentID: domain.OrchestratorID,
		Type: domain.ArtifactLog, Location: run.Log,
		Description: fmt.Sprintf("the log of %s (%s)", run.ID, run.Name), Timestamp: r.o.Now()}
	if err := r.o.Artifacts.Create(context.WithoutCancel(ctx), art); err != nil {
		run.Notes = append(run.Notes, "its log was not recorded as an artifact: "+err.Error())
	}
}

// timeoutGrace is how long past its timeout a run is given before the
// runner ends it itself, should the backend not have; a variable so that a
// test can shorten it.
var timeoutGrace = time.Minute

// attempt is how one attempt ended.
type attempt struct {
	status     domain.VerificationStatus
	reason     string
	exit       int
	res        results
	notes      []string
	full, tail string
}

// attempt runs the command once and reads how it went. A run whose exit
// code is not 0 failed, whatever its results say; a run whose results hold
// a failure failed, whatever its exit code; a run with a parser passed
// only when the parser read its results.
func (r *Runner) attempt(ctx context.Context, cmd config.VerifyCommand, p *sandbox.Profile, t *target, lg *runLog) attempt {
	prs, _ := newParser(cmd.Parse)
	full := textutil.NewCondenser(textutil.DefaultOptions())
	tail := textutil.NewCondenser(textutil.Options{Tail: textutil.DefaultOptions().Tail})
	s := newSink(lg, prs, cmd.Parse == "go-test-json", full, tail)

	actx, cancel := context.WithTimeout(ctx, cmd.Wait()+timeoutGrace)
	defer cancel()
	st, err := r.o.Sandbox.Run(actx, p, cmd.Run, sandbox.Stdio{Stdout: s.stdout(), Stderr: s.stderr()})
	s.flush()
	if afterRun != nil {
		afterRun()
	}
	a := attempt{exit: st.Code, full: full.String(), tail: tail.String()}
	end := func(status domain.VerificationStatus, reason string) attempt {
		a.status, a.reason = status, reason
		return a
	}
	switch {
	case ctx.Err() != nil:
		return end(domain.VerificationCancelled, "it was cancelled")
	case st.Killed == sandbox.KilledTimeout || errors.Is(actx.Err(), context.DeadlineExceeded):
		return end(domain.VerificationTimeout, fmt.Sprintf("it ran past its timeout of %s", cmd.Wait()))
	case errors.Is(err, sandbox.ErrNotRun):
		return end(domain.VerificationError, "it could not be started: "+err.Error())
	case err != nil:
		return end(domain.VerificationError, "it did not run to the end: "+err.Error())
	case st.Killed == sandbox.KilledCancel:
		return end(domain.VerificationCancelled, "it was cancelled")
	case strings.HasPrefix(st.Killed, "limit:"):
		return end(domain.VerificationError, "the sandbox's "+strings.TrimPrefix(st.Killed, "limit:")+" limit ended it")
	case st.Killed != "":
		return end(domain.VerificationError, "it was ended: "+st.Killed)
	}
	if prs != nil {
		a.res = prs.finish(t.fs)
	}
	switch {
	case st.Code != 0:
		if a.res.err != nil {
			a.notes = append(a.notes, "its results could not be read: "+a.res.err.Error())
		}
		return end(domain.VerificationFailed, "")
	case a.res.failed > 0:
		return end(domain.VerificationFailed, fmt.Sprintf("it exited 0, but its results hold %d failed test(s)", a.res.failed))
	case a.res.err != nil:
		return end(domain.VerificationError, "its results could not be read: "+a.res.err.Error())
	case prs != nil && !a.res.found:
		return end(domain.VerificationError, "its results could not be read: the output held no test result for "+
			"parse: "+cmd.Parse)
	}
	return end(domain.VerificationPassed, "")
}

// fsWalk calls fn for every entry under the folder rel of fsys, links
// included but never followed, with its slash-separated path from the
// root and whether it is a regular file. A folder that is not there holds
// nothing.
func fsWalk(fsys *os.Root, rel string, fn func(rel string, regular bool) error) error {
	if info, err := fsys.Lstat(rel); err != nil || !info.IsDir() {
		return nil
	}
	return fs.WalkDir(fsys.FS(), rel, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return fn(p, d.Type().IsRegular())
	})
}
