package config

import (
	"fmt"
	"time"
)

// CommunicationConfig says how and when messages are shown to agents.
// These are efficiency settings: they change what a task costs in prompts
// and turns, not what an agent may do, so a project may set any of them.
type CommunicationConfig struct {
	// ShortIDs shows each message's short id (M12) in its frame, tells the
	// agents to cite one with re= when they answer a specific message, and
	// quotes to a recipient the messages a sender referred to with refs=
	// that it was not sent. Off, prompts read as they did before short ids.
	// The agents' re=, refs= and change= are read either way.
	ShortIDs bool `yaml:"shortIds"`
	// Passive lets a message that asks nothing of its recipient (an
	// INFORMATION, a STATUS_UPDATE, a copy of a broadcast) wait for the
	// recipient's next turn instead of starting one; it is shown there
	// under FYI. A task left with only such messages waiting gives them a
	// turn, so none is lost and no task waits on one. Off, every message
	// wakes its recipient, as before.
	Passive bool `yaml:"passive"`
	// MaxPassiveAge is the longest a passive message waits before it wakes
	// its recipient anyway (an observer's excepted: it is never woken).
	MaxPassiveAge time.Duration `yaml:"maxPassiveAge"`
	// Recap is what an agent starting or rebuilding its session is told of
	// the task so far: RecapV2, where the task stands (what the agent owes
	// and waits on, the decisions, its change sets, then the latest
	// messages), or RecapV1, the last 15 messages it was party to, as
	// before.
	Recap string `yaml:"recap"`
	// RecapBytes is the most bytes a RecapV2 recap may take. What the agent
	// owes and waits on is kept before the conversation when it must be
	// cut.
	RecapBytes int `yaml:"recapBytes"`
	// DeltaBoard shows an agent whose session holds an earlier team board
	// only what changed on it since: the rows and lines that changed,
	// opened or went away, or one line saying nothing did. A session that
	// is new or rebuilt, and an agent whose last turn failed, is shown the
	// full board. Off, every turn carries the full board, as before.
	DeltaBoard bool `yaml:"deltaBoard"`
	// BoardFullEvery is how many deliveries may pass, the one with the full
	// board included, before an agent is shown the full board again. It
	// bounds how long an agent builds on a board its CLI may have dropped
	// from a compacted session.
	BoardFullEvery int `yaml:"boardFullEvery"`
	// DropAcks records a pure acknowledgement ("Thanks, got it.": a short
	// INFORMATION, STATUS_UPDATE or ANSWER that only says it was heard
	// and answers no request) and delivers it to nobody. Off, one is
	// delivered as before: with passive on it waits for its recipient's
	// next turn.
	DropAcks bool `yaml:"dropAcks"`
	// AckMaxBytes is the longest message, in bytes, that can be a pure
	// acknowledgement.
	AckMaxBytes int `yaml:"ackMaxBytes"`
	// BatchBoundary holds a recipient's turn while an agent with a message
	// waiting for it is still sending the rest of its reply, so the whole
	// reply is read in one turn; never longer than this, in case the end
	// of the reply never comes. 0 hands each message over as it comes, as
	// before.
	BatchBoundary time.Duration `yaml:"batchBoundary"`
	// Settle holds an idle agent's turn until no message that wakes it has
	// come for this long, so messages from several agents that come close
	// together share one turn; never longer than MaxSettle after the
	// first. 0 starts the turn at once, as before.
	Settle    time.Duration `yaml:"settle"`
	MaxSettle time.Duration `yaml:"maxSettle"`
	// KnowledgeDedup shows a turn that continues an agent's session only
	// the project knowledge entries the session has not been shown, or was
	// shown before they changed, under "KNOWLEDGE (new since your last
	// turn):". A session that is new or rebuilt, and an agent whose last
	// turn failed, is shown all of it. Off, every turn carries all its
	// knowledge, as before.
	KnowledgeDedup bool `yaml:"knowledgeDedup"`
	// KnowledgeLimit is how many knowledge entries one delivery may carry.
	KnowledgeLimit int `yaml:"knowledgeLimit"`
	// KnowledgeBytes is the most bytes the knowledge of one delivery may
	// take. The first entry that does not fit whole is cut to fit and
	// marked as cut, naming the entry; the entries after it wait for a
	// later turn. 0 sets no bound, as before.
	KnowledgeBytes int `yaml:"knowledgeBytes"`
	// KnowledgeRanking finds the knowledge for a delivery by the words it
	// says most (up to 12), in a full-text index, and ranks the entries by
	// relevance (BM25, the title counting twice the body), preferring the
	// task's own entries, decisions and recent entries; of entries with
	// the same title only the newest is sent. Off, an entry is found only
	// when it holds a message's whole text, as before; that search is also
	// what is used when the ranking fails.
	KnowledgeRanking bool `yaml:"knowledgeRanking"`
}

// DefaultMaxPassiveAge is how long a passive message waits at most unless
// the settings say otherwise.
const DefaultMaxPassiveAge = 10 * time.Minute

// The recaps communication.recap may choose.
const (
	RecapV1 = "v1"
	RecapV2 = "v2"
)

// The bounds of communication.recapBytes: below the least, the state of a
// task no longer fits beside its heading; above the most, the recap would
// cost more than the conversation it replaces.
const (
	MinRecapBytes = 500
	MaxRecapBytes = 100000
)

// DefaultBoardFullEvery is how many deliveries may pass between full team
// boards unless the settings say otherwise.
const DefaultBoardFullEvery = 10

// The default and the bounds of communication.ackMaxBytes. Above the most,
// a message is a report, whatever phrase it opens with.
const (
	DefaultAckMaxBytes = 160
	MaxAckMaxBytes     = 1000
)

// The defaults of communication.batchBoundary and communication.maxSettle,
// and the longest either may be: a turn held longer than that is a stall.
const (
	DefaultBatchBoundary = 2 * time.Second
	DefaultMaxSettle     = 2 * time.Second
	MaxBatchWait         = time.Minute
)

// The defaults and the bounds of communication.knowledgeLimit and
// communication.knowledgeBytes. Below the least byte budget an entry's
// title and the mark of a cut leave too little of its body to be worth
// showing; above the most, the knowledge would outweigh the turn it
// serves.
const (
	DefaultKnowledgeLimit = 6
	MaxKnowledgeLimit     = 50
	DefaultKnowledgeBytes = 1500
	MinKnowledgeBytes     = 200
	MaxKnowledgeBytes     = 100000
)

func defaultCommunication() CommunicationConfig {
	return CommunicationConfig{ShortIDs: true, Passive: true, MaxPassiveAge: DefaultMaxPassiveAge,
		Recap: RecapV2, RecapBytes: 2000, DeltaBoard: true, BoardFullEvery: DefaultBoardFullEvery,
		DropAcks: true, AckMaxBytes: DefaultAckMaxBytes,
		BatchBoundary: DefaultBatchBoundary, MaxSettle: DefaultMaxSettle,
		KnowledgeDedup: true, KnowledgeLimit: DefaultKnowledgeLimit, KnowledgeBytes: DefaultKnowledgeBytes,
		KnowledgeRanking: true}
}

func (c CommunicationConfig) validate() []error {
	var errs []error
	if c.MaxPassiveAge <= 0 {
		errs = append(errs, fmt.Errorf("config: communication.maxPassiveAge must be positive, got %s", c.MaxPassiveAge))
	}
	switch c.Recap {
	case RecapV1, RecapV2:
	default:
		errs = append(errs, fmt.Errorf("config: communication.recap must be %s or %s, got %q", RecapV1, RecapV2, c.Recap))
	}
	if c.RecapBytes < MinRecapBytes || c.RecapBytes > MaxRecapBytes {
		errs = append(errs, fmt.Errorf("config: communication.recapBytes must be %d to %d, got %d",
			MinRecapBytes, MaxRecapBytes, c.RecapBytes))
	}
	if c.BoardFullEvery < 1 {
		errs = append(errs, fmt.Errorf("config: communication.boardFullEvery must be 1 or more (1 sends the full board every time), got %d",
			c.BoardFullEvery))
	}
	if c.AckMaxBytes < 1 || c.AckMaxBytes > MaxAckMaxBytes {
		errs = append(errs, fmt.Errorf("config: communication.ackMaxBytes must be 1 to %d, got %d",
			MaxAckMaxBytes, c.AckMaxBytes))
	}
	if c.BatchBoundary < 0 || c.BatchBoundary > MaxBatchWait {
		errs = append(errs, fmt.Errorf("config: communication.batchBoundary must be 0 (off) to %s, got %s",
			MaxBatchWait, c.BatchBoundary))
	}
	if c.MaxSettle <= 0 || c.MaxSettle > MaxBatchWait {
		errs = append(errs, fmt.Errorf("config: communication.maxSettle must be positive and at most %s, got %s",
			MaxBatchWait, c.MaxSettle))
	}
	if c.Settle < 0 || c.Settle > c.MaxSettle {
		errs = append(errs, fmt.Errorf("config: communication.settle must be 0 (off) to maxSettle (%s), got %s",
			c.MaxSettle, c.Settle))
	}
	if c.KnowledgeLimit < 1 || c.KnowledgeLimit > MaxKnowledgeLimit {
		errs = append(errs, fmt.Errorf("config: communication.knowledgeLimit must be 1 to %d, got %d",
			MaxKnowledgeLimit, c.KnowledgeLimit))
	}
	if c.KnowledgeBytes != 0 && (c.KnowledgeBytes < MinKnowledgeBytes || c.KnowledgeBytes > MaxKnowledgeBytes) {
		errs = append(errs, fmt.Errorf("config: communication.knowledgeBytes must be 0 (no bound) or %d to %d, got %d",
			MinKnowledgeBytes, MaxKnowledgeBytes, c.KnowledgeBytes))
	}
	return errs
}
