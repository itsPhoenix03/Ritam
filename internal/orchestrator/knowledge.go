package orchestrator

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Knowledge, once per session and within a budget.
//
// Every delivery carries the project knowledge most relevant to what it
// says, and every delivery stays in the agent's CLI session, re-read on
// each later turn: an entry relevant to a whole exchange was sent with
// every turn of it. With Communication.KnowledgeDedup on, an agent's
// session is remembered to hold the entries it was shown, as each was
// then, and a turn that continues the session is shown only the entries it
// does not hold, or holds as they were before they changed, under
// ports.KnowledgeNewHeading (ports.KnowledgeNewMetadataKey). The session
// is known the way the team board's is (board.go): what a turn showed is
// remembered only once the turn is seen to complete; a turn that failed,
// was killed or is retried gives nothing back, and the next turn shows all
// the knowledge; a prompt that opens a session, new or rebuilt, always
// shows all of it (core.RenderBrief), and then the session holds only
// that. The memory lives with the run's inbox, so a new run shows each
// agent all its knowledge again.
//
// Communication.KnowledgeBytes bounds what one delivery carries: entries
// are added in the order they rank, and the first that does not fit whole
// is cut to fit and marked as cut, naming the entry (cutKnowledge).
//
// With both off, the knowledge is attached as the message is routed, as
// before (attachKnowledge); with either on, it is worked out again as the
// turn is handed over, for the whole of what the turn carries.

// knowledgeMemory is the knowledge an agent's session holds: each entry it
// was shown, with the time the entry was last changed when it was shown.
type knowledgeMemory map[domain.KnowledgeID]time.Time

// knowledgeTurn is what an agent's session holds once it has read a turn:
// opened if the turn's prompt opens a session, which shows all the turn's
// knowledge, resumed if it continues one.
type knowledgeTurn struct {
	opened, resumed knowledgeMemory
}

// sentKnowledge is the knowledge to hand an agent with a turn: all of it,
// for a prompt that opens a session; the new entries, for one that
// continues it (fresh, when known is set; ports.KnowledgeNothingNew for
// none); and what the session holds once the turn is read (nil: nothing to
// remember).
type sentKnowledge struct {
	full, fresh string
	known       bool
	next        *knowledgeTurn
}

// knowledgeLimit is how many entries a delivery may carry.
func (o *Orchestrator) knowledgeLimit() int {
	if o.comm.KnowledgeLimit > 0 {
		return o.comm.KnowledgeLimit
	}
	return knowledgeContextLimit
}

// knowledgeAtHandOver reports whether the knowledge of a turn is worked
// out as it is handed over (knowledgeFor), not as its messages are routed.
func (o *Orchestrator) knowledgeAtHandOver() bool {
	return o.Knowledge != nil && (o.comm.KnowledgeDedup || o.comm.KnowledgeBytes > 0)
}

// knowledgeFor is the knowledge to hand agent with a turn carrying msgs.
func (o *Orchestrator) knowledgeFor(ctx context.Context, t *domain.Task, ib *taskInbox, agent domain.AgentID, msgs []*domain.Message) sentKnowledge {
	var held knowledgeMemory
	known := false
	if o.comm.KnowledgeDedup && ib != nil {
		ib.tmu.Lock()
		held, known = ib.knowledge[agent]
		ib.tmu.Unlock()
	}
	limit := o.knowledgeLimit()
	// Enough to find limit entries the session does not hold, past those
	// recorded from the messages themselves.
	hits := o.knowledgeHits(ctx, t, msgs, limit+len(held)+len(msgs))
	full, opened := o.renderKnowledge(t, hits[:min(limit, len(hits))])
	out := sentKnowledge{full: full}
	if !o.comm.KnowledgeDedup {
		return out
	}
	out.next = &knowledgeTurn{opened: opened, resumed: opened}
	if !known {
		// What the session holds is not known, so a resumed prompt shows
		// all the knowledge, as a new one does.
		return out
	}
	var fresh []*domain.KnowledgeEntry
	for _, e := range hits {
		if at, ok := held[e.ID]; ok && at.Equal(knowledgeStamp(e)) {
			continue
		}
		if fresh = append(fresh, e); len(fresh) == limit {
			break
		}
	}
	text, shown := o.renderKnowledge(t, fresh)
	out.known, out.fresh = true, text
	if text == "" {
		out.fresh = ports.KnowledgeNothingNew
	}
	resumed := knowledgeMemory{}
	maps.Copy(resumed, held)
	maps.Copy(resumed, shown)
	out.next.resumed = resumed
	return out
}

// knowledgeHits are the entries relevant to msgs, each message's in the
// order they rank, every entry once: at most limit for each message, as a
// message routed alone was given. An entry recorded from one of msgs
// (recordKnowledge) is left out. As the message was routed, before it was
// recorded, it could not be found; as its turn is handed over it is found
// first, for it holds the very words searched for, and would show the
// agent the message a second time.
func (o *Orchestrator) knowledgeHits(ctx context.Context, t *domain.Task, msgs []*domain.Message, limit int) []*domain.KnowledgeEntry {
	seen := map[domain.KnowledgeID]bool{}
	own := map[string]bool{}
	for _, m := range msgs {
		own[messageKnowledgeTitle(m)] = true
	}
	var out []*domain.KnowledgeEntry
	for _, m := range msgs {
		query := strings.TrimSpace(m.Content)
		if query == "" {
			query = t.Title
		}
		hits, err := o.Knowledge.ContextFor(ctx, t.ID, query, limit)
		if err != nil {
			o.log.Warn("retrieve knowledge context", "taskId", string(t.ID), "error", err)
			continue
		}
		for _, h := range hits {
			if h.Entry != nil && !seen[h.Entry.ID] && !own[h.Entry.Title] {
				seen[h.Entry.ID] = true
				out = append(out, h.Entry)
			}
		}
	}
	return out
}

// messageKnowledgeTitle is the title of the entry recordKnowledge records
// from m, which names m.
func messageKnowledgeTitle(m *domain.Message) string {
	return fmt.Sprintf("%s %s", m.Type, m.ID)
}

// knowledgeStamp is when e last changed, as a session that was shown it
// remembers it.
func knowledgeStamp(e *domain.KnowledgeEntry) time.Time {
	if e.UpdatedAt.IsZero() {
		return e.CreatedAt
	}
	return e.UpdatedAt
}

// renderKnowledge writes entries in order, within Communication.
// KnowledgeBytes when it is set, and reports the entries shown. The first
// entry that does not fit whole is cut to fit, and fills what is left, so
// no entry after it is written. A cut entry counts as shown only when
// nothing comes before it, and so it could never be shown whole; otherwise
// the next turn offers it again. An entry of which too little would fit to
// be worth showing is passed over, so that it never keeps the entries
// after it from being shown.
func (o *Orchestrator) renderKnowledge(t *domain.Task, entries []*domain.KnowledgeEntry) (string, knowledgeMemory) {
	budget := o.comm.KnowledgeBytes
	var b strings.Builder
	shown := knowledgeMemory{}
	for _, e := range entries {
		entry := fmt.Sprintf("- [%s] %s\n  %s\n", e.Category, e.Title, e.Body)
		if budget <= 0 || b.Len()+len(entry) <= budget {
			b.WriteString(entry)
			shown[e.ID] = knowledgeStamp(e)
			continue
		}
		cut := o.cutKnowledge(t, e, budget-b.Len())
		if cut == "" {
			continue
		}
		if b.Len() == 0 {
			shown[e.ID] = knowledgeStamp(e)
		}
		b.WriteString(cut)
		break
	}
	return b.String(), shown
}

// minKnowledgeBody is the least of an entry's body worth showing cut.
const minKnowledgeBody = 40

// cutKnowledge is e cut to fit in room bytes, marked as cut and naming the
// entry, or "" when not enough of it would fit to be worth showing.
//
// Where the rest of the entry is kept for the agent to read, the mark is
// where it would say so; nothing keeps it yet, so the mark names the entry
// only.
func (o *Orchestrator) cutKnowledge(_ *domain.Task, e *domain.KnowledgeEntry, room int) string {
	head := fmt.Sprintf("- [%s] %s\n  ", e.Category, e.Title)
	mark := fmt.Sprintf(" [cut to fit; the rest of %s is not shown]\n", e.ID)
	n := room - len(head) - len(mark)
	if n < minKnowledgeBody {
		return ""
	}
	body := e.Body[:n]
	for !utf8.ValidString(body) {
		body = body[:len(body)-1]
	}
	return head + body + mark
}

// handKnowledge notes that rec, just handed over, carries k (nil: nothing
// to remember). Until the turn is seen to complete, what the agent's
// session holds is in doubt, and its next turn shows all the knowledge.
// Called with ib.tmu held.
func (ib *taskInbox) handKnowledge(rec *turnRec, k *knowledgeTurn) {
	ib.forgetKnowledge(rec.AgentID)
	if k != nil {
		rec.knowledge = k
		if ib.knowledgeTurn == nil {
			ib.knowledgeTurn = map[domain.AgentID]*turnRec{}
		}
		ib.knowledgeTurn[rec.AgentID] = rec
	}
}

// settleKnowledge remembers what rec's knowledge leaves the agent's
// session holding once rec is seen to complete, and forgets it when rec
// failed or was killed, as settleBoard does the board: a turn whose usage
// report is still to come waits for it, and only the agent's latest turn
// decides. Called with ib.tmu held.
func (ib *taskInbox) settleKnowledge(rec *turnRec) {
	agent := rec.AgentID
	if rec.knowledge == nil || ib.knowledgeTurn[agent] != rec {
		return
	}
	if rec.Outcome == domain.TurnCompleted && rec.pending {
		return
	}
	if rec.Outcome != domain.TurnCompleted {
		ib.forgetKnowledge(agent)
		return
	}
	delete(ib.knowledgeTurn, agent)
	held := rec.knowledge.resumed
	if rec.PromptMode == ports.PromptBrief || rec.PromptMode == ports.PromptRebuilt {
		held = rec.knowledge.opened
	}
	if ib.knowledge == nil {
		ib.knowledge = map[domain.AgentID]knowledgeMemory{}
	}
	ib.knowledge[agent] = held
}

// forgetKnowledge makes agent's next turn show all its knowledge: what its
// session holds is no longer known. A turn that may not have reached the
// agent calls it, and so must a report that the agent's CLI compacted its
// session. Called with ib.tmu held.
func (ib *taskInbox) forgetKnowledge(agent domain.AgentID) {
	delete(ib.knowledge, agent)
	delete(ib.knowledgeTurn, agent)
}

// setKnowledge puts k on d, a delivery about to be handed over: the
// knowledge for a prompt that opens a session, and for one that continues
// it what the session has not been shown. It returns what the agent's
// session holds once it has read d.
func setKnowledge(d *domain.Message, k sentKnowledge) *knowledgeTurn {
	if d.Metadata == nil {
		d.Metadata = map[string]string{}
	}
	if k.full != "" {
		d.Metadata["knowledge"] = k.full
	} else {
		delete(d.Metadata, "knowledge")
	}
	if k.known {
		d.Metadata[ports.KnowledgeNewMetadataKey] = k.fresh
	} else {
		delete(d.Metadata, ports.KnowledgeNewMetadataKey)
	}
	return k.next
}
