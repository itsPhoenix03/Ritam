package domain

import (
	"fmt"
	"strings"
	"time"
)

// ChangeReview is one verdict on one change set, bound to the exact change
// it judged: the change set's hash when the review was asked for, or when
// it arrived. A review counts for the change set's gates only while that is
// still the change set's hash and nothing has made it stale (Counts), so an
// approval never carries over to a change made after it.
type ChangeReview struct {
	TaskID    TaskID      `json:"taskId"`
	ChangeSet ChangeSetID `json:"changeSet"`
	Hash      string      `json:"hash"`
	// Reviewer is the agent whose REVIEW this is, or HumanAgentID for the
	// human's approval (:approve-change).
	Reviewer AgentID `json:"reviewer"`
	Verdict  Verdict `json:"verdict"`
	// MessageID is the REVIEW the verdict came in. The human's approval is
	// no message, and has an id of its own that names none.
	MessageID MessageID `json:"messageId"`
	At        time.Time `json:"at"`
	// Stale is set once a newer change by the same author changed a file
	// this change set changed: the reviewer judged files that are no longer
	// as they were.
	Stale bool `json:"stale"`
	// Request is the REVIEW_REQUEST the review answers, if it answers one.
	Request MessageID `json:"request,omitempty"`
	// Note is what the human wrote with an approval.
	Note string `json:"note,omitempty"`
}

// Counts reports whether r still speaks for change set cs as it stands: it
// is a review of cs, of the hash cs has now, it has not gone stale, and cs
// was not superseded. A review with no hash judged nothing that can be
// named, so it counts for nothing.
func (r *ChangeReview) Counts(cs *ChangeSet) bool {
	return r != nil && cs != nil && r.ChangeSet == cs.ID && r.Hash != "" && r.Hash == cs.Hash && !r.Stale &&
		cs.State != ChangeSuperseded
}

// ReviewsNeeded is how many approvals change set cs needs under policy p:
// the policy's count when it reviews change sets, and at least one when the
// checks found something suspicious or worse in it, whatever the policy
// says.
func ReviewsNeeded(cs *ChangeSet, p ReviewPolicy) int {
	n := 0
	if p.ReviewsChanges() && p.Required > 0 {
		n = p.Required
	}
	if n == 0 && cs.NeedsReview() {
		n = 1
	}
	return n
}

// ReviewGate is the review gate's result for change set cs under policy p,
// from reviews, the reviews of cs's task in the order they were stored.
// barred says why an agent's review counts for nothing now, "" when it
// counts: the author's own, an observer's, a dropped agent's. applies is
// false when cs needs no review (ReviewsNeeded), and then there is no gate.
//
// Only reviews that still count (ChangeReview.Counts) are read, and of
// those each reviewer's latest, so a reviewer may change its mind on the
// same change. The human's latest approval passes the gate whatever the
// agents said: it is the human's override. Otherwise one reject or one
// request for changes fails it, enough approvals pass it, and it waits for
// more approvals until then. A verdict this build does not know fails it.
func ReviewGate(cs *ChangeSet, p ReviewPolicy, reviews []*ChangeReview, barred func(AgentID) string) (g GateResult, applies bool) {
	need := ReviewsNeeded(cs, p)
	if need == 0 {
		return GateResult{}, false
	}
	g = GateResult{Kind: GateReview, Refs: []string{string(cs.ID)}}
	latest := map[AgentID]*ChangeReview{}
	var order []AgentID
	var human *ChangeReview
	for _, r := range reviews {
		switch {
		case !r.Counts(cs):
		case r.Reviewer == HumanAgentID:
			human = r
		case barred != nil && barred(r.Reviewer) != "":
		default:
			if _, seen := latest[r.Reviewer]; !seen {
				order = append(order, r.Reviewer)
			}
			latest[r.Reviewer] = r
		}
	}
	if human != nil && human.Verdict == VerdictApprove {
		g.Status, g.Reason = GatePassed, fmt.Sprintf("%s was approved by the human", cs.ID)
		g.Refs = append(g.Refs, string(human.MessageID))
		return g, true
	}
	var approved, changes, rejected []string
	if human != nil {
		rejected = append(rejected, "the human")
		g.Refs = append(g.Refs, string(human.MessageID))
	}
	for _, a := range order {
		r := latest[a]
		g.Refs = append(g.Refs, string(r.MessageID))
		switch r.Verdict {
		case VerdictApprove:
			approved = append(approved, string(a))
		case VerdictChanges:
			changes = append(changes, string(a))
		default:
			rejected = append(rejected, string(a))
		}
	}
	switch {
	case len(rejected) > 0:
		g.Status, g.Reason = GateFailed, fmt.Sprintf("%s was rejected by %s", cs.ID, strings.Join(rejected, ", "))
	case len(changes) > 0:
		g.Status, g.Reason = GateFailed, fmt.Sprintf("%s: changes requested by %s", cs.ID, strings.Join(changes, ", "))
	case len(approved) >= need:
		g.Status, g.Reason = GatePassed, fmt.Sprintf("%s was approved by %s", cs.ID, strings.Join(approved, ", "))
	case len(approved) > 0:
		more := strings.Replace(plural(need-len(approved), "review"), " ", " more ", 1)
		g.Status = GatePending
		g.Reason = fmt.Sprintf("%s waits for %s (approved by %s)", cs.ID, more, strings.Join(approved, ", "))
	default:
		g.Status, g.Reason = GatePending, fmt.Sprintf("%s waits for %s", cs.ID, plural(need, "review"))
	}
	return g, true
}

// HumanGate is the human gate's result for change set cs: there is one only
// when policy p asks the human to approve every change set. It passes on
// the human's latest approval that still counts, and waits for one until
// then.
func HumanGate(cs *ChangeSet, p ReviewPolicy, reviews []*ChangeReview) (g GateResult, applies bool) {
	if !p.Human {
		return GateResult{}, false
	}
	g = GateResult{Kind: GateHuman, Refs: []string{string(cs.ID)}}
	var latest *ChangeReview
	for _, r := range reviews {
		if r.Reviewer == HumanAgentID && r.Counts(cs) {
			latest = r
		}
	}
	switch {
	case latest == nil:
		g.Status, g.Reason = GatePending, fmt.Sprintf("%s waits for the human's approval", cs.ID)
	case latest.Verdict == VerdictApprove:
		g.Status, g.Reason = GatePassed, fmt.Sprintf("the human approved %s", cs.ID)
		g.Refs = append(g.Refs, string(latest.MessageID))
	default:
		g.Status, g.Reason = GateFailed, fmt.Sprintf("the human did not approve %s", cs.ID)
		g.Refs = append(g.Refs, string(latest.MessageID))
	}
	return g, true
}
