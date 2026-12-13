package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Kinds of the notes about verification. A note that verification on the
// workspace holds a decision back is a "decision-deferred" one, as any
// other deferred decision's is.
const (
	metaVerificationFailed = "verification-failed"
	metaGatesPassed        = "gates-passed"
)

// metaVerificationCaveat carries, on a FINAL_DECISION taken up, what the
// verification runs say the decision must be read with: it goes into the
// decision's evidence. The mark is the orchestrator's alone; an agent's
// reply cannot carry it in.
const metaVerificationCaveat = "verificationCaveat"

// verifyJob is one verification command to run on one target: a change
// set at its hash, or the workspace as it stands (cs "") at its key.
type verifyJob struct {
	trigger string
	name    string
	cs      domain.ChangeSetID
	hash    string
	// author made the change set; "" for the workspace and for changes no
	// agent's turn made. A newer change from the same author replaces the
	// job.
	author domain.AgentID

	// cancel ends the job once it has started, and why says why it was
	// ended early; both are guarded by the runVerify's lock.
	cancel context.CancelFunc
	why    string
}

// verifyOutcome is a job and the run it made, as stored; run is nil when
// none could be recorded, and then none was made.
type verifyOutcome struct {
	job *verifyJob
	run *domain.VerificationRun
}

// runVerify are the verification runs of one task's run. The commands run
// off the run loop, one at a time, since one can take minutes and holds the
// workspace's writer lock while it runs; the run loop acts on each outcome
// as it comes back. They are bound to the run: a pause, a stop or the
// task's end cancels them, and the next run's start runs again what was
// cut short.
type runVerify struct {
	ctx  context.Context
	task domain.TaskID
	out  chan verifyOutcome

	mu      sync.Mutex
	queue   []*verifyJob
	current *verifyJob
	working bool
	// decision is set while a FINAL_DECISION waits for the before-decision
	// runs: when the last of them has ended, the authority is told how
	// they went.
	decision bool
}

// results is where the outcomes come back: none, ever, when the run
// verifies nothing.
func (rv *runVerify) results() <-chan verifyOutcome {
	if rv == nil {
		return nil
	}
	return rv.out
}

// has reports whether a job of the trigger is queued or running. The
// caller holds rv.mu.
func (rv *runVerify) has(trigger string) bool {
	if rv.current != nil && rv.current.trigger == trigger {
		return true
	}
	for _, j := range rv.queue {
		if j.trigger == trigger {
			return true
		}
	}
	return false
}

// openVerify starts verifying a run's change sets, and verifies at once the
// newest change set of each author that passed its checks and has a
// command with no run on it that ended: one whose run was cut short by a
// pause, a stop or ritam's own end is not left unverified. It returns nil
// when nothing is verified.
func (o *Orchestrator) openVerify(ctx context.Context, id domain.TaskID, r *taskRun) *runVerify {
	if o.verifier == nil || o.verifyPlan == nil || o.storage.VerificationRuns == nil || o.storage.ChangeSets == nil {
		return nil
	}
	rv := &runVerify{ctx: ctx, task: id, out: make(chan verifyOutcome)}
	o.mu.Lock()
	r.verify = rv
	o.mu.Unlock()
	sets, err := o.storage.ChangeSets.ListByTask(ctx, id)
	if err != nil {
		o.log.Warn("list a task's change sets to verify them", "taskId", string(id), "error", err)
		return rv
	}
	seen := map[domain.AgentID]bool{}
	for i := len(sets) - 1; i >= 0; i-- {
		cs := sets[i]
		if seen[cs.AgentID] || !verifiable(cs) {
			continue
		}
		seen[cs.AgentID] = true
		o.verifyOn(ctx, rv, cs)
	}
	return rv
}

// verifiable reports whether change set cs is verified after it changed:
// it passed its checks and can still move, and ritam's own verification
// did not write it. What a verification command writes (a coverage file,
// a cache) is captured as a change set like any other, and verifying that
// would run the commands for ever.
func verifiable(cs *domain.ChangeSet) bool {
	return cs != nil && cs.AgentID != domain.OrchestratorID && !cs.State.IsTerminal() &&
		domain.ChecksGate(cs).Status == domain.GatePassed
}

// liveVerify is the task's live run's verification, nil with no run, or one
// on its way out.
func (o *Orchestrator) liveVerify(task domain.TaskID) *runVerify {
	o.mu.Lock()
	defer o.mu.Unlock()
	if r, ok := o.running[task]; ok && !r.stopping && !r.ending {
		return r.verify
	}
	return nil
}

// verifying reports whether a verification command of the task's run is
// running or waits to.
func (o *Orchestrator) verifying(task domain.TaskID) bool {
	rv := o.liveVerify(task)
	if rv == nil {
		return false
	}
	rv.mu.Lock()
	defer rv.mu.Unlock()
	return rv.working || len(rv.queue) > 0
}

// verifyChange runs the after-change commands on change set cs of task, by
// the task's live run. With no run, or one on its way out, it does
// nothing: the next run's start verifies it.
func (o *Orchestrator) verifyChange(ctx context.Context, task domain.TaskID, cs *domain.ChangeSet) {
	if rv := o.liveVerify(task); rv != nil {
		o.verifyOn(ctx, rv, cs)
	}
}

// verifyOn queues the after-change commands that apply to change set cs and
// have no run on its current hash that ended with a result. It is also
// what starts the runs a gate still waits for.
func (o *Orchestrator) verifyOn(ctx context.Context, rv *runVerify, cs *domain.ChangeSet) {
	if !verifiable(cs) {
		return
	}
	cmds := o.commandsAt(ports.VerifyAfterChange, cs)
	if len(cmds) == 0 {
		return
	}
	runs, err := o.storage.VerificationRuns.ListByTask(ctx, rv.task)
	if err != nil {
		o.log.Warn("list a task's verification runs", "taskId", string(rv.task), "error", err)
		return
	}
	var jobs []*verifyJob
	for _, c := range cmds {
		if r := domain.LatestVerification(runs, cs.ID, cs.Hash, c.Name); r != nil && r.Status.Settled() {
			continue
		}
		jobs = append(jobs, &verifyJob{trigger: ports.VerifyAfterChange, name: c.Name, cs: cs.ID, hash: cs.Hash,
			author: cs.AgentID})
	}
	o.enqueueVerify(rv, jobs)
}

// enqueueVerify queues jobs and starts the worker if it is not running. A
// job queued or running already is not queued twice. A newer change from
// an author replaces that author's run of the same command on an older
// change: the queued one is dropped, and the running one cancelled, since
// the newer change is what the author stands by now.
func (o *Orchestrator) enqueueVerify(rv *runVerify, jobs []*verifyJob) {
	if len(jobs) == 0 {
		return
	}
	rv.mu.Lock()
	for _, j := range jobs {
		same := func(k *verifyJob) bool {
			return k != nil && k.trigger == j.trigger && k.name == j.name && k.cs == j.cs && k.hash == j.hash
		}
		if same(rv.current) || containsJob(rv.queue, same) {
			continue
		}
		if j.trigger == ports.VerifyAfterChange {
			older := func(k *verifyJob) bool {
				return k != nil && k.trigger == ports.VerifyAfterChange && k.author == j.author && k.name == j.name &&
					k.cs != j.cs
			}
			kept := rv.queue[:0:0]
			for _, k := range rv.queue {
				if !older(k) {
					kept = append(kept, k)
				}
			}
			rv.queue = kept
			if cur := rv.current; older(cur) && cur.cancel != nil && cur.why == "" {
				cur.why = fmt.Sprintf("replaced by %s, a newer change from %s", j.cs, authorName(j.author))
				cur.cancel()
			}
		}
		rv.queue = append(rv.queue, j)
	}
	start := !rv.working && len(rv.queue) > 0
	if start {
		rv.working = true
	}
	rv.mu.Unlock()
	if start {
		go o.verifyQueue(rv)
	}
}

func containsJob(jobs []*verifyJob, match func(*verifyJob) bool) bool {
	for _, j := range jobs {
		if match(j) {
			return true
		}
	}
	return false
}

// verifyQueue runs the queued jobs one after another and hands each outcome
// to the run loop, until the queue is empty or the run ends. Each job runs
// under a context of its own, so that a newer change can cancel it alone.
func (o *Orchestrator) verifyQueue(rv *runVerify) {
	for {
		rv.mu.Lock()
		if len(rv.queue) == 0 || rv.ctx.Err() != nil {
			rv.working, rv.current = false, nil
			rv.mu.Unlock()
			return
		}
		job := rv.queue[0]
		rv.queue = rv.queue[1:]
		ctx, cancel := context.WithCancel(rv.ctx)
		job.cancel, rv.current = cancel, job
		rv.mu.Unlock()

		run := o.runVerification(ctx, rv, job)
		cancel()
		// The job is no longer running once its run is stored: the loop
		// that reads the outcome must not count it as still to come.
		rv.mu.Lock()
		rv.current = nil
		rv.mu.Unlock()
		select {
		case rv.out <- verifyOutcome{job: job, run: run}:
		case <-rv.ctx.Done():
			rv.mu.Lock()
			rv.working = false
			rv.mu.Unlock()
			return
		}
	}
}

// runVerification stores a run of the job as running, runs it, and stores
// how it ended, announcing both. The records are written whatever becomes
// of ctx: a run cancelled part-way is stored as cancelled, never left as
// running. It returns nil, and runs nothing, when no run can be recorded:
// a run that left no record could never be read by a gate.
func (o *Orchestrator) runVerification(ctx context.Context, rv *runVerify, job *verifyJob) *domain.VerificationRun {
	if ctx.Err() != nil {
		return nil
	}
	keep := context.WithoutCancel(ctx)
	n, err := o.storage.VerificationRuns.NextSequence(keep)
	if err != nil {
		o.log.Warn("number a verification run", "taskId", string(rv.task), "error", err)
		return nil
	}
	started := &domain.VerificationRun{ID: domain.FormatVerificationRunID(n), TaskID: rv.task, ChangeSet: job.cs,
		Hash: job.hash, Name: job.name, Status: domain.VerificationRunning, StartedAt: time.Now()}
	if err := o.storage.VerificationRuns.Create(keep, started); err != nil {
		o.log.Warn("record a verification run", "taskId", string(rv.task), "error", err)
		return nil
	}
	o.Events.emit(keep, domain.EvtVerificationStarted, rv.task, job.author,
		fmt.Sprintf("%s started on %s (%s)", job.name, verifiedTarget(job.cs), started.ID),
		map[string]string{"run": string(started.ID), "name": job.name, "changeSet": string(job.cs),
			"hash": job.hash, "trigger": job.trigger})

	got, err := o.verifier.Run(ctx, ports.VerifyRequest{ID: started.ID, Task: rv.task, Name: job.name,
		ChangeSet: job.cs, Hash: job.hash})
	rv.mu.Lock()
	why := job.why
	rv.mu.Unlock()
	run := o.endedRun(ctx, started, got, err, why)
	if err := o.storage.VerificationRuns.Update(keep, run); err != nil {
		o.log.Warn("record how a verification run ended", "taskId", string(rv.task), "run", string(run.ID),
			"error", err)
	}
	o.announceVerification(keep, run, job.trigger, job.author)
	return run
}

// endedRun is the run to store from what the verifier returned. It is the
// run that was asked for whatever the verifier says, and never a pass the
// verifier did not report: no run, or one that did not end, is an error;
// one whose context was cancelled and that did not pass was cut short, and
// counts for nothing. The texts a command's output fills are cleared of
// the planted secrets, since agents are told them.
func (o *Orchestrator) endedRun(ctx context.Context, started, got *domain.VerificationRun, err error, why string) *domain.VerificationRun {
	run := got.Clone()
	switch {
	case err != nil || run == nil:
		run = started.Clone()
		run.Status = domain.VerificationError
		run.Reason = "the verifier returned no run"
		if err != nil {
			run.Reason = fmt.Sprintf("the run could not be made: %v", err)
		}
	case run.Status == domain.VerificationPassed:
	case ctx.Err() != nil:
		run.Status = domain.VerificationCancelled
		run.Reason = cmpOr(why, "the task's run ended before it finished")
	case !run.Status.Settled() && run.Status != domain.VerificationCancelled &&
		run.Status != domain.VerificationSkipped:
		run.Reason = fmt.Sprintf("it ended with no result (status %q)", run.Status)
		run.Status = domain.VerificationError
	}
	run.ID, run.TaskID, run.ChangeSet, run.Hash, run.Name =
		started.ID, started.TaskID, started.ChangeSet, started.Hash, started.Name
	if run.StartedAt.IsZero() {
		run.StartedAt = started.StartedAt
	}
	if run.EndedAt.IsZero() {
		run.EndedAt = time.Now()
	}
	run.Reason, run.Summary = o.scrub(run.Reason), o.scrub(run.Summary)
	for i := range run.Notes {
		run.Notes[i] = o.scrub(run.Notes[i])
	}
	for i := range run.Failures {
		run.Failures[i].Name, run.Failures[i].Output = o.scrub(run.Failures[i].Name), o.scrub(run.Failures[i].Output)
	}
	return run
}

func cmpOr(s, or string) string {
	if s != "" {
		return s
	}
	return or
}

// announceVerification records how a run ended as an event: passed, failed
// (failed, error, timeout) or cancelled.
func (o *Orchestrator) announceVerification(ctx context.Context, run *domain.VerificationRun, trigger string, author domain.AgentID) {
	typ := domain.EvtVerificationCancelled
	switch {
	case run.Status == domain.VerificationPassed:
		typ = domain.EvtVerificationPassed
	case run.Status.Fails():
		typ = domain.EvtVerificationFailed
	}
	o.Events.emit(ctx, typ, run.TaskID, author, verificationLine(run), map[string]string{
		"run": string(run.ID), "name": run.Name, "changeSet": string(run.ChangeSet), "hash": run.Hash,
		"trigger": trigger, "status": string(run.Status), "reason": run.Reason,
		"attempts": strconv.Itoa(run.Attempts), "flaky": strconv.FormatBool(run.Flaky),
		"passed": strconv.Itoa(run.Passed), "failed": strconv.Itoa(run.Failed), "skipped": strconv.Itoa(run.Skipped),
		"backend": run.Backend, "log": run.Log, "notes": strings.Join(run.Notes, "; "),
	})
}

// verificationLine says in a line how a run went: "unit failed on CS-007
// (VR-012): 2 failures".
func verificationLine(run *domain.VerificationRun) string {
	verb := map[domain.VerificationStatus]string{
		domain.VerificationPassed: "passed", domain.VerificationFailed: "failed",
		domain.VerificationError: "ended in an error", domain.VerificationTimeout: "timed out",
		domain.VerificationCancelled: "was cancelled", domain.VerificationRunning: "is running",
	}[run.Status]
	if verb == "" {
		verb = "ended as " + string(run.Status)
	}
	s := fmt.Sprintf("%s %s on %s (%s)", run.Name, verb, verifiedTarget(run.ChangeSet), run.ID)
	switch {
	case run.Status == domain.VerificationPassed && run.Flaky:
		s += fmt.Sprintf(", flaky: it passed on attempt %d", run.Attempts)
	case run.Failed == 1:
		s += ": 1 failure"
	case run.Failed > 1:
		s += fmt.Sprintf(": %d failures", run.Failed)
	case run.Reason != "" && run.Status != domain.VerificationPassed:
		s += ": " + run.Reason
	}
	return s
}

// verifiedTarget names what a run verified.
func verifiedTarget(cs domain.ChangeSetID) string {
	if cs == "" {
		return "the workspace"
	}
	return string(cs)
}

// authorName names who made a change, for a note.
func authorName(a domain.AgentID) string {
	if a == "" {
		return "outside any agent's turn"
	}
	return string(a)
}

// applyVerify acts on a run that ended, on the run loop. It returns
// done=true when the run must end: its context is over.
func (o *Orchestrator) applyVerify(ctx context.Context, id domain.TaskID, rv *runVerify, res verifyOutcome) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	switch res.job.trigger {
	case ports.VerifyAfterChange:
		o.changeVerified(ctx, id, res)
	case ports.VerifyBeforeDecision:
		o.decisionVerified(ctx, id, rv)
	}
	return false, nil
}

// changeVerified tells the author of a change set that a run on it did not
// pass, with the run's summary and the path of its full log, so that it can
// put it right; a change no agent of the task made is told to the
// authority. A run that never started (a command held for approval, no
// sandbox) is no fault of the author's and is told to nobody: its event
// says why. Nor is one on a change set that has moved on since.
func (o *Orchestrator) changeVerified(ctx context.Context, id domain.TaskID, res verifyOutcome) {
	run := res.run
	if run == nil || !run.Status.Fails() || run.Attempts == 0 {
		return
	}
	cs, err := o.storage.ChangeSets.Get(ctx, run.ChangeSet)
	if err != nil || cs.State.IsTerminal() || cs.Hash != run.Hash {
		return
	}
	t, err := o.Tasks.Get(ctx, id)
	if err != nil {
		o.log.Warn("tell an agent a verification failed", "taskId", string(id), "error", err)
		return
	}
	to, author := o.toldOfChange(t, cs)
	if to == "" {
		return
	}
	end := "Put it right; your next change is verified again."
	if !author {
		end = fmt.Sprintf("It is %s; weigh it before your FINAL_DECISION.", whoMade(cs))
	}
	m := o.changeNote(to, metaVerificationFailed, cs, failureReport(run)+"\n\n"+end)
	m.Metadata["verificationRun"] = string(run.ID)
	if err := o.deliverOrQueue(ctx, t, m); err != nil {
		o.log.Warn("tell an agent a verification failed", "taskId", string(id), "changeSet", string(cs.ID),
			"agentId", string(to), "error", err)
	}
}

// failureReport is a run that did not pass, for an agent: the line, the
// condensed output and where the full log is.
func failureReport(run *domain.VerificationRun) string {
	s := verificationLine(run)
	if run.Summary != "" {
		s += "\n\n" + run.Summary
	}
	if run.Log != "" {
		s += "\n\nFull log: " + run.Log
	}
	return s
}

// decisionVerify is where the verification of the workspace stands for a
// FINAL_DECISION: the commands that run before a decision, on the
// workspace as it stands now (key).
type decisionVerify struct {
	key string
	// missing are the commands with no run on key that ended with a
	// result; err says the runs could not be read.
	missing []string
	err     error
	// gate is the verification gate of the workspace at key; failedRuns
	// are the required commands' latest runs that did not pass.
	gate       domain.GateResult
	failedRuns []*domain.VerificationRun
	// flaky are the latest runs that passed after a failed attempt, on the
	// workspace and on the change sets still standing.
	flaky []*domain.VerificationRun
}

// waiting reports whether the decision must wait for verification.
func (v decisionVerify) waiting() bool { return len(v.missing) > 0 || v.err != nil }

// failed reports whether the verification gate of the workspace failed.
func (v decisionVerify) failed() bool { return v.gate.Status == domain.GateFailed }

// waits says what the decision waits for, nothing when it need not.
func (v decisionVerify) waits() []string {
	switch {
	case v.err != nil:
		return []string{fmt.Sprintf("the verification runs could not be read (%v)", v.err)}
	case len(v.missing) > 0:
		return []string{"verification of the workspace by " + strings.Join(v.missing, ", ")}
	}
	return nil
}

// decisionVerification works out the verification of the workspace for a
// FINAL_DECISION. Every before-decision command runs, whatever its paths:
// the workspace as a whole is what is decided on. It is the zero value,
// which holds nothing, when the task's run verifies nothing.
//
// The workspace is named by its key, which the task's change sets make up:
// a new change, or one reverted, makes a new key, and the commands run
// again. What ritam's own verification wrote is left out of it, or each run
// would make the next one due.
func (o *Orchestrator) decisionVerification(ctx context.Context, t *domain.Task) decisionVerify {
	var v decisionVerify
	if o.liveVerify(t.ID) == nil {
		return v
	}
	sets, err := o.storage.ChangeSets.ListByTask(ctx, t.ID)
	if err != nil {
		v.err = err
		return v
	}
	runs, err := o.storage.VerificationRuns.ListByTask(ctx, t.ID)
	if err != nil {
		v.err = err
		return v
	}
	v.key = workspaceKey(sets)
	var required []string
	for _, c := range o.commandsAt(ports.VerifyBeforeDecision, nil) {
		if c.Required {
			required = append(required, c.Name)
		}
		r := domain.LatestVerification(runs, "", v.key, c.Name)
		switch {
		case r == nil || !r.Status.Settled():
			v.missing = append(v.missing, c.Name)
		case r.Status.Fails() && c.Required:
			v.failedRuns = append(v.failedRuns, r)
		}
	}
	v.gate = domain.VerificationGate("", v.key, required, runs)
	v.flaky = flakyRuns(sets, runs, v.key)
	return v
}

// workspaceKey names the workspace as the task's change sets have left it.
func workspaceKey(sets []*domain.ChangeSet) string {
	h := sha256.New()
	for _, cs := range sets {
		if cs.AgentID == domain.OrchestratorID {
			continue
		}
		undone := ""
		if cs.State == domain.ChangeReverted || cs.State == domain.ChangeConflicted {
			undone = string(cs.State)
		}
		fmt.Fprintf(h, "%s %s %s\n", cs.ID, cs.Hash, undone)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// flakyRuns are the latest runs that passed after a failed attempt: on the
// workspace at key, and on each change set still standing at its hash.
func flakyRuns(sets []*domain.ChangeSet, runs []*domain.VerificationRun, key string) []*domain.VerificationRun {
	current := map[domain.ChangeSetID]string{"": key}
	for _, cs := range sets {
		if !cs.State.IsTerminal() {
			current[cs.ID] = cs.Hash
		}
	}
	var out []*domain.VerificationRun
	for _, r := range runs {
		hash, ok := current[r.ChangeSet]
		if !ok || r.Status != domain.VerificationPassed || !r.Flaky ||
			domain.LatestVerification(runs, r.ChangeSet, hash, r.Name) != r {
			continue
		}
		out = append(out, r)
	}
	return out
}

// deferForVerification starts the before-decision commands that have not
// run on the workspace as it stands, and tells the authority its
// FINAL_DECISION waits for them: it is told again when they end.
func (o *Orchestrator) deferForVerification(ctx context.Context, t *domain.Task, m *domain.Message, v decisionVerify) {
	if rv := o.liveVerify(t.ID); rv != nil && len(v.missing) > 0 {
		jobs := make([]*verifyJob, 0, len(v.missing))
		for _, name := range v.missing {
			jobs = append(jobs, &verifyJob{trigger: ports.VerifyBeforeDecision, name: name, hash: v.key})
		}
		// Marked before the jobs are queued: the outcomes are read on the
		// run loop, after this, and the last of them tells the authority.
		rv.mu.Lock()
		rv.decision = true
		rv.mu.Unlock()
		o.enqueueVerify(rv, jobs)
	}
	what := strings.Join(v.waits(), "; ")
	o.Events.emit(ctx, domain.EvtDecisionDeferred, t.ID, m.FromAgent, "decision not taken up until "+what,
		map[string]string{"messageId": string(m.ID), "count": strconv.Itoa(len(v.missing)), "gate": "verification"})
	gate := v.gate
	if v.err != nil {
		gate = domain.GateResult{Kind: domain.GateVerification, Status: domain.GatePending, Reason: what}
	}
	o.Events.emit(ctx, domain.EvtReviewGateBlocked, t.ID, m.FromAgent,
		"FINAL_DECISION waits for the verification gate: "+gate.Reason,
		map[string]string{"gate": string(domain.GateVerification), "status": string(gate.Status),
			"reason": gate.Reason, "refs": strings.Join(gate.Refs, ","), "messageId": string(m.ID)})
	content := fmt.Sprintf("Note from the orchestrator: your FINAL_DECISION was not taken up yet: it waits for "+
		"%s. You will be told how they went; then send FINAL_DECISION again. Have no files changed meanwhile, or "+
		"the commands run again on the changed workspace.", what)
	if v.err != nil {
		content = fmt.Sprintf("Note from the orchestrator: your FINAL_DECISION was not taken up: %s. Send it "+
			"again; if this goes on, ask the human (to=human).", what)
	}
	o.notice(ctx, t, t.AuthorityAgent, "decision-deferred", content)
}

// decisionVerified tells the authority how the before-decision runs went,
// once the last of them has ended: the gate passed, and it is to send its
// FINAL_DECISION again; or it failed, and that decision will be held for
// the human; or the workspace changed meanwhile.
func (o *Orchestrator) decisionVerified(ctx context.Context, id domain.TaskID, rv *runVerify) {
	rv.mu.Lock()
	if !rv.decision || rv.has(ports.VerifyBeforeDecision) {
		rv.mu.Unlock()
		return
	}
	rv.decision = false
	rv.mu.Unlock()
	t, err := o.Tasks.Get(ctx, id)
	if err != nil || t.State.IsTerminal() || t.State == domain.TaskPaused || t.AuthorityAgent == "" {
		return
	}
	v := o.decisionVerification(ctx, t)
	switch {
	case v.waiting():
		o.notice(ctx, t, t.AuthorityAgent, "decision-deferred", fmt.Sprintf(
			"Note from the orchestrator: the verification of the workspace is not complete: the decision waits "+
				"for %s, as the workspace changed while the commands ran or a run could not be made. Send "+
				"FINAL_DECISION again to have it verified as it stands now.", strings.Join(v.waits(), "; ")))
	case v.failed():
		var reports []string
		for _, r := range v.failedRuns {
			reports = append(reports, failureReport(r))
		}
		o.notice(ctx, t, t.AuthorityAgent, metaVerificationFailed, o.scrub(fmt.Sprintf(
			"Note from the orchestrator: verification of the workspace did not pass.\n\n%s\n\n"+
				"A FINAL_DECISION sent on the workspace as it stands is held for the human, who may approve it "+
				"anyway or reject it. Or have the failure put right first: the commands run again on the "+
				"changed workspace.", strings.Join(reports, "\n\n"))))
	default:
		o.notice(ctx, t, t.AuthorityAgent, metaGatesPassed, o.scrub(fmt.Sprintf(
			"Note from the orchestrator: the verification gate passed (%s). Send your FINAL_DECISION again to "+
				"complete the task.", v.gate.Reason)))
	}
}

// verificationCaveats records, on a FINAL_DECISION taken up, what the
// verification runs say it must be read with: a run that passed only
// after a failed attempt, and a gate that failed, which holds the decision
// for the human. Each goes into the decision's evidence too.
func (o *Orchestrator) verificationCaveats(ctx context.Context, t *domain.Task, m *domain.Message, v decisionVerify) {
	var notes []string
	if len(v.flaky) > 0 {
		var parts, ids []string
		for _, r := range v.flaky {
			parts = append(parts, fmt.Sprintf("%s was flaky (%s)", r.Name, r.ID))
			ids = append(ids, string(r.ID))
		}
		note := strings.Join(parts, "; ")
		o.Events.emit(ctx, domain.EvtDecisionCaveat, t.ID, m.FromAgent, note,
			map[string]string{"kind": "FLAKY_VERIFICATION", "runs": strings.Join(ids, ",")})
		notes = append(notes, note)
	}
	if v.failed() {
		var lines []string
		for _, r := range v.failedRuns {
			lines = append(lines, verificationLine(r))
		}
		what := strings.Join(lines, "; ")
		o.Events.emit(ctx, domain.EvtDecisionCaveat, t.ID, m.FromAgent,
			"decision held for you: verification of the workspace did not pass: "+what+"; approve it anyway, "+
				"or reject it to have it put right",
			map[string]string{"kind": "VERIFICATION_FAILED", "refs": strings.Join(v.gate.Refs, ",")})
		notes = append(notes, "verification did not pass: "+what)
	}
	if len(notes) == 0 {
		return
	}
	if m.Metadata == nil {
		m.Metadata = map[string]string{}
	}
	m.Metadata[metaVerificationCaveat] = strings.Join(notes, "; ")
}

// endStrandedVerification ends the task's runs a stopped ritam left
// running: nothing runs them any more, and a run left as running would
// stand for ever. Each is stored as cancelled, which counts for nothing,
// so its command runs again when it is next wanted.
func (o *Orchestrator) endStrandedVerification(ctx context.Context, id domain.TaskID) {
	if o.storage.VerificationRuns == nil {
		return
	}
	runs, err := o.storage.VerificationRuns.ListByTask(ctx, id)
	if err != nil {
		o.log.Warn("list a task's verification runs", "taskId", string(id), "error", err)
		return
	}
	for _, run := range runs {
		if run.Status != domain.VerificationRunning {
			continue
		}
		run.Status, run.Reason, run.EndedAt = domain.VerificationCancelled, "ritam stopped while it ran", time.Now()
		if err := o.storage.VerificationRuns.Update(ctx, run); err != nil {
			o.log.Warn("end a verification run left running", "taskId", string(id), "run", string(run.ID),
				"error", err)
			continue
		}
		o.announceVerification(ctx, run, "", "")
	}
}
