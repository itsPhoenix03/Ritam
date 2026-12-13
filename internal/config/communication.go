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
}

// DefaultMaxPassiveAge is how long a passive message waits at most unless
// the settings say otherwise.
const DefaultMaxPassiveAge = 10 * time.Minute

func defaultCommunication() CommunicationConfig {
	return CommunicationConfig{ShortIDs: true, Passive: true, MaxPassiveAge: DefaultMaxPassiveAge}
}

func (c CommunicationConfig) validate() []error {
	if c.MaxPassiveAge <= 0 {
		return []error{fmt.Errorf("config: communication.maxPassiveAge must be positive, got %s", c.MaxPassiveAge)}
	}
	return nil
}
