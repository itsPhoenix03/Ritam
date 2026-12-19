package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/ports"
)

// AgentGateway is the slice of the agent manager the message bus needs. It is
// declared here, at the point of use, so the orchestrator core does not depend
// on a concrete agent-manager implementation.
//
// Agents are started per task: each task gets its own instance of each of
// its agents, so one agent can work on several tasks at once.
type AgentGateway interface {
	StartFor(ctx context.Context, task domain.TaskID, id domain.AgentID) error
	StopFor(ctx context.Context, task domain.TaskID, id domain.AgentID) error
	Send(ctx context.Context, t *domain.Task, m domain.Message) error
	SendTask(ctx context.Context, t *domain.Task, m domain.Message) error
	AdapterFor(task domain.TaskID, id domain.AgentID) (ports.AgentAdapter, bool)
	Statuses() []domain.Agent
	// ReportOutboundFor feeds crash and error signals back into agent state.
	// The orchestrator owns the adapter's outbound channel, so it is the only
	// component that can observe a runtime failing.
	ReportOutboundFor(task domain.TaskID, id domain.AgentID, out ports.Outbound)
}

// RightsReporter is what an AgentGateway may also report: what each agent may
// do on a task. The orchestrator learns it here rather than from the app's
// access policy, which it must not depend on. A gateway that does not report
// rights (a test's, say) leaves the roster without them and refuses nothing
// on their account.
type RightsReporter interface {
	// AgentRights reports id's rights on t; known is false when there are
	// none to report (an unknown agent, or a mock that runs no CLI).
	AgentRights(t *domain.Task, id domain.AgentID) (rights ports.AgentRights, known bool)
}

// MessageBus validates and routes every message. Agents never reach each other
// by any other path: an agent emits a message, the bus checks identity,
// routing and authority, records it, and only then delivers it.
type MessageBus struct {
	messages  ports.MessageRepository
	events    *EventBus
	authority *AuthorityManager
	agents    AgentGateway
	log       *logging.Logger

	// Enrich optionally augments a message just before it is handed to an
	// adapter. The orchestrator uses it to attach relevant shared knowledge,
	// which is what gives a stateless one-shot agent invocation the context it
	// would otherwise have lost. It never changes what is recorded in the
	// message log, only what the recipient is told.
	Enrich func(ctx context.Context, t *domain.Task, m *domain.Message)

	// RecordOnly optionally reports messages that are to be recorded and
	// announced to their recipients but not handed to their adapters. The
	// orchestrator uses it for a FINAL_DECISION that is about to complete the
	// task: invoking every recipient would start a paid, multi-minute CLI call
	// whose answer is thrown away the moment the task ends.
	RecordOnly func(t *domain.Task, m *domain.Message) bool

	// Handoff optionally takes over delivery of an enriched message to one
	// recipient, returning true when it has. The orchestrator uses it to hold
	// messages for a running task in that agent's inbox and hand them over
	// together when the agent is free (see inbox.go). Without it, or when it
	// returns false, the message goes to the adapter at once.
	Handoff func(ctx context.Context, t *domain.Task, m *domain.Message) bool

	// Holds optionally reports whether a message for to waits in an inbox
	// rather than going to its adapter at once. Such a message gets a queued
	// delivery in Store, written in the same transaction as the message, and
	// is then given to Handoff; it never falls back to the adapter, since the
	// queued delivery already promises it to the next run.
	//
	// Inboxes used to live only in memory: whatever waited in one when the
	// run ended -- a reply that reached a busy agent, then a pause -- was
	// dropped, and the agent was told to carry on without it.
	Holds func(ctx context.Context, t *domain.Task, to domain.AgentID) bool
	Store *ports.Storage

	// Modes optionally decides, for the recipients m waits for in an inbox
	// (Holds), whether each delivery starts the recipient's turn or waits
	// for its next one (domain.DeliveryModeFor). The mode is queued with the
	// delivery and handed to Handoff with the message (ports.FYIMetadataKey).
	// Without it, or for a recipient it leaves out, a delivery wakes, as
	// every delivery did before passive ones existed. It may also mark m,
	// before it is recorded, as a pure acknowledgement whose deliveries
	// are dropped: queued already acknowledged and handed to nobody
	// (ack.go).
	Modes func(ctx context.Context, t *domain.Task, m *domain.Message, to []domain.AgentID) map[domain.AgentID]domain.DeliveryMode

	// Reviews optionally binds a REVIEW that names a change set to the
	// change it judged (reviews.go), once its links are checked. The review
	// it returns is stored with the message, in the same transaction, so a
	// verdict is never kept without the REVIEW it came in, nor the other
	// way round; it needs Store. An error refuses the message, as
	// Authorize's do. Reviewed is then told of the review, once the message
	// is delivered.
	Reviews  func(ctx context.Context, t *domain.Task, m *domain.Message) (*domain.ChangeReview, error)
	Reviewed func(ctx context.Context, t *domain.Task, m *domain.Message, r *domain.ChangeReview)
}

// NewMessageBus builds a MessageBus.
func NewMessageBus(messages ports.MessageRepository, events *EventBus, authority *AuthorityManager, agents AgentGateway, log *logging.Logger) *MessageBus {
	if log == nil {
		log = logging.NewDiscard()
	}
	return &MessageBus{messages: messages, events: events, authority: authority, agents: agents, log: log}
}

// Route validates, records and delivers a message.
//
// The pipeline is deliberately explicit: agent -> message -> validation ->
// permission check -> action -> event -> state update. A rejected message is
// recorded as a violation event and is never delivered.
func (b *MessageBus) Route(ctx context.Context, t *domain.Task, m *domain.Message) error {
	if m.ID == "" {
		m.ID = domain.NewMessageID()
	}
	if m.Timestamp.IsZero() {
		m.Timestamp = time.Now()
	}
	m.TaskID = t.ID
	m.Round = t.Round

	if err := b.authority.Authorize(t, m); err != nil {
		b.refused(ctx, t, m, err)
		return err
	}

	b.checkLinks(ctx, t, m)
	var review *domain.ChangeReview
	if b.Reviews != nil && b.Store != nil {
		var err error
		if review, err = b.Reviews(ctx, t, m); err != nil {
			b.refused(ctx, t, m, err)
			return err
		}
	}
	held := b.heldFor(ctx, t, m)
	var modes map[domain.AgentID]domain.DeliveryMode
	if b.Modes != nil && len(held) > 0 {
		modes = b.Modes(ctx, t, m, sortedKeys(held))
	}
	if err := b.record(ctx, m, held, modes, review); err != nil {
		return fmt.Errorf("record message: %w", err)
	}

	b.events.emit(ctx, domain.EvtAgentMessageSent, t.ID, m.FromAgent,
		fmt.Sprintf("%s -> %s %s", m.FromAgent, m.ToAgent, m.Type),
		map[string]string{"messageType": string(m.Type), "to": string(m.ToAgent)})

	switch m.Type {
	case domain.MsgDelegate:
		b.events.emit(ctx, domain.EvtAgentDelegatedTask, t.ID, m.FromAgent,
			fmt.Sprintf("%s delegated to %s", m.FromAgent, m.ToAgent), nil)
	case domain.MsgChallenge:
		b.events.emit(ctx, domain.EvtAgentChallenged, t.ID, m.FromAgent,
			fmt.Sprintf("%s challenged %s", m.FromAgent, m.ToAgent), nil)
	}

	err := b.deliver(ctx, t, m, held, modes)
	if review != nil && b.Reviewed != nil {
		b.Reviewed(ctx, t, m, review)
	}
	return err
}

// refused records a refused message as a violation event, when err is
// one.
func (b *MessageBus) refused(ctx context.Context, t *domain.Task, m *domain.Message, err error) {
	var v *Violation
	if !errors.As(err, &v) {
		return
	}
	evtType := domain.EvtValidationRejected
	// A role exceeded is an authority exceeded: what the agent may send was
	// decided for it, by its authority or by its role.
	if v.Kind == ViolationAuthority || v.Kind == ViolationRole {
		evtType = domain.EvtAuthorityViolation
	}
	b.events.emit(ctx, evtType, t.ID, m.FromAgent, v.Error(), map[string]string{
		"kind":        string(v.Kind),
		"messageType": string(m.Type),
		"to":          string(m.ToAgent),
	})
}

// targets lists who m is for: its recipient, or every other participant of
// a broadcast.
func targets(t *domain.Task, m *domain.Message) []domain.AgentID {
	if m.ToAgent != domain.BroadcastAgentID {
		return []domain.AgentID{m.ToAgent}
	}
	var out []domain.AgentID
	for _, p := range t.Participants {
		if p != m.FromAgent {
			out = append(out, p)
		}
	}
	return out
}

// heldFor returns the recipients m will wait for in an inbox (see Holds):
// not the human, nor a dropped agent, nor anyone when m is only recorded --
// those get no queued delivery, as nothing will ever hand it over.
func (b *MessageBus) heldFor(ctx context.Context, t *domain.Task, m *domain.Message) map[domain.AgentID]bool {
	if b.Holds == nil || b.Store == nil || b.Store.Deliveries == nil {
		return nil
	}
	if b.RecordOnly != nil && b.RecordOnly(t, m) {
		return nil
	}
	held := map[domain.AgentID]bool{}
	for _, to := range targets(t, m) {
		if to == domain.HumanAgentID || t.IsDropped(to) || !b.Holds(ctx, t, to) {
			continue
		}
		held[to] = true
	}
	return held
}

// record appends m, stores the review it carries, and queues its
// deliveries to held, each with its mode, in one transaction, so a crash
// never leaves a recorded message that no inbox will hand over, nor a
// review without its message. The events about it are published by the
// caller, after the commit.
func (b *MessageBus) record(ctx context.Context, m *domain.Message, held map[domain.AgentID]bool, modes map[domain.AgentID]domain.DeliveryMode, review *domain.ChangeReview) error {
	if len(held) == 0 && review == nil {
		return b.messages.Append(ctx, m)
	}
	write := func(s *ports.Storage) error {
		if err := s.Messages.Append(ctx, m); err != nil {
			return err
		}
		if review != nil {
			if err := s.ChangeReviews.Create(ctx, review); err != nil {
				return err
			}
		}
		for _, to := range sortedKeys(held) {
			// A dropped acknowledgement is queued as already carried:
			// nothing will hand it over, and nothing is lost by that
			// (ack.go).
			status := domain.DeliveryQueued
			if modes[to] == deliveryDropped {
				status = domain.DeliveryAcknowledged
			}
			if err := s.Deliveries.Enqueue(ctx, &domain.Delivery{
				MessageID: m.ID, Recipient: to, TaskID: m.TaskID, Status: status, QueuedAt: m.Timestamp,
				Mode: modeOf(modes, to),
			}); err != nil {
				return err
			}
		}
		return nil
	}
	if b.Store.Tx == nil {
		return write(b.Store)
	}
	return b.Store.WithTx(ctx, write)
}

// modeOf is the mode the delivery to to is stored with: what modes
// decided, passive for a dropped acknowledgement, or wake.
func modeOf(modes map[domain.AgentID]domain.DeliveryMode, to domain.AgentID) domain.DeliveryMode {
	if modes[to] == domain.DeliveryPassive || modes[to] == deliveryDropped {
		return domain.DeliveryPassive
	}
	return domain.DeliveryWake
}

func sortedKeys(set map[domain.AgentID]bool) []domain.AgentID {
	out := make([]domain.AgentID, 0, len(set))
	for a := range set {
		out = append(out, a)
	}
	slices.Sort(out)
	return out
}

// deliver hands the message to the recipient's adapter. Messages addressed to
// the human are not delivered to any runtime: the TUI reads them from history.
func (b *MessageBus) deliver(ctx context.Context, t *domain.Task, m *domain.Message, held map[domain.AgentID]bool, modes map[domain.AgentID]domain.DeliveryMode) error {
	recordOnly := b.RecordOnly != nil && b.RecordOnly(t, m)

	var firstErr error
	for _, to := range targets(t, m) {
		if to == domain.HumanAgentID {
			continue
		}
		if t.IsDropped(to) {
			// Taken off the task (see domain.Task.Dropped): the message is in
			// the history, but the agent is not handed it.
			b.events.emit(ctx, domain.EvtAgentMessageReceived, t.ID, to,
				fmt.Sprintf("%s was dropped from the task: %s from %s recorded, not delivered", to, m.Type, m.FromAgent),
				map[string]string{"messageId": string(m.ID), "invoked": "false"})
			continue
		}
		if recordOnly {
			// The message is already in history; only the invocation is
			// skipped. The event is kept so the timeline still shows who was
			// told what.
			b.events.emit(ctx, domain.EvtAgentMessageReceived, t.ID, to,
				fmt.Sprintf("%s received %s from %s (recorded, not invoked)", to, m.Type, m.FromAgent),
				map[string]string{"messageId": string(m.ID), "invoked": "false"})
			continue
		}
		if held[to] && modes[to] == deliveryDropped {
			b.dropAck(ctx, t, m, to)
			continue
		}
		delivered := m.Clone()
		delivered.ToAgent = to
		if b.Enrich != nil {
			b.Enrich(ctx, t, delivered)
		}
		// Only a delivery queued as passive is marked so; whatever mark a
		// message came in with is not the orchestrator's.
		markPassive(delivered, held[to] && modeOf(modes, to) == domain.DeliveryPassive)
		if held[to] {
			// Queued for to with the message: an inbox hands it over, now
			// or in the next run.
			if b.Handoff != nil {
				b.Handoff(ctx, t, delivered)
			}
			continue
		}
		if b.Handoff != nil && b.Handoff(ctx, t, delivered) {
			continue
		}

		// The task record travels with every delivery, not just the opening
		// assignment. Supporting agents are never briefed up front, so the
		// first thing they ever see is a DELEGATE — and without the task they
		// would not know the task, their own role, or which agent ids they are
		// allowed to reply to.
		var err error
		if m.Type == domain.MsgTaskAssignment {
			err = b.agents.SendTask(ctx, t, *delivered)
		} else {
			err = b.agents.Send(ctx, t, *delivered)
		}
		if err != nil {
			b.log.Error("deliver message", "taskId", string(t.ID), "agentId", string(to),
				"messageId", string(m.ID), "error", err)
			b.events.emit(ctx, domain.EvtAgentFailed, t.ID, to,
				fmt.Sprintf("delivery to %s failed: %v", to, err), nil)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		b.events.emit(ctx, domain.EvtAgentMessageReceived, t.ID, to,
			fmt.Sprintf("%s received %s from %s", to, m.Type, m.FromAgent),
			map[string]string{"messageId": string(m.ID)})
	}
	return firstErr
}

// History returns the recorded messages of a task.
func (b *MessageBus) History(ctx context.Context, id domain.TaskID) ([]*domain.Message, error) {
	return b.messages.ListByTask(ctx, id)
}
