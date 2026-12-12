package tui

import (
	"slices"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
)

// results runs a command and every command batched inside it, and returns
// their messages. A tea.Tick command sleeps for its duration first.
func results(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range b {
			out = append(out, results(c)...)
		}
		return out
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}

// drain runs cmds and feeds their messages back through Update until none is
// left. Spinner ticks are not fed back: each would schedule the next.
func drain(m Model, cmds ...tea.Cmd) Model {
	for len(cmds) > 0 {
		cmd := cmds[0]
		cmds = cmds[1:]
		for _, msg := range results(cmd) {
			if _, tick := msg.(tickMsg); tick {
				continue
			}
			n, more := m.Update(msg)
			m = n.(Model)
			cmds = append(cmds, more)
		}
	}
	return m
}

// TestABurstOfEventsReadsTheTaskTwiceAtMost: events that arrive while the
// task is being read cost one more read, not one each.
func TestABurstOfEventsReadsTheTaskTwiceAtMost(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	var cmds []tea.Cmd
	for range 20 {
		n, cmd := m.Update(domainEventMsg(domain.Event{Type: domain.EvtToolCall, TaskID: "TASK-001",
			AgentID: "opus", Summary: "opus Bash: go test"}))
		m = n.(Model)
		cmds = append(cmds, cmd)
	}
	drain(m, cmds...)
	if n := svc.callCount("TaskMessages"); n > 2 {
		t.Errorf("20 events read the task's messages %d times", n)
	}
}

// event sends an event of the current task through Update.
func event(m Model) (Model, tea.Cmd) {
	n, cmd := m.Update(domainEventMsg(domain.Event{Type: domain.EvtAgentMessageSent, TaskID: "TASK-001",
		AgentID: "opus", Timestamp: time.Now()}))
	return n.(Model), cmd
}

// TestTheReloadAfterABurstSeesTheLastEvent: a message stored while the
// first load ran, whose event came during that load, is on screen once the
// loads are done.
func TestTheReloadAfterABurstSeesTheLastEvent(t *testing.T) {
	svc := newFakeService()
	svc.messages["TASK-001"] = fixtureMessages()
	m := populatedModel(svc)
	m, first := event(m)
	loaded := results(first)
	svc.messages["TASK-001"] = append(slices.Clone(svc.messages["TASK-001"]), &domain.Message{ID: "LATE",
		TaskID: "TASK-001", FromAgent: "opus", ToAgent: "codex", Type: domain.MsgQuestion, Content: "one more thing",
		Timestamp: time.Now()})
	m, second := event(m)
	if second != nil {
		t.Errorf("an event during a load started another: %v", results(second))
	}
	for _, msg := range loaded {
		n, more := m.Update(msg)
		m = drain(n.(Model), more)
	}
	if !slices.ContainsFunc(m.messages, func(msg *domain.Message) bool { return msg.ID == "LATE" }) {
		t.Errorf("the message stored during the first load is not shown: %d messages", len(m.messages))
	}
	if n := svc.callCount("TaskMessages"); n != 2 {
		t.Errorf("the task was read %d times, want 2", n)
	}
}

// TestAnEventAfterTheLoadsLoadsAtOnce: once the loads that events asked for
// are back, the next event loads the task at once.
func TestAnEventAfterTheLoadsLoadsAtOnce(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m, cmd := event(m)
	m = drain(m, cmd)
	if _, cmd = event(m); !slices.ContainsFunc(results(cmd), isTaskDetail) {
		t.Error("an event after a finished load did not load the task")
	}
}

// TestTheReloadWaitsAGapAfterTheLoad: the load that events asked for while
// one ran starts 100 ms after it, so the screen's reads do not hold the
// store's only connection back to back.
func TestTheReloadWaitsAGapAfterTheLoad(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m, first := event(m)
	loaded := results(first)
	m, _ = event(m)
	var again tea.Cmd
	for _, msg := range loaded {
		var n tea.Model
		n, again = m.Update(msg)
		m = n.(Model)
	}
	start := time.Now()
	due := results(again)
	if took := time.Since(start); took < 100*time.Millisecond {
		t.Errorf("the next load was due after %v, want 100ms", took)
	}
	if len(due) != 1 {
		t.Fatalf("the load came back as %v", due)
	}
	if _, cmd := m.Update(due[0]); !slices.ContainsFunc(results(cmd), isTaskDetail) {
		t.Error("the due load did not read the task")
	}
}

// TestNavigationStillLoadsAtOnce: choosing a task while a load that events
// asked for runs reads the chosen task at once.
func TestNavigationStillLoadsAtOnce(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m.tasks = append(m.tasks, &domain.Task{ID: "TASK-002", Title: "another", State: domain.TaskDeliberating})
	m, _ = event(m)
	m, cmd := m.selectTaskID("TASK-002")
	if !slices.ContainsFunc(results(cmd), func(msg tea.Msg) bool {
		d, ok := msg.(taskDetailMsg)
		return ok && d.taskID == "TASK-002"
	}) {
		t.Error("choosing a task while a load ran did not read it")
	}
}

// TestOnlyTheLastLoadEndsTheWait: with two loads out, events wait for the
// newer one; the older coming back starts nothing.
func TestOnlyTheLastLoadEndsTheWait(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m, older := m.reloadDetail()
	m, newer := m.reloadDetail()
	m, _ = event(m)
	n, cmd := m.Update(results(older)[0])
	m = n.(Model)
	if cmd != nil {
		t.Errorf("the older load started %v", results(cmd))
	}
	if _, cmd = m.Update(results(newer)[0]); cmd == nil {
		t.Error("the newer load did not start the one the event asked for")
	}
}

// TestALoadCoversTheEventsBeforeIt: a load the human asked for reads
// everything stored so far, so the events that came before it ask for no
// further load.
func TestALoadCoversTheEventsBeforeIt(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m, _ = event(m)
	m, _ = event(m)
	m, load := m.reloadDetail()
	if _, cmd := m.Update(results(load)[0]); cmd != nil {
		t.Errorf("a load after the events started another: %v", results(cmd))
	}
}

// TestAnUnnumberedResultStartsNothing: a result without a number is applied
// as before, and is not taken for the load that events wait for.
func TestAnUnnumberedResultStartsNothing(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m, first := event(m)
	m, _ = event(m)
	n, due := m.Update(results(first)[0])
	m = n.(Model)
	if due == nil {
		t.Fatal("setup: no load is due")
	}
	if _, cmd := m.Update(taskDetailMsg{taskID: "TASK-001", messages: fixtureMessages()}); cmd != nil {
		t.Errorf("an unnumbered result started %v", results(cmd))
	}
}

// TestADueLoadWithoutATaskReadsNothing: a load that falls due after the
// task was left reads nothing.
func TestADueLoadWithoutATaskReadsNothing(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m.currentTaskID = ""
	if _, cmd := m.Update(detailDueMsg{}); cmd != nil {
		t.Errorf("a due load without a task ran %v", results(cmd))
	}
}

// isTaskDetail reports whether msg is a loaded task.
func isTaskDetail(msg tea.Msg) bool {
	_, ok := msg.(taskDetailMsg)
	return ok
}
