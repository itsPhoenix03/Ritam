package orchestrator

import (
	"slices"
	"testing"
	"time"

	"ritam/internal/domain"
)

// TestQuietTurnsOrder: the quiescence rule tries the authority first, then
// the agent whose passive delivery has waited longest, then by id; it
// tries none while a delivery that wakes its agent waits anywhere, an aged
// passive one included, but an observer's never ages into one.
func TestQuietTurnsOrder(t *testing.T) {
	o := &Orchestrator{Authority: NewAuthorityManager(), comm: Communication{Passive: true, MaxPassiveAge: time.Hour}}
	task := &domain.Task{AuthorityAgent: "opus", Participants: []domain.AgentID{"opus", "codex", "scout", "sonnet", "watch"},
		Roles: map[domain.AgentID]domain.AgentRole{"watch": domain.RoleObserver}}
	now := time.Now()
	msg := func(age time.Duration, passive bool) *domain.Message {
		m := &domain.Message{ID: domain.NewMessageID(), Timestamp: now.Add(-age)}
		markPassive(m, passive)
		return m
	}
	for _, tc := range []struct {
		name    string
		pending map[domain.AgentID][]*domain.Message
		want    []domain.AgentID
	}{
		{"the authority first, then the longest waiting", map[domain.AgentID][]*domain.Message{
			"codex": {msg(time.Minute, true), msg(3*time.Minute, true)},
			"opus":  {msg(time.Second, true)},
			"scout": {msg(2*time.Minute, true)},
		}, []domain.AgentID{"opus", "codex", "scout"}},
		{"the longest waiting without the authority", map[domain.AgentID][]*domain.Message{
			"codex": {msg(time.Minute, true)},
			"scout": {msg(2*time.Minute, true)},
		}, []domain.AgentID{"scout", "codex"}},
		{"by id when they waited as long", map[domain.AgentID][]*domain.Message{
			"sonnet": {msg(time.Minute, true)},
			"codex":  {msg(time.Minute, true)},
		}, []domain.AgentID{"codex", "sonnet"}},
		{"none while a delivery wakes its agent", map[domain.AgentID][]*domain.Message{
			"opus":  {msg(time.Second, true)},
			"codex": {msg(time.Minute, true), msg(time.Second, false)},
		}, nil},
		{"none while a passive delivery has aged", map[domain.AgentID][]*domain.Message{
			"opus":  {msg(time.Second, true)},
			"codex": {msg(2*time.Hour, true)},
		}, nil},
		{"an observer's never ages", map[domain.AgentID][]*domain.Message{
			"watch": {msg(2*time.Hour, true)},
			"codex": {msg(time.Minute, true)},
		}, []domain.AgentID{"watch", "codex"}},
	} {
		ib := newTaskInbox()
		ib.pending = tc.pending
		if got := o.quietTurns(task, ib); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestWakeOnes: what starts an agent's turn is what was queued to wake it
// and what has waited as passive longer than maxPassiveAge, which is ten
// minutes unless set; never anything of an observer's.
func TestWakeOnes(t *testing.T) {
	task := &domain.Task{AuthorityAgent: "opus", Roles: map[domain.AgentID]domain.AgentRole{"watch": domain.RoleObserver}}
	now := time.Now()
	fresh, aged, wake := &domain.Message{Timestamp: now}, &domain.Message{Timestamp: now.Add(-11 * time.Minute)},
		&domain.Message{Timestamp: now}
	markPassive(fresh, true)
	markPassive(aged, true)
	o := &Orchestrator{Authority: NewAuthorityManager(), comm: Communication{Passive: true}}
	if got := o.wakeOnes(task, "codex", []*domain.Message{fresh, aged, wake}); len(got) != 2 || got[0] != aged || got[1] != wake {
		t.Errorf("codex: %v", got)
	}
	if got := o.wakeOnes(task, "watch", []*domain.Message{fresh, aged}); len(got) != 0 {
		t.Errorf("an observer was woken: %v", got)
	}
	// The authority is the authority, whatever role the task gave it.
	task.Roles["opus"] = domain.RoleObserver
	if got := o.wakeOnes(task, "opus", []*domain.Message{fresh, aged}); len(got) != 1 || got[0] != aged {
		t.Errorf("the authority's aged note must wake it: %v", got)
	}
	o.comm.MaxPassiveAge = 20 * time.Minute
	if got := o.wakeOnes(task, "codex", []*domain.Message{fresh, aged}); len(got) != 0 {
		t.Errorf("within the age set, nothing wakes: %v", got)
	}
}

// TestOutputDue: a turn not yet seen to end, or one that ended with its
// usage report still to come, may have output on its way.
func TestOutputDue(t *testing.T) {
	ib := newTaskInbox()
	if ib.outputDue() {
		t.Error("no turns, no output due")
	}
	ib.open["codex"] = []*turnRec{{}}
	if !ib.outputDue() {
		t.Error("an open turn has output due")
	}
	ib.open["codex"] = nil
	ib.last["codex"] = &turnRec{}
	if ib.outputDue() {
		t.Error("a turn ended and reported has none due")
	}
	ib.last["codex"].pending = true
	if !ib.outputDue() {
		t.Error("a turn whose usage report is to come may have messages to come")
	}
}

// TestPassiveLastKeepsOrder: what woke the agent comes first, then what is
// passive, each in the order it came.
func TestPassiveLastKeepsOrder(t *testing.T) {
	a, b, c, d := &domain.Message{ID: "a"}, &domain.Message{ID: "b"}, &domain.Message{ID: "c"}, &domain.Message{ID: "d"}
	markPassive(a, true)
	markPassive(c, true)
	var got []domain.MessageID
	for _, m := range passiveLast([]*domain.Message{a, b, c, d}) {
		got = append(got, m.ID)
	}
	if !slices.Equal(got, []domain.MessageID{"b", "d", "a", "c"}) {
		t.Errorf("order %v", got)
	}
	markPassive(a, false)
	if isPassive(a) {
		t.Error("unmarked, a message is not passive")
	}
}
