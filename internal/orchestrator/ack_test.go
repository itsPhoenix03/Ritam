package orchestrator_test

import (
	"context"
	"strings"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// recorded is the stored message of task id whose content holds text.
func recorded(t *testing.T, h *harness, id domain.TaskID, text string) *domain.Message {
	t.Helper()
	msgs, err := h.store.Messages.ListByTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, text) {
			return m
		}
	}
	t.Fatalf("no message holding %q was recorded", text)
	return nil
}

// receivedEvents are the received events for agent about m.
func receivedEvents(t *testing.T, h *harness, m *domain.Message, agent domain.AgentID) []domain.Event {
	t.Helper()
	var out []domain.Event
	for _, e := range h.snapshot() {
		if e.Type == domain.EvtAgentMessageReceived && e.AgentID == agent && e.Details["messageId"] == string(m.ID) {
			out = append(out, e)
		}
	}
	return out
}

// TestAckRecordedNotDelivered: "Thanks, got it." is recorded, marked as an
// acknowledgement, and handed to nobody: its delivery is queued already
// acknowledged, codex takes no turn for it, nothing waits in its inbox or
// shows on the board as unread, the quiescence rule finds nothing to hand
// over, and the timeline says it was not delivered.
func TestAckRecordedNotDelivered(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true, DropAcks: true})
	r.send(t, "scout", "codex", domain.MsgInformation, "Thanks, got it.")
	r.dispatch()

	m := recorded(t, r.h, r.task.ID, "Thanks, got it.")
	if m.Metadata[domain.MetaAck] != "true" {
		t.Errorf("the acknowledgement is recorded marked as one: %v", m.Metadata)
	}
	d := deliveryOf(t, r.h, r.task.ID, "codex", "Thanks, got it.")
	if d == nil || d.Status != domain.DeliveryAcknowledged || d.Mode != domain.DeliveryPassive || d.TurnID != "" {
		t.Fatalf("its delivery is queued already acknowledged, by no turn: %+v", d)
	}
	if n := len(r.codex.deliveries()); n != 0 {
		t.Fatalf("codex was handed the acknowledgement: %d deliveries", n)
	}
	if b := r.h.orch.Backlog(r.task.ID); len(b) != 0 {
		t.Errorf("nothing waits in an inbox: %v", b)
	}
	if r.quiet() || r.h.orch.FlushPassiveIfQuiet(context.Background(), r.task.ID, true) {
		t.Error("the quiescence rule found something to hand over")
	}
	if turns := turnsOf(t, r.h, r.task.ID, "codex"); len(turns) != 0 {
		t.Errorf("codex took %d turns", len(turns))
	}
	ev := receivedEvents(t, r.h, m, "codex")
	if len(ev) != 1 || ev[0].Details["invoked"] != "false" || ev[0].Details[domain.MetaAck] != "true" ||
		!strings.Contains(ev[0].Summary, "not delivered") {
		t.Errorf("the timeline says codex was sent it and not handed it: %+v", ev)
	}

	// The board another agent is shown counts nothing unread for codex,
	// and no waiting line was opened by it.
	r.send(t, "opus", "scout", domain.MsgQuestion, "Which revision has the two-heap design?")
	got := r.scout.deliveries()
	if len(got) != 1 {
		t.Fatalf("scout is asked a question: %d deliveries", len(got))
	}
	board := got[0].Metadata[ports.TeamMetadataKey]
	if strings.Contains(board, "codex: 1 unread") || strings.Contains(board, "waiting on codex") ||
		strings.Contains(board, "- codex:") {
		t.Errorf("the acknowledgement shows on the board:\n%s", board)
	}
	if !strings.Contains(board, "- opus: waiting on scout") {
		t.Errorf("the board is not the one expected:\n%s", board)
	}
}

// TestAnAckToEveryoneReachesNobody: an acknowledgement to everyone is
// dropped for every recipient alike, the authority included.
func TestAnAckToEveryoneReachesNobody(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true, DropAcks: true})
	r.send(t, "scout", domain.BroadcastAgentID, domain.MsgStatusUpdate, "On it.")
	r.dispatch()
	for _, a := range []domain.AgentID{"opus", "codex"} {
		d := deliveryOf(t, r.h, r.task.ID, a, "On it.")
		if d == nil || d.Status != domain.DeliveryAcknowledged {
			t.Errorf("%s: %+v", a, d)
		}
	}
	if n := len(r.opus.deliveries()) + len(r.codex.deliveries()); n != 0 || r.quiet() {
		t.Errorf("an acknowledgement to everyone was handed over: %d deliveries", n)
	}
}

// TestAnAckNeverHidesAnAnswer: what reads like thanks but answers a request
// is delivered and wakes the agent that asked, since it is waiting for it,
// and the request is closed on the board. A status update reporting work
// done, and one with a question, are not acknowledgements either.
func TestAnAckNeverHidesAnAnswer(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true, DropAcks: true})
	r.send(t, "scout", "codex", domain.MsgQuestion, "Is rev 4 the two-heap design?")
	r.codex.finish()
	r.send(t, "codex", "scout", domain.MsgAnswer, "Got it, thanks.")
	m := recorded(t, r.h, r.task.ID, "Got it, thanks.")
	if m.Metadata[domain.MetaAck] != "" {
		t.Errorf("an answer that closes a request was marked as an acknowledgement")
	}
	got := r.scout.deliveries()
	if len(got) != 1 || !strings.Contains(got[0].Content, "Got it, thanks.") {
		t.Fatalf("the answer must wake scout: %+v", got)
	}
	if d := deliveryOf(t, r.h, r.task.ID, "scout", "Got it, thanks."); d == nil || d.Mode != domain.DeliveryWake {
		t.Errorf("the answer is queued to wake: %+v", d)
	}
	if strings.Contains(got[0].Metadata[ports.TeamMetadataKey], "waiting on codex") {
		t.Errorf("the request stays open on the board:\n%s", got[0].Metadata[ports.TeamMetadataKey])
	}

	r.send(t, "codex", "opus", domain.MsgStatusUpdate, "Ok, done.")
	r.send(t, "codex", "opus", domain.MsgInformation, "Thanks, is the cookie set on login?")
	for _, text := range []string{"Ok, done.", "is the cookie set on login?"} {
		if m := recorded(t, r.h, r.task.ID, text); m.Metadata[domain.MetaAck] != "" {
			t.Errorf("%q was marked as an acknowledgement", text)
		}
		if d := deliveryOf(t, r.h, r.task.ID, "opus", text); d == nil || d.Status != domain.DeliveryQueued {
			t.Errorf("%q must wait for opus: %+v", text, d)
		}
	}
}

// TestDropAcksOffMakesPassive: with communication.dropAcks off an
// acknowledgement is marked as one and queued passive, and rides along
// with its recipient's next turn under FYI, as passive deliveries made
// every acknowledgement before.
func TestDropAcksOffMakesPassive(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true})
	r.send(t, "scout", "codex", domain.MsgInformation, "Thanks, got it.")
	r.dispatch()
	if m := recorded(t, r.h, r.task.ID, "Thanks, got it."); m.Metadata[domain.MetaAck] != "true" {
		t.Errorf("the acknowledgement is marked as one: %v", m.Metadata)
	}
	d := deliveryOf(t, r.h, r.task.ID, "codex", "Thanks, got it.")
	if d == nil || d.Status != domain.DeliveryQueued || d.Mode != domain.DeliveryPassive {
		t.Fatalf("its delivery is queued passive: %+v", d)
	}
	if len(r.codex.deliveries()) != 0 || r.h.orch.Backlog(r.task.ID)["codex"] != 1 {
		t.Fatalf("it waits for codex's next turn: %d deliveries, backlog %v", len(r.codex.deliveries()),
			r.h.orch.Backlog(r.task.ID))
	}
	r.send(t, "opus", "codex", domain.MsgQuestion, "Which revision has the two-heap design?")
	got := r.codex.deliveries()
	if len(got) != 1 || !fyiAfter(got[0].Content, "two-heap design", "Thanks, got it.") {
		t.Fatalf("the acknowledgement rides along under FYI: %+v", got)
	}
}

// TestAcksWithTheSwitchesOff: with passive deliveries off, a dropped
// acknowledgement is still dropped; with both switches off it wakes its
// recipient and is recorded unmarked, as before either existed.
func TestAcksWithTheSwitchesOff(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{DropAcks: true})
	r.send(t, "scout", "codex", domain.MsgInformation, "Thanks, got it.")
	if d := deliveryOf(t, r.h, r.task.ID, "codex", "Thanks, got it."); d == nil || d.Status != domain.DeliveryAcknowledged ||
		len(r.codex.deliveries()) != 0 {
		t.Errorf("dropped with passive deliveries off: %+v, %d deliveries", d, len(r.codex.deliveries()))
	}
	// What is not an acknowledgement wakes, as every message does with
	// passive deliveries off.
	r.send(t, "scout", "codex", domain.MsgInformation, "The heap moved to heap.go.")
	if d := deliveryOf(t, r.h, r.task.ID, "codex", "heap.go"); d == nil || d.Mode != domain.DeliveryWake ||
		len(r.codex.deliveries()) != 1 {
		t.Errorf("a note wakes codex with passive deliveries off: %+v, %d deliveries", d, len(r.codex.deliveries()))
	}

	r = newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{})
	r.send(t, "scout", "codex", domain.MsgInformation, "Thanks, got it.")
	if m := recorded(t, r.h, r.task.ID, "Thanks, got it."); m.Metadata[domain.MetaAck] != "" {
		t.Errorf("marked with both switches off: %v", m.Metadata)
	}
	if d := deliveryOf(t, r.h, r.task.ID, "codex", "Thanks, got it."); d == nil || d.Mode != domain.DeliveryWake ||
		len(r.codex.deliveries()) != 1 {
		t.Errorf("with both switches off it wakes codex: %+v, %d deliveries", d, len(r.codex.deliveries()))
	}
}

// TestAckMaxBytesIsTheSetting: an acknowledgement longer than
// communication.ackMaxBytes is delivered.
func TestAckMaxBytesIsTheSetting(t *testing.T) {
	r := newPassiveRig(t, domain.RoleImplementer, orchestrator.Communication{Passive: true, DropAcks: true, AckMaxBytes: 10})
	r.send(t, "scout", "codex", domain.MsgInformation, "Thanks, got it.")
	r.send(t, "scout", "codex", domain.MsgInformation, "Noted.")
	if d := deliveryOf(t, r.h, r.task.ID, "codex", "Thanks, got it."); d == nil || d.Status != domain.DeliveryQueued {
		t.Errorf("15 bytes over a bound of 10 must be delivered: %+v", d)
	}
	if d := deliveryOf(t, r.h, r.task.ID, "codex", "Noted."); d == nil || d.Status != domain.DeliveryAcknowledged {
		t.Errorf("6 bytes within a bound of 10 is dropped: %+v", d)
	}
}
