package domain

import (
	"slices"
	"testing"
)

// reviewRequest is the orchestrator's request, id, that agent review
// change set cs.
func reviewRequest(id string, sec int, agent AgentID, cs string) *Message {
	m := msgAt(id, sec, OrchestratorID, agent, MsgReviewRequest, true)
	m.Metadata = map[string]string{MetaChange: cs, MetaChangeHash: "sha256:00"}
	return m
}

// review is from's REVIEW to to, with the header fields given.
func review(id string, sec int, from, to AgentID, fields map[string]string, re MessageID) *Message {
	m := msgAt(id, sec, from, to, MsgReview, false)
	m.Metadata, m.InReplyTo = fields, re
	return m
}

// TestReviewRequestOpensLedgerRequest: the orchestrator's REVIEW_REQUEST is
// a request owed by the agent asked, of a thread of its own, although the
// orchestrator's other notes open nothing. One that names no change set,
// or none an agent is asked, opens nothing; nor does one from anyone but
// the orchestrator, or the orchestrator's note naming a change set.
func TestReviewRequestOpensLedgerRequest(t *testing.T) {
	l := BuildLedger([]*Message{reviewRequest("RR1", 0, "rev", "CS-7")})
	if len(l) != 1 {
		t.Fatalf("want one request, got %d", len(l))
	}
	if r := l[0]; !r.Open() || r.Message.ToAgent != "rev" || r.Thread != "RR1" || r.Parent != "" {
		t.Fatalf("the request is owed by rev, open, in a thread of its own: %+v", r)
	}
	if open := OpenRequests(l); len(open) != 1 || open[0].Message.ID != "RR1" {
		t.Fatalf("open = %+v", open)
	}

	noChange := reviewRequest("RR2", 0, "rev", "CS-7")
	delete(noChange.Metadata, MetaChange)
	badChange := reviewRequest("RR3", 0, "rev", "CS-x")
	fromAgent := reviewRequest("RR4", 0, "rev", "CS-7")
	fromAgent.FromAgent = "codex"
	fromHuman := reviewRequest("RR5", 0, "rev", "CS-7")
	fromHuman.FromAgent = HumanAgentID
	fromHuman.Metadata[MetaOrchestrator] = "reminder" // a note recorded as the human's
	// The orchestrator's note about a change set, such as what its checks
	// found, names it as a request does, and asks nothing.
	note := reviewRequest("RR10", 0, "rev", "CS-7")
	note.Type, note.RequiresResponse = MsgInformation, false
	note.Metadata[MetaOrchestrator] = "findings"
	for name, m := range map[string]*Message{
		"no change set":       noChange,
		"a bad change set":    badChange,
		"an agent's":          fromAgent,
		"the human's":         fromHuman,
		"to the human":        reviewRequest("RR6", 0, HumanAgentID, "CS-7"),
		"to everyone":         reviewRequest("RR7", 0, BroadcastAgentID, "CS-7"),
		"to the orchestrator": reviewRequest("RR8", 0, OrchestratorID, "CS-7"),
		"to nobody":           reviewRequest("RR9", 0, "", "CS-7"),
		"a note":              note,
	} {
		if l := BuildLedger([]*Message{m}); len(l) != 0 {
			t.Errorf("%s: only the orchestrator's REVIEW_REQUEST to an agent opens a request, got %+v", name, l)
		}
	}

	// The reviewer's own request in service of the review joins its thread.
	l = BuildLedger([]*Message{reviewRequest("RR1", 0, "rev", "CS-7"), msgAt("Q1", 5, "rev", "codex", MsgQuestion, false)})
	if q := find(l, "Q1"); q.Parent != "RR1" || q.Thread != "RR1" {
		t.Errorf("rev's question while it owes the review belongs to the review's thread: %+v", q)
	}
}

// TestReviewWithChangeClosesRequest: the reviewer's REVIEW with a verdict
// and change= naming the change set closes the request, wherever it is
// sent and in whatever form the id is written.
func TestReviewWithChangeClosesRequest(t *testing.T) {
	for _, to := range []AgentID{"codex", "opus", HumanAgentID, BroadcastAgentID} {
		for _, cs := range []string{"CS-7", "cs-7", "CS-007"} {
			ans := review("R1", 10, "rev", to, map[string]string{MetaChange: cs, MetaVerdict: "approve"}, "")
			l := BuildLedger([]*Message{reviewRequest("RR1", 0, "rev", "CS-7"), ans})
			if r := find(l, "RR1"); r.Open() || r.Answer != ans || r.Abandoned {
				t.Errorf("a REVIEW to %s with change=%s must close the request: %+v", to, cs, r)
			}
		}
	}
}

// TestAReviewNamingTheRequestClosesIt: a REVIEW with a verdict and re= the
// request, naming no change set, closes the request.
func TestAReviewNamingTheRequestClosesIt(t *testing.T) {
	ans := review("R1", 10, "rev", "codex", map[string]string{MetaVerdict: "changes"}, "RR1")
	l := BuildLedger([]*Message{reviewRequest("RR1", 0, "rev", "CS-7"), ans})
	if r := find(l, "RR1"); r.Open() || r.Answer != ans {
		t.Fatalf("a REVIEW with re= the request must close it: %+v", r)
	}
}

// TestOnlyTheReviewersReviewOfThatChangeClosesTheRequest: nothing but the
// agent asked sending a REVIEW with a verdict that names the change set, or
// the request, closes a review request. The usual matching, under which a
// reply to the asker or to everyone closes a request, does not apply:
// nothing is sent to the orchestrator, and a broadcast is not a review.
func TestOnlyTheReviewersReviewOfThatChangeClosesTheRequest(t *testing.T) {
	approve := func(cs string) map[string]string { return map[string]string{MetaChange: cs, MetaVerdict: "approve"} }
	other := msgAt("X1", 1, "rev", "codex", MsgInformation, false)
	for name, m := range map[string]*Message{
		"another change set":        review("R1", 10, "rev", "codex", approve("CS-8"), ""),
		"another change set by re=": review("R1", 10, "rev", "codex", approve("CS-8"), "RR1"),
		"a change set unreadable":   review("R1", 10, "rev", "codex", approve("CS-x"), "RR1"),
		"another agent":             review("R1", 10, "codex", "opus", approve("CS-7"), ""),
		"another agent by re=":      review("R1", 10, "codex", "opus", map[string]string{MetaVerdict: "approve"}, "RR1"),
		"no verdict":                review("R1", 10, "rev", "codex", map[string]string{MetaChange: "CS-7"}, "RR1"),
		"a verdict unreadable":      review("R1", 10, "rev", "codex", map[string]string{MetaChange: "CS-7", MetaVerdict: "maybe"}, ""),
		"naming nothing":            review("R1", 10, "rev", "codex", map[string]string{MetaVerdict: "approve"}, ""),
		"naming another message":    review("R1", 10, "rev", "codex", map[string]string{MetaVerdict: "approve"}, "X1"),
		"an answer naming it": func() *Message {
			m := msgAt("R1", 10, "rev", "codex", MsgAnswer, false)
			m.Metadata, m.InReplyTo = approve("CS-7"), "RR1"
			return m
		}(),
		"a broadcast naming it": func() *Message {
			m := msgAt("R1", 10, "rev", BroadcastAgentID, MsgInformation, false)
			m.Metadata, m.InReplyTo = approve("CS-7"), "RR1"
			return m
		}(),
		"a status update to everyone": msgAt("R1", 10, "rev", BroadcastAgentID, MsgStatusUpdate, false),
	} {
		l := BuildLedger([]*Message{reviewRequest("RR1", 0, "rev", "CS-7"), other, m})
		if r := find(l, "RR1"); !r.Open() {
			t.Errorf("%s: the review request was closed by %+v", name, r.Answer)
		}
	}

	// A request recorded without an id is not named by a REVIEW naming
	// nothing.
	noID := reviewRequest("", 0, "rev", "CS-7")
	l := BuildLedger([]*Message{noID, review("R1", 10, "rev", "codex", map[string]string{MetaVerdict: "approve"}, "")})
	if len(l) != 1 || !l[0].Open() {
		t.Errorf("a REVIEW naming nothing closed a request: %+v", l)
	}
}

// TestAReviewClosesEveryRequestItAnswersAndTheOrchestratorsClosingNoteToo:
// one REVIEW of a change set answers every open request for that review
// from its sender, and the usual answers its other requests get still
// work: a REVIEW to codex that names the change set also answers codex's
// question to the reviewer. A request nobody answered is closed by the
// orchestrator's closing note, as any is.
func TestAReviewClosesEveryRequestItAnswersAndTheOrchestratorsClosingNoteToo(t *testing.T) {
	ans := review("R1", 10, "rev", "codex", map[string]string{MetaChange: "CS-7", MetaVerdict: "approve"}, "")
	l := BuildLedger([]*Message{
		reviewRequest("RR1", 0, "rev", "CS-7"),
		reviewRequest("RR2", 1, "rev", "CS-7"),
		reviewRequest("RR3", 2, "rev", "CS-8"),
		reviewRequest("RR4", 3, "codex", "CS-7"),
		msgAt("Q1", 4, "codex", "rev", MsgQuestion, false),
		ans,
	})
	for id, open := range map[MessageID]bool{"RR1": false, "RR2": false, "RR3": true, "RR4": true, "Q1": false} {
		if r := find(l, id); r.Open() != open {
			t.Errorf("%s open = %v, want %v", id, r.Open(), open)
		}
	}

	closing := msgAt("C1", 60, OrchestratorID, "rev", MsgInformation, false)
	closing.Metadata = map[string]string{MetaOrchestrator: "closed", MetaCloses: "RR1"}
	l = BuildLedger([]*Message{reviewRequest("RR1", 0, "rev", "CS-7"), closing})
	if r := find(l, "RR1"); r.Open() || !r.Abandoned || r.Answer != closing {
		t.Errorf("the closing note must close the review request as abandoned: %+v", r)
	}
}

// TestOnlyTheOrchestratorSendsAReviewRequest: a REVIEW_REQUEST asks for a
// reply, and no agent is offered it, whatever its role, the authority
// included; an agent that reaches for one is pointed at a QUESTION.
func TestOnlyTheOrchestratorSendsAReviewRequest(t *testing.T) {
	if !MsgReviewRequest.ExpectsResponse() || !MsgReviewRequest.OrchestratorOnly() || !IsKnownMessageType(MsgReviewRequest) {
		t.Fatal("REVIEW_REQUEST is a known type that asks for a reply and only the orchestrator sends")
	}
	if MsgReviewRequest.RequiresAuthority() {
		t.Error("REVIEW_REQUEST is not the authority's either")
	}
	for _, typ := range AllMessageTypes() {
		if typ != MsgReviewRequest && typ.OrchestratorOnly() {
			t.Errorf("%s is the orchestrator's only", typ)
		}
	}
	for _, role := range []AgentRole{RoleAuthority, RoleImplementer, RoleReviewer, RoleObserver, "", "BOSS"} {
		for _, authority := range []bool{false, true} {
			if slices.Contains(AllowedTypesFor(role, authority), MsgReviewRequest) {
				t.Errorf("role %q (authority %v) is offered REVIEW_REQUEST", role, authority)
			}
		}
		if alt := AlternativeFor(role, MsgReviewRequest); alt == "" {
			t.Errorf("role %q is told nothing to send instead", role)
		}
	}
	if alt := AlternativeFor(RoleImplementer, MsgReviewRequest); alt != AlternativeFor(RoleReviewer, MsgReviewRequest) ||
		!containsWord(alt, "QUESTION") {
		t.Errorf("an implementer or a reviewer is pointed at a QUESTION: %q", alt)
	}
}

func containsWord(s, w string) bool {
	return slices.Contains(splitWords(s), w)
}

func splitWords(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '_' || r >= 'A' && r <= 'Z' {
			cur += string(r)
			continue
		}
		if cur != "" {
			out = append(out, cur)
			cur = ""
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
