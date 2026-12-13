package domain

import "testing"

// TestDeliveryModeTable: one case per rule, in the order the rules are
// tried, and the cases that tell their order apart. The recipient is
// codex throughout. Codex asked opus a question (q0) that opus answered
// (a0), and opus asked codex one (q1) that codex answered (a1). In the
// cases marked asked, codex has a question open to opus (q2, answered by
// a2 where a case says so) and one to sonnet (q3), and opus one to sonnet
// (q4).
func TestDeliveryModeTable(t *testing.T) {
	const (
		opus   AgentID = "opus"
		codex  AgentID = "codex"
		sonnet AgentID = "sonnet"
		human          = HumanAgentID
		all            = BroadcastAgentID
	)
	q0 := msgAt("q0", 0, codex, opus, MsgQuestion, false)
	a0 := msgAt("a0", 0, opus, codex, MsgAnswer, false)
	q1 := msgAt("q1", 1, opus, codex, MsgQuestion, false)
	a1 := msgAt("a1", 2, codex, opus, MsgAnswer, false)
	q2 := msgAt("q2", 3, codex, opus, MsgQuestion, false)
	q3 := msgAt("q3", 4, codex, sonnet, MsgQuestion, false)
	q4 := msgAt("q4", 5, opus, sonnet, MsgQuestion, false)

	note := func(kind string) *Message {
		m := msgAt("n", 9, OrchestratorID, codex, MsgInformation, false)
		m.Metadata = map[string]string{MetaOrchestrator: kind}
		return m
	}
	verdict := func(from, to AgentID, v string) *Message {
		m := msgAt("r", 9, from, to, MsgReview, false)
		m.Metadata = map[string]string{MetaVerdict: v}
		return m
	}
	// The orchestrator asks codex to review a change set: a request by
	// its type, and work set by it too.
	reviewRequest := msgAt("rr", 9, OrchestratorID, codex, MsgReviewRequest, false)
	reviewRequest.Metadata = map[string]string{MetaChange: "CS-7"}
	legacyRetrying := msgAt("n", 9, human, codex, MsgInformation, false)
	legacyRetrying.Metadata = map[string]string{MetaOrchestrator: NoticeRetrying}

	for _, tc := range []struct {
		name  string
		m     *Message
		role  AgentRole
		want  DeliveryMode
		asked bool
	}{
		// 1. An observer is never woken, by the human, a question or an
		// answer to its own request included.
		{"to an observer", msgAt("m", 9, opus, codex, MsgInformation, false), RoleObserver, DeliveryPassive, false},
		{"the human to an observer", msgAt("m", 9, human, codex, MsgInformation, true), RoleObserver, DeliveryPassive, false},
		{"a question to an observer", msgAt("m", 9, opus, codex, MsgQuestion, false), RoleObserver, DeliveryPassive, false},
		{"an answer to an observer's question", msgAt("a2", 9, opus, codex, MsgAnswer, false), RoleObserver, DeliveryPassive, true},

		// 2. The human's messages wake, whatever they are.
		{"the human's note", msgAt("m", 9, human, codex, MsgInformation, false), RoleImplementer, DeliveryWake, false},
		{"the human's broadcast", msgAt("m", 9, human, all, MsgStatusUpdate, false), RoleReviewer, DeliveryWake, false},

		// 3. A request to the recipient wakes it; the same request to
		// someone else reaches it as a copy that asks it nothing.
		{"a question", msgAt("m", 9, opus, codex, MsgQuestion, false), RoleImplementer, DeliveryWake, false},
		{"a question to everyone", msgAt("m", 9, opus, all, MsgQuestion, false), RoleImplementer, DeliveryWake, false},
		{"a note that needs a reply", msgAt("m", 9, opus, codex, MsgInformation, true), RoleImplementer, DeliveryWake, false},
		{"a copy of a question to sonnet", msgAt("m", 9, opus, sonnet, MsgQuestion, false), RoleImplementer, DeliveryPassive, false},

		// 4. Work set or settled.
		{"a task assignment", msgAt("m", 9, opus, codex, MsgTaskAssignment, false), RoleImplementer, DeliveryWake, false},
		{"a delegation", msgAt("m", 9, opus, codex, MsgDelegate, false), RoleImplementer, DeliveryWake, false},
		{"an implement", msgAt("m", 9, opus, codex, MsgImplement, false), RoleImplementer, DeliveryWake, false},
		{"a change request", msgAt("m", 9, opus, codex, MsgRequestChange, false), RoleImplementer, DeliveryWake, false},
		{"an approval", msgAt("m", 9, opus, codex, MsgApprove, false), RoleImplementer, DeliveryWake, false},
		{"a rejection", msgAt("m", 9, opus, codex, MsgReject, false), RoleImplementer, DeliveryWake, false},
		{"a challenge", msgAt("m", 9, sonnet, codex, MsgChallenge, false), RoleImplementer, DeliveryWake, false},
		{"a challenge to everyone", msgAt("m", 9, sonnet, all, MsgChallenge, false), RoleReviewer, DeliveryWake, false},
		{"a review request", reviewRequest, RoleReviewer, DeliveryWake, false},
		{"a copy of an approval for sonnet", msgAt("m", 9, opus, sonnet, MsgApprove, false), RoleImplementer, DeliveryPassive, false},

		// 5. The answer to what the recipient asked, whatever its type and
		// whoever else it went to.
		{"the answer to codex's question", msgAt("a2", 9, opus, codex, MsgAnswer, false), RoleImplementer, DeliveryWake, true},
		{"an answer by note", msgAt("a2", 9, opus, codex, MsgInformation, false), RoleImplementer, DeliveryWake, true},
		{"an answer to everyone", msgAt("a2", 9, opus, all, MsgStatusUpdate, false), RoleImplementer, DeliveryWake, true},
		{"sonnet's note answering codex", msgAt("m", 9, sonnet, codex, MsgInformation, false), RoleImplementer, DeliveryWake, true},
		{"an answer that answers nothing", msgAt("m", 9, sonnet, codex, MsgAnswer, false), RoleImplementer, DeliveryPassive, false},
		{"sonnet's answer to opus copied to codex", msgAt("m", 9, sonnet, opus, MsgAnswer, false), RoleImplementer, DeliveryPassive, true},

		// 6. A review asking for changes or rejecting.
		{"a review asking for changes", verdict(opus, codex, "changes"), RoleImplementer, DeliveryWake, false},
		{"a review rejecting", verdict(sonnet, codex, "reject"), RoleImplementer, DeliveryWake, false},
		{"a review approving", verdict(sonnet, codex, "approve"), RoleImplementer, DeliveryPassive, false},
		{"a review without a verdict", msgAt("m", 9, sonnet, codex, MsgReview, false), RoleImplementer, DeliveryPassive, false},
		{"a copy of a review asking sonnet for changes", verdict(opus, sonnet, "changes"), RoleImplementer, DeliveryPassive, false},

		// 7. The orchestrator's notes wake, but for the ones that only
		// inform; one of a kind nobody listed wakes too.
		{"a reminder", note("reminder"), RoleImplementer, DeliveryWake, false},
		{"a checkpoint", note("checkpoint"), RoleAuthority, DeliveryWake, false},
		{"a retry", note("retry"), RoleImplementer, DeliveryWake, false},
		{"a change reverted", note("change-reverted"), RoleImplementer, DeliveryWake, false},
		{"a decision deferred", note("decision-deferred"), RoleAuthority, DeliveryWake, false},
		{"a kind nobody listed", note("something-new"), RoleImplementer, DeliveryWake, false},
		{"a retry under way", note(NoticeRetrying), RoleAuthority, DeliveryPassive, false},
		{"a retry under way, sent as the human", legacyRetrying, RoleAuthority, DeliveryPassive, false},

		// 8 and 9. Everything else waits.
		{"an acknowledgement", msgAt("m", 9, sonnet, codex, MsgInformation, false), RoleImplementer, DeliveryPassive, false},
		{"a note", msgAt("m", 9, opus, codex, MsgInformation, false), RoleImplementer, DeliveryPassive, false},
		{"a status update", msgAt("m", 9, sonnet, codex, MsgStatusUpdate, false), RoleImplementer, DeliveryPassive, false},
		{"a proposal", msgAt("m", 9, sonnet, all, MsgProposal, false), RoleImplementer, DeliveryPassive, false},
		{"a decision copied to everyone", msgAt("m", 9, opus, all, MsgFinalDecision, false), RoleImplementer, DeliveryPassive, false},
		{"a broadcast note", msgAt("m", 9, sonnet, all, MsgInformation, false), RoleAuthority, DeliveryPassive, false},
		{"a copy of an implementation result for opus", msgAt("m", 9, sonnet, opus, MsgImplementationResult, false), RoleAuthority, DeliveryPassive, false},
	} {
		history := []*Message{q0, a0, q1, a1}
		if tc.asked {
			history = append(history, q2, q3, q4)
		}
		ledger := BuildLedger(append(history, tc.m))
		if got := DeliveryModeFor(tc.m, codex, ledger, tc.role); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestDeliveryModeIsWakeUnlessPassive: a delivery's mode is one of two,
// and an unset one wakes, as every delivery did before there were modes.
func TestDeliveryModeIsWakeUnlessPassive(t *testing.T) {
	var d Delivery
	if d.Mode == DeliveryPassive {
		t.Error("an unset mode is passive")
	}
	if DeliveryWake == DeliveryPassive || DeliveryWake != "wake" || DeliveryPassive != "passive" {
		t.Errorf("modes %q and %q", DeliveryWake, DeliveryPassive)
	}
}
