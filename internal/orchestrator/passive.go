package orchestrator

import (
	"context"
	"slices"
	"sort"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Passive deliveries.
//
// A turn is a CLI call of a minute or more, and its prompt stays in the
// agent's session for good, so waking an agent for a message that asks
// nothing of it -- a status update, the copy of a broadcast, a note it can
// read whenever it next works -- costs a turn for nothing. With
// Communication.Passive on, such a message is queued as passive
// (domain.DeliveryModeFor): it does not start its recipient's turn, but
// rides along with the next one, after what woke it, under FYI.
//
// Nothing passive may be left behind, and no task may stand still because
// of one:
//
//   - The quiescence rule. When the task is quiet -- no turn running, none
//     about to be retried, none whose output is still being read, and no
//     delivery that wakes its agent waiting anywhere -- one turn is
//     started for what is passive: for the authority when some waits for
//     it, otherwise for the agent whose passive delivery has waited
//     longest. The run loop applies it on every dispatch tick, and before
//     the idle timer pauses the task.
//   - Ageing. A passive delivery that has waited longer than MaxPassiveAge
//     wakes its agent like any other.
//
// An observer is never woken: what it is sent waits for a quiet task, and
// never ages into waking it. Its turns are always the quiescence rule's.

// defaultMaxPassiveAge is how long a passive delivery waits at most when
// Communication.MaxPassiveAge is not set.
const defaultMaxPassiveAge = 10 * time.Minute

// maxPassiveAge is how long a passive delivery may wait before it wakes its
// agent.
func (o *Orchestrator) maxPassiveAge() time.Duration {
	if o.comm.MaxPassiveAge > 0 {
		return o.comm.MaxPassiveAge
	}
	return defaultMaxPassiveAge
}

// markPassive marks m, as it waits in an inbox, passive or not
// (ports.FYIMetadataKey).
func markPassive(m *domain.Message, passive bool) {
	if !passive {
		delete(m.Metadata, ports.FYIMetadataKey)
		return
	}
	if m.Metadata == nil {
		m.Metadata = map[string]string{}
	}
	m.Metadata[ports.FYIMetadataKey] = "true"
}

// isPassive reports whether m waits in an inbox as passive.
func isPassive(m *domain.Message) bool { return m.Metadata[ports.FYIMetadataKey] != "" }

// passiveLast orders msgs for a turn: those that woke the agent first, then
// the passive ones, each in the order they came.
func passiveLast(msgs []*domain.Message) []*domain.Message {
	out := make([]*domain.Message, 0, len(msgs))
	for _, m := range msgs {
		if !isPassive(m) {
			out = append(out, m)
		}
	}
	for _, m := range msgs {
		if isPassive(m) {
			out = append(out, m)
		}
	}
	return out
}

// attachPassive marks a delivery whose prompt says how to read messages
// under FYI (ports.PassiveMetadataKey), when there can be any.
func (o *Orchestrator) attachPassive(m *domain.Message) {
	if !o.comm.Passive {
		delete(m.Metadata, ports.PassiveMetadataKey)
		return
	}
	if m.Metadata == nil {
		m.Metadata = map[string]string{}
	}
	m.Metadata[ports.PassiveMetadataKey] = "on"
}

// deliveryModes is the bus's Modes hook: whether m's delivery to each of to
// wakes its recipient or waits for its next turn. The ledger is read with m
// in it, so that an answer is known to close the request it answers. With
// passive deliveries off, or the history unreadable, every delivery wakes:
// a mode that cannot be decided must not leave a message waiting.
//
// A pure acknowledgement is decided first, for every recipient alike
// (ack.go): it is marked as one, and its deliveries are dropped, or
// passive with DropAcks off.
func (o *Orchestrator) deliveryModes(ctx context.Context, t *domain.Task, m *domain.Message, to []domain.AgentID) map[domain.AgentID]domain.DeliveryMode {
	if !o.comm.Passive && !o.comm.DropAcks {
		return nil
	}
	history, err := o.storage.Messages.ListByTask(ctx, t.ID)
	if err != nil {
		o.log.Warn("read the history for delivery modes", "taskId", string(t.ID), "messageId", string(m.ID), "error", err)
		return nil
	}
	ledger := domain.BuildLedger(append(history, m))
	modes := make(map[domain.AgentID]domain.DeliveryMode, len(to))
	if mode, ack := o.ackMode(m, ledger); ack {
		for _, a := range to {
			modes[a] = mode
		}
		return modes
	}
	if !o.comm.Passive {
		return nil
	}
	for _, a := range to {
		modes[a] = domain.DeliveryModeFor(m, a, ledger, o.roleOn(t, a))
	}
	return modes
}

// roleOn is the role agent plays on t, as delivery modes read it: the
// task's authority is the authority, whatever role it was given.
func (o *Orchestrator) roleOn(t *domain.Task, agent domain.AgentID) domain.AgentRole {
	if t.AuthorityAgent == agent {
		return domain.RoleAuthority
	}
	return o.Authority.RoleOf(t, agent)
}

// wakeOnes are those of msgs, waiting for agent, that start its turn: each
// queued to wake it, and each passive one that has waited longer than
// maxPassiveAge, unless agent is an observer, which is never woken.
func (o *Orchestrator) wakeOnes(t *domain.Task, agent domain.AgentID, msgs []*domain.Message) []*domain.Message {
	now := time.Now()
	ages := o.roleOn(t, agent) != domain.RoleObserver
	var out []*domain.Message
	for _, m := range msgs {
		if !isPassive(m) || ages && now.Sub(m.Timestamp) > o.maxPassiveAge() {
			out = append(out, m)
		}
	}
	return out
}

// flushPassiveIfQuiet is the quiescence rule: when the task is quiet, it
// starts one turn for what waits as passive, and reports whether it did.
// Quiet means no turn is running or about to be retried, no turn that
// ended has output still on its way, and nothing waits that wakes its
// agent, held or not. That agent's turn comes first, and may change what
// the others are sent.
//
// idle says the idle timer ran out: nothing has come from any agent for
// that long, so output a turn still seemed to owe is not waited for. A
// usage report that never came must not keep what is passive from being
// seen before the task is paused.
//
// The turn goes to the authority when something passive waits for it,
// since what it does next may set the others work; otherwise to the agent
// whose passive delivery has waited longest. An agent that cannot take a
// turn now (dropped, or kept out of a closing task) is passed over for the
// next.
func (o *Orchestrator) flushPassiveIfQuiet(ctx context.Context, id domain.TaskID, idle bool) bool {
	ib := o.inbox(id)
	if ib == nil {
		return false
	}
	t, err := o.Tasks.Get(ctx, id)
	if err != nil || t.State.IsTerminal() || t.State == domain.TaskPaused {
		return false
	}
	if o.busy(id, t) || !idle && ib.outputDue() {
		return false
	}
	candidates := o.quietTurns(t, ib)
	if len(candidates) == 0 {
		return false
	}
	ledger, err := o.ledger(ctx, id)
	if err != nil {
		return false
	}
	for _, agent := range candidates {
		if o.flushTurn(ctx, t, ledger, ib, agent, true) {
			return true
		}
	}
	return false
}

// quietTurns lists the agents the quiescence rule may start a turn for, in
// the order it tries them: the authority first, then by how long their
// oldest passive delivery has waited, then by id. It lists none while a
// delivery that wakes its agent waits anywhere.
func (o *Orchestrator) quietTurns(t *domain.Task, ib *taskInbox) []domain.AgentID {
	ib.mu.Lock()
	waiting := make(map[domain.AgentID][]*domain.Message, len(ib.pending))
	for a, msgs := range ib.pending {
		if len(msgs) > 0 {
			waiting[a] = slices.Clone(msgs)
		}
	}
	ib.mu.Unlock()

	type queued struct {
		agent domain.AgentID
		since time.Time
	}
	order := make([]queued, 0, len(waiting))
	for a, msgs := range waiting {
		if len(o.wakeOnes(t, a, msgs)) > 0 {
			return nil
		}
		since := msgs[0].Timestamp
		for _, m := range msgs[1:] {
			if m.Timestamp.Before(since) {
				since = m.Timestamp
			}
		}
		order = append(order, queued{a, since})
	}
	sort.Slice(order, func(i, j int) bool {
		if ai, aj := order[i].agent == t.AuthorityAgent, order[j].agent == t.AuthorityAgent; ai != aj {
			return ai
		}
		if !order[i].since.Equal(order[j].since) {
			return order[i].since.Before(order[j].since)
		}
		return order[i].agent < order[j].agent
	})
	out := make([]domain.AgentID, len(order))
	for i, q := range order {
		out[i] = q.agent
	}
	return out
}

// outputDue reports whether a turn handed over may still have output on
// its way: one not yet seen to end, or one that ended and whose usage
// report, which an adapter sends after the turn's messages, is not in.
func (ib *taskInbox) outputDue() bool {
	ib.tmu.Lock()
	defer ib.tmu.Unlock()
	for _, q := range ib.open {
		if len(q) > 0 {
			return true
		}
	}
	for _, rec := range ib.last {
		if rec.pending {
			return true
		}
	}
	return false
}
