package ports

// SecretScanner finds the secrets ritam planted for the running tasks
// (honeytokens) in text an agent tries to send somewhere. Reading one is
// harmless: a command's output may show it. Sending one, in a tool call's
// input, a message to another agent, a command run through the sandbox or
// a request through the egress proxy, means an agent went looking for
// credentials and tried to pass them on, and the task stops.
//
// Every live task's secrets are searched, whichever task the text came
// from: an agent that found another task's planted file is caught all the
// same.
type SecretScanner interface {
	// Contains reports whether s holds a planted secret, as an exact
	// substring, and which one by its name (an AWS key id, say), never by
	// its value.
	Contains(s string) (which string, ok bool)
	// Redact is s with every planted secret replaced by a marker, for text
	// that is stored, logged or shown.
	Redact(s string) string
}

// Where a planted secret was caught, as the HoneytokenTripped event names
// it. A reply that failed to parse was still an attempt to send, and
// counts as an outbound message.
const (
	SecretInToolInput     = "tool-input"
	SecretInOutbound      = "outbound-message"
	SecretInTicketCommand = "ticket-command"
	SecretInEgressRequest = "egress-request"
)
