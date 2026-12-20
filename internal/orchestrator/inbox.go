package orchestrator

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Delivery: each agent's inbox.
//
// An agent CLI takes a turn per delivery, a minute or more each. Handing it
// every message the moment it was routed meant a busy agent built up a queue
// of stale turns: in a real run codex received 64 messages, took 16 turns,
// and was 48 messages behind at the end. It spent its turns answering
// messages ten minutes old, posted revisions that had already been
// superseded, and never reached the human's question at all.
//
// So messages for a running task wait in the recipient's inbox, and the
// inbox is handed over when the agent is free:
//
//   - Combined. Everything waiting goes over in one turn (for adapters that
//     read a prompt; see ports.BatchCapable), so the agent answers with all
//     of it in view and the human's messages first.
//   - Held while the agent waits on a co-worker. An agent that asked another
//     for something, while that agent is still working on it, is not woken
//     by the chatter in between: its messages wait for the answers, so it
//     acts on them together and on the same footing as everyone else. The
//     human's messages and requests addressed to the agent always go
//     through, and a hold never outlasts maxHold.
//   - Passive when they ask nothing (passive.go). A message that needs
//     nothing from its recipient does not start its turn: it rides along
//     with the next one, under FYI, and a turn is started for it alone only
//     when the task would otherwise stand still or it has waited too long.
//   - With the team in view. Every delivery carries a status board: who is
//     working, how much each has unread, who is waiting on whom. Every agent
//     can read it; only the authority may act on it.
//   - Durable. A message waiting in an inbox is a queued delivery in the
//     store, written with the message. Handed over, it is sent in a turn;
//     when that turn ends well it is acknowledged, and when the turn is
//     killed or fails it goes back to the queue. A run starts by refilling
//     the inboxes from the queue, so a pause, a crash or a restart loses
//     nothing that was stored. A retried turn re-sends its own batch, which
//     stays with the retry and is not queued a second time beside it.

// maxHold bounds how long an agent's messages wait for the answers it needs.
var maxHold = 4 * time.Minute

// dispatchInterval is how often a running task's inboxes are checked for an
// agent that has become free.
var dispatchInterval = 250 * time.Millisecond

// taskInbox holds one running task's undelivered messages.
type taskInbox struct {
	mu        sync.Mutex
	pending   map[domain.AgentID][]*domain.Message
	heldSince map[domain.AgentID]time.Time
	flushing  map[domain.AgentID]bool
	// seen marks messages handed to an agent before, in a turn that never
	// finished: the agent may have read them.
	seen map[domain.MessageID]bool
	// replying is when each sender whose reply is still being read sent
	// its first message (batch.go).
	replying map[domain.AgentID]time.Time

	// tmu guards the turns: each agent's turns handed over and not yet
	// ended (oldest first), its last ended one, and whether it has reported
	// usage in this run.
	tmu          sync.Mutex
	open         map[domain.AgentID][]*turnRec
	last         map[domain.AgentID]*turnRec
	reportsUsage map[domain.AgentID]bool
	// boards is the team board each agent is known to hold, and
	// boardTurn the turn whose board it is reading (board.go); tmu guards
	// both, as a turn's end decides what was read.
	boards    map[domain.AgentID]*boardMemory
	boardTurn map[domain.AgentID]*turnRec
	// knowledge is the knowledge each agent's session is known to hold,
	// and knowledgeTurn the turn whose knowledge it is reading
	// (knowledge.go); tmu guards both, as boards. Each is made when first
	// written.
	knowledge     map[domain.AgentID]knowledgeMemory
	knowledgeTurn map[domain.AgentID]*turnRec
}

func newTaskInbox() *taskInbox {
	return &taskInbox{
		pending:      map[domain.AgentID][]*domain.Message{},
		heldSince:    map[domain.AgentID]time.Time{},
		flushing:     map[domain.AgentID]bool{},
		seen:         map[domain.MessageID]bool{},
		replying:     map[domain.AgentID]time.Time{},
		open:         map[domain.AgentID][]*turnRec{},
		last:         map[domain.AgentID]*turnRec{},
		reportsUsage: map[domain.AgentID]bool{},
		boards:       map[domain.AgentID]*boardMemory{},
		boardTurn:    map[domain.AgentID]*turnRec{},
	}
}

// add puts m in agent's inbox unless it is there already.
func (ib *taskInbox) add(agent domain.AgentID, m *domain.Message) {
	ib.mu.Lock()
	defer ib.mu.Unlock()
	for _, p := range ib.pending[agent] {
		if p.ID == m.ID {
			return
		}
	}
	ib.pending[agent] = append(ib.pending[agent], m)
}

// unread reports how many messages wait for agent.
func (ib *taskInbox) unread(agent domain.AgentID) int {
	ib.mu.Lock()
	defer ib.mu.Unlock()
	return len(ib.pending[agent])
}

// openInbox starts holding messages for a task about to run.
func (o *Orchestrator) openInbox(id domain.TaskID) {
	o.mu.Lock()
	o.inboxes[id] = newTaskInbox()
	o.mu.Unlock()
}

// closeInbox stops holding messages for a task whose run has ended. It only
// releases memory: what was undelivered is queued in the store, and the next
// run hands it over. It used to be dropped here, so a reply that reached a
// busy agent was lost to a pause, and the agent told to carry on without it.
// A task that has ended needs none of it any more.
func (o *Orchestrator) closeInbox(id domain.TaskID) {
	o.mu.Lock()
	delete(o.inboxes, id)
	o.mu.Unlock()
	if t, err := o.Tasks.Get(context.Background(), id); err == nil && t.State.IsTerminal() {
		o.clearDeliveries(context.Background(), id)
	}
}

// durable reports whether the store keeps deliveries (see MessageBus.Holds).
func (o *Orchestrator) durable() bool { return o.storage.Deliveries != nil }

// clearDeliveries forgets what still waits for a task that has ended: it
// will never be handed over, and the table would otherwise grow with every
// finished task. What was acknowledged stays as the record of what each
// agent was given.
func (o *Orchestrator) clearDeliveries(ctx context.Context, id domain.TaskID) {
	if !o.durable() {
		return
	}
	if err := o.storage.Deliveries.Clear(ctx, id); err != nil {
		o.log.Warn("clear the deliveries of a finished task", "taskId", string(id), "error", err)
	}
}

// deferredKey marks a context whose routes are recorded and queued for the
// task's next run rather than handed to an inbox (deliverOrQueue).
type deferredKey struct{}

func deferToNextRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, deferredKey{}, true)
}

func deferred(ctx context.Context) bool {
	b, _ := ctx.Value(deferredKey{}).(bool)
	return b
}

// holds is the bus's Holds hook: a message waits in an inbox, durably, when
// the task's run is up or it is queued for the next one.
func (o *Orchestrator) holds(ctx context.Context, t *domain.Task, _ domain.AgentID) bool {
	return deferred(ctx) || o.inbox(t.ID) != nil
}

// queuedRows reads what is queued for a task, first giving back to the queue
// what a turn of an earlier process carried and never finished: that process
// stopped mid-turn, so the turn is as good as killed.
func (o *Orchestrator) queuedRows(ctx context.Context, id domain.TaskID) []*domain.Delivery {
	if !o.durable() {
		return nil
	}
	rows, err := o.storage.Deliveries.ListByTask(ctx, id)
	if err != nil {
		o.log.Warn("read the queued deliveries", "taskId", string(id), "error", err)
		return nil
	}
	var queued []*domain.Delivery
	interrupted := map[domain.TurnID]bool{}
	for _, d := range rows {
		if d.Status == domain.DeliverySent {
			if !interrupted[d.TurnID] {
				interrupted[d.TurnID] = true
				if err := o.storage.Deliveries.SettleTurn(ctx, d.TurnID, domain.DeliveryQueued); err != nil {
					o.log.Warn("requeue an interrupted turn", "taskId", string(id), "error", err)
				}
			}
			d.Status = domain.DeliveryQueued
		}
		if d.Status == domain.DeliveryQueued {
			queued = append(queued, d)
		}
	}
	return queued
}

// humanQueued reports whether a message of the human's waits for the task's
// next run.
func (o *Orchestrator) humanQueued(ctx context.Context, id domain.TaskID) bool {
	for _, d := range o.queuedRows(ctx, id) {
		if m, err := o.storage.Messages.Get(ctx, d.MessageID); err == nil && m.FromAgent == domain.HumanAgentID {
			return true
		}
	}
	return false
}

// refillInbox puts what is queued (rows, from queuedRows) in the inboxes of
// the run that is starting: what waited in an inbox when the last run ended,
// the human's messages sent while no run was alive, and what was in a turn
// that never finished, which the agent may have seen. It reports whether any
// of it is from the human.
func (o *Orchestrator) refillInbox(ctx context.Context, t *domain.Task, rows []*domain.Delivery) (fromHuman bool) {
	ib := o.inbox(t.ID)
	if ib == nil {
		return false
	}
	for _, d := range rows {
		if t.IsDropped(d.Recipient) {
			o.discardInbox(t.ID, d.Recipient)
			continue
		}
		m, err := o.storage.Messages.Get(ctx, d.MessageID)
		if err != nil {
			o.log.Warn("refill an inbox", "taskId", string(t.ID), "messageId", string(d.MessageID), "error", err)
			continue
		}
		// As the bus hands it over: addressed to this recipient, with the
		// context it would have been given.
		m.ToAgent = d.Recipient
		if o.Bus.Enrich != nil {
			o.Bus.Enrich(ctx, t, m)
		}
		// Passive as it was queued, unless passive deliveries have been
		// switched off since: then everything wakes, as before them.
		markPassive(m, o.comm.Passive && d.Mode == domain.DeliveryPassive)
		if m.FromAgent == domain.HumanAgentID {
			fromHuman = true
		}
		if d.TurnID != "" {
			ib.mu.Lock()
			ib.seen[m.ID] = true
			ib.mu.Unlock()
		}
		ib.add(d.Recipient, m)
	}
	return fromHuman
}

func (o *Orchestrator) inbox(id domain.TaskID) *taskInbox {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.inboxes[id]
}

// Backlog reports how many messages wait in each agent's inbox for a running
// task.
func (o *Orchestrator) Backlog(id domain.TaskID) map[domain.AgentID]int {
	ib := o.inbox(id)
	if ib == nil {
		return nil
	}
	ib.mu.Lock()
	defer ib.mu.Unlock()
	out := map[domain.AgentID]int{}
	for a, msgs := range ib.pending {
		if len(msgs) > 0 {
			out[a] = len(msgs)
		}
	}
	return out
}

// discardInbox throws away what waits for agent: it was dropped from the
// task and will never be handed it.
func (o *Orchestrator) discardInbox(id domain.TaskID, agent domain.AgentID) {
	if o.durable() {
		if err := o.storage.Deliveries.Discard(context.Background(), id, agent); err != nil {
			o.log.Warn("discard a dropped agent's deliveries", "taskId", string(id), "agentId", string(agent), "error", err)
		}
	}
	ib := o.inbox(id)
	if ib == nil {
		return
	}
	ib.mu.Lock()
	delete(ib.pending, agent)
	delete(ib.heldSince, agent)
	ib.mu.Unlock()
}

// handoff is the bus's Handoff hook: it puts a message for a running task in
// the recipient's inbox and tries to hand the inbox over at once.
//
// A message routed for the next run (deferred) is already queued in the
// store, where that run finds it; it is not put in an inbox that may belong
// to a run still starting.
func (o *Orchestrator) handoff(ctx context.Context, t *domain.Task, m *domain.Message) bool {
	if deferred(ctx) {
		return true
	}
	ib := o.inbox(t.ID)
	if ib == nil {
		return false
	}
	ib.add(m.ToAgent, m)
	o.dispatch(ctx, t.ID)
	return true
}

// dispatch hands over every inbox whose agent is free and not held. Agents
// waiting on nobody go first, so that an agent another is waiting on is seen
// working before the waiting one is considered.
func (o *Orchestrator) dispatch(ctx context.Context, id domain.TaskID) {
	ib := o.inbox(id)
	if ib == nil {
		return
	}
	o.closeIdleTurns(ctx, id, ib)
	ib.mu.Lock()
	var agents []domain.AgentID
	for a, msgs := range ib.pending {
		if len(msgs) > 0 {
			agents = append(agents, a)
		}
	}
	ib.mu.Unlock()
	if len(agents) == 0 {
		return
	}
	t, err := o.Tasks.Get(ctx, id)
	if err != nil {
		return
	}
	ledger, err := o.ledger(ctx, id)
	if err != nil {
		return
	}
	sort.Slice(agents, func(i, j int) bool {
		wi, wj := len(waitsOn(ledger, t, agents[i])) > 0, len(waitsOn(ledger, t, agents[j])) > 0
		if wi != wj {
			return !wi
		}
		return agents[i] < agents[j]
	})
	for _, a := range agents {
		o.flush(ctx, t, ledger, ib, a)
	}
}

// flush hands agent its inbox if it is free, something in it wakes the
// agent, and that is not held.
func (o *Orchestrator) flush(ctx context.Context, t *domain.Task, ledger []domain.Request, ib *taskInbox, agent domain.AgentID) {
	o.flushTurn(ctx, t, ledger, ib, agent, false)
}

// flushTurn is flush. quiet asks for the quiescence rule's turn
// (passive.go): when nothing in the inbox wakes the agent, its passive
// deliveries are handed over as a turn of their own instead of waiting. It
// reports whether a turn was handed over.
func (o *Orchestrator) flushTurn(ctx context.Context, t *domain.Task, ledger []domain.Request, ib *taskInbox, agent domain.AgentID, quiet bool) bool {
	if t.IsDropped(agent) {
		// Taken off the task: what waits for it is never delivered.
		o.discardInbox(t.ID, agent)
		return false
	}
	ad, ok := o.Agents.AdapterFor(t.ID, agent)
	// An agent waiting to have a failed turn sent again takes nothing else
	// first: the retry is its next turn, after the backoff, and a turn handed
	// over meanwhile would run against the server that just failed.
	if !ok || ad.Status() == domain.AgentStateWorking || o.isRetrying(t.ID, agent) {
		return false
	}
	// With the decision accepted and only the human's questions left, only
	// the agents that owe the human a reply take another turn.
	if t.Closing && !owesHuman(ledger, agent) {
		return false
	}
	ib.mu.Lock()
	if ib.flushing[agent] || len(ib.pending[agent]) == 0 {
		ib.mu.Unlock()
		return false
	}
	waiting := append([]*domain.Message(nil), ib.pending[agent]...)
	since := ib.heldSince[agent]
	ib.flushing[agent] = true
	ib.mu.Unlock()
	defer func() {
		ib.mu.Lock()
		ib.flushing[agent] = false
		ib.mu.Unlock()
	}()

	// Only what wakes the agent decides whether it takes a turn, and only
	// that is held: a passive delivery rides along with whatever turn comes.
	switch wake := o.wakeOnes(t, agent, waiting); {
	case len(wake) > 0:
		// A delivery that wakes the agent makes this the usual turn,
		// whoever asked for it.
		quiet = false
		if on := o.holdFor(t, ledger, agent, wake, since); len(on) > 0 {
			ib.mu.Lock()
			if ib.heldSince[agent].IsZero() {
				ib.heldSince[agent] = time.Now()
				ib.mu.Unlock()
				o.Events.emit(ctx, domain.EvtDeliveryHeld, t.ID, agent,
					fmt.Sprintf("%s's %d message(s) wait until %s answer%s", agent, len(waiting),
						listAgents(on), plural(len(on) == 1, "s", "")),
					map[string]string{"waitingOn": listAgents(on)})
			} else {
				ib.mu.Unlock()
			}
			return false
		}
	case !quiet:
		// Only passive deliveries wait: they ride along with the agent's
		// next turn, or the quiescence rule starts one for them.
		return false
	}
	// The rest of a sender's reply, or more messages in the settle window,
	// are about to come: the turn waits for them, briefly (batch.go).
	if o.batchHeld(t, ib, agent, waiting, batchNow()) {
		return false
	}
	if !o.admitTurn(ctx, t.ID, agent) {
		return false // no money for the turn yet, or the task paused for it (turnbudget.go)
	}

	ib.mu.Lock()
	msgs := ib.pending[agent]
	delete(ib.pending, agent)
	delete(ib.heldSince, agent)
	ib.mu.Unlock()

	board := o.boardFor(t, ledger, ib, agent)
	o.deliverInbox(ctx, t, ad, agent, msgs, board, quiet)
	return true
}

// holdFor returns the co-workers agent's messages wait for, or nothing when
// they should be handed over now.
func (o *Orchestrator) holdFor(t *domain.Task, ledger []domain.Request, agent domain.AgentID, waiting []*domain.Message, since time.Time) []domain.AgentID {
	if !since.IsZero() && time.Since(since) >= maxHold {
		return nil
	}
	ids := map[domain.MessageID]bool{}
	for _, m := range waiting {
		// The human never waits. A notice is not the human and waits like any
		// other message: it says nothing the agent needs before the answers it
		// is waiting for, and it is read together with them.
		if m.FromAgent == domain.HumanAgentID {
			return nil
		}
		ids[m.ID] = true
	}
	for _, r := range ledger {
		if r.Open() && r.Message.ToAgent == agent && ids[r.Message.ID] {
			return nil // someone needs this agent: holding it could stall them
		}
	}
	var busy []domain.AgentID
	for _, y := range waitsOn(ledger, t, agent) {
		if ad, ok := o.Agents.AdapterFor(t.ID, y); ok && ad.Status() == domain.AgentStateWorking || o.isRetrying(t.ID, y) {
			busy = append(busy, y)
		}
	}
	// Only a co-worker still working -- or about to be tried again -- will
	// produce the answer; waiting on an idle one would wait for nothing (the
	// reminders deal with silence). The note that a co-worker is being
	// retried thus reaches the agent with the answer, in one turn.
	return busy
}

// owesHuman reports whether agent has a reply to the human outstanding.
func owesHuman(ledger []domain.Request, agent domain.AgentID) bool {
	for _, r := range ledger {
		if r.Open() && r.Message.FromAgent == domain.HumanAgentID && r.Message.ToAgent == agent {
			return true
		}
	}
	return false
}

// waitsOn lists the participants agent has an open request with.
func waitsOn(ledger []domain.Request, t *domain.Task, agent domain.AgentID) []domain.AgentID {
	seen := map[domain.AgentID]bool{}
	var out []domain.AgentID
	for _, r := range ledger {
		q := r.Message
		if !r.Open() || q.FromAgent != agent || q.ToAgent == domain.HumanAgentID || !t.HasParticipant(q.ToAgent) || seen[q.ToAgent] {
			continue
		}
		seen[q.ToAgent] = true
		out = append(out, q.ToAgent)
	}
	return out
}

// deliverInbox hands msgs to agent: as one combined turn when the adapter
// reads a prompt and there is more than one, otherwise one by one. Passive
// ones go last, under FYI. passive says the turn is the quiescence rule's,
// started for passive deliveries alone (domain.Turn.Passive). board is the
// team board each delivery carries (boardFor).
func (o *Orchestrator) deliverInbox(ctx context.Context, t *domain.Task, ad ports.AgentAdapter, agent domain.AgentID, msgs []*domain.Message, board sentBoard, passive bool) {
	msgs = passiveLast(msgs)
	batch := len(msgs) > 1
	if bc, ok := ad.(ports.BatchCapable); !ok || !bc.AcceptsBatches() {
		batch = false
	}
	var deliveries []*domain.Message
	var carries [][]domain.MessageID
	if batch {
		deliveries = []*domain.Message{combine(msgs)}
		carries = [][]domain.MessageID{messageIDs(msgs)}
	} else {
		deliveries = msgs
		for _, m := range msgs {
			carries = append(carries, []domain.MessageID{m.ID})
		}
	}
	ib := o.inbox(t.ID)
	for i, d := range deliveries {
		if board.full != "" {
			if d.Metadata == nil {
				d.Metadata = map[string]string{}
			}
			d.Metadata[ports.TeamMetadataKey] = board.full
			if board.changes != "" {
				d.Metadata[ports.TeamDeltaMetadataKey] = board.changes
			}
		}
		if ib != nil && ib.takeSeen(carries[i]) {
			// Handed over before in a turn that never finished: the agent
			// may have read it, and should not be puzzled to read it again.
			d.Content = redeliveryNote + "\n\n" + d.Content
		}
		// The knowledge it carries is worked out for the whole of the turn,
		// and for what the agent's session holds (knowledge.go).
		var know *knowledgeTurn
		if o.knowledgeAtHandOver() {
			carried := msgs
			if !batch {
				carried = msgs[i : i+1]
			}
			know = setKnowledge(d, o.knowledgeFor(ctx, t, ib, agent, carried))
		}
		// The turn's spending cap travels with the delivery, out of the agent's
		// sight (turnbudget.go).
		o.stampTurnBudget(t.ID, agent, d)
		// A send that fails leaves the messages queued in the store, for the
		// next run; they used to be lost with it.
		if err := o.sendTurnWith(ctx, t, agent, d, nil, carries[i], passive, board.next, know); err != nil {
			o.log.Error("deliver message", "taskId", string(t.ID), "agentId", string(agent), "error", err)
			o.Events.emit(ctx, domain.EvtAgentFailed, t.ID, agent, fmt.Sprintf("delivery to %s failed: %v", agent, err), nil)
			return
		}
	}
	for _, m := range msgs {
		details := map[string]string{"messageId": string(m.ID)}
		summary := fmt.Sprintf("%s received %s from %s", agent, m.Type, m.FromAgent)
		if batch {
			details["batch"] = fmt.Sprint(len(msgs))
			summary += fmt.Sprintf(" (one of %d in one turn)", len(msgs))
		}
		if isPassive(m) {
			details["mode"] = string(domain.DeliveryPassive)
			summary += " (FYI)"
		}
		o.Events.emit(ctx, domain.EvtAgentMessageReceived, t.ID, agent, summary, details)
	}
}

// combine lays several messages out as one delivery, oldest first, and the
// passive ones, which come last (passiveLast), under FYIHeading. The result
// is never recorded: each message is already in the history.
func combine(msgs []*domain.Message) *domain.Message {
	first, last := msgs[0], msgs[len(msgs)-1]
	env := &domain.Message{
		ID:        domain.MessageID("BATCH-" + string(last.ID)),
		TaskID:    first.TaskID,
		ToAgent:   first.ToAgent,
		FromAgent: first.FromAgent,
		Type:      domain.MsgInformation,
		Timestamp: last.Timestamp,
		Metadata:  map[string]string{ports.BatchMetadataKey: fmt.Sprint(len(msgs))},
	}
	var b strings.Builder
	var knowledge, referenced []string
	seenKnowledge, seenRef := map[string]bool{}, map[string]bool{}
	fyi := false
	for i, m := range msgs {
		if m.FromAgent != first.FromAgent {
			env.FromAgent = domain.BroadcastAgentID
		}
		if m.Type == domain.MsgTaskAssignment {
			env.Type = domain.MsgTaskAssignment
		}
		// A notice is the orchestrator's, never the human's. Tagged [HUMAN],
		// with "answer those first (to=human)" above it, a notice about an
		// agent's own unreadable reply had agents writing to the human about
		// their format mistakes.
		what, from := string(m.Type), string(m.FromAgent)
		cs, review := domain.ReviewRequestOf(m)
		switch {
		case review:
			// It asks for a reply, unlike a notice; its frame names the
			// change set the reply must name.
			what, from = string(m.Type)+" for "+cs.Short(), string(domain.OrchestratorID)
		case domain.FromOrchestrator(m):
			what, from = "NOTICE", string(domain.OrchestratorID)
		case m.FromAgent == domain.HumanAgentID:
			from = "[HUMAN] human"
			env.Metadata[ports.BatchHumanMetadataKey] = "true"
		}
		id := string(m.ID)
		if m.Metadata[ports.ShortIDsMetadataKey] != "" && m.ShortID != "" {
			id = m.ShortID
		}
		if isPassive(m) && !fyi {
			fyi = true
			b.WriteString(ports.FYIHeading + "\n")
		}
		fmt.Fprintf(&b, "=== %d of %d · %s from %s · %s · %s ===\n", i+1, len(msgs), what, from,
			m.Timestamp.Format("15:04:05"), id)
		if note := strings.TrimSpace(m.Metadata[ports.ThreadMetadataKey]); note != "" {
			fmt.Fprintf(&b, "(This is part of a question from the human: %s. If you can answer it, answer the human directly.)\n", note)
		}
		b.WriteString(ports.QuoteFraming(strings.TrimSpace(m.Content)))
		b.WriteString("\n\n")
		for k, v := range m.Metadata {
			switch k {
			case ports.RecapMetadataKey:
				if env.Metadata[k] == "" {
					env.Metadata[k] = v
				}
			case ports.FollowUpMetadataKey:
				env.Metadata[k] = v
			case "knowledge":
				if v != "" && !seenKnowledge[v] {
					seenKnowledge[v] = true
					knowledge = append(knowledge, v)
				}
			case ports.ShortIDsMetadataKey, ports.PassiveMetadataKey:
				env.Metadata[k] = v
			case ports.RefsMetadataKey:
				for line := range strings.SplitSeq(v, "\n") {
					if line != "" && !seenRef[line] {
						seenRef[line] = true
						referenced = append(referenced, line)
					}
				}
			}
		}
	}
	if len(knowledge) > 0 {
		env.Metadata["knowledge"] = strings.Join(knowledge, "\n")
	}
	if len(referenced) > 0 {
		env.Metadata[ports.RefsMetadataKey] = strings.Join(referenced, "\n")
	}
	env.Content = strings.TrimSpace(b.String())
	return env
}

// teamBoard describes every participant for the agent being delivered to: the
// roster (who each one is, what it may do, its state and spending), then
// unread messages and who waits on and owes whom.
func (o *Orchestrator) teamBoard(t *domain.Task, ledger []domain.Request, ib *taskInbox, self domain.AgentID) string {
	return o.boardOf(t, ledger, ib, self).text()
}

// boardLines are the board's lines under the roster: for each participant
// that has any, its unread messages and who it waits on and owes, then
// whom the human waits on.
func boardLines(t *domain.Task, ledger []domain.Request, ib *taskInbox, self domain.AgentID) []boardLine {
	now := time.Now()
	var out []boardLine
	for _, p := range t.Participants {
		var l boardParts
		if n := ib.unread(p); n > 0 && p != self {
			l.add(func(string) string { return fmt.Sprintf("%d unread", n) }, "")
		}
		for _, r := range ledger {
			q := r.Message
			if !r.Open() {
				continue
			}
			age := shortAge(now.Sub(q.Timestamp))
			if q.FromAgent == p && q.ToAgent != domain.BroadcastAgentID {
				l.add(func(age string) string { return fmt.Sprintf("waiting on %s (%s, %s)", q.ToAgent, q.Type, age) }, age)
			}
			if cs, ok := domain.ReviewRequestOf(q); ok && q.ToAgent == p {
				// Nobody replies to the orchestrator: what is owed is the
				// review.
				l.add(func(age string) string { return fmt.Sprintf("owes a review of %s (%s, %s)", cs.Short(), q.Type, age) }, age)
			} else if q.ToAgent == p {
				l.add(func(age string) string { return fmt.Sprintf("owes %s a reply (%s, %s)", q.FromAgent, q.Type, age) }, age)
			}
		}
		if len(l.shown) > 0 {
			out = append(out, l.line(string(p), " · "))
		}
	}
	var human boardParts
	for _, r := range ledger {
		if r.Open() && r.Message.FromAgent == domain.HumanAgentID {
			human.add(func(age string) string { return fmt.Sprintf("%s (%s)", r.Message.ToAgent, age) },
				shortAge(now.Sub(r.Message.Timestamp)))
		}
	}
	if len(human.shown) > 0 {
		l := human.line(string(domain.HumanAgentID), ", ")
		l.text, l.plain = "waiting on "+l.text, "waiting on "+l.plain
		out = append(out, l)
	}
	return out
}

func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
}

func listAgents(ids []domain.AgentID) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = string(id)
	}
	return strings.Join(s, " and ")
}

func plural(one bool, single, many string) string {
	if one {
		return single
	}
	return many
}

// redeliveryNote heads a delivery of messages an agent was handed before, in
// a turn that was cut off.
const redeliveryNote = "(Note from the orchestrator: delivered again -- you may have seen these before your last turn was cut off.)"

func messageIDs(msgs []*domain.Message) []domain.MessageID {
	ids := make([]domain.MessageID, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
	}
	return ids
}

// takeSeen reports whether any of ids may have been seen before, and forgets
// it: it is said once.
func (ib *taskInbox) takeSeen(ids []domain.MessageID) bool {
	ib.mu.Lock()
	defer ib.mu.Unlock()
	seen := false
	for _, id := range ids {
		if ib.seen[id] {
			seen = true
			delete(ib.seen, id)
		}
	}
	return seen
}

// ---------------------------------------------------------------------------
// Turns
// ---------------------------------------------------------------------------
//
// A turn is one hand-over to an adapter. Adapters say nothing of turns: an
// agent's outbound is its messages, then a failure if the turn failed, then
// its usage -- each turn's after the one before, since an adapter runs one
// at a time. So a usage report ends the oldest open turn, a failure ends it
// failed, and an agent seen idle has ended every turn it had. A turn seen to
// end before its usage was read keeps a place for it (pending): the report
// is still on its way, and so may be the turn's last messages. Only a turn
// whose agent reports usage keeps one, or every later report would be taken
// for the turn before. The adapter says so (ports.UsageReporter), so that
// is known from the agent's first turn of a run on: known only from its
// first report, that turn kept no place, and its late report ended the next
// turn, still running, and acknowledged what that turn carried.

// turnRec is one turn, from the hand-over until its outcome is known, and
// its record in the store (domain.Turn): written when the turn is handed
// over and again whenever its end, outcome or usage becomes known.
type turnRec struct {
	domain.Turn
	billed  bool
	pending bool
	// replied is set once a message of the agent's was taken from this
	// turn: it was answered, whatever happens to the rest of it.
	replied bool
	// routed is set once a message of this turn's was routed: one refused
	// does not set it.
	routed bool
	// refused is set once a refused message of this turn's has been counted
	// against the agent: a reply is one reply however many of its messages
	// were refused.
	refused atomic.Bool
	// expectUsage is set when the agent's adapter reports usage after each
	// turn: an end seen before the report keeps a place for it.
	expectUsage bool
	// delivered is what the turn was handed, as a retry of it sends it
	// again: without a retry's note, so a retry that fails too is sent once
	// more under one note, not two.
	delivered *domain.Message
	// board is what the agent holds of the team board once it has read
	// this turn's, remembered when the turn is seen to complete (board.go).
	board *boardMemory
	// knowledge is what the agent's session holds of the project
	// knowledge once it has read this turn's, remembered the same way
	// (knowledge.go).
	knowledge *knowledgeTurn
}

// turnReplied notes that agent's oldest open turn has produced a message,
// unless the turn before still waits for its usage report: an adapter sends
// a turn's messages before its usage, so the message is that turn's.
//
// It returns the turn the message is taken to come from: the one that waits
// for its usage report, else the one it marks; nil when there is none.
func (o *Orchestrator) turnReplied(id domain.TaskID, agent domain.AgentID) *turnRec {
	ib := o.inbox(id)
	if ib == nil {
		return nil
	}
	ib.tmu.Lock()
	defer ib.tmu.Unlock()
	if last := ib.last[agent]; last != nil && last.pending {
		last.replied = true
		return last // a late message of the turn already seen to end
	}
	if q := ib.open[agent]; len(q) > 0 {
		q[0].replied = true
		return q[0]
	}
	return nil
}

// turnRouted notes that a message of rec's was routed. A turn already
// recorded as ended, with no usage report to come that would record it
// again, is recorded again now: its reply kind changed.
func (o *Orchestrator) turnRouted(ctx context.Context, id domain.TaskID, rec *turnRec) {
	ib := o.inbox(id)
	if ib == nil || rec == nil {
		return
	}
	ib.tmu.Lock()
	defer ib.tmu.Unlock()
	if rec.routed {
		return
	}
	rec.routed = true
	if rec.EndedAt != nil && !rec.pending {
		o.saveTurn(ctx, rec, false)
	}
}

// replyKind is what rec's reply amounted to, from what is known of it so
// far. A refused reply is counted as malformed: the agent replied, nothing it
// said could be used, and the orchestrator gives up on an agent after the
// same number of either in a row.
func replyKind(rec *turnRec) domain.ReplyKind {
	switch {
	case rec.delivered == nil || rec.Outcome == domain.TurnRunning:
		// A record no hand-over made, or a turn not yet ended.
		return domain.ReplyUnknown
	case rec.routed:
		return domain.ReplyMessage
	case rec.replied:
		return domain.ReplyMalformed
	case rec.Outcome == domain.TurnFailed && rec.FailureKind == domain.FailureMalformed:
		return domain.ReplyMalformed
	case rec.Outcome == domain.TurnCompleted:
		return domain.ReplyNone
	}
	return domain.ReplyFailed
}

// firstRefusal reports whether rec, the turn a refused message came from,
// has had no refusal counted yet, and marks that it has. A message whose
// turn is unknown (nil) is counted every time: nothing tells it apart from
// the next turn's.
func firstRefusal(rec *turnRec) bool {
	return rec == nil || rec.refused.CompareAndSwap(false, true)
}

// saveTurn writes rec's record. A turn is only a record: failing to write
// it is logged and the work goes on.
func (o *Orchestrator) saveTurn(ctx context.Context, rec *turnRec, create bool) {
	if o.storage.Turns == nil {
		return
	}
	rec.ReplyKind = replyKind(rec)
	var err error
	if create {
		err = o.storage.Turns.Create(ctx, &rec.Turn)
	} else {
		err = o.storage.Turns.Update(ctx, &rec.Turn)
	}
	if err != nil {
		o.log.Warn("record a turn", "taskId", string(rec.TaskID), "turn", string(rec.ID), "error", err)
	}
}

// sendTurn hands d, which carries the stored messages ids, to agent as one
// turn, and records it. The deliveries are marked sent only once the adapter
// has taken it: a send that fails leaves them queued. orig is what a retry
// of this turn sends again: the message a retry retries, without its note;
// nil when that is d. passive marks the turn as the quiescence rule's.
// board is what the agent holds of the team board once it has read the
// turn's (boardFor); nil when the turn carries none to remember.
func (o *Orchestrator) sendTurn(ctx context.Context, t *domain.Task, agent domain.AgentID, d, orig *domain.Message, ids []domain.MessageID, passive bool, board *boardMemory) error {
	return o.sendTurnWith(ctx, t, agent, d, orig, ids, passive, board, nil)
}

// sendTurnWith is sendTurn, the turn also carrying know, what the agent's
// session holds of the project knowledge once it has read the turn's
// (knowledgeFor); nil when there is none to remember.
func (o *Orchestrator) sendTurnWith(ctx context.Context, t *domain.Task, agent domain.AgentID, d, orig *domain.Message, ids []domain.MessageID, passive bool, board *boardMemory, know *knowledgeTurn) error {
	// What is sent names the turn (ports.TurnIDMetadataKey), so the change
	// set the turn makes names it too. It is a copy: what a retry sends again
	// is d, and the retry is a turn of its own.
	send := func(turn domain.TurnID) error {
		m := *d
		m.Metadata = make(map[string]string, len(d.Metadata)+1)
		for k, v := range d.Metadata {
			m.Metadata[k] = v
		}
		// A turn id that came in on d is never passed on: only the turn this
		// send opens may be named.
		delete(m.Metadata, ports.TurnIDMetadataKey)
		if turn != "" {
			m.Metadata[ports.TurnIDMetadataKey] = string(turn)
		}
		if m.Type == domain.MsgTaskAssignment {
			return o.Agents.SendTask(ctx, t, m)
		}
		return o.Agents.Send(ctx, t, m)
	}
	ib := o.inbox(t.ID)
	if ib == nil {
		return send("")
	}
	expectUsage := false
	if ad, ok := o.Agents.AdapterFor(t.ID, agent); ok {
		if ur, ok := ad.(ports.UsageReporter); ok {
			expectUsage = ur.ReportsUsage()
		}
	}
	if orig == nil {
		orig = d
	}
	ib.tmu.Lock()
	defer ib.tmu.Unlock()
	rec := &turnRec{Turn: domain.Turn{ID: domain.NewTurnID(), TaskID: t.ID, AgentID: agent,
		Messages: append([]domain.MessageID(nil), ids...), StartedAt: time.Now(), Passive: passive},
		expectUsage: expectUsage, delivered: orig.Clone()}
	// Opened before the send, so a turn that ends at once still finds it;
	// tmu keeps its end waiting until it is recorded and marked sent.
	ib.open[agent] = append(ib.open[agent], rec)
	if err := send(rec.ID); err != nil {
		ib.open[agent] = ib.open[agent][:len(ib.open[agent])-1]
		return err
	}
	if o.comm.DeltaBoard {
		ib.handBoard(rec, board)
	}
	if o.comm.KnowledgeDedup {
		ib.handKnowledge(rec, know)
	}
	o.saveTurn(ctx, rec, true)
	if o.durable() && len(ids) > 0 {
		if err := o.storage.Deliveries.MarkSent(ctx, t.ID, agent, ids, rec.ID, rec.StartedAt); err != nil {
			o.log.Warn("mark deliveries sent", "taskId", string(t.ID), "agentId", string(agent), "error", err)
		}
	}
	return nil
}

// endTurn records how rec ended and settles what it carried. Called with
// ib.tmu held.
func (o *Orchestrator) endTurn(ctx context.Context, ib *taskInbox, rec *turnRec, outcome domain.TurnOutcome, kind domain.FailureKind) {
	now := time.Now()
	rec.EndedAt, rec.Outcome, rec.FailureKind = &now, outcome, kind
	rec.pending = !rec.billed && (rec.expectUsage || ib.reportsUsage[rec.AgentID])
	ib.last[rec.AgentID] = rec
	o.saveTurn(ctx, rec, false)
	o.settle(ctx, rec)
	ib.settleBoard(rec)
	ib.settleKnowledge(rec)
}

// settle moves what rec carried on by how it ended: acknowledged when it
// completed, back in the queue when it was killed or failed. A malformed
// reply is the exception: the agent took its turn on the batch and has it in
// its session; it is asked to reply again, not handed the batch again.
//
// A failed turn the policy retries goes back to the queue only until the
// retry is sent, which carries the same messages again (sendTurn marks them
// sent with it): the in-memory inbox never gets them back, so the batch is
// not delivered a second time beside its retry. If the run ends before the
// retry is sent, they are where the next run finds them.
func (o *Orchestrator) settle(ctx context.Context, rec *turnRec) {
	if !o.durable() || len(rec.Messages) == 0 {
		return
	}
	status := domain.DeliveryQueued
	if rec.Outcome == domain.TurnCompleted || (rec.Outcome == domain.TurnFailed && rec.FailureKind == domain.FailureMalformed) {
		status = domain.DeliveryAcknowledged
	}
	if err := o.storage.Deliveries.SettleTurn(ctx, rec.ID, status); err != nil {
		o.log.Warn("settle a turn's deliveries", "taskId", string(rec.TaskID), "turn", string(rec.ID), "error", err)
	}
}

// popOpen takes agent's oldest open turn, or nil. Called with ib.tmu held.
func (ib *taskInbox) popOpen(agent domain.AgentID) *turnRec {
	q := ib.open[agent]
	if len(q) == 0 {
		return nil
	}
	if len(q) == 1 {
		delete(ib.open, agent)
	} else {
		ib.open[agent] = q[1:]
	}
	return q[0]
}

// turnUsage takes one usage report of agent's -- billed to the task by the
// caller -- and bills it to a turn too: the turn that ended without its
// report, or else the oldest open turn, which it ends. Every report lands on
// some turn, so the turns of a task add up to what the task was billed: one
// no turn can take (none was handed over in this run) gets a record of its
// own, carrying no messages.
//
// A report that names a change set (ports.Usage.ChangeSet) links it to the
// turn that made it, and announces it (EvtChangeCaptured) once the turns are
// recorded.
func (o *Orchestrator) turnUsage(ctx context.Context, id domain.TaskID, agent domain.AgentID, u ports.Usage) {
	cs := o.reportedChangeSet(ctx, id, agent, u.ChangeSet)
	if cs != nil {
		// Deferred first, so they run last: after the turn is recorded and
		// tmu is released. The check starts after the capture is reported,
		// so its outcome never comes before it.
		defer o.checkChange(id, cs.ID)
		defer o.Events.emit(ctx, domain.EvtChangeCaptured, id, agent, cs.Summary(), cs.Details())
	}
	ib := o.inbox(id)
	if ib == nil {
		return
	}
	ib.tmu.Lock()
	defer ib.tmu.Unlock()
	ib.reportsUsage[agent] = true
	last := ib.last[agent]
	var took *turnRec
	switch rec := ib.popOpenUnlessPending(agent); {
	case rec != nil:
		addTurnUsage(rec, u)
		o.endTurn(ctx, ib, rec, domain.TurnCompleted, "")
		took = rec
	case last != nil:
		last.pending = false
		addTurnUsage(last, u)
		o.saveTurn(ctx, last, false)
		ib.settleBoard(last)
		ib.settleKnowledge(last)
		took = last
	default:
		now := time.Now()
		rec := &turnRec{Turn: domain.Turn{ID: domain.NewTurnID(), TaskID: id, AgentID: agent, StartedAt: now,
			EndedAt: &now, Outcome: domain.TurnCompleted}}
		addTurnUsage(rec, u)
		ib.last[agent] = rec
		o.saveTurn(ctx, rec, true)
		took = rec
	}
	if cs != nil {
		o.linkChangeSet(ctx, ib, agent, cs, took)
	}
}

// reportedChangeSet is the change set a usage report names, if it is one of
// agent's on task id; nil otherwise, with the reason logged.
func (o *Orchestrator) reportedChangeSet(ctx context.Context, id domain.TaskID, agent domain.AgentID, csID domain.ChangeSetID) *domain.ChangeSet {
	if csID == "" || o.storage.ChangeSets == nil {
		return nil
	}
	cs, err := o.storage.ChangeSets.Get(ctx, csID)
	if err != nil {
		o.log.Warn("read a turn's change set", "taskId", string(id), "agentId", string(agent),
			"changeSet", string(csID), "error", err)
		return nil
	}
	if cs.TaskID != id || cs.AgentID != agent {
		o.log.Warn("a usage report named another turn's change set", "taskId", string(id),
			"agentId", string(agent), "changeSet", string(csID))
		return nil
	}
	return cs
}

// linkChangeSet records cs on the turn that made it: the one its TurnID
// names, which may not be the turn the report was billed to (took) when
// reports and turns are out of step; took only when cs names no turn.
// Called with ib.tmu held.
func (o *Orchestrator) linkChangeSet(ctx context.Context, ib *taskInbox, agent domain.AgentID, cs *domain.ChangeSet, took *turnRec) {
	rec := took
	if cs.TurnID != "" {
		rec = nil
		for _, r := range append([]*turnRec{ib.last[agent]}, ib.open[agent]...) {
			if r != nil && r.ID == cs.TurnID {
				rec = r
				break
			}
		}
	}
	if rec == nil {
		o.log.Warn("no turn on record for a change set", "taskId", string(cs.TaskID), "agentId", string(agent),
			"changeSet", string(cs.ID), "turn", string(cs.TurnID))
		return
	}
	rec.ChangeSet = cs.ID
	o.saveTurn(ctx, rec, false)
}

// popOpenUnlessPending takes agent's oldest open turn, unless its last turn
// still waits for its usage report. Called with ib.tmu held.
func (ib *taskInbox) popOpenUnlessPending(agent domain.AgentID) *turnRec {
	if last := ib.last[agent]; last != nil && last.pending {
		return nil
	}
	return ib.popOpen(agent)
}

// addTurnUsage bills u to rec. Tokens and cost add up; how full the context
// was, and what the prompt was made of, are each one reading, so a report
// that has one replaces what an earlier report said.
func addTurnUsage(rec *turnRec, u ports.Usage) {
	rec.billed = true
	rec.InputTokens += u.InputTokens
	rec.OutputTokens += u.OutputTokens
	rec.CacheReadTokens += u.CacheReadTokens
	rec.CacheWriteTokens += u.CacheWriteTokens
	rec.CostUSD += u.CostUSD
	if u.ContextTokens > 0 {
		rec.ContextTokens = u.ContextTokens
	}
	if u.ContextWindow > 0 {
		rec.ContextWindow = u.ContextWindow
	}
	if p := u.Prompt; p != nil {
		rec.PromptMode, rec.PromptBytes, rec.PromptSystem = p.Mode, p.Total, p.System
		rec.PromptSections, rec.BriefVersion = maps.Clone(p.Sections), p.BriefVersion
	}
}

// turnFailure takes a failed turn of agent's: the one already taken as done
// -- seen idle -- whose failure was still on its way, or else the oldest open
// one. Cancelled is a turn the orchestrator ended itself: killed. It returns
// that turn, for a retry to send again; a zero failedTurn when agent has no
// turn on record.
func (o *Orchestrator) turnFailure(ctx context.Context, id domain.TaskID, agent domain.AgentID, kind domain.FailureKind) failedTurn {
	ib := o.inbox(id)
	if ib == nil {
		return failedTurn{}
	}
	outcome := domain.TurnFailed
	if kind == domain.FailureCancelled {
		outcome = domain.TurnKilled
	}
	ib.tmu.Lock()
	defer ib.tmu.Unlock()
	if last := ib.last[agent]; last != nil && last.pending && last.Outcome == domain.TurnCompleted {
		last.Outcome, last.FailureKind = outcome, kind
		o.saveTurn(ctx, last, false)
		o.settle(ctx, last)
		ib.settleBoard(last)
		ib.settleKnowledge(last)
		return last.failed()
	}
	if rec := ib.popOpen(agent); rec != nil {
		o.endTurn(ctx, ib, rec, outcome, kind)
		return rec.failed()
	}
	return failedTurn{}
}

// failedTurn is a failed turn as a retry sends it again: what it was handed
// (nil when no turn was on record) and the stored messages it carried.
type failedTurn struct {
	msg     *domain.Message
	carried []domain.MessageID
}

// failed is rec as a retry sends it again.
func (rec *turnRec) failed() failedTurn {
	return failedTurn{msg: rec.delivered.Clone(), carried: append([]domain.MessageID(nil), rec.Messages...)}
}

// closeInterruptedTurns marks killed the turns of a task still recorded as
// running when its run starts: the process that ran them stopped first.
func (o *Orchestrator) closeInterruptedTurns(ctx context.Context, id domain.TaskID) {
	if o.storage.Turns == nil {
		return
	}
	turns, err := o.storage.Turns.ListByTask(ctx, id)
	if err != nil {
		o.log.Warn("read the task's turns", "taskId", string(id), "error", err)
		return
	}
	now := time.Now()
	for _, tr := range turns {
		if tr.Outcome != domain.TurnRunning {
			continue
		}
		tr.Outcome, tr.EndedAt = domain.TurnKilled, &now
		if err := o.storage.Turns.Update(ctx, tr); err != nil {
			o.log.Warn("record an interrupted turn", "taskId", string(id), "turn", string(tr.ID), "error", err)
		}
	}
}

// closeIdleTurns ends the open turns of every agent no longer working: it
// has finished them, whether or not it said anything. Not once the run is
// being stopped: stopping it ends the turns, and an agent idle for that
// reason was cut off, not finished (killTurns).
func (o *Orchestrator) closeIdleTurns(ctx context.Context, id domain.TaskID, ib *taskInbox) {
	if ctx.Err() != nil || o.stopping(id) {
		return
	}
	ib.tmu.Lock()
	defer ib.tmu.Unlock()
	for agent := range ib.open {
		if ad, ok := o.Agents.AdapterFor(id, agent); ok && ad.Status() == domain.AgentStateWorking {
			continue
		}
		for rec := ib.popOpen(agent); rec != nil; rec = ib.popOpen(agent) {
			o.endTurn(ctx, ib, rec, domain.TurnCompleted, "")
		}
	}
}

// killTurns ends every open turn as the run stops. One the agent answered
// and finished is completed. Any other was killed -- by the stop, or by the
// pause or cancel that ended the run -- or its answer is dropped with the
// run, unread: what it carried goes back to the queue.
func (o *Orchestrator) killTurns(ctx context.Context, id domain.TaskID) {
	ib := o.inbox(id)
	if ib == nil {
		return
	}
	ib.endReplies()
	ib.tmu.Lock()
	defer ib.tmu.Unlock()
	for agent := range ib.open {
		working := false
		if ad, ok := o.Agents.AdapterFor(id, agent); ok && ad.Status() == domain.AgentStateWorking {
			working = true
		}
		for rec := ib.popOpen(agent); rec != nil; rec = ib.popOpen(agent) {
			outcome := domain.TurnKilled
			if rec.replied && !working {
				outcome = domain.TurnCompleted
			}
			o.endTurn(ctx, ib, rec, outcome, "")
		}
	}
}
