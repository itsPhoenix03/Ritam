package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// commandsAt are the verification commands in force that run at point, on
// change set cs: those whose paths match a file it touches, or that have
// none. With cs nil, every one that runs at point.
func (o *Orchestrator) commandsAt(point string, cs *domain.ChangeSet) []ports.VerifyCommand {
	if o.verifier == nil || o.verifyPlan == nil {
		return nil
	}
	var out []ports.VerifyCommand
	for _, c := range o.verifyPlan.VerifyCommands() {
		if c.RunsAt(point) && (cs == nil || watchesChange(c, cs)) {
			out = append(out, c)
		}
	}
	return out
}

// watchesChange reports whether command c verifies a change to a file cs
// touches: a renamed file by its old name too.
func watchesChange(c ports.VerifyCommand, cs *domain.ChangeSet) bool {
	if c.Watches == nil {
		return true
	}
	for _, f := range cs.Files {
		if c.Watches(f.Path) || (f.OldPath != "" && c.Watches(f.OldPath)) {
			return true
		}
	}
	return false
}

// VerificationGate is the verification gate of change set id as it stands
// now: passed only when the latest run on its current hash of every
// required after-change command whose paths match it passed, failed when
// one of those failed, ended in an error or timed out, and pending
// otherwise. A change set ritam's own verification wrote is verified by no
// command, and one no required command applies to waits for none, so
// both pass it; the other gates still apply to them.
func (o *Orchestrator) VerificationGate(ctx context.Context, id domain.ChangeSetID) (domain.GateResult, error) {
	cs, err := o.storage.ChangeSets.Get(ctx, id)
	if err != nil {
		return domain.GateResult{}, err
	}
	required := o.requiredAfterChange(cs)
	var runs []*domain.VerificationRun
	if len(required) > 0 && o.storage.VerificationRuns != nil {
		if runs, err = o.storage.VerificationRuns.ListByTask(ctx, cs.TaskID); err != nil {
			return domain.GateResult{}, err
		}
	}
	return domain.VerificationGate(cs.ID, cs.Hash, required, runs), nil
}

// requiredAfterChange are the names of the required after-change commands
// that verify cs: none for what ritam's own verification wrote.
func (o *Orchestrator) requiredAfterChange(cs *domain.ChangeSet) []string {
	if cs.AgentID == domain.OrchestratorID {
		return nil
	}
	var required []string
	for _, c := range o.commandsAt(ports.VerifyAfterChange, cs) {
		if c.Required {
			required = append(required, c.Name)
		}
	}
	return required
}

// GateReports are the gate reports of task id's change sets that a
// FINAL_DECISION waits on, as they stand now (decisionGates).
func (o *Orchestrator) GateReports(ctx context.Context, id domain.TaskID) ([]domain.GateReport, error) {
	t, err := o.Tasks.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	g, err := o.decisionGates(ctx, t)
	return g.reports, err
}

// setGates are the gates of a task's change sets: a report for each that
// bears on the workspace, and the runs that failed a change set's
// verification gate.
type setGates struct {
	reports    []domain.GateReport
	failedRuns []*domain.VerificationRun
}

// decisionGates are the gates a FINAL_DECISION waits on besides the
// verification of the workspace: one report for each change set of the
// task that still bears on the workspace, in the order they were made.
//
// A reverted change set bears on nothing: its change was taken out. One
// landed passed its gates to land. One superseded keeps its checks gate
// alone: its files were changed again, and the newer change set is
// reviewed and verified in its place, but what its checks found may still
// be in them, and no newer change's checks look at it again. Every other
// one has its checks gate, its review gate when it needs a review
// (domain.ReviewsNeeded), its human gate when the task's policy asks for
// the human, and its verification gate when it is its author's newest: the
// commands run on the workspace as a whole, so the newest change of an
// author is verified with everything that author did before it, and an
// older one's runs are replaced by the newer one's (enqueueVerify). What
// ritam's own verification wrote is checked, and neither reviewed nor
// verified.
func (o *Orchestrator) decisionGates(ctx context.Context, t *domain.Task) (setGates, error) {
	var g setGates
	if o.storage.ChangeSets == nil || o.storage.ChangeReviews == nil {
		return g, nil
	}
	sets, err := o.storage.ChangeSets.ListByTask(ctx, t.ID)
	if err != nil {
		return g, err
	}
	reviews, err := o.storage.ChangeReviews.ListByTask(ctx, t.ID)
	if err != nil {
		return g, err
	}
	var runs []*domain.VerificationRun
	if o.storage.VerificationRuns != nil {
		if runs, err = o.storage.VerificationRuns.ListByTask(ctx, t.ID); err != nil {
			return g, err
		}
	}
	history, err := o.storage.Messages.ListByTask(ctx, t.ID)
	if err != nil {
		return g, err
	}
	book := newReviewBook(history, sets)
	newest := map[domain.AgentID]domain.ChangeSetID{}
	for _, cs := range sets {
		if !cs.State.IsTerminal() {
			newest[cs.AgentID] = cs.ID
		}
	}
	for _, cs := range sets {
		if cs.State == domain.ChangeReverted || cs.State == domain.ChangeLanded {
			continue
		}
		r := domain.GateReport{ChangeSet: cs.ID, Hash: cs.Hash}
		checks := domain.ChecksGate(cs)
		if checks.Status == domain.GateFailed {
			checks.Reason += fmt.Sprintf(" (the human may waive each: :waive %s <finding> <reason>; or revert it: "+
				":revert %s)", cs.ID.Short(), cs.ID.Short())
		}
		r.Results = append(r.Results, checks)
		if cs.State != domain.ChangeSuperseded && cs.AgentID != domain.OrchestratorID {
			barred := func(a domain.AgentID) string { return o.reviewerBarred(t, cs, a) }
			if rg, ok := domain.ReviewGate(cs, t.Review, reviews, barred); ok {
				if rg.Status == domain.GatePending {
					rg.Reason += o.reviewHint(t, cs, reviews, book)
				}
				r.Results = append(r.Results, rg)
			}
			if hg, ok := domain.HumanGate(cs, t.Review, reviews); ok {
				if hg.Status == domain.GatePending {
					hg.Reason += fmt.Sprintf(" (:approve-change %s)", cs.ID.Short())
				}
				r.Results = append(r.Results, hg)
			}
		}
		if cs.State != domain.ChangeSuperseded && newest[cs.AgentID] == cs.ID {
			if required := o.requiredAfterChange(cs); len(required) > 0 {
				vg := domain.VerificationGate(cs.ID, cs.Hash, required, runs)
				r.Results = append(r.Results, vg)
				if vg.Status == domain.GateFailed {
					for _, name := range required {
						if run := domain.LatestVerification(runs, cs.ID, cs.Hash, name); run != nil && run.Status.Fails() {
							g.failedRuns = append(g.failedRuns, run)
						}
					}
				}
			}
		}
		g.reports = append(g.reports, r)
	}
	return g, nil
}

// askedToReview are the agents with a review request open, by the change
// set they were asked to review.
func askedToReview(ledger []domain.Request) map[domain.ChangeSetID][]domain.AgentID {
	out := map[domain.ChangeSetID][]domain.AgentID{}
	for _, r := range domain.OpenRequests(ledger) {
		if id, ok := domain.ReviewRequestOf(r.Message); ok {
			out[id] = append(out[id], r.Message.ToAgent)
		}
	}
	return out
}

// reviewHint says, after a review gate that waits, who was asked, or who
// can be: the agents asked and not answered yet; or that no agent of the
// task can review the change set, and the human must approve it; or that
// every agent that could was asked already, and the human must approve it
// or name another; or that the agent to be asked is reviewing another
// change set first; or that nobody was asked yet. reviews are the task's,
// and book what its messages say of the requests.
func (o *Orchestrator) reviewHint(t *domain.Task, cs *domain.ChangeSet, reviews []*domain.ChangeReview,
	book *reviewBook) string {
	c := o.chooseReviewers(t, cs, reviews, book)
	switch {
	case len(c.asked) > 0:
		return " (asked " + listAgents(c.asked) + ")"
	case len(o.eligibleReviewers(t, cs)) == 0:
		return fmt.Sprintf(" (no agent of the task can review it: the human may approve it with :approve-change %s)",
			cs.ID.Short())
	case len(c.free) == 0 && len(c.busy) > 0:
		return fmt.Sprintf(" (%s is to be asked once it has reviewed the change set it was asked to review)",
			c.busy[0])
	case len(c.free) == 0:
		return fmt.Sprintf(" (no agent is left to ask: the human may approve it with :approve-change %s, or add a "+
			"reviewer with :reviewers %s add <agent>)", cs.ID.Short(), t.ID)
	}
	return fmt.Sprintf(" (nobody has been asked: an agent that did not make it may review it, with a REVIEW naming "+
		"change=%s; or the human may approve it with :approve-change %s)", cs.ID.Short(), cs.ID.Short())
}

// eligibleReviewers are the agents of task t whose review of cs would
// count, in the order they take part.
func (o *Orchestrator) eligibleReviewers(t *domain.Task, cs *domain.ChangeSet) []domain.AgentID {
	var out []domain.AgentID
	for _, p := range t.Participants {
		if o.reviewerBarred(t, cs, p) == "" {
			out = append(out, p)
		}
	}
	return out
}

// reviewersToAsk are the agents that may be asked to review cs, in the
// order they are asked: the reviewers the task's policy names, in its
// order; then the agents whose role on the task is REVIEWER; then the
// other agents that are not the authority, those of another kind than the
// author's first (a codex agent's change is better read by a claude one,
// which does not share its blind spots); then the authority, whose time
// is the task's to spend last. Only agents whose review would count
// (reviewerBarred) are named, and none whose last turn failed
// (failingNow). The author, when the policy lets it review its own
// change, comes last unless the policy names it.
func (o *Orchestrator) reviewersToAsk(t *domain.Task, cs *domain.ChangeSet) []domain.AgentID {
	var out []domain.AgentID
	seen := map[domain.AgentID]bool{}
	add := func(a domain.AgentID) {
		if seen[a] {
			return
		}
		seen[a] = true
		if o.reviewerBarred(t, cs, a) == "" && !o.failingNow(t.ID, a) {
			out = append(out, a)
		}
	}
	for _, a := range t.Review.Reviewers {
		add(a)
	}
	for _, a := range t.Participants {
		if a != cs.AgentID && o.Authority.RoleOf(t, a) == domain.RoleReviewer {
			add(a)
		}
	}
	author := o.kindOf(t.ID, cs.AgentID)
	var same []domain.AgentID
	for _, a := range t.Participants {
		if a == t.AuthorityAgent || a == cs.AgentID {
			continue
		}
		// An agent whose kind cannot be told is not taken for another
		// kind: diversity that cannot be known is not counted on.
		if k := o.kindOf(t.ID, a); author != "" && k != "" && k != author {
			add(a)
		} else {
			same = append(same, a)
		}
	}
	for _, a := range same {
		add(a)
	}
	if t.AuthorityAgent != cs.AgentID {
		add(t.AuthorityAgent)
	}
	add(cs.AgentID)
	return out
}

// startGateWork starts what the change sets' gates in g wait for: the
// verification of a change set that has not run, and, for a change set
// waiting for a review, the review of the agents first in order
// (askForReviews) until as many are asked as approvals are needed. A
// decision waits, so no change set waits for its author's settle here. It
// reports whether it asked anyone.
func (o *Orchestrator) startGateWork(ctx context.Context, t *domain.Task, g setGates) bool {
	askedAny := false
	for _, r := range g.reports {
		if r.Passed() {
			continue
		}
		var review, verify bool
		for _, res := range r.Results {
			if res.Status != domain.GatePending {
				continue
			}
			review = review || res.Kind == domain.GateReview
			verify = verify || res.Kind == domain.GateVerification
		}
		if !review && !verify {
			continue
		}
		cs, err := o.storage.ChangeSets.Get(ctx, r.ChangeSet)
		if err != nil {
			o.log.Warn("read a change set a decision waits for", "taskId", string(t.ID), "changeSet",
				string(r.ChangeSet), "error", err)
			continue
		}
		if verify {
			o.verifyChange(ctx, t.ID, cs)
		}
		if review {
			if asked, _ := o.askForReviews(ctx, t, cs); asked {
				askedAny = true
			}
		}
	}
	return askedAny
}

// askForReviews asks for the review of cs, while its review gate waits:
// the agents first in order that are free (chooseReviewers), until as many
// approvals are given or asked for as it needs. An agent reviewing
// another change set of the task is asked once it has answered. It
// reports whether it asked anyone, and how many approvals no agent is
// left to give, which only the human can stand in for: none while an
// agent may still be asked.
//
// Asking is one at a time: two looks at once would each find nobody
// asked, and ask twice.
func (o *Orchestrator) askForReviews(ctx context.Context, t *domain.Task, cs *domain.ChangeSet) (asked bool, short int) {
	o.asking.Lock()
	defer o.asking.Unlock()
	reviews, err := o.storage.ChangeReviews.ListByChangeSet(ctx, cs.ID)
	if err != nil {
		return false, 0
	}
	barred := func(a domain.AgentID) string { return o.reviewerBarred(t, cs, a) }
	if g, ok := domain.ReviewGate(cs, t.Review, reviews, barred); !ok || g.Status != domain.GatePending {
		return false, 0
	}
	history, err := o.storage.Messages.ListByTask(ctx, t.ID)
	if err != nil {
		return false, 0
	}
	sets, err := o.storage.ChangeSets.ListByTask(ctx, t.ID)
	if err != nil {
		return false, 0
	}
	c := o.chooseReviewers(t, cs, reviews, newReviewBook(history, sets))
	if len(c.asked) > 0 && cs.State == domain.ChangeChecked {
		// Asked for before its checks had passed.
		o.markInReview(ctx, cs.ID)
	}
	for _, a := range c.free {
		if c.covered >= c.need {
			break
		}
		if _, err := o.RequestReview(ctx, cs.ID, a); err != nil {
			o.log.Info("ask an agent for a review", "taskId", string(t.ID), "changeSet", string(cs.ID),
				"agentId", string(a), "error", err)
			continue
		}
		c.covered++
		asked = true
	}
	if c.covered < c.need && len(c.busy) == 0 {
		short = c.need - c.covered
	}
	return asked, short
}

// gateWait is where a FINAL_DECISION held back by its gates stands, for one
// run of a task. It is the run's alone: a decision held back is never
// carried into another run, where the authority is told to carry on and
// sends it again.
type gateWait struct {
	// mu is held while the gates are read and the authority told, so that
	// two things moving the gates at once tell it once.
	mu sync.Mutex
	// held is set while a decision waits for its gates; the authority is
	// told once they have all passed, and then it is cleared.
	held bool
	// told is the failure the authority was last told of, so that each is
	// told once.
	told string
}

// gateWaitOf is the gate wait of task id's live run, nil with none or one
// on its way out.
func (o *Orchestrator) gateWaitOf(id domain.TaskID) *gateWait {
	o.mu.Lock()
	defer o.mu.Unlock()
	if r, ok := o.running[id]; ok && !r.stopping && !r.ending {
		return &r.gates
	}
	return nil
}

// holdForGates marks the decision v describes as held back by its gates.
func (o *Orchestrator) holdForGates(id domain.TaskID, v decisionVerify) {
	if gw := o.gateWaitOf(id); gw != nil {
		gw.mu.Lock()
		gw.held, gw.told = true, v.failureKey()
		gw.mu.Unlock()
	}
}

// gatesMoved is called when something a change set's gate reads has moved:
// a review, a waiver, a check, a verification run, a supersession, a
// revert, the review policy. A decision held back by its gates in the
// task's live run is told, once, that they have all passed, or of a gate
// that did not pass. With no decision held back, nobody is told anything:
// the gates are read when a decision comes. Either way, who is asked for a
// review is looked at again (requestReviews), as what moved may need one,
// or have answered one.
func (o *Orchestrator) gatesMoved(ctx context.Context, id domain.TaskID) {
	if !o.gateChanges {
		return
	}
	o.reviewsDue(id)
	gw := o.gateWaitOf(id)
	if gw == nil {
		return
	}
	gw.mu.Lock()
	defer gw.mu.Unlock()
	if !gw.held {
		return
	}
	if rv := o.liveVerify(id); rv != nil {
		rv.mu.Lock()
		running := rv.decision && rv.has(ports.VerifyBeforeDecision)
		rv.mu.Unlock()
		if running {
			// The workspace is being verified for the decision; the last of
			// those runs tells the authority (decisionVerified).
			return
		}
	}
	t, err := o.Tasks.Get(ctx, id)
	if err != nil || t.State.IsTerminal() || t.State == domain.TaskPaused || t.AuthorityAgent == "" {
		return
	}
	o.tellGates(ctx, t, gw, o.decisionVerification(ctx, t))
}

// tellGates tells the authority, whose decision gw holds back, where its
// gates stand in v: a gate that did not pass, once for each failure; that
// the workspace must be verified again, as it changed; or that every gate
// passed. Until then it is told nothing more. The caller holds gw.mu.
//
// What a change set's gate waits for now is started first: a gate that
// moved may wait for something it did not before, such as the review a
// finding asks for once the checks have found it.
func (o *Orchestrator) tellGates(ctx context.Context, t *domain.Task, gw *gateWait, v decisionVerify) {
	if v.setsWaiting() && o.startGateWork(ctx, t, v.sets) {
		v = o.decisionVerification(ctx, t)
	}
	if key := v.failureKey(); key != "" && key != gw.told {
		gw.told = key
		o.gateNote(ctx, t, metaVerificationFailed, v.failureNote())
	}
	switch {
	case v.setsWaiting():
		// A change set's gate still waits: for a review, a check, a run.
	case v.waiting():
		gw.held = false
		o.gateNote(ctx, t, "decision-deferred", fmt.Sprintf(
			"Note from the orchestrator: the verification of the workspace is not complete: the decision waits "+
				"for %s, as the workspace changed since or a run could not be made. Send FINAL_DECISION again "+
				"to have it verified as it stands now.", strings.Join(v.waits(), "; ")))
	case !v.failed():
		gw.held, gw.told = false, ""
		o.gateNote(ctx, t, metaGatesPassed, v.passedNote())
	}
}

// gateNote tells the task's authority content, as a note of kind: at once
// when the run is live, at its next run otherwise.
func (o *Orchestrator) gateNote(ctx context.Context, t *domain.Task, kind, content string) {
	m := &domain.Message{FromAgent: domain.OrchestratorID, ToAgent: t.AuthorityAgent, Type: domain.MsgInformation,
		Content: o.scrub(content), Metadata: map[string]string{domain.MetaOrchestrator: kind}}
	if err := o.deliverOrQueue(ctx, t, m); err != nil {
		o.log.Warn("tell the authority where its decision's gates stand", "taskId", string(t.ID), "kind", kind,
			"error", err)
	}
}
