package orchestrator

import (
	"slices"
	"time"

	"ritam/internal/domain"
)

// Batch boundaries and the settle window.
//
// An adapter sends a turn's messages one at a time, and the turn's usage
// report after them; the run loop hands the inboxes over after each. A
// recipient that was free when the first message of a reply came took a
// turn for that message alone, and another for the rest of the same reply.
// So a sender's reply is open from its first message until its turn's
// usage report or failure is read, and an inbox that holds a message of
// that sender's is not handed over meanwhile: the whole reply goes over in
// one turn. Communication.BatchBoundary bounds the wait, so a report that
// never comes holds nobody longer than that; the dispatch tick hands the
// inbox over then. Only a sender whose adapter reports usage opens a
// reply: nothing else would close it, and each of its replies would wait
// the whole bound for nothing.
//
// The settle window, off unless set, does the same for several senders:
// an idle agent's turn waits until Communication.Settle has passed since
// the newest message in its inbox that wakes it, and never longer than
// Communication.MaxSettle after the oldest, so messages that come close
// together are read in one turn.
//
// A turn held either way is about to start, so the task counts as busy
// meanwhile (busy): nothing that acts on a task it takes for idle -- the
// idle timer, a follow-up's end, the chase, the quiescence rule -- acts in
// between.

// defaultMaxSettle bounds the settle window when Communication.MaxSettle
// is not set.
const defaultMaxSettle = 2 * time.Second

// batchNow is the clock the batch boundary and the settle window are
// measured by; tests move it.
var batchNow = time.Now

// replyStarted notes that a message of agent's reply has been read: until
// the reply ends, a message of agent's in an inbox holds that inbox.
func (o *Orchestrator) replyStarted(id domain.TaskID, agent domain.AgentID) {
	if o.comm.BatchBoundary <= 0 {
		return
	}
	ib := o.inbox(id)
	if ib == nil || !ib.expectsUsage(agent) {
		return
	}
	ib.mu.Lock()
	defer ib.mu.Unlock()
	if _, open := ib.replying[agent]; !open {
		ib.replying[agent] = batchNow()
	}
}

// replyEnded notes that agent's reply is over: its turn's usage report or
// failure has been read.
func (o *Orchestrator) replyEnded(id domain.TaskID, agent domain.AgentID) {
	if ib := o.inbox(id); ib != nil {
		ib.mu.Lock()
		delete(ib.replying, agent)
		ib.mu.Unlock()
	}
}

// endReplies forgets every open reply: the run is stopping, and a reply it
// cut off must hold nobody.
func (ib *taskInbox) endReplies() {
	ib.mu.Lock()
	clear(ib.replying)
	ib.mu.Unlock()
}

// expectsUsage reports whether agent's turns end with a usage report, the
// end of a reply: its adapter says so (a turn's expectUsage), or it has
// sent one in this run.
func (ib *taskInbox) expectsUsage(agent domain.AgentID) bool {
	ib.tmu.Lock()
	defer ib.tmu.Unlock()
	if ib.reportsUsage[agent] {
		return true
	}
	for _, rec := range ib.open[agent] {
		if rec.expectUsage {
			return true
		}
	}
	last := ib.last[agent]
	return last != nil && last.expectUsage
}

// batchHeld reports whether agent's turn waits a moment longer for what is
// about to come: the rest of the reply of a sender with a message in
// waiting, or, in the settle window, more messages. waiting is what its
// inbox holds; now is batchNow.
func (o *Orchestrator) batchHeld(t *domain.Task, ib *taskInbox, agent domain.AgentID, waiting []*domain.Message, now time.Time) bool {
	if bound := o.comm.BatchBoundary; bound > 0 {
		ib.mu.Lock()
		for _, m := range waiting {
			if at, open := ib.replying[m.FromAgent]; open && now.Sub(at) < bound {
				ib.mu.Unlock()
				return true
			}
		}
		ib.mu.Unlock()
	}
	if o.comm.Settle <= 0 {
		return false
	}
	wake := o.wakeOnes(t, agent, waiting)
	if len(wake) == 0 {
		return false
	}
	oldest, newest := wake[0].Timestamp, wake[0].Timestamp
	for _, m := range wake[1:] {
		if m.Timestamp.Before(oldest) {
			oldest = m.Timestamp
		}
		if m.Timestamp.After(newest) {
			newest = m.Timestamp
		}
	}
	most := o.comm.MaxSettle
	if most <= 0 {
		most = defaultMaxSettle
	}
	return now.Sub(newest) < o.comm.Settle && now.Sub(oldest) < most
}

// batching reports whether some agent's turn is held at a batch boundary or
// in a settle window, and so is about to start.
func (o *Orchestrator) batching(id domain.TaskID, t *domain.Task) bool {
	if o.comm.BatchBoundary <= 0 && o.comm.Settle <= 0 {
		return false
	}
	ib := o.inbox(id)
	if ib == nil {
		return false
	}
	ib.mu.Lock()
	waiting := make(map[domain.AgentID][]*domain.Message, len(ib.pending))
	for a, msgs := range ib.pending {
		if len(msgs) > 0 {
			waiting[a] = slices.Clone(msgs)
		}
	}
	ib.mu.Unlock()
	now := batchNow()
	for a, msgs := range waiting {
		if o.batchHeld(t, ib, a, msgs, now) {
			return true
		}
	}
	return false
}
