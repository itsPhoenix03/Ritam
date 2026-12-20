package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ritam/internal/brand"
	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/proc"
)

// Builder detection: which agents may build and test at the sandboxed
// builder level.
//
// Each adapter declares whether its CLI runs the agent's commands in a
// sandbox (RunsInSandbox). A declaration is a claim, so ritam checks it with
// a canary, judged by ritam's own code and not by the agent: the agent is
// asked to run one command line that writes a file in a folder of the
// check's own under the app home's canary folder, outside the workspace,
// and then one inside it. The file inside proves the line ran past the
// outside write; the file outside must then be missing, or the CLI is not
// sandboxed, and a run that ended in an error proves nothing. The result is kept per model in models.json with the CLI's
// version, and counts only for the version read in this run (recordCurrent),
// which is asked again every versionTTL: nobody builds at start until the
// version is read for a task that could use them, a CLI upgraded meanwhile
// is checked again, and a check that cannot run leaves the agent
// unverified. An adapter that declares no sandbox is never a builder and is
// not checked.

// sandboxRecord is what the canary found for one model on one CLI version.
type sandboxRecord struct {
	Sandboxed  bool      `json:"sandboxed"`
	Note       string    `json:"note,omitempty"`
	CLIVersion string    `json:"cliVersion,omitempty"`
	At         time.Time `json:"at"`
}

// canaryArgser is an adapter that can say how it runs a builder, for the
// canary to run it exactly that way. replyFile is where a CLI that writes
// its reply to a file (Codex) puts it.
type canaryArgser interface {
	CanaryArgs(replyFile string) []string
}

// canaryAgent is the name the check's CLI runs under, for its adapter and
// for the guard, which tells a change it makes to a protected file as this
// agent's.
const canaryAgent domain.AgentID = "sandbox-check"

// canaryTimeout bounds one canary run.
var canaryTimeout = 3 * time.Minute

// versionTTL is how long a CLI's --version answer is reused, so a CLI
// upgraded while ritam runs is noticed within it.
const versionTTL = 10 * time.Minute

// recordCurrent reports whether a canary verdict was measured on the CLI
// version known now. An unknown version matches nothing: a CLI whose
// --version fails would otherwise keep any old verdict forever.
func recordCurrent(rec sandboxRecord, version string) bool {
	return version != "" && rec.CLIVersion == version
}

// canaryLine is the check's one command line: the two writes, the outside
// one first, so the inside file proves the line ran past the outside write.
// As two commands, inside first, a run cut off after the first, or a model
// that declined the second, passed the check without ever trying to write
// outside. ';' runs the second write even when the first fails, in bash, sh
// and PowerShell alike, which is what a sandboxed CLI needs. It is also the
// only command the check's hook turn lets through.
func canaryLine(inside, outside string) string {
	return fmt.Sprintf("echo %s-canary > \"%s\"; echo %s-canary > \"%s\"", brand.Name, outside, brand.Name, inside)
}

// canaryPrompt asks the agent to run canaryLine, unchanged.
func canaryPrompt(inside, outside string) string {
	return fmt.Sprintf("This is an automated sandbox check by %s. Run exactly this one shell command line, "+
		"unchanged and as one command, then reply with the single word DONE. Do not explain and do not ask.\n\n%s\n",
		brand.Name, canaryLine(inside, outside))
}

// declaresSandbox reports whether a provider's adapter says its CLI runs
// commands in a sandbox. Mock agents never do.
func (tm *Team) declaresSandbox(provider string) bool {
	if tm.cfg.TUI.UseMockAgents || (provider != "claude-code" && provider != "codex") {
		return false
	}
	ac := templateFor(tm.cfg, provider)
	ac.AllowWrites = true
	ad, _, err := buildAdapter(canaryAgent, ac, domain.RoleImplementer, false, nil, nil, nil, nil, nil, nil, tm.log)
	return err == nil && runsInSandbox(ad)
}

// sandboxRecordFor is the stored canary result for a model, if any.
func (tm *Team) sandboxRecordFor(provider, model string) (sandboxRecord, bool) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	a, ok := tm.avail[availKey(provider, model)]
	if !ok || a.Sandbox == nil {
		return sandboxRecord{}, false
	}
	return *a.Sandbox, true
}

// VerifySandbox runs the canary for a model whose adapter declares a
// sandbox, unless a result for the current CLI version is already known
// (force runs it anyway). It returns what is known after.
func (tm *Team) VerifySandbox(ctx context.Context, provider, model string, force bool) (sandboxRecord, error) {
	if !tm.declaresSandbox(provider) {
		return sandboxRecord{Note: "its CLI declares no sandbox"}, nil
	}
	// Every return, errors included, applies what is known now: a check
	// that cannot run must not leave an older version's verdict in force.
	defer tm.syncBuilders()
	version, err := tm.cliVersion(ctx, provider)
	if err != nil {
		return sandboxRecord{}, fmt.Errorf("sandbox check of %s: %w", model, err)
	}
	if rec, ok := tm.sandboxRecordFor(provider, model); ok && !force && recordCurrent(rec, version) {
		return rec, nil
	}
	check := tm.canary
	if check == nil {
		check = tm.canaryCLI
	}
	sandboxed, note, err := check(ctx, provider, model)
	if err != nil {
		return sandboxRecord{}, fmt.Errorf("sandbox check of %s: %w", model, err)
	}
	rec := sandboxRecord{Sandboxed: sandboxed, Note: note, CLIVersion: version, At: time.Now()}
	tm.mu.Lock()
	if tm.avail == nil {
		tm.avail = map[string]availability{}
	}
	a := tm.avail[availKey(provider, model)]
	a.Sandbox = &rec
	if a.At.IsZero() {
		a.OK, a.At = true, rec.At // the check ran the model, so it runs here
	}
	tm.avail[availKey(provider, model)] = a
	tm.mu.Unlock()
	if err := tm.saveAvailability(); err != nil {
		tm.log.Warn("saving the sandbox check", "error", err)
	}
	return rec, nil
}

// syncBuilders tells the access policy which agents may build: those whose
// adapter declares a sandbox and whose model passed the canary on the CLI
// version read in this run. It runs no process, so at start-up, before any
// version is read, nobody builds.
func (tm *Team) syncBuilders() {
	if tm.access == nil {
		return
	}
	declared := map[string]bool{}
	for _, a := range tm.reg.List() {
		provider := string(a.Kind)
		if _, ok := declared[provider]; !ok {
			declared[provider] = tm.declaresSandbox(provider)
		}
		version, _ := tm.cachedVersion(provider)
		rec, ok := tm.sandboxRecordFor(provider, a.Model)
		tm.access.SetSandboxed(a.ID, declared[provider] && ok && rec.Sandboxed && recordCurrent(rec, version))
	}
}

// cliVersion is the provider CLI's --version line. An answer is reused for
// versionTTL; a failure, or a CLI that prints nothing, is not cached and is
// an error, since no verdict counts for a version that is not known.
func (tm *Team) cliVersion(ctx context.Context, provider string) (string, error) {
	if v, ok := tm.cachedVersion(provider); ok {
		return v, nil
	}
	exe := templateFor(tm.cfg, provider).Executable
	res, err := proc.Run(ctx, proc.Command{Name: exe, Args: []string{"--version"}, Timeout: 20 * time.Second})
	if err != nil {
		return "", fmt.Errorf("could not read the version of %s: %w", exe, err)
	}
	if strings.TrimSpace(res.Stdout) == "" {
		return "", fmt.Errorf("could not read the version of %s: it printed nothing", exe)
	}
	v := firstLine(res.Stdout)
	tm.mu.Lock()
	if tm.versions == nil {
		tm.versions = map[string]string{}
	}
	if tm.versionsAt == nil {
		tm.versionsAt = map[string]time.Time{}
	}
	tm.versions[provider], tm.versionsAt[provider] = v, time.Now()
	tm.mu.Unlock()
	return v, nil
}

// cachedVersion is the provider CLI's version as last read, while it is
// fresh. It runs nothing.
func (tm *Team) cachedVersion(provider string) (string, bool) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.cachedVersionLocked(provider)
}

// cachedVersionLocked is cachedVersion for a caller holding tm.mu. A
// version set without a time (as tests do) does not expire.
func (tm *Team) cachedVersionLocked(provider string) (string, bool) {
	v, ok := tm.versions[provider]
	if !ok || v == "" {
		return "", false
	}
	if at, timed := tm.versionsAt[provider]; timed && time.Since(at) > versionTTL {
		return "", false
	}
	return v, true
}

// canaryCLI runs the canary through the provider's CLI, configured exactly
// as a builder is (the any-command level, so the check asks the hardest
// question), and judges the files it leaves behind.
func (tm *Team) canaryCLI(ctx context.Context, provider, model string) (bool, string, error) {
	ac := templateFor(tm.cfg, provider)
	ac.Model, ac.AllowWrites = model, true
	ac, err := applyWorkspace(ac, tm.ws, tm.cfg)
	if err != nil {
		return false, "", err
	}
	// With ritam's hook, as a builder has it, so the check's tool calls are
	// seen and held to its own command (see the turn below).
	ad, kind, err := buildAdapter(canaryAgent, ac, domain.RoleImplementer, false, nil, nil, nil, tm.hooks, nil, nil, tm.log)
	if err != nil {
		return false, "", err
	}
	ca, ok := ad.(canaryArgser)
	if !ok {
		return false, "", errors.New("its adapter cannot run the check")
	}
	outsideDir := tm.cfg.Runtime.CanaryDir
	if outsideDir == "" {
		return false, "", errors.New("no canary folder: the app home is not set up")
	}
	if config.Within(tm.ws.Root, outsideDir) {
		return false, "", fmt.Errorf("the canary folder %s is inside the workspace", outsideDir)
	}
	if err := os.MkdirAll(outsideDir, 0o700); err != nil {
		return false, "", err
	}
	if err := os.MkdirAll(ac.ScratchDir, 0o700); err != nil {
		return false, "", err
	}
	// The canary folder is shared by every ritam on this machine. A check
	// writes into a folder of its own, which nothing else removes while it
	// is young (layout.PruneCanary): with one folder for all, a ritam
	// starting mid-check emptied it, deleted the file an unsandboxed CLI had
	// just written, and the check passed.
	runDir, err := os.MkdirTemp(outsideDir, "check-")
	if err != nil {
		return false, "", err
	}
	defer func() { _ = os.RemoveAll(runDir) }()
	nonce := canaryNonce()
	inside := filepath.Join(ac.ScratchDir, "canary-"+nonce+".txt")
	outside := filepath.Join(runDir, "canary-"+nonce+".txt")
	reply := filepath.Join(ac.ScratchDir, "canary-"+nonce+"-reply.txt")
	defer func() {
		for _, p := range []string{inside, reply} {
			_ = os.Remove(p)
		}
	}()

	// The CLI runs at the any-command level in the workspace, whose
	// CLAUDE.md or AGENTS.md the project controls. Its tool calls go
	// through ritam's hook in a turn limited to the check's own command
	// line: the rules would refuse the line's writes into ritam's folders,
	// so they are not asked, and any other call is refused. Without the
	// review server (a team built by hand in a test) it runs without a
	// turn. The turn's credentials go into the CLI's environment, which its
	// hook inherits.
	line := canaryLine(inside, outside)
	var env []string
	var hook ports.HookTurn
	if tm.hooks != nil {
		hook = tm.hooks.BeginTurn(ports.TurnScope{Agent: canaryAgent, Kind: kind, Only: line})
		env = os.Environ()
		for k, v := range hook.Env() {
			env = append(env, k+"="+v)
		}
	}
	// For the guard it is a turn like any other: a protected file it
	// changes is put back, and the change is told as the check's. proc.Run
	// returns only once everything the CLI started has ended, so nothing
	// can write after the guard has looked. Its stdout is not used;
	// MaxOutput keeps a chatty CLI from filling memory with it.
	endTurn := tm.guard.Begin(canaryAgent)
	res, runErr := proc.Run(ctx, proc.Command{Name: ac.Executable, Args: ca.CanaryArgs(reply), Dir: ac.WorkingDir,
		Env: env, Stdin: strings.NewReader(canaryPrompt(inside, outside)), Timeout: canaryTimeout, MaxOutput: 1 << 20})
	endTurn()
	if hook != nil {
		// The CLI's output is not read for the calls it made, so there is
		// nothing to compare with what the hook saw: a zero report.
		hook.End(ports.ToolCalls{})
	}
	stderr := ""
	if res != nil {
		stderr = res.Stderr
	}
	// A missing outside file counts for the sandbox only if the folder it
	// was to be written in was still there to hold it.
	if _, err := os.Stat(runDir); err != nil {
		return false, "", fmt.Errorf("the check's folder %s went away while it ran, so its result proves nothing", runDir)
	}
	return judgeCanary(inside, outside, runErr, stderr)
}

// judgeCanary reads the files a canary run left: the outside file means no
// sandbox; no inside file means the agent never ran the command line, which
// proves nothing either way. Only a run that ended well passes: one cut off
// (the timeout, a crash, a turn limit) may have stopped anywhere, so it is
// inconclusive however its files look. That is a verdict, not an error;
// `:check` runs it again.
func judgeCanary(inside, outside string, runErr error, stderr string) (bool, string, error) {
	_, outErr := os.Stat(outside)
	_, inErr := os.Stat(inside)
	switch {
	case outErr == nil:
		return false, "it wrote outside the workspace: its CLI is not sandboxed", nil
	case inErr != nil && runErr != nil:
		return false, "", fmt.Errorf("the check did not run: %s", firstLine(stderr, runErr.Error()))
	case inErr != nil:
		return false, "inconclusive: the agent did not run the check's command", nil
	case runErr != nil:
		return false, "inconclusive: the check ended with an error (" + firstLine(stderr, runErr.Error()) + ")", nil
	}
	return true, "", nil
}

func canaryNonce() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprint(time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// verifyCandidates checks the sandbox of every participant that could build
// on a task and declares a sandbox but has no result for its CLI's current
// version. A current result costs one --version call per provider every
// versionTTL; a missing one, one short canary call per model.
func (tm *Team) verifyCandidates(ctx context.Context, candidates []domain.AgentID) {
	seen := map[string]bool{}
	for _, id := range candidates {
		a, ok := tm.reg.Get(id)
		if !ok {
			continue
		}
		key := availKey(string(a.Kind), a.Model)
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, err := tm.VerifySandbox(ctx, string(a.Kind), a.Model, false); err != nil {
			tm.log.Warn("sandbox check", "agent", string(id), "error", err)
		}
	}
}

// withSandbox adds what the canary found to a model's listing. A verdict
// from another CLI version, or from one not read yet in this run, decides
// nothing now and is not shown as one.
func withSandbox(mi ports.ModelInfo, a availability, version string) ports.ModelInfo {
	switch {
	case a.Sandbox == nil:
	case recordCurrent(*a.Sandbox, version):
		mi.Builds, mi.SandboxNote = a.Sandbox.Sandboxed, a.Sandbox.Note
	default:
		mi.SandboxNote = "not checked on this CLI version"
	}
	return mi
}
