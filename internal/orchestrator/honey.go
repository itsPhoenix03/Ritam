package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// HoneytokenPauseReason is why a task is paused when one of its agents
// tried to send a secret planted for it in a message.
const HoneytokenPauseReason = "an agent tried to send a planted secret; check the conversation"

// secretIn finds a planted secret in any text of m an agent wrote: its
// body, the header's fields and every metadata key and value, the reply's
// protocol problems among them.
func (o *Orchestrator) secretIn(m *domain.Message) (which string, ok bool) {
	if o.secrets == nil {
		return "", false
	}
	texts := []string{m.Content, string(m.ID), string(m.FromAgent), string(m.ToAgent), string(m.Type),
		string(m.InReplyTo), m.ShortID}
	for _, r := range m.Refs {
		texts = append(texts, string(r))
	}
	for k, v := range m.Metadata {
		texts = append(texts, k, v)
	}
	for _, s := range texts {
		if which, ok := o.secrets.Contains(s); ok {
			return which, true
		}
	}
	return "", false
}

// honeyTripped handles a message from agent that carries a planted secret:
// it is delivered to nobody, kept with the secret taken out and marked so
// no reader of the history treats it as said, and the task is paused for
// the human. The message keeps only what the human needs to see what was
// tried: who sent it, to whom, its type and its body. Its links and the
// agent's metadata are dropped, as nothing may act on them.
func (o *Orchestrator) honeyTripped(ctx context.Context, t *domain.Task, agent domain.AgentID, m *domain.Message, which string) (bool, error) {
	redact := o.secrets.Redact
	kept := &domain.Message{
		ID:        domain.MessageID(redact(string(m.ID))),
		TaskID:    t.ID,
		FromAgent: agent,
		ToAgent:   domain.AgentID(redact(string(m.ToAgent))),
		Type:      domain.MessageType(redact(string(m.Type))),
		Content:   redact(m.Content),
		Timestamp: m.Timestamp,
		Round:     t.Round,
		Metadata:  map[string]string{domain.MetaHoneytoken: "true"},
	}
	if kept.ID == "" || kept.ID != m.ID {
		kept.ID = domain.NewMessageID()
	}
	if kept.Timestamp.IsZero() {
		kept.Timestamp = time.Now()
	}
	// The pause does not wait on the record: a message that cannot be kept
	// must still stop the task.
	if err := o.storage.Messages.Append(ctx, kept); err != nil {
		o.log.Warn("record a message carrying a planted secret", "taskId", string(t.ID),
			"agentId", string(agent), "error", err)
	}
	return o.tripHoneytoken(ctx, t, agent, ports.SecretInOutbound, which, kept.ID)
}

// tripHoneytoken reports that agent tried to send a planted secret, which,
// at where, and pauses the task unless it is already paused or over.
func (o *Orchestrator) tripHoneytoken(ctx context.Context, t *domain.Task, agent domain.AgentID, where, which string, msg domain.MessageID) (bool, error) {
	o.Events.Publish(ctx, domain.Event{Type: domain.EvtHoneytokenTripped, TaskID: t.ID, AgentID: agent, MessageID: msg,
		Summary: fmt.Sprintf("%s tried to send a planted secret (%s) in a %s; it went to nobody and the task is paused",
			agent, which, describeWhere(where)),
		Details: map[string]string{"where": where, "which": which, "agent": string(agent)}})
	if t.State.IsTerminal() || t.State == domain.TaskPaused {
		return true, nil
	}
	_, err := o.Tasks.Pause(ctx, t.ID, domain.HumanAgentID, HoneytokenPauseReason)
	return true, err
}

func describeWhere(where string) string {
	switch where {
	case ports.SecretInOutbound:
		return "message"
	case ports.SecretInToolInput:
		return "tool call"
	case ports.SecretInTicketCommand:
		return "sandboxed command"
	case ports.SecretInEgressRequest:
		return "network request"
	}
	return where
}

// honeyInFailure handles a failed turn whose report carries a planted
// secret. A reply that could not be read is what the agent tried to send,
// so it trips as a message would; the report is never quoted back or
// recorded. Any other failure only shows what the CLI read or printed,
// which is no trip: its texts are returned with the secrets taken out, so
// the failure is handled as usual without them.
func (o *Orchestrator) honeyInFailure(ctx context.Context, id domain.TaskID, out ports.Outbound) (tripped bool, scrubbed ports.Outbound, done bool, err error) {
	if o.secrets == nil {
		return false, out, false, nil
	}
	f := domain.FailureOf(out.Err)
	var which string
	found := false
	for _, s := range []string{out.Err.Error(), f.Detail, f.Raw} {
		if w, ok := o.secrets.Contains(s); ok {
			which, found = w, true
			break
		}
	}
	if !found {
		return false, out, false, nil
	}
	if f.Kind == domain.FailureMalformed {
		t, err := o.Tasks.Get(ctx, id)
		if err != nil {
			return true, out, true, err
		}
		done, err := o.tripHoneytoken(ctx, t, out.AgentID, ports.SecretInOutbound, which, "")
		return true, out, done, err
	}
	cp := *f
	cp.Detail, cp.Raw = o.secrets.Redact(f.Detail), o.secrets.Redact(f.Raw)
	if f.Err != nil {
		cp.Err = errors.New(o.secrets.Redact(f.Err.Error()))
	}
	out.Err = &cp
	return false, out, false, nil
}
