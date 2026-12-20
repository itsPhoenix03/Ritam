package orchestrator

import (
	"context"
	"fmt"
	"sync"
	"time"

	"ritam/internal/domain"
)

// Choosing reviewers. Each change set that needs a review
// (domain.ReviewsNeeded) is reviewed by agents the orchestrator asks
// itself, once its checks have passed, with nobody asking for it: a
// decision that waits for a review must never wait with nobody asked. The
// agents are taken in one order (reviewersToAsk), each asked once for a
// change as it stands; one that leaves its request unanswered, or is
// dropped, is replaced by the next; and with no agent left, the human is
// asked. An author that changes its files again soon after is given time
// to (the settle), so that the change it is still making is reviewed
// rather than each step of it.

// NoReviewSettle, as Deps.ReviewSettle, asks for a change set's reviews as
// soon as its checks have passed, with no wait for a newer change.
const NoReviewSettle time.Duration = -1

// defaultReviewSettle is the settle when Deps.ReviewSettle is not set: the
// default of review.changes.settle.
const defaultReviewSettle = 20 * time.Second

// runReviews is where one run's asking for reviews stands. It is the
// run's alone: a new run looks at every change set afresh.
type runReviews struct {
	// due is signalled when something who is asked depends on has moved:
	// a check, a review, a request closed (as unanswered, or as its agent
	// was dropped), the policy, a role, a settle that ran out. The run
	// loop then looks at every change set (requestReviews). It holds one
	// signal, as one look covers them all.
	due chan struct{}

	mu sync.Mutex
	// seen are the change sets found checked. One found checked for the
	// first time starts its author's settle; those already checked when
	// the run started waited long enough before it, and start none.
	seen map[domain.ChangeSetID]bool
	// until is, by author, when its change sets stop waiting for a newer
	// change.
	until map[domain.AgentID]time.Time
	// human is, by change set, the hash the human was asked to review it
	// at: the human is asked once for a change, unless an agent is asked
	// for it meanwhile and fails it too.
	human map[domain.ChangeSetID]string
	// timers end the settles; stopped is set, and they are stopped, when
	// the run ends.
	timers  []*time.Timer
	stopped bool
}

// signal marks the run's change sets as due for a look, once: a signal
// already waiting covers this one too. It never blocks, as it is called
// from event handlers.
func (rv *runReviews) signal() {
	if rv == nil {
		return
	}
	select {
	case rv.due <- struct{}{}:
	default:
	}
}

// dueC is where the run loop hears a look is due: never, with no run state.
func (rv *runReviews) dueC() <-chan struct{} {
	if rv == nil {
		return nil
	}
	return rv.due
}

// stop stops the settles' timers once the run has ended.
func (rv *runReviews) stop() {
	rv.mu.Lock()
	defer rv.mu.Unlock()
	rv.stopped = true
	for _, tm := range rv.timers {
		tm.Stop()
	}
	rv.timers = nil
}

// settling are the change sets, of sets in the order they were made, whose
// reviews wait for a newer change now: those older than a change set of
// the same author that is being checked, which may make them moot, and
// every one of an author whose last change set found checked was found
// less than settle ago. A change set found checked for the first time
// starts its author's settle here, and a look is due when it runs out.
// With no settle, nothing waits.
func (rv *runReviews) settling(sets []*domain.ChangeSet, checking map[domain.ChangeSetID]bool, settle time.Duration,
	now time.Time) map[domain.ChangeSetID]bool {
	held := map[domain.ChangeSetID]bool{}
	if settle <= 0 {
		return held
	}
	rv.mu.Lock()
	defer rv.mu.Unlock()
	newer := map[domain.AgentID]bool{}
	for i := len(sets) - 1; i >= 0; i-- {
		cs := sets[i]
		if newer[cs.AgentID] {
			held[cs.ID] = true
		}
		if checking[cs.ID] {
			newer[cs.AgentID] = true
		}
	}
	for _, cs := range sets {
		if cs.Checked && !rv.seen[cs.ID] {
			rv.seen[cs.ID] = true
			rv.until[cs.AgentID] = now.Add(settle)
			if !rv.stopped {
				rv.timers = append(rv.timers, time.AfterFunc(settle, rv.signal))
			}
		}
	}
	for _, cs := range sets {
		if now.Before(rv.until[cs.AgentID]) {
			held[cs.ID] = true
		}
	}
	return held
}

// openReviews starts asking for the reviews of a run's change sets, with a
// look at them all once the run loop starts. It returns nil when change
// sets have no gates, and nobody is asked for a review on their account.
func (o *Orchestrator) openReviews(ctx context.Context, id domain.TaskID, r *taskRun) *runReviews {
	if !o.gateChanges {
		return nil
	}
	rv := &runReviews{due: make(chan struct{}, 1), seen: map[domain.ChangeSetID]bool{},
		until: map[domain.AgentID]time.Time{}, human: map[domain.ChangeSetID]string{}}
	if sets, err := o.storage.ChangeSets.ListByTask(ctx, id); err == nil {
		for _, cs := range sets {
			if cs.Checked {
				rv.seen[cs.ID] = true
			}
		}
	}
	context.AfterFunc(ctx, rv.stop)
	o.mu.Lock()
	r.reviews = rv
	o.mu.Unlock()
	rv.signal()
	return rv
}

// reviewsDue tells task id's live run that a look at its change sets'
// reviews is due. With no run, or one on its way out, it does nothing:
// the next run looks at them all when it starts.
func (o *Orchestrator) reviewsDue(id domain.TaskID) {
	o.mu.Lock()
	var rv *runReviews
	if r, ok := o.running[id]; ok && !r.stopping && !r.ending {
		rv = r.reviews
	}
	o.mu.Unlock()
	rv.signal()
}

// requestReviews asks for the reviews the task's change sets need, on the
// run loop: for each change set whose checks have passed and whose review
// gate waits, and that does not wait for a newer change (settling), the
// agents first in order are asked until as many approvals are given or
// asked for as it needs (askForReviews); with no agent left to ask, the
// human is (askHuman). rc is the run's checks, whose change sets in
// progress hold their authors' older ones.
func (o *Orchestrator) requestReviews(ctx context.Context, id domain.TaskID, rv *runReviews, rc *runChecks) {
	t, err := o.Tasks.Get(ctx, id)
	if err != nil || t.State.IsTerminal() || t.State == domain.TaskPaused {
		return
	}
	sets, err := o.storage.ChangeSets.ListByTask(ctx, id)
	if err != nil {
		o.log.Warn("list a task's change sets to ask for their reviews", "taskId", string(id), "error", err)
		return
	}
	held := rv.settling(sets, rc.checking(), o.reviewSettle, time.Now())
	for _, cs := range sets {
		if !awaitsReviewers(cs) || held[cs.ID] {
			continue
		}
		asked, short := o.askForReviews(ctx, t, cs)
		if asked {
			// An agent asked may yet fail the change too; then the human
			// is asked again.
			rv.mu.Lock()
			delete(rv.human, cs.ID)
			rv.mu.Unlock()
		}
		if short > 0 {
			o.askHuman(ctx, t, cs, rv, short)
		}
	}
}

// awaitsReviewers reports whether cs may have reviewers asked for it now:
// it is checked, its checks gate has not failed, it is still open, and an
// agent made it. A change whose checks found something harmful waits for
// the human's waiver first: its author is told and may change it, and a
// review of what is about to change is a turn spent for nothing. What
// ritam's own verification wrote has no review gate.
func awaitsReviewers(cs *domain.ChangeSet) bool {
	return cs.Checked && !cs.State.IsTerminal() && cs.AgentID != domain.OrchestratorID &&
		domain.ChecksGate(cs).Status != domain.GateFailed
}

// askHuman tells the human that change set cs needs short more approvals
// than any agent of the task is left to give, once for the change as it
// stands: a ReviewGateBlocked event marked ask=human, which the UI shows.
func (o *Orchestrator) askHuman(ctx context.Context, t *domain.Task, cs *domain.ChangeSet, rv *runReviews, short int) {
	rv.mu.Lock()
	if rv.human[cs.ID] == cs.Hash {
		rv.mu.Unlock()
		return
	}
	rv.human[cs.ID] = cs.Hash
	rv.mu.Unlock()
	need := "a review and no agent can give it"
	if short > 1 {
		need = fmt.Sprintf("%d reviews and no agent can give them", short)
	}
	summary := fmt.Sprintf("%s needs %s: :approve-change %s, or add a reviewer (:reviewers %s add <agent>)",
		cs.ID, need, cs.ID.Short(), t.ID)
	o.Events.emit(ctx, domain.EvtReviewGateBlocked, t.ID, "", summary, map[string]string{
		"gate": string(domain.GateReview), "status": string(domain.GatePending), "reason": summary,
		"refs": string(cs.ID), "changeSets": string(cs.ID), "ask": "human"})
}

// checking are the change sets the run's checks have in hand.
func (rc *runChecks) checking() map[domain.ChangeSetID]bool {
	out := map[domain.ChangeSetID]bool{}
	if rc == nil {
		return out
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	for id := range rc.pending {
		out[id] = true
	}
	return out
}

// reviewBook is what a task's messages say about the reviews the
// orchestrator asked for: which requests are open, and every one sent.
type reviewBook struct {
	// open is, by change set, the agents with a request open for it.
	open map[domain.ChangeSetID][]domain.AgentID
	// openOn is, by agent, the change sets it has a request open for.
	openOn map[domain.AgentID][]domain.ChangeSetID
	// sent holds each request sent, answered, open or closed.
	sent map[sentReview]bool
	// live are the change sets not yet reverted, superseded or landed.
	live map[domain.ChangeSetID]bool
}

// sentReview is one review request: who was asked, for which change set
// as it stood then.
type sentReview struct {
	cs    domain.ChangeSetID
	hash  string
	agent domain.AgentID
}

// newReviewBook reads the book from a task's messages and change sets.
func newReviewBook(history []*domain.Message, sets []*domain.ChangeSet) *reviewBook {
	b := &reviewBook{open: askedToReview(domain.BuildLedger(history)), openOn: map[domain.AgentID][]domain.ChangeSetID{},
		sent: map[sentReview]bool{}, live: map[domain.ChangeSetID]bool{}}
	for cs, agents := range b.open {
		for _, a := range agents {
			b.openOn[a] = append(b.openOn[a], cs)
		}
	}
	for _, m := range history {
		if id, ok := domain.ReviewRequestOf(m); ok {
			b.sent[sentReview{id, m.Metadata[domain.MetaChangeHash], m.ToAgent}] = true
		}
	}
	for _, cs := range sets {
		if !cs.State.IsTerminal() {
			b.live[cs.ID] = true
		}
	}
	return b
}

// sentBefore reports whether agent was asked to review cs as it stands,
// by a request that named its hash or, written before requests did, none.
func (b *reviewBook) sentBefore(cs *domain.ChangeSet, agent domain.AgentID) bool {
	return b.sent[sentReview{cs.ID, cs.Hash, agent}] || b.sent[sentReview{cs.ID, "", agent}]
}

// busy reports whether agent has a review of another change set of the
// task still to give: one still open, since a review of one reverted,
// superseded or landed is owed for nothing.
func (b *reviewBook) busy(agent domain.AgentID, cs domain.ChangeSetID) bool {
	for _, other := range b.openOn[agent] {
		if other != cs && b.live[other] {
			return true
		}
	}
	return false
}

// reviewChoice is where the review of one change set stands, and who may
// be asked for it next.
type reviewChoice struct {
	// need is how many approvals it needs; covered how many are given or
	// asked for: approvals that count, and requests still open, of agents
	// whose review would count.
	need, covered int
	// asked are the agents with a request open for it.
	asked []domain.AgentID
	// free are the agents that may be asked now, in the order they are
	// asked; busy those that may be once they have given the review of
	// another change set they were asked for.
	free, busy []domain.AgentID
}

// chooseReviewers is where the review of cs stands on task t, from the
// reviews of the task or of cs and what book says. An agent whose review
// of cs counts, one asked and not answered, and one asked before for cs as
// it stands, which reviewed it or let its request go unanswered, is never
// asked again for the same change.
func (o *Orchestrator) chooseReviewers(t *domain.Task, cs *domain.ChangeSet, reviews []*domain.ChangeReview,
	book *reviewBook) reviewChoice {
	c := reviewChoice{need: domain.ReviewsNeeded(cs, t.Review)}
	done := map[domain.AgentID]bool{}
	for _, r := range reviews {
		if r.Reviewer == domain.HumanAgentID || done[r.Reviewer] || !r.Counts(cs) ||
			o.reviewerBarred(t, cs, r.Reviewer) != "" {
			continue
		}
		done[r.Reviewer] = true
		c.covered++
	}
	for _, a := range book.open[cs.ID] {
		if done[a] || o.reviewerBarred(t, cs, a) != "" {
			continue
		}
		done[a] = true
		c.covered++
		c.asked = append(c.asked, a)
	}
	for _, a := range o.reviewersToAsk(t, cs) {
		switch {
		case done[a] || book.sentBefore(cs, a):
		case book.busy(a, cs.ID):
			c.busy = append(c.busy, a)
		default:
			c.free = append(c.free, a)
		}
	}
	return c
}

// failingNow reports whether agent's last turn on task id failed, with no
// readable message from it since: whether or not a retry of it waits, it
// may not answer a review request soon, if at all. Every retry is of a
// failed turn counted here, so a retry waiting needs no check of its own.
func (o *Orchestrator) failingNow(id domain.TaskID, agent domain.AgentID) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.failing[id][agent]) > 0
}

// kindOf is the kind of CLI agent runs on task id, "" when it cannot be
// told: an agent no adapter is known for, or no agent at all.
func (o *Orchestrator) kindOf(id domain.TaskID, agent domain.AgentID) domain.AgentKind {
	if agent == "" || o.Agents == nil {
		return ""
	}
	if ad, ok := o.Agents.AdapterFor(id, agent); ok && ad != nil {
		return ad.Kind()
	}
	return ""
}
