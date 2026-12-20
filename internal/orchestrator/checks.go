package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Kinds of the notes telling agents what the automated checks found in a
// change set.
const (
	metaChangeRejected = "change-rejected"
	metaChangeFindings = "change-findings"
)

// maxNoticeFindings is the most findings one notice lists; the rest are
// counted.
const maxNoticeFindings = 5

// checkOutcome is what the checks of one change set came back with: the
// findings, or why they could not be had. hash is the change set's hash as
// it was read before the checks ran, so that what is recorded is about the
// change that was checked.
type checkOutcome struct {
	id       domain.ChangeSetID
	hash     string
	findings []domain.ChangeFinding
	err      error
}

// runChecks are the checks of one run's change sets. They run off the run
// loop, one change set at a time, since they read every content a change
// added and take about a second and a half per megabyte of it; the run
// loop applies each outcome as it comes back. They are bound to the run:
// a pause or a stop abandons them, and the change sets they were checking
// stay captured for the next run to check.
type runChecks struct {
	ctx context.Context
	out chan checkOutcome

	mu sync.Mutex
	// queue is the change sets waiting to be checked, in order; pending
	// is every change set queued or being checked and not yet applied,
	// so that one announced twice is checked once.
	queue   []domain.ChangeSetID
	pending map[domain.ChangeSetID]bool
	working bool
}

// results is where the outcomes come back: none, ever, when the run checks
// nothing.
func (rc *runChecks) results() <-chan checkOutcome {
	if rc == nil {
		return nil
	}
	return rc.out
}

// openChecks starts checking a run's change sets, and checks at once every
// one of the task's that is neither checked nor over: a set whose capture
// was announced while no run was live, or whose announcement was lost when
// an adapter stopped just after storing it, is never left unchecked. It
// returns nil when there is no checker.
func (o *Orchestrator) openChecks(ctx context.Context, id domain.TaskID, r *taskRun) *runChecks {
	if o.checker == nil || o.storage.ChangeSets == nil {
		return nil
	}
	rc := &runChecks{ctx: ctx, out: make(chan checkOutcome), pending: map[domain.ChangeSetID]bool{}}
	o.mu.Lock()
	r.checks = rc
	o.mu.Unlock()
	o.checkLeftovers(ctx, id)
	return rc
}

// checkLeftovers checks the task's change sets that were never checked and
// can still move: whatever state a revert left them in, what they hold is
// still in the workspace in part.
func (o *Orchestrator) checkLeftovers(ctx context.Context, id domain.TaskID) {
	sets, err := o.storage.ChangeSets.ListByTask(ctx, id)
	if err != nil {
		o.log.Warn("list a task's change sets to check them", "taskId", string(id), "error", err)
		return
	}
	for _, cs := range sets {
		if !cs.Checked && !cs.State.IsTerminal() {
			o.checkChange(id, cs.ID)
		}
	}
}

// checkChange has change set cs of task checked by the task's live run. With
// no run, or one on its way out, it does nothing: the change set stays
// captured, and the next run's start checks it.
func (o *Orchestrator) checkChange(task domain.TaskID, cs domain.ChangeSetID) {
	o.mu.Lock()
	var rc *runChecks
	if r, ok := o.running[task]; ok && !r.stopping && !r.ending {
		rc = r.checks
	}
	o.mu.Unlock()
	if rc == nil {
		return
	}
	rc.mu.Lock()
	if rc.pending[cs] {
		rc.mu.Unlock()
		return
	}
	rc.pending[cs] = true
	rc.queue = append(rc.queue, cs)
	start := !rc.working
	rc.working = true
	rc.mu.Unlock()
	if start {
		go o.checkQueue(rc)
	}
}

// checkQueue checks the queued change sets one after another and hands each
// outcome to the run loop, until the queue is empty or the run ends. An
// outcome that comes back after the run ended is dropped unapplied; one
// handed over as it ends is not applied either (applyCheck).
func (o *Orchestrator) checkQueue(rc *runChecks) {
	for {
		rc.mu.Lock()
		if len(rc.queue) == 0 || rc.ctx.Err() != nil {
			rc.working = false
			rc.mu.Unlock()
			return
		}
		id := rc.queue[0]
		rc.queue = rc.queue[1:]
		rc.mu.Unlock()
		res := o.runCheck(rc.ctx, id)
		select {
		case rc.out <- res:
		case <-rc.ctx.Done():
			return
		}
	}
}

// runCheck reads the change set's hash, then runs the checks on it.
func (o *Orchestrator) runCheck(ctx context.Context, id domain.ChangeSetID) checkOutcome {
	res := checkOutcome{id: id}
	cs, err := o.storage.ChangeSets.Get(ctx, id)
	if err != nil {
		res.err = err
		return res
	}
	res.hash = cs.Hash
	res.findings, res.err = o.checker.Check(ctx, id)
	return res
}

// applyCheck records what the checks found in a change set and acts on it,
// on the run loop. It returns done=true when the run must end: its context
// is over, or the task was paused for a critical finding.
func (o *Orchestrator) applyCheck(ctx context.Context, id domain.TaskID, rc *runChecks, res checkOutcome) (bool, error) {
	rc.mu.Lock()
	delete(rc.pending, res.id)
	rc.mu.Unlock()
	if err := ctx.Err(); err != nil {
		// Paused or stopped as the outcome came back: it is not applied,
		// and the change set is checked again at the next run's start.
		return true, err
	}
	if res.err != nil {
		o.checkFailed(ctx, id, res.id, res.err)
		return false, nil
	}
	cs, err := o.recordCheck(ctx, res)
	if err != nil {
		o.checkFailed(ctx, id, res.id, err)
		return false, nil
	}
	if cs == nil {
		return false, nil
	}
	// A newer change by the same author leaves the reviews of the files it
	// changed again stale.
	o.supersede(ctx, id, cs)
	done, err := o.actOnCheck(ctx, id, cs)
	if err == nil && !done {
		// A change set that passed its checks is verified next.
		o.verifyChange(ctx, id, cs)
		o.gatesMoved(ctx, id)
	}
	return done, err
}

// checkFailed reports checks that could not be run or recorded. The change
// set is left as it was, captured, and is never taken as having passed:
// the next run's start checks it again.
func (o *Orchestrator) checkFailed(ctx context.Context, id domain.TaskID, cs domain.ChangeSetID, err error) {
	o.log.Warn("the checks of a change set could not be run", "taskId", string(id), "changeSet", string(cs),
		"error", err)
	o.Events.emit(ctx, domain.EvtChangeCheckFailed, id, "",
		fmt.Sprintf("%s could not be checked (%v); it stays unchecked and is checked again when the task next runs",
			cs, err),
		map[string]string{"changeSet": string(cs), "error": err.Error()})
}

// errCheckedChangeMoved refuses findings about a change set whose files are
// no longer those that were checked.
var errCheckedChangeMoved = errors.New("its record changed while it was checked")

// recordCheck stores the findings on the change set and moves it to the
// state they put it in, with a versioned update, reading it again when
// another writer moved it on meanwhile. It returns nil, and stores
// nothing, when the change set no longer needs the outcome: it was checked
// already, or it was reverted, superseded or landed while the checks ran,
// which stays as it is.
func (o *Orchestrator) recordCheck(ctx context.Context, res checkOutcome) (*domain.ChangeSet, error) {
	worst := domain.WorstSeverity(res.findings)
	for attempt := 1; ; attempt++ {
		cs, err := o.storage.ChangeSets.Get(ctx, res.id)
		if err != nil {
			return nil, err
		}
		if cs.Checked || cs.State.IsTerminal() {
			return nil, nil
		}
		if cs.Hash != res.hash || domain.ChangeSetHash(cs.Files) != cs.Hash {
			return nil, fmt.Errorf("%s: %w", cs.ID, errCheckedChangeMoved)
		}
		to := checkedState(cs.State, worst)
		if to != cs.State && !domain.CanTransitionChange(cs.State, to) {
			return nil, nil
		}
		cs.State, cs.Findings, cs.Checked, cs.UpdatedAt = to, res.findings, true, time.Now()
		err = o.storage.ChangeSets.Update(ctx, cs)
		if err == nil {
			return cs, nil
		}
		if !errors.Is(err, ports.ErrConflict) || attempt == maxChangeAttempts {
			return nil, err
		}
	}
}

// checkedState is the state the checks move a change set to from from. A
// captured one is rejected by a critical finding and checked otherwise.
// One a revert has moved on already, conflicted say, keeps its state:
// what the checks found is recorded on it all the same.
func checkedState(from domain.ChangeState, worst domain.Severity) domain.ChangeState {
	if from != domain.ChangeCaptured {
		return from
	}
	if worst.Rank() >= domain.SeverityCritical.Rank() {
		return domain.ChangeRejected
	}
	return domain.ChangeChecked
}

// actOnCheck reports a checked change set and acts on its worst finding: a
// critical one pauses the task, a harmful one is told to the author and
// the authority. A suspicious one needs no act here: the change set needs
// a review (ChangeSet.NeedsReview), which the findings themselves say.
func (o *Orchestrator) actOnCheck(ctx context.Context, id domain.TaskID, cs *domain.ChangeSet) (bool, error) {
	worst := cs.Worst()
	summary := fmt.Sprintf("%s checked: no findings", cs.ID)
	if n := len(cs.Findings); n > 0 {
		summary = fmt.Sprintf("%s checked: %s, the worst %s (%s)", cs.ID, countFindings(n), worst,
			findingLine(worstFinding(cs)))
		switch {
		case worst.Rank() >= domain.SeverityCritical.Rank():
			summary += "; it is rejected and the task paused"
		case worst.Rank() >= domain.SeverityHarmful.Rank():
			summary += "; the human must look at it"
		case worst.Rank() >= domain.SeveritySuspicious.Rank():
			summary += "; it needs a review"
		}
	}
	o.Events.emit(ctx, domain.EvtChangeChecked, id, cs.AgentID, summary, map[string]string{
		"changeSet": string(cs.ID), "worst": string(worst), "count": strconv.Itoa(len(cs.Findings)),
		"state": string(cs.State), "needsReview": strconv.FormatBool(cs.NeedsReview()),
	})
	switch {
	case worst.Rank() >= domain.SeverityCritical.Rank():
		return o.criticalChange(ctx, id, cs)
	case worst.Rank() >= domain.SeverityHarmful.Rank():
		o.harmfulChange(ctx, id, cs)
	}
	return false, nil
}

// criticalChange pauses the task for a change set with a critical finding,
// and tells the author, or the authority when no agent of the task made
// it. The note waits for the next run: the task is paused, and an agent
// handed it now would start a turn on a task that is not running.
func (o *Orchestrator) criticalChange(ctx context.Context, id domain.TaskID, cs *domain.ChangeSet) (bool, error) {
	what := describeFindings(cs, domain.SeverityCritical)
	reason := o.scrub(fmt.Sprintf("%s contains %s; revert it (:revert %s) or override", cs.ID, what, cs.ID.Short()))
	t, err := o.Tasks.Get(ctx, id)
	if err != nil {
		return true, err
	}
	to, author := o.toldOfChange(t, cs)
	content := fmt.Sprintf("The automated checks rejected your change %s: it contains %s. The task is paused "+
		"until the human reverts it or overrides; leave those files as they are until then.", cs.ID, what)
	if !author {
		content = fmt.Sprintf("The automated checks rejected %s, %s: it contains %s. The task is paused until "+
			"the human reverts it or overrides.", cs.ID, whoMade(cs), what)
	}
	if to != "" {
		m := o.changeNote(to, metaChangeRejected, cs, content)
		// No run can go live for the task until this one has let go of it,
		// so the note is queued with no count kept (deliverOrQueue).
		if err := o.Bus.Route(deferToNextRun(ctx), t, m); err != nil {
			o.log.Warn("tell an agent the checks rejected a change", "taskId", string(id),
				"changeSet", string(cs.ID), "agentId", string(to), "error", err)
		}
	}
	if t.State.IsTerminal() || t.State == domain.TaskPaused {
		return true, nil
	}
	_, err = o.Tasks.Pause(ctx, id, domain.HumanAgentID, reason)
	return true, err
}

// harmfulChange tells the author and the authority what harmful findings
// the checks made in a change set, so that the author can put right what
// it can and the authority weighs them before its decision. A change no
// agent of the task made is told to the authority alone.
func (o *Orchestrator) harmfulChange(ctx context.Context, id domain.TaskID, cs *domain.ChangeSet) {
	t, err := o.Tasks.Get(ctx, id)
	if err != nil {
		o.log.Warn("tell the agents what the checks found", "taskId", string(id), "error", err)
		return
	}
	list := listFindings(cs, domain.SeverityHarmful)
	to, author := o.toldOfChange(t, cs)
	var msgs []*domain.Message
	if author {
		msgs = append(msgs, o.changeNote(to, metaChangeFindings, cs, fmt.Sprintf(
			"The automated checks found what the human must look at in your change %s:\n%s\nThe human decides "+
				"whether each may pass. If one is a mistake, put it right and say what you changed.", cs.ID, list)))
	}
	if authority := t.AuthorityAgent; authority != "" && (!author || authority != to) {
		msgs = append(msgs, o.changeNote(authority, metaChangeFindings, cs, fmt.Sprintf(
			"The automated checks found what the human must look at in %s, %s:\n%s\nWeigh them before your "+
				"FINAL_DECISION.", cs.ID, whoMade(cs), list)))
	}
	if err := o.deliverOrQueue(ctx, t, msgs...); err != nil {
		o.log.Warn("tell the agents what the checks found", "taskId", string(id), "changeSet", string(cs.ID),
			"error", err)
	}
}

// toldOfChange is who is told of a change set's findings: its author, when
// an agent of the task made it and is on the task still, or else the
// authority; author says which.
func (o *Orchestrator) toldOfChange(t *domain.Task, cs *domain.ChangeSet) (to domain.AgentID, author bool) {
	if a := cs.AgentID; a != "" && !t.IsDropped(a) && (t.HasParticipant(a) || t.AuthorityAgent == a) {
		return a, true
	}
	return t.AuthorityAgent, false
}

// changeNote is a note from the orchestrator to agent about change set cs.
func (o *Orchestrator) changeNote(agent domain.AgentID, kind string, cs *domain.ChangeSet, content string) *domain.Message {
	return &domain.Message{
		FromAgent: domain.OrchestratorID,
		ToAgent:   agent,
		Type:      domain.MsgInformation,
		Content:   o.scrub(content),
		Metadata:  map[string]string{domain.MetaOrchestrator: kind, "changeSet": string(cs.ID)},
	}
}

// scrub takes the planted secrets out of a text the orchestrator writes
// from a change set's record. A finding never holds what it matched, but
// a path can hold anything.
func (o *Orchestrator) scrub(s string) string {
	if o.secrets == nil {
		return s
	}
	return o.secrets.Redact(s)
}

// whoMade names who made a change set, for a note to someone else.
func whoMade(cs *domain.ChangeSet) string {
	if cs.External() {
		return "changes made between turns, which no agent's turn made"
	}
	return string(cs.AgentID) + "'s change"
}

// worstFinding is the first of the change set's worst findings.
func worstFinding(cs *domain.ChangeSet) domain.ChangeFinding {
	worst := cs.Worst()
	for _, f := range cs.Findings {
		if f.Severity.Rank() >= worst.Rank() {
			return f
		}
	}
	return domain.ChangeFinding{}
}

// describeFindings names the first finding of at least the severity at,
// and counts the others: "F1 (CC-SECRET) in config.yaml line 4 and 2 more
// critical findings".
func describeFindings(cs *domain.ChangeSet, at domain.Severity) string {
	var first *domain.ChangeFinding
	more := 0
	for i, f := range cs.Findings {
		if f.Severity.Rank() < at.Rank() {
			continue
		}
		if first == nil {
			first = &cs.Findings[i]
		} else {
			more++
		}
	}
	if first == nil {
		return "no finding"
	}
	s := findingLine(*first)
	switch more {
	case 0:
	case 1:
		s += fmt.Sprintf(" and 1 more %s finding", at)
	default:
		s += fmt.Sprintf(" and %d more %s findings", more, at)
	}
	return s
}

// listFindings lists the findings of at least the severity at, one a line,
// each with its message, up to maxNoticeFindings of them.
func listFindings(cs *domain.ChangeSet, at domain.Severity) string {
	var lines []string
	more := 0
	for _, f := range cs.Findings {
		if f.Severity.Rank() < at.Rank() {
			continue
		}
		if len(lines) == maxNoticeFindings {
			more++
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s, %s: %s", findingLine(f), f.Severity, f.Message))
	}
	if more > 0 {
		lines = append(lines, fmt.Sprintf("- and %d more", more))
	}
	return strings.Join(lines, "\n")
}

// findingLine names a finding by its id, check and place, never by what
// it matched: "F1 (CC-SECRET) in config.yaml line 4".
func findingLine(f domain.ChangeFinding) string {
	s := fmt.Sprintf("%s (%s)", f.ID, f.Check)
	switch {
	case f.Path != "" && f.Line > 0:
		s += fmt.Sprintf(" in %s line %d", f.Path, f.Line)
	case f.Path != "":
		s += " in " + f.Path
	}
	return s
}

func countFindings(n int) string {
	if n == 1 {
		return "1 finding"
	}
	return strconv.Itoa(n) + " findings"
}

// ChangeCaptured reports a change set no turn reported -- changes found
// between turns, or those a turn that was cut off left -- and has it
// checked by its task's live run. With no run live, the next run's start
// checks it.
func (o *Orchestrator) ChangeCaptured(ctx context.Context, cs *domain.ChangeSet) {
	o.Events.emit(ctx, domain.EvtChangeCaptured, cs.TaskID, cs.AgentID, cs.Summary(), cs.Details())
	o.checkChange(cs.TaskID, cs.ID)
}
