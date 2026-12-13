package domain

import "slices"

// Wake and passive deliveries.
//
// Every message used to start a turn for each agent it reached, and a turn
// is a CLI call of a minute or more whose prompt the session keeps for
// good. Many messages ask nothing of their recipient: a status update, a
// copy of a broadcast, a note it can read whenever it next works. Those are
// passive. They wait in the recipient's inbox and ride along with its next
// turn, and the orchestrator starts a turn for them alone only when the
// task would otherwise stand still (the quiescence rule) or one has waited
// too long. Anything that asks the recipient for something, or answers
// what it asked, wakes it as before.

// wakeTypes are the types that set their recipient work or settle work it
// did, whether or not they are phrased as a request. Another such type is
// one more entry here.
var wakeTypes = []MessageType{
	MsgTaskAssignment, MsgDelegate, MsgImplement, MsgRequestChange, MsgApprove, MsgReject, MsgChallenge,
	MsgReviewRequest,
}

// NoticeRetrying is the kind (MetaOrchestrator) of the note telling the
// authority that a co-worker's failed turn is being tried again. It asks
// for nothing: the co-worker's answer follows.
const NoticeRetrying = "retrying"

// informationalNotices are the kinds of the orchestrator's notes that ask
// nothing of their recipient. Every other note wakes it, a kind added later
// included, so a note that needs action is never left waiting because no
// one listed it.
var informationalNotices = []string{NoticeRetrying}

// DeliveryModeFor decides whether m's delivery to recipient wakes it or
// waits for its next turn. ledger is the task's request ledger with m in
// it (BuildLedger over the history and m), so that an answer is known to
// close the request it answers. role is the role recipient plays on the
// task, and RoleAuthority for the task's authority whatever its role: the
// authority is offered every type, and a task whose authority only ever
// took passive turns would move only when nothing else did.
//
// The first rule that matches decides:
//
//  1. To an observer: passive. It watches, and is never woken; the
//     quiescence rule hands it what waits when the task is quiet.
//  2. From the human: wake.
//  3. A request to the recipient (RequiresResponse, or a type that
//     expects a response): wake.
//  4. A type that sets the recipient work or settles its work (wakeTypes):
//     wake.
//  5. An answer that closes a request the recipient asked, by re= or by
//     the ledger's matching: wake.
//  6. A REVIEW to the recipient asking for changes or rejecting: wake.
//  7. A note of the orchestrator's that asks for action: wake. All do but
//     the informationalNotices.
//
// Anything else is passive: information, status updates, proposals that
// ask nothing, decisions copied to everyone, and copies. A message reaches
// the recipient as a copy when it is addressed to someone else and not to
// everyone: rules 3, 4 and 6 are about what is asked of the recipient, and
// a copy asks it nothing.
func DeliveryModeFor(m *Message, recipient AgentID, ledger []Request, role AgentRole) DeliveryMode {
	addressed := m.ToAgent == recipient || m.ToAgent == BroadcastAgentID
	switch {
	case role == RoleObserver:
		return DeliveryPassive
	case m.FromAgent == HumanAgentID && !FromOrchestrator(m):
		return DeliveryWake
	case addressed && (m.RequiresResponse || m.Type.ExpectsResponse()):
		return DeliveryWake
	case addressed && slices.Contains(wakeTypes, m.Type):
		return DeliveryWake
	case closesRequestOf(ledger, m, recipient):
		return DeliveryWake
	case addressed && asksForChanges(m):
		return DeliveryWake
	case FromOrchestrator(m) && !slices.Contains(informationalNotices, m.Metadata[MetaOrchestrator]):
		return DeliveryWake
	}
	// A pure acknowledgement is passive like the rest of what is left here;
	// whether one is delivered at all is for where deliveries are queued.
	return DeliveryPassive
}

// closesRequestOf reports whether m closes a request agent asked: one that
// was open before m and has m as its answer.
func closesRequestOf(ledger []Request, m *Message, agent AgentID) bool {
	for _, r := range ledger {
		if r.Answer != nil && r.Answer.ID == m.ID && r.Message.FromAgent == agent {
			return true
		}
	}
	return false
}

// asksForChanges reports whether m is a REVIEW whose verdict asks for
// changes or rejects what it reviewed.
//
// Only the change set's author has to act on one, but whose change set a
// REVIEW is about is not known here: change= is optional, and names a
// record this package cannot read. So every such REVIEW wakes its
// recipient, since a mode that cannot be decided must wake.
func asksForChanges(m *Message) bool {
	if m.Type != MsgReview {
		return false
	}
	v, ok := VerdictOf(m)
	return ok && (v == VerdictChanges || v == VerdictReject)
}
