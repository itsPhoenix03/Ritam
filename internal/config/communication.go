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

func defaultCommunication() CommunicationConfig {
	return CommunicationConfig{ShortIDs: true, Passive: true, MaxPassiveAge: DefaultMaxPassiveAge,
		Recap: RecapV2, RecapBytes: 2000}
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
	return errs
}
