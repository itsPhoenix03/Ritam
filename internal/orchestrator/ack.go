package orchestrator

import (
	"context"
	"fmt"

	"ritam/internal/domain"
)

// Pure acknowledgements.
//
// "Thanks, got it." asks nothing and tells its recipient nothing it can act
// on, yet delivered it costs a turn, or its bytes in the next one. With
// Communication.DropAcks on, such a message (domain.IsPureAck) is recorded
// as any other, marked domain.MetaAck, and its deliveries are queued
// already acknowledged: no inbox is handed one, so it wakes nobody, waits
// for nobody's next turn and shows on no board as unread. With DropAcks
// off and Passive on it is marked too, and its deliveries are passive, as
// passive deliveries made every acknowledgement before.
//
// Nothing the ledger needs is ever taken for one: a message that closes a
// request answers someone who is waiting, so it is delivered as before.
// The ledger is read from the history, where an acknowledgement is
// recorded like any message, so what it closes and opens is the same
// whether or not anyone is handed it.

// deliveryDropped is the mode deliveryModes gives a pure acknowledgement's
// deliveries when they are dropped. It is never stored: MessageBus.record
// queues such a delivery passive and already acknowledged, and deliver
// hands it to no inbox.
const deliveryDropped domain.DeliveryMode = "dropped"

// ackMode reports whether m, about to be recorded, is a pure
// acknowledgement, and if so marks it and returns the mode of each of its
// deliveries: dropped with DropAcks on, passive otherwise. ledger is the
// task's ledger with m in it.
func (o *Orchestrator) ackMode(m *domain.Message, ledger []domain.Request) (domain.DeliveryMode, bool) {
	if !domain.IsPureAck(m, closesAny(ledger, m), o.comm.AckMaxBytes) {
		return "", false
	}
	if m.Metadata == nil {
		m.Metadata = map[string]string{}
	}
	m.Metadata[domain.MetaAck] = "true"
	if o.comm.DropAcks {
		return deliveryDropped, true
	}
	return domain.DeliveryPassive, true
}

// closesAny reports whether the ledger takes m as the answer to any
// request, whoever asked it.
func closesAny(ledger []domain.Request, m *domain.Message) bool {
	for _, r := range ledger {
		if r.Answer != nil && r.Answer.ID == m.ID {
			return true
		}
	}
	return false
}

// dropAck tells the timeline that to was sent m, a pure acknowledgement,
// and was not handed it.
func (b *MessageBus) dropAck(ctx context.Context, t *domain.Task, m *domain.Message, to domain.AgentID) {
	b.events.emit(ctx, domain.EvtAgentMessageReceived, t.ID, to,
		fmt.Sprintf("%s was sent %s from %s: an acknowledgement, recorded, not delivered", to, m.Type, m.FromAgent),
		map[string]string{"messageId": string(m.ID), "invoked": "false", domain.MetaAck: "true"})
}
