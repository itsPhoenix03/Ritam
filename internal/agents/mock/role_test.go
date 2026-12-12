package mockagent_test

import (
	"slices"
	"testing"

	mockagent "ritam/internal/agents/mock"
	"ritam/internal/domain"
)

// TestAReviewerAndAnObserverSendOnlyWhatTheirRolesAllow: whatever a mock
// reviewer or observer is sent, it replies only with types its role may
// send, and an observer never questions an agent -- so a mock team with
// such roles runs without the orchestrator refusing its own scripts.
func TestAReviewerAndAnObserverSendOnlyWhatTheirRolesAllow(t *testing.T) {
	tk := task("opus", "opus", "rev")
	for role, behave := range map[domain.AgentRole]mockagent.Behavior{
		domain.RoleReviewer: mockagent.ReviewerBehavior(),
		domain.RoleObserver: mockagent.ObserverBehavior(),
	} {
		allowed := domain.AllowedTypesFor(role, false)
		for _, typ := range domain.AllMessageTypes() {
			in := domain.Message{TaskID: tk.ID, FromAgent: "opus", ToAgent: "rev", Type: typ, RequiresResponse: typ.ExpectsResponse()}
			for _, out := range behave("rev", tk, in) {
				if !slices.Contains(allowed, out.Type) {
					t.Errorf("%s sent %s in reply to %s", role, out.Type, typ)
				}
				if out.Type == domain.MsgQuestion && role == domain.RoleObserver && out.ToAgent != domain.HumanAgentID {
					t.Errorf("an observer questioned %s", out.ToAgent)
				}
			}
		}
	}
}

// TestAMockReviewerReviewsWhatItIsAskedToChange: asked to implement or to
// change something, a reviewer answers with a REVIEW asking for an
// implementer; asked to investigate, it answers as an implementer would.
func TestAMockReviewerReviewsWhatItIsAskedToChange(t *testing.T) {
	tk := task("opus", "opus", "rev")
	rev := mockagent.ReviewerBehavior()
	for _, typ := range []domain.MessageType{domain.MsgImplement, domain.MsgRequestChange} {
		out := rev("rev", tk, domain.Message{FromAgent: "opus", ToAgent: "rev", Type: typ})
		if len(out) != 1 || out[0].Type != domain.MsgReview || out[0].ToAgent != "opus" ||
			out[0].Metadata[domain.MetaVerdict] != string(domain.VerdictChanges) {
			t.Errorf("%s: want a REVIEW with verdict=changes to opus, got %+v", typ, out)
		}
	}
	if out := rev("rev", tk, domain.Message{FromAgent: "opus", ToAgent: "rev", Type: domain.MsgDelegate}); len(out) != 1 ||
		out[0].Type != domain.MsgAnswer {
		t.Errorf("DELEGATE: want an ANSWER, got %+v", out)
	}
}

// TestAMockObserverRepliesOnlyWhenAsked: an observer answers what asks for
// a reply with INFORMATION to whoever asked, and lets the rest pass.
func TestAMockObserverRepliesOnlyWhenAsked(t *testing.T) {
	tk := task("opus", "opus", "watch")
	obs := mockagent.ObserverBehavior()
	if out := obs("watch", tk, domain.Message{FromAgent: "codex", ToAgent: "watch", Type: domain.MsgQuestion}); len(out) != 1 ||
		out[0].Type != domain.MsgInformation || out[0].ToAgent != "codex" {
		t.Errorf("a QUESTION: want INFORMATION to codex, got %+v", out)
	}
	if out := obs("watch", tk, domain.Message{FromAgent: "opus", ToAgent: "watch", Type: domain.MsgInformation,
		RequiresResponse: true}); len(out) != 1 || out[0].Type != domain.MsgInformation {
		t.Errorf("a message that asks for a reply: want INFORMATION, got %+v", out)
	}
	if out := obs("watch", tk, domain.Message{FromAgent: "opus", ToAgent: "watch", Type: domain.MsgInformation}); len(out) != 0 {
		t.Errorf("INFORMATION asks for nothing: got %+v", out)
	}
}
