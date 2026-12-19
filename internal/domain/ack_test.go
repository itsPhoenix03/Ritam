package domain

import (
	"strings"
	"testing"
)

// ackFrom is an agent's message of type typ from codex to opus.
func ackFrom(typ MessageType, content string) *Message {
	return &Message{ID: "MSG-ack", FromAgent: "codex", ToAgent: "opus", Type: typ, Content: content}
}

// TestIsPureAckPositive: twenty ways agents say they heard, in each of the
// three informing types, are pure acknowledgements: each set phrase alone
// or opening the message, with punctuation, capitals and a little more
// after it.
func TestIsPureAckPositive(t *testing.T) {
	phrasings := []string{
		"ok",
		"OK.",
		"Okay, thanks!",
		"Thanks, got it.",
		"Thank you",
		"Got it, thanks!",
		"Noted.",
		"Acknowledged",
		"ack",
		"Understood. I'll wait for your results.",
		"Will do.",
		"Sounds good to me!",
		"Great, thanks for the quick reply.",
		"Perfect, that works.",
		"Agreed.",
		"Roger that, will start w/o delay",
		"On it.",
		"Copy that, thanks.",
		"  thanks for the update!  ",
		"Thanks — appreciated, I’ll take it from here.",
	}
	if len(phrasings) != 20 {
		t.Fatalf("%d phrasings, want 20", len(phrasings))
	}
	for _, typ := range []MessageType{MsgInformation, MsgStatusUpdate, MsgAnswer} {
		for _, p := range phrasings {
			if !IsPureAck(ackFrom(typ, p), false, 0) {
				t.Errorf("%s %q is not taken for a pure acknowledgement", typ, p)
			}
		}
	}
	// The bound is the setting's, and a message of exactly that many bytes
	// is still an acknowledgement.
	if m := ackFrom(MsgInformation, "Thanks, got it."); !IsPureAck(m, false, len(m.Content)) ||
		IsPureAck(m, false, len(m.Content)-1) {
		t.Error("a message of exactly ackMaxBytes is an acknowledgement, one byte longer is not")
	}
	// Sixty characters may follow the phrase, and not one more.
	rest := strings.Repeat("a", 60)
	if !IsPureAck(ackFrom(MsgInformation, "Thanks "+rest), false, 0) {
		t.Error("sixty characters after the phrase are allowed")
	}
}

// TestIsPureAckNegative: what says more than "heard" is never taken for an
// acknowledgement: a question, a path, "done", an answer that closes a
// request, a long text, and each other exclusion.
func TestIsPureAckNegative(t *testing.T) {
	long := "Thanks, got it. " + strings.Repeat("x", DefaultAckMaxBytes)
	for _, tc := range []struct {
		name          string
		m             *Message
		closesRequest bool
		max           int
	}{
		{"a question", ackFrom(MsgInformation, "Thanks, got it?"), false, 0},
		{"a question later on", ackFrom(MsgInformation, "Ok. Is the cookie set on login?"), false, 0},
		{"a path", ackFrom(MsgInformation, "Thanks, see auth/logout.go"), false, 0},
		{"a Windows path", ackFrom(MsgInformation, `Noted, it is in auth\logout.go`), false, 0},
		{"a backtick", ackFrom(MsgInformation, "Ok, `make` works"), false, 0},
		{"done", ackFrom(MsgStatusUpdate, "Done."), false, 0},
		{"done after a phrase", ackFrom(MsgStatusUpdate, "Ok, done."), false, 0},
		{"finished work", ackFrom(MsgStatusUpdate, "Great, finished the refactor"), false, 0},
		{"a failure", ackFrom(MsgInformation, "Thanks, but the test still fails."), false, 0},
		{"a disagreement", ackFrom(MsgInformation, "Ok, I disagree with that plan"), false, 0},
		{"a negation", ackFrom(MsgInformation, "Understood, not touching the login flow"), false, 0},
		{"a request", ackFrom(MsgInformation, "Thanks, please rerun the suite"), false, 0},
		{"an added point", ackFrom(MsgInformation, "Thanks! Also the admin page shares it"), false, 0},
		{"a number", ackFrom(MsgInformation, "Ok, 3 of them"), false, 0},
		{"an answer that closes a request", ackFrom(MsgAnswer, "Thanks, got it."), true, 0},
		{"information that closes a request", ackFrom(MsgInformation, "Ok."), true, 0},
		{"a long text", ackFrom(MsgInformation, long), false, 0},
		{"longer than the bound, however few its words", ackFrom(MsgInformation, "Thanks"+strings.Repeat("!", DefaultAckMaxBytes)), false, 0},
		{"over the setting's bound", ackFrom(MsgInformation, "Thanks, got it."), false, 10},
		{"too much after the phrase", ackFrom(MsgInformation, "Thanks "+strings.Repeat("a", 61)), false, 0},
		{"a phrase not at the start", ackFrom(MsgInformation, "The fix looks fine, thanks"), false, 0},
		{"a phrase inside a word", ackFrom(MsgInformation, "Okra"), false, 0},
		{"a phrase's first word alone", ackFrom(MsgInformation, "Thank goodness the build is green"), false, 0},
		{"a contraction", ackFrom(MsgInformation, "Ok, I don't agree"), false, 0},
		{"a curly contraction", ackFrom(MsgInformation, "Ok, I don’t agree"), false, 0},
		{"a word that is no phrase", ackFrom(MsgInformation, "Fine."), false, 0},
		{"empty", ackFrom(MsgInformation, "  "), false, 0},
		{"asks for a response", func() *Message { m := ackFrom(MsgInformation, "Thanks."); m.RequiresResponse = true; return m }(), false, 0},
		{"a proposal", ackFrom(MsgProposal, "Ok."), false, 0},
		{"a review", ackFrom(MsgReview, "Perfect."), false, 0},
		{"a challenge", ackFrom(MsgChallenge, "Ok."), false, 0},
		{"a result", ackFrom(MsgImplementationResult, "Ok."), false, 0},
		{"a delegation", ackFrom(MsgDelegate, "Ok."), false, 0},
		{"the human's", func() *Message { m := ackFrom(MsgInformation, "Thanks."); m.FromAgent = HumanAgentID; return m }(), false, 0},
		{"the orchestrator's", func() *Message { m := ackFrom(MsgInformation, "Ok."); m.FromAgent = OrchestratorID; return m }(), false, 0},
		{"an old note of the orchestrator's", func() *Message {
			m := ackFrom(MsgInformation, "Ok.")
			m.FromAgent, m.Metadata = HumanAgentID, map[string]string{MetaOrchestrator: NoticeRetrying}
			return m
		}(), false, 0},
		{"names a change set", func() *Message {
			m := ackFrom(MsgInformation, "Thanks.")
			m.Metadata = map[string]string{MetaChange: "CS-7"}
			return m
		}(), false, 0},
		{"refers to messages", func() *Message { m := ackFrom(MsgInformation, "Noted."); m.Refs = []MessageID{"MSG-3"}; return m }(), false, 0},
		{"nil", nil, false, 0},
	} {
		if IsPureAck(tc.m, tc.closesRequest, tc.max) {
			t.Errorf("%s is taken for a pure acknowledgement", tc.name)
		}
	}
}
