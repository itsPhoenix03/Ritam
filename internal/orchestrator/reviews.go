package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Reviews bound to change sets. A REVIEW that names a change set
// (change=CS-7) is a verdict on that change set as it stands: it is stored
// with the change set's hash, and counts for the change set's review gate
// only while that hash is still the change set's and no newer change by the
// same author has made it stale (domain.ChangeReview.Counts). A REVIEW that
// names no change set is advice, as it always was, and counts for nothing.

// reviewerBarred says why reviewer's review of change set cs counts for
// nothing on task t, and "" when it counts. It is the one rule for who may
// review a change set: a review request is refused to whoever it bars
// (refuseReview), and a review from whoever it bars is advice only.
//
// The reviewer must be an agent on the task that can answer: not the human
// or the orchestrator, not one dropped, and not an observer, which judges
// nothing. The author reviews its own change only where the task's policy
// allows it (AllowSelf).
func (o *Orchestrator) reviewerBarred(t *domain.Task, cs *domain.ChangeSet, reviewer domain.AgentID) string {
	switch {
	case domain.IsReservedAgentID(reviewer):
		return fmt.Sprintf("%q is not an agent", reviewer)
	case !t.HasParticipant(reviewer):
		return fmt.Sprintf("%q does not take part in %s", reviewer, t.ID)
	case t.IsDropped(reviewer):
		return fmt.Sprintf("%s was dropped from %s", reviewer, t.ID)
	case o.Authority.RoleOf(t, reviewer) == domain.RoleObserver:
		return fmt.Sprintf("%s is an observer on %s, and an observer reviews nothing", reviewer, t.ID)
	case reviewer == cs.AgentID && !t.Review.AllowSelf:
		return fmt.Sprintf("%s made %s, and %s's review policy does not let an author review its own change",
			reviewer, cs.ID.Short(), t.ID)
	}
	return ""
}

// bindReview binds an agent's REVIEW that names a change set to it, before
// the REVIEW is recorded: the review it returns is stored with the message,
// in the same transaction (MessageBus.Reviews). Every other message, and a
// REVIEW that names no change set, binds nothing.
//
// The change set must be one of the task's: a REVIEW naming one that does
// not exist, or another task's, is refused as a protocol problem, as is one
// with no verdict (an unreadable verdict is refused before, by
// checkVerdict). A REVIEW whose sender's review cannot count, or of a change
// set with nothing left to review, is delivered as advice, and its sender
// told why it counts for nothing; nothing is stored. So is one that could
// not be bound because the store could not be read: it fails closed, but a
// store's error is no reason to refuse the message or end the run.
//
// A review answering a request is bound to the hash the request asked
// about, which is the one its reviewer was shown; any other to the change
// set's hash as it stands.
func (o *Orchestrator) bindReview(ctx context.Context, t *domain.Task, m *domain.Message) (*domain.ChangeReview, error) {
	named, ok := m.Metadata[domain.MetaChange]
	if !ok || m.Type != domain.MsgReview || domain.FromOrchestrator(m) || !t.HasParticipant(m.FromAgent) {
		return nil, nil
	}
	id, valid := domain.ParseChangeSetID(named)
	if !valid {
		return nil, nil
	}
	refuse := func(format string, a ...any) error {
		return &Violation{Kind: ViolationProtocol, TaskID: t.ID, AgentID: m.FromAgent, Message: m.Type,
			Reason: fmt.Sprintf(format, a...)}
	}
	cs, err := o.storage.ChangeSets.Get(ctx, id)
	switch {
	case errors.Is(err, ports.ErrNotFound), err == nil && cs.TaskID != t.ID:
		return nil, refuse("unknown change set %s: no change set of %s has that id", id.Short(), t.ID)
	case err != nil:
		o.log.Warn("bind a review to its change set", "taskId", string(t.ID), "changeSet", string(id), "error", err)
		addProblem(m, fmt.Sprintf("your REVIEW of %s could not be bound to it (%v) and counts for nothing; "+
			"send it again", id.Short(), err))
		return nil, nil
	}
	verdict, ok := domain.VerdictOf(m)
	if !ok {
		return nil, refuse("a REVIEW of a change set (change=%s) needs a verdict: approve, changes or reject",
			cs.ID.Short())
	}
	if cs.State.IsTerminal() {
		addProblem(m, fmt.Sprintf("%s is %s: there is nothing left to review, and your REVIEW counts for nothing",
			cs.ID.Short(), cs.State))
		return nil, nil
	}
	if why := o.reviewerBarred(t, cs, m.FromAgent); why != "" {
		addProblem(m, fmt.Sprintf("your REVIEW of %s counts for no gate (%s); it was delivered as advice",
			cs.ID.Short(), why))
		return nil, nil
	}
	r := &domain.ChangeReview{TaskID: t.ID, ChangeSet: cs.ID, Hash: cs.Hash, Reviewer: m.FromAgent, Verdict: verdict,
		MessageID: m.ID, At: m.Timestamp}
	history, err := o.storage.Messages.ListByTask(ctx, t.ID)
	if err != nil {
		o.log.Warn("find the review request a review answers", "taskId", string(t.ID), "error", err)
		return r, nil
	}
	for _, q := range domain.OpenRequests(domain.BuildLedger(history)) {
		if asked, ok := domain.ReviewRequestOf(q.Message); ok && asked == cs.ID && q.Message.ToAgent == m.FromAgent {
			r.Request = q.Message.ID
			if h := q.Message.Metadata[domain.MetaChangeHash]; h != "" {
				r.Hash = h
			}
		}
	}
	return r, nil
}

// addProblem notes a protocol problem with m, for its sender to be told
// with the rest of them (notifyPartialReply).
func addProblem(m *domain.Message, problem string) {
	if m.Metadata == nil {
		m.Metadata = map[string]string{}
	}
	if earlier := m.Metadata[ports.ProtocolProblemsMetadataKey]; earlier != "" {
		problem = earlier + "; " + problem
	}
	m.Metadata[ports.ProtocolProblemsMetadataKey] = problem
}

// reviewDetails are a review's facts as event details.
func reviewDetails(r *domain.ChangeReview) map[string]string {
	return map[string]string{"changeSet": string(r.ChangeSet), "hash": r.Hash, "reviewer": string(r.Reviewer),
		"verdict": string(r.Verdict), "messageId": string(r.MessageID), "request": string(r.Request)}
}

// reviewed acts on a review stored with its REVIEW (MessageBus.Reviewed): it
// is announced; a rejection rejects the change set; and a decision waiting
// for its gates is told if they all passed now.
func (o *Orchestrator) reviewed(ctx context.Context, t *domain.Task, _ *domain.Message, r *domain.ChangeReview) {
	summary := fmt.Sprintf("%s reviewed %s: %s", r.Reviewer, r.ChangeSet, r.Verdict)
	if r.Verdict == domain.VerdictReject {
		cs, err := o.updateChange(ctx, r.ChangeSet, func(cs *domain.ChangeSet) bool {
			if cs.Hash != r.Hash || !domain.CanTransitionChange(cs.State, domain.ChangeRejected) {
				return false
			}
			cs.State = domain.ChangeRejected
			return true
		})
		switch {
		case err != nil:
			o.log.Warn("reject a change set its reviewer rejected", "taskId", string(t.ID),
				"changeSet", string(r.ChangeSet), "error", err)
		case cs.State == domain.ChangeRejected:
			summary += fmt.Sprintf("; %s is rejected", r.ChangeSet)
		}
	}
	o.Events.emit(ctx, domain.EvtChangeReviewed, t.ID, r.Reviewer, summary, reviewDetails(r))
	o.gatesMoved(ctx, t.ID)
}

// updateChange applies edit to change set id with a versioned update,
// reading it again when another writer moved it on meanwhile. edit returns
// false to write nothing. It returns the change set as written, or as read
// when nothing was.
func (o *Orchestrator) updateChange(ctx context.Context, id domain.ChangeSetID, edit func(*domain.ChangeSet) bool) (*domain.ChangeSet, error) {
	for attempt := 1; ; attempt++ {
		cs, err := o.storage.ChangeSets.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if !edit(cs) {
			return cs, nil
		}
		cs.UpdatedAt = time.Now()
		err = o.storage.ChangeSets.Update(ctx, cs)
		if err == nil {
			return cs, nil
		}
		if !errors.Is(err, ports.ErrConflict) || attempt == maxChangeAttempts {
			return nil, err
		}
	}
}

// touchedPaths are the files a change set changed, a renamed one by its
// old name too.
func touchedPaths(cs *domain.ChangeSet) map[string]bool {
	out := map[string]bool{}
	for _, f := range cs.Files {
		out[f.Path] = true
		if f.OldPath != "" {
			out[f.OldPath] = true
		}
	}
	return out
}

// supersede acts on change set cs of an agent's once it is checked: every
// older change set of the same author still open that cs changed a file of
// has its reviews marked stale, since its reviewers judged files that are
// no longer as they were, and its reviewers are asked to review cs, and it
// too if it stays open.
//
// Only an older change set whose every file cs changed again is superseded,
// and drops out of the decision's review and verification gates. Each
// change set is what one turn changed, not all of the author's work so far,
// so one with a file cs left alone still holds changes nobody else's
// review covers: it stays open, and needs a review again.
func (o *Orchestrator) supersede(ctx context.Context, id domain.TaskID, cs *domain.ChangeSet) {
	if !o.gateChanges || cs.External() || cs.AgentID == domain.OrchestratorID {
		return
	}
	sets, err := o.storage.ChangeSets.ListByTask(ctx, id)
	if err != nil {
		o.log.Warn("list a task's change sets to supersede them", "taskId", string(id), "error", err)
		return
	}
	type ask struct {
		cs       *domain.ChangeSet
		reviewer domain.AgentID
	}
	var asks []ask
	var replaced domain.ChangeSetID
	newer := touchedPaths(cs)
	for _, old := range sets {
		if old.ID == cs.ID {
			// The list is in the order the change sets were made: what
			// follows is newer than cs.
			break
		}
		if old.AgentID != cs.AgentID || old.State.IsTerminal() {
			continue
		}
		var shared, left []string
		for p := range touchedPaths(old) {
			if newer[p] {
				shared = append(shared, p)
			} else {
				left = append(left, p)
			}
		}
		if len(shared) == 0 {
			continue
		}
		stale, err := o.storage.ChangeReviews.MarkStale(ctx, old.ID)
		if err != nil {
			// Not marked, the reviews would go on counting for files that
			// changed since; the decision's gates read them, so the task
			// is held up rather than let through.
			o.log.Warn("mark the reviews of a change set stale", "taskId", string(id), "changeSet", string(old.ID),
				"error", err)
			stale = nil
		}
		superseded := false
		if len(left) == 0 {
			moved, err := o.updateChange(ctx, old.ID, func(c *domain.ChangeSet) bool {
				if !domain.CanTransitionChange(c.State, domain.ChangeSuperseded) {
					return false
				}
				c.State = domain.ChangeSuperseded
				return true
			})
			if err != nil {
				o.log.Warn("supersede a change set", "taskId", string(id), "changeSet", string(old.ID), "error", err)
			}
			if superseded = err == nil && moved.State == domain.ChangeSuperseded; superseded {
				replaced = old.ID
			}
		}
		var reviewers []string
		seen := map[domain.AgentID]bool{}
		for _, r := range stale {
			if seen[r.Reviewer] {
				continue
			}
			seen[r.Reviewer] = true
			reviewers = append(reviewers, string(r.Reviewer))
			if r.Reviewer == domain.HumanAgentID {
				// The human approves again with :approve-change; the gate
				// says so.
				continue
			}
			asks = append(asks, ask{cs, r.Reviewer})
			if !superseded {
				asks = append(asks, ask{old, r.Reviewer})
			}
		}
		if len(stale) == 0 {
			continue
		}
		summary := fmt.Sprintf("the reviews of %s by %s count no more: %s, a newer change by %s, changed %s",
			old.ID, strings.Join(reviewers, ", "), cs.ID, cs.AgentID, strings.Join(firstPaths(shared, 3), ", "))
		if superseded {
			summary += fmt.Sprintf("; %s is superseded by it", old.ID)
		}
		o.Events.emit(ctx, domain.EvtReviewStale, id, cs.AgentID, summary, map[string]string{
			"changeSet": string(old.ID), "by": string(cs.ID), "reviewers": strings.Join(reviewers, ","),
			"superseded": strconv.FormatBool(superseded)})
	}
	if replaced != "" {
		if _, err := o.updateChange(ctx, cs.ID, func(c *domain.ChangeSet) bool {
			c.Supersedes = replaced
			return true
		}); err != nil {
			o.log.Warn("record what a change set superseded", "taskId", string(id), "changeSet", string(cs.ID),
				"error", err)
		}
	}
	asked := map[ask]bool{}
	for _, a := range asks {
		// A reviewer that judged the newer change set as it stands, asked
		// for its review when a decision waited, has nothing to judge
		// again.
		if asked[a] || o.reviewedAsItStands(ctx, a.cs, a.reviewer) {
			continue
		}
		asked[a] = true
		if _, err := o.RequestReview(ctx, a.cs.ID, a.reviewer); err != nil {
			// A reviewer that may not be asked now (dropped since, made an
			// observer, asked already) is not asked; the gate still waits
			// for a review, and says so.
			o.log.Info("ask a reviewer again after its review went stale", "taskId", string(id),
				"changeSet", string(a.cs.ID), "agentId", string(a.reviewer), "error", err)
		}
	}
}

// reviewedAsItStands reports whether reviewer's review of cs counts for it
// as it stands (domain.ChangeReview.Counts).
func (o *Orchestrator) reviewedAsItStands(ctx context.Context, cs *domain.ChangeSet, reviewer domain.AgentID) bool {
	reviews, err := o.storage.ChangeReviews.ListByChangeSet(ctx, cs.ID)
	if err != nil {
		return false
	}
	for _, r := range reviews {
		if r.Reviewer == reviewer && r.Counts(cs) {
			return true
		}
	}
	return false
}

// firstPaths are the first n of paths, sorted, and how many more there are.
func firstPaths(paths []string, n int) []string {
	sorted := append([]string(nil), paths...)
	slices.Sort(sorted)
	if len(sorted) <= n {
		return sorted
	}
	return append(sorted[:n:n], fmt.Sprintf("%d more", len(sorted)-n))
}

// ApproveChange records the human's approval of change set id as it stands
// now, with note: it passes the change set's review gate, whatever its
// reviewers said, and its human gate. It is the human's override, and is
// recorded as one. A change set reverted, superseded or landed has nothing
// left to approve, nor has a finished task. id may be written as CS-7 or
// as CS-007.
func (o *Orchestrator) ApproveChange(ctx context.Context, id domain.ChangeSetID, note string) error {
	id = storedID(id)
	if o.storage.ChangeSets == nil || o.storage.ChangeReviews == nil {
		return fmt.Errorf("approve %s: no change sets are recorded", id.Short())
	}
	cs, err := o.storage.ChangeSets.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("approve %s: %w", id.Short(), err)
	}
	t, err := o.Tasks.Get(ctx, cs.TaskID)
	if err != nil {
		return fmt.Errorf("approve %s: %w", cs.ID.Short(), err)
	}
	switch {
	case t.State.IsTerminal():
		return fmt.Errorf("approve %s: %s is %s", cs.ID.Short(), t.ID, t.State)
	case cs.State.IsTerminal():
		return fmt.Errorf("approve %s: it is %s, and there is nothing left to approve", cs.ID.Short(), cs.State)
	}
	note = strings.TrimSpace(note)
	r := &domain.ChangeReview{TaskID: t.ID, ChangeSet: cs.ID, Hash: cs.Hash, Reviewer: domain.HumanAgentID,
		Verdict: domain.VerdictApprove, MessageID: domain.NewMessageID(), At: time.Now(), Note: note}
	if err := o.storage.ChangeReviews.Create(ctx, r); err != nil {
		return fmt.Errorf("approve %s: %w", cs.ID.Short(), err)
	}
	o.Events.emit(ctx, domain.EvtChangeReviewed, t.ID, domain.HumanAgentID,
		fmt.Sprintf("the human approved %s", cs.ID), reviewDetails(r))
	o.Events.emit(ctx, domain.EvtHumanOverride, t.ID, domain.HumanAgentID,
		strings.TrimSpace(fmt.Sprintf("APPROVE-CHANGE %s: %s", cs.ID.Short(), note)),
		map[string]string{"changeSet": string(cs.ID), "hash": cs.Hash})
	o.gatesMoved(ctx, t.ID)
	return nil
}

// WaiveFinding lets finding (F2) of change set id pass its checks gate,
// for reason, which the waiver records and must give: a waiver with no
// reason waives nothing (domain.ChecksGate). A critical finding may be
// waived too, since the human decides; the change set stays rejected all
// the same, as the record of what its checks found. A change set that was
// reverted has nothing left in the workspace to waive. It is recorded as
// the human's override.
func (o *Orchestrator) WaiveFinding(ctx context.Context, id domain.ChangeSetID, finding, reason string) error {
	id = storedID(id)
	reason = strings.TrimSpace(reason)
	finding = strings.ToUpper(strings.TrimSpace(finding))
	if reason == "" {
		return fmt.Errorf("waive %s %s: say why: a waiver needs a reason", id.Short(), finding)
	}
	if o.storage.ChangeSets == nil {
		return fmt.Errorf("waive %s %s: no change sets are recorded", id.Short(), finding)
	}
	var found domain.ChangeFinding
	var problem error
	cs, err := o.updateChange(ctx, id, func(cs *domain.ChangeSet) bool {
		problem = nil
		if cs.State == domain.ChangeReverted {
			problem = fmt.Errorf("it was reverted, and nothing of it is left to waive")
			return false
		}
		for i := range cs.Findings {
			if cs.Findings[i].ID == finding {
				cs.Findings[i].Waived = reason
				found = cs.Findings[i]
				return true
			}
		}
		problem = fmt.Errorf("it has no finding %s", finding)
		return false
	})
	if err == nil {
		err = problem
	}
	if err != nil {
		return fmt.Errorf("waive %s %s: %w", id.Short(), finding, err)
	}
	o.Events.emit(ctx, domain.EvtHumanOverride, cs.TaskID, domain.HumanAgentID,
		fmt.Sprintf("WAIVE %s %s: %s", cs.ID.Short(), finding, reason),
		map[string]string{"changeSet": string(cs.ID), "finding": finding, "check": found.Check,
			"severity": string(found.Severity)})
	// A change set held back from verification by this finding alone may
	// be verified now; only an author's newest is, as at a run's start, so
	// that verifying it never stands in for a newer one.
	if o.newestOfAuthor(ctx, cs) {
		o.verifyChange(ctx, cs.TaskID, cs)
	}
	o.gatesMoved(ctx, cs.TaskID)
	return nil
}

// storedID is change set id as it is stored (CS-007), however the human
// wrote it (CS-7, cs-7); one that names no change set is left as it is,
// for the lookup to refuse.
func storedID(id domain.ChangeSetID) domain.ChangeSetID {
	if parsed, ok := domain.ParseChangeSetID(string(id)); ok {
		return parsed
	}
	return id
}

// newestOfAuthor reports whether cs is the newest change set of its author
// on its task that is still open.
func (o *Orchestrator) newestOfAuthor(ctx context.Context, cs *domain.ChangeSet) bool {
	sets, err := o.storage.ChangeSets.ListByTask(ctx, cs.TaskID)
	if err != nil {
		return false
	}
	for i := len(sets) - 1; i >= 0; i-- {
		if s := sets[i]; s.AgentID == cs.AgentID && !s.State.IsTerminal() {
			return s.ID == cs.ID
		}
	}
	return false
}
