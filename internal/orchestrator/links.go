package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Communication is how messages are shown to agents. Its zero value shows
// them as they were shown before any of it existed.
type Communication struct {
	// ShortIDs shows each message's short id (M12) in its frame, says in
	// the reply format how to cite one with re=, and quotes to a recipient
	// the messages a sender referred to (refs=) that it was not sent. An
	// agent's re=, refs= and change= are read either way.
	ShortIDs bool
	// Passive lets a message that asks nothing of its recipient wait for
	// the recipient's next turn instead of starting one, and shows it there
	// under FYI (passive.go). Off, every message wakes its recipient.
	Passive bool
	// MaxPassiveAge is how long a passive message may wait before it wakes
	// its recipient anyway; zero is defaultMaxPassiveAge.
	MaxPassiveAge time.Duration
	// Recap is what an agent with no memory of the task is told of it
	// (recap.go): RecapV2, where the task stands; anything else, the
	// transcript of RecapV1. RecapBytes bounds a RecapV2 recap; 0 means
	// DefaultRecapBytes.
	Recap      string
	RecapBytes int
	// DeltaBoard shows an agent whose session holds an earlier team board
	// only what changed on it since (board.go). Off, every delivery carries
	// the full board.
	DeltaBoard bool
	// BoardFullEvery is how many deliveries may pass, counting the one
	// with the full board, before the full board is sent again; zero is
	// defaultBoardFullEvery.
	BoardFullEvery int
	// DropAcks records a pure acknowledgement ("Thanks, got it.") and
	// delivers it to nobody (ack.go). Off, one is delivered as before:
	// passive with Passive on, and then still marked as an
	// acknowledgement; with Passive off too, as any message. AckMaxBytes
	// bounds how long one may be; zero is domain.DefaultAckMaxBytes.
	DropAcks    bool
	AckMaxBytes int
	// BatchBoundary holds a recipient's turn while a sender with a message
	// in its inbox is still sending the rest of its reply: until that
	// sender's usage report or failure is read, and never longer than
	// this (batch.go). Zero hands each message over as it comes, as
	// before.
	BatchBoundary time.Duration
	// Settle holds an idle agent's turn until this long has passed since
	// the newest message waiting that wakes it, and never longer than
	// MaxSettle (zero: defaultMaxSettle) after the oldest, so messages
	// from several senders that come close together share one turn. Zero
	// starts the turn at once, as before.
	Settle    time.Duration
	MaxSettle time.Duration
	// KnowledgeDedup shows a turn that continues an agent's session only
	// the knowledge entries the session has not been shown, or was shown
	// before they changed (knowledge.go). KnowledgeLimit is how many
	// entries a delivery carries (zero: knowledgeContextLimit), and
	// KnowledgeBytes how many bytes they may take (zero: no bound). With
	// KnowledgeDedup off and no bound, knowledge is attached as before.
	KnowledgeDedup bool
	KnowledgeLimit int
	KnowledgeBytes int
	// KnowledgeRanking finds a delivery's knowledge with knowledge.Store's
	// Context, ranked by relevance to what it says (knowledge.go). Off, or
	// when the ranking fails, it is found with ContextFor, as before.
	KnowledgeRanking bool
}

// Communication reports how messages are shown to agents, as configured.
func (o *Orchestrator) Communication() Communication { return o.comm }

// checkLinks checks what an agent's message says it is linked to -- the
// message it answers (re=), the messages it refers to (refs=) and the
// change set it is about (change=) -- before it is recorded, and turns short
// ids into the ids they stand for. A link that does not hold is dropped,
// and the agent is told why as a protocol problem: the message itself is
// still delivered, because the keys are optional and a wrong one says
// nothing about the rest of the message.
//
// re= must name a message the sender was sent: answering anything else
// would close another agent's request. refs= must name messages the sender
// sent or was sent, since each is quoted to a recipient that was not:
// otherwise an agent could have any message of the task, found by guessing
// its number, put in front of another.
func (b *MessageBus) checkLinks(ctx context.Context, t *domain.Task, m *domain.Message) {
	if !t.HasParticipant(m.FromAgent) || domain.FromOrchestrator(m) {
		return
	}
	var problems []string
	note := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	if re := m.InReplyTo; re != "" {
		m.InReplyTo = ""
		switch prior, err := b.lookup(ctx, t, re); {
		case err != nil:
			note("re=%s names no message of this task and was ignored", clip(string(re)))
		case !sentTo(prior, m.FromAgent):
			note("re=%s is not a message you were sent and was ignored", clip(string(re)))
		default:
			m.InReplyTo = prior.ID
		}
	}
	if len(m.Refs) > 0 {
		named := m.Refs
		if len(named) > domain.MaxRefs {
			note("refs= named %d messages; only the first %d were kept", len(named), domain.MaxRefs)
			named = named[:domain.MaxRefs]
		}
		m.Refs = nil
		for _, r := range named {
			switch ref, err := b.lookup(ctx, t, r); {
			case err != nil:
				note("refs: %s names no message of this task and was dropped", clip(string(r)))
			case !seenBy(ref, m.FromAgent):
				note("refs: %s is not a message you sent or were sent and was dropped", clip(string(r)))
			case !slices.Contains(m.Refs, ref.ID):
				m.Refs = append(m.Refs, ref.ID)
			}
		}
	}
	if c, ok := m.Metadata[domain.MetaChange]; ok {
		if id, valid := changeSetID(c); valid {
			m.Metadata[domain.MetaChange] = id
		} else {
			delete(m.Metadata, domain.MetaChange)
			note("change=%s is not a change set id such as CS-7 and was ignored", clip(c))
		}
	}
	if len(problems) == 0 {
		return
	}
	if m.Metadata == nil {
		m.Metadata = map[string]string{}
	}
	all := strings.Join(problems, "; ")
	if earlier := m.Metadata[ports.ProtocolProblemsMetadataKey]; earlier != "" {
		all = earlier + "; " + all
	}
	m.Metadata[ports.ProtocolProblemsMetadataKey] = all
}

// lookup finds the message of t an agent named, by its short id or its id.
func (b *MessageBus) lookup(ctx context.Context, t *domain.Task, id domain.MessageID) (*domain.Message, error) {
	if short, ok := domain.ParseShortID(string(id)); ok {
		return b.messages.GetByShortID(ctx, t.ID, short)
	}
	m, err := b.messages.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if m.TaskID != t.ID {
		return nil, fmt.Errorf("%w: message %s of %s", ports.ErrNotFound, id, t.ID)
	}
	return m, nil
}

// sentTo reports whether m was addressed to agent: to it, or to everyone by
// someone else.
func sentTo(m *domain.Message, agent domain.AgentID) bool {
	return m.ToAgent == agent || m.ToAgent == domain.BroadcastAgentID && m.FromAgent != agent
}

// seenBy reports whether agent has m: it sent it, or was sent it.
func seenBy(m *domain.Message, agent domain.AgentID) bool {
	return m.FromAgent == agent || sentTo(m, agent)
}

// changeSetID reads a change set id as an agent may write it (CS-7, cs-7,
// or CS-007 as the id is stored) and returns it in its usual form. Only the
// form is checked here; whether the change set exists is for what acts on
// it to check.
func changeSetID(s string) (string, bool) {
	if len(s) < 4 || !strings.EqualFold(s[:3], "CS-") || s[3] == '+' {
		return "", false
	}
	n, err := strconv.Atoi(s[3:])
	if err != nil || n < 1 {
		return "", false
	}
	return "CS-" + strconv.Itoa(n), true
}

// clip shortens what an agent wrote, to quote it back in a note.
func clip(s string) string {
	const most = 40
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "..."
	}
	return s
}

// attachIDs marks a delivery whose messages are shown with their short ids,
// and quotes into it each message its sender referred to that the
// recipient was not sent: a reference then costs the sender an id rather
// than a paraphrase, and the recipient need not ask what it is.
func (o *Orchestrator) attachIDs(ctx context.Context, t *domain.Task, m *domain.Message) {
	if !o.comm.ShortIDs {
		return
	}
	if m.Metadata == nil {
		m.Metadata = map[string]string{}
	}
	m.Metadata[ports.ShortIDsMetadataKey] = "on"
	var lines []string
	for _, id := range m.Refs {
		ref, err := o.storage.Messages.Get(ctx, id)
		if err != nil {
			o.log.Warn("read a referenced message", "taskId", string(t.ID), "messageId", string(id), "error", err)
			continue
		}
		if !seenBy(ref, m.ToAgent) {
			lines = append(lines, referenced(ref))
		}
	}
	if len(lines) > 0 {
		m.Metadata[ports.RefsMetadataKey] = strings.Join(lines, "\n")
	}
}

// excerptChars is how much of a referenced message is quoted.
const excerptChars = 300

// referenced is the line that quotes ref to a recipient that was not sent
// it: its id, type, sender and time, then its opening words. It is one
// line, so nothing in the message can pass for a line of the orchestrator's.
func referenced(ref *domain.Message) string {
	id := ref.ShortID
	if id == "" {
		id = string(ref.ID)
	}
	what, from := string(ref.Type), string(ref.FromAgent)
	if domain.FromOrchestrator(ref) {
		what, from = "NOTICE", string(domain.OrchestratorID)
	}
	text, more := []rune(strings.Join(strings.Fields(ref.Content), " ")), ""
	if len(text) > excerptChars {
		text, more = text[:excerptChars], " ..."
	}
	return fmt.Sprintf("Referenced %s (%s from %s, %s): %s%s", id, what, from, ref.Timestamp.Format("15:04"), string(text), more)
}
