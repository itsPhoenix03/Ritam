package config

// CommunicationConfig says how messages are shown to agents. These are
// efficiency settings: they change what a prompt costs, not what an agent
// may do, so a project may set any of them.
type CommunicationConfig struct {
	// ShortIDs shows each message's short id (M12) in its frame, tells the
	// agents to cite one with re= when they answer a specific message, and
	// quotes to a recipient the messages a sender referred to with refs=
	// that it was not sent. Off, prompts read as they did before short ids.
	// The agents' re=, refs= and change= are read either way.
	ShortIDs bool `yaml:"shortIds"`
}

func defaultCommunication() CommunicationConfig {
	return CommunicationConfig{ShortIDs: true}
}
