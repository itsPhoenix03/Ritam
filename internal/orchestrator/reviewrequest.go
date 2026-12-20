package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"ritam/internal/domain"
)

// Requests for a review. The orchestrator asks one agent to review one
// change set with a REVIEW_REQUEST, which only it may send. The ledger
// counts the request as owed by the agent asked until that agent's REVIEW
// names the change set (change=) or the request (re=), so the existing
// chase reminds the agent of it and closes it when it stays unanswered,
// and a resume asks for it again. Nothing here decides who reviews or
// when: that is for whoever calls RequestReview.

// ErrReviewRefused is wrapped by every refusal of RequestReview: the change
// set, its task or the agent named cannot take a review request now. Any
// other error is the store's.
var ErrReviewRefused = errors.New("review request refused")

// The most files and findings one review request lists; the rest are
// counted. A request is read in full by a model on every turn it is part
// of, so a change of a thousand files is named by its first ones.
const (
	maxReviewFiles    = 50
	maxReviewFindings = 20
)

// RequestReview asks reviewer to review change set id, with a
// REVIEW_REQUEST sent as the orchestrator's. It goes to the reviewer at
// once when the task's run is live, and otherwise waits for the task's next
// run. It returns the request as recorded.
//
// It fails closed: a request the ledger could not track, or one no review
// could answer, is refused with ErrReviewRefused (refuseReview) rather than
// sent.
func (o *Orchestrator) RequestReview(ctx context.Context, id domain.ChangeSetID, reviewer domain.AgentID) (*domain.Message, error) {
	if o.storage.ChangeSets == nil {
		return nil, fmt.Errorf("request a review of %s: %w: no change sets are recorded", id.Short(), ErrReviewRefused)
	}
	cs, err := o.storage.ChangeSets.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("request a review of %s: %w", id.Short(), err)
	}
	t, err := o.Tasks.Get(ctx, cs.TaskID)
	if err != nil {
		return nil, fmt.Errorf("request a review of %s: %w", cs.ID.Short(), err)
	}
	history, err := o.storage.Messages.ListByTask(ctx, t.ID)
	if err != nil {
		return nil, fmt.Errorf("request a review of %s: %w", cs.ID.Short(), err)
	}
	if why := o.refuseReview(t, history, cs, reviewer); why != "" {
		return nil, fmt.Errorf("request a review of %s from %s: %w: %s", cs.ID.Short(), reviewer, ErrReviewRefused, why)
	}
	m := &domain.Message{
		FromAgent:        domain.OrchestratorID,
		ToAgent:          reviewer,
		Type:             domain.MsgReviewRequest,
		RequiresResponse: true,
		Content:          o.scrub(reviewRequestContent(t, cs, reviewReplyTo(t, cs, reviewer), shownPatch(cs))),
		Metadata:         map[string]string{domain.MetaChange: cs.ID.Short(), domain.MetaChangeHash: cs.Hash},
	}
	if err := o.deliverOrQueue(ctx, t, m); err != nil {
		return nil, fmt.Errorf("request a review of %s from %s: %w", cs.ID.Short(), reviewer, err)
	}
	o.Events.emit(ctx, domain.EvtChangeReviewRequested, t.ID, reviewer,
		fmt.Sprintf("%s was asked to review %s", reviewer, cs.ID),
		map[string]string{"changeSet": string(cs.ID), "hash": cs.Hash, "reviewer": string(reviewer),
			"request": string(m.ID)})
	o.markInReview(ctx, cs.ID)
	return m, nil
}

// markInReview moves change set id, checked, to in-review, as a review of
// it has been asked for. One not checked yet stays as it is: its checks
// come first, and it is moved once they have passed and a request is
// still open (requestReviews).
func (o *Orchestrator) markInReview(ctx context.Context, id domain.ChangeSetID) {
	if _, err := o.updateChange(ctx, id, func(c *domain.ChangeSet) bool {
		if c.State != domain.ChangeChecked {
			return false
		}
		c.State = domain.ChangeInReview
		return true
	}); err != nil {
		o.log.Warn("mark a change set in review", "changeSet", string(id), "error", err)
	}
}

// refuseReview says why reviewer may not be asked to review cs, on task t
// whose messages so far are history, and "" when it may.
//
// A finished task, and a change set that was reverted, superseded or
// landed, have nothing left to review. A task with no message yet has not
// been started: its first run briefs the authority only when it finds
// nothing recorded, so a request queued before then would take the
// briefing's place.
//
// The reviewer must be one whose review could count (reviewerBarred). A
// request already open for the same change set and reviewer is not sent
// again. And a change set whose id the request could not carry is refused,
// since no REVIEW could then name it and the request would open nothing
// the ledger tracks.
func (o *Orchestrator) refuseReview(t *domain.Task, history []*domain.Message, cs *domain.ChangeSet, reviewer domain.AgentID) string {
	asked, named := domain.ParseChangeSetID(string(cs.ID))
	switch {
	case t.State.IsTerminal():
		return fmt.Sprintf("%s is %s", t.ID, t.State)
	case len(history) == 0:
		return fmt.Sprintf("%s has not started", t.ID)
	case cs.State.IsTerminal():
		return fmt.Sprintf("%s is %s: there is nothing left to review", cs.ID.Short(), cs.State)
	case !named:
		return fmt.Sprintf("%q is not a change set id a review can name", cs.ID)
	}
	if why := o.reviewerBarred(t, cs, reviewer); why != "" {
		return why
	}
	for _, r := range domain.OpenRequests(domain.BuildLedger(history)) {
		if id, ok := domain.ReviewRequestOf(r.Message); ok && id == asked && r.Message.ToAgent == reviewer {
			return fmt.Sprintf("%s was asked already (%s) and has not answered", reviewer, messageName(r.Message))
		}
	}
	return ""
}

// reviewReplyTo is who a review of cs is sent to: its author, so that the
// author hears what the reviewer found, when the author is another agent
// still on the task; otherwise the authority, when that is not the
// reviewer; otherwise the human.
func reviewReplyTo(t *domain.Task, cs *domain.ChangeSet, reviewer domain.AgentID) domain.AgentID {
	if a := cs.AgentID; a != "" && a != reviewer && t.HasParticipant(a) && !t.IsDropped(a) {
		return a
	}
	if a := t.AuthorityAgent; a != "" && a != reviewer && !t.IsDropped(a) {
		return a
	}
	return domain.HumanAgentID
}

// shownPatch is the path a review request names for cs's patch: the one
// written for it, relative to its root where it lies inside it, and ""
// when none was written or the file is not there now. The patch is written
// only when the human asks for it (:diff), and the file is in the
// workspace, where it can be removed; a request must never send its reader
// looking for a file that does not exist. Only a plain file counts, as the
// patch is written as one.
func shownPatch(cs *domain.ChangeSet) string {
	if cs.Patch == "" {
		return ""
	}
	info, err := os.Lstat(cs.Patch)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	if rel, err := filepath.Rel(cs.Root, cs.Patch); err == nil && filepath.IsLocal(rel) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(cs.Patch)
}

// reviewRequestContent is what a review request says: which change set, by
// whom and how large, for which task; its patch when one is written; its
// files with their lines added and removed; what the automated checks
// found; what to check; and the REVIEW to reply with, to replyTo.
//
// File names, finding messages and the task's title come from what agents
// and people wrote, and a file name can hold a line break, a control
// character or a line made to look like a message's frame or a reply
// header. Each is written on one line, as it is when it is plain printable
// text and quoted otherwise (quotedPath, oneLine), so that nothing in them
// can change the request's layout or put a line of its own in the
// reviewer's prompt.
//
// It names no verification result: verification is not recorded yet.
func reviewRequestContent(t *domain.Task, cs *domain.ChangeSet, replyTo domain.AgentID, patch string) string {
	var b strings.Builder
	id := cs.ID.Short()
	by := "by " + string(cs.AgentID)
	if cs.External() {
		by = "(changes made between turns, which no agent's turn made)"
	}
	added, removed := cs.Lines()
	fmt.Fprintf(&b, "Review %s %s (%s, +%d −%d) for %s: %s.\n", id, by, countFiles(len(cs.Files)), added, removed,
		t.ID, strings.TrimRight(oneLine(t.Title), "."))
	if patch != "" {
		// Agents' tools are refused reads of the folder the patch is
		// kept in, so the reviewer is told to read the files instead of
		// being sent to a read the review would refuse.
		fmt.Fprintf(&b, "Patch: %s (kept for the human; your tools may not read it, so read the files below)\n",
			quotedPath(patch))
	}
	b.WriteString("Files:\n")
	for i, f := range cs.Files {
		if i == maxReviewFiles {
			fmt.Fprintf(&b, "  and %d more\n", len(cs.Files)-i)
			break
		}
		fmt.Fprintf(&b, "  %s\n", reviewFileLine(f))
	}
	switch {
	case !cs.Checked:
		b.WriteString("Automated checks: not run yet.\n")
	case len(cs.Findings) == 0:
		b.WriteString("Automated findings: none.\n")
	default:
		b.WriteString("Automated findings:\n")
		for i, f := range cs.Findings {
			if i == maxReviewFindings {
				fmt.Fprintf(&b, "  and %d more\n", len(cs.Findings)-i)
				break
			}
			fmt.Fprintf(&b, "  %s\n", reviewFindingLine(f))
		}
	}
	b.WriteString("Check: it does what the task asks; the tests cover it; nothing unrelated changed")
	if cs.Checked && len(cs.Findings) > 0 {
		b.WriteString("; each finding above (say why it is fine or not)")
	}
	b.WriteString(".\n")
	fmt.Fprintf(&b, "Reply with a REVIEW to %s with change=%s and verdict approve, changes or reject.", replyTo, id)
	return b.String()
}

// reviewFileLine is one file of a change set as a review request lists it:
// what was done to it (A, M, D or R), its path, the path it was renamed
// from, and its lines added and removed, or why it has none to show.
func reviewFileLine(f domain.FileChange) string {
	op := "?"
	switch f.Op {
	case domain.FileAdded:
		op = "A"
	case domain.FileModified:
		op = "M"
	case domain.FileDeleted:
		op = "D"
	case domain.FileRenamed:
		op = "R"
	}
	s := op + " " + quotedPath(f.Path)
	if f.OldPath != "" {
		s += " (from " + quotedPath(f.OldPath) + ")"
	}
	switch {
	case f.TooLarge:
		return s + "  (too large to show)"
	case f.Ignored:
		return s + "  (ignored by .gitignore: not shown)"
	case f.Binary:
		return s + "  (binary)"
	}
	return fmt.Sprintf("%s  +%d −%d", s, f.Added, f.Removed)
}

// reviewFindingLine is one finding as a review request lists it: its id,
// check and severity, where it is, what it says, and the human's waiver.
// A finding never holds the text it matched, so nothing secret is quoted.
func reviewFindingLine(f domain.ChangeFinding) string {
	s := fmt.Sprintf("%s %s (%s)", oneLine(f.ID), oneLine(f.Check), oneLine(string(f.Severity)))
	switch {
	case f.Path != "" && f.Line > 0:
		s += fmt.Sprintf(" %s line %d", quotedPath(f.Path), f.Line)
	case f.Path != "":
		s += " " + quotedPath(f.Path)
	}
	s += ": " + oneLine(f.Message)
	if f.Waived != "" {
		s += " (waived by the human: " + oneLine(f.Waived) + ")"
	}
	return s
}

// quotedPath writes a path as it is when it is plain printable text, and
// Go-quoted otherwise: one holding a line break, a control or format
// character, a byte that is not UTF-8, a space at either end, a quote or a
// backslash. Quoting the last two as well keeps a quoted name from being
// mistaken for a plain one that looks quoted.
func quotedPath(p string) string {
	if p != "" && p == strings.TrimSpace(p) && !strings.ContainsAny(p, `"\`) && plain(p) {
		return p
	}
	return strconv.Quote(p)
}

// oneLine writes text as it is when it is plain printable text, and
// Go-quoted otherwise, so that it takes one line whatever it holds.
func oneLine(s string) string {
	if plain(s) {
		return s
	}
	return strconv.Quote(s)
}

// plain reports whether s is UTF-8 made of printable characters only:
// letters, marks, numbers, punctuation, symbols and the ASCII space.
func plain(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

// messageName is how a message is named to the human: its short id, or
// its id when it was recorded before short ids.
func messageName(m *domain.Message) string {
	if m.ShortID != "" {
		return m.ShortID
	}
	return string(m.ID)
}

// reviewReminder is the reminder to the agent asked to review change set
// cs that has not sent its REVIEW: the event's summary and the note.
func reviewReminder(t *domain.Task, q *domain.Message, cs domain.ChangeSetID) (summary, content string) {
	tell := fmt.Sprintf("tell %s why", t.AuthorityAgent)
	if q.ToAgent == t.AuthorityAgent || t.AuthorityAgent == "" {
		tell = "tell the human why (to=human)"
	}
	return fmt.Sprintf("reminder: %s has not reviewed %s", q.ToAgent, cs.Short()),
		fmt.Sprintf("Reminder from the orchestrator: you were asked to review %s (%s) and have not sent your "+
			"REVIEW. Send it now, as the request says, with change=%s and verdict approve, changes or reject; "+
			"if you cannot review it, %s.", cs.Short(), messageName(q), cs.Short(), tell)
}

// abandonReview closes the request for a review of cs that its agent left
// unanswered after a reminder. The closing note is recorded, addressed to
// that agent, and wakes nobody: no agent asked for the review, so nobody
// waits for it, and RequestAbandoned tells whoever chooses reviewers to
// ask another.
func (o *Orchestrator) abandonReview(ctx context.Context, t *domain.Task, q *domain.Message, cs domain.ChangeSetID) {
	o.Events.emit(ctx, domain.EvtRequestAbandoned, t.ID, q.ToAgent,
		fmt.Sprintf("%s never reviewed %s: its review request is closed as unanswered", q.ToAgent, cs.Short()),
		map[string]string{"request": string(q.ID), "changeSet": string(cs)})
	if err := o.Bus.Route(ctx, t, &domain.Message{
		FromAgent: domain.OrchestratorID,
		ToAgent:   q.ToAgent,
		Type:      domain.MsgInformation,
		Content: fmt.Sprintf("You did not review %s after a reminder; the orchestrator has closed its request (%s) "+
			"as unanswered.", cs.Short(), messageName(q)),
		Metadata: map[string]string{domain.MetaOrchestrator: "closed", domain.MetaCloses: string(q.ID)},
	}); err != nil {
		o.log.Warn("close an unanswered review request", "taskId", string(t.ID), "error", err)
	}
}
