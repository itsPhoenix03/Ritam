package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// fragment is a piece of an agent's live output, as the bus publishes it.
func fragment(agent domain.AgentID, kind ports.ActivityKind, text string) domain.Event {
	return domain.Event{Type: domain.EvtAgentActivity, TaskID: "TASK-001", AgentID: agent, Summary: text,
		Details: map[string]string{"kind": string(kind)}}
}

// toolCall is a stored event of an agent's tool call.
func toolCall(agent domain.AgentID) domain.Event {
	return domain.Event{Type: domain.EvtToolCall, TaskID: "TASK-001", AgentID: agent, Summary: string(agent) + " Bash: go test"}
}

// summaries is the Summary of each event of a batch.
func summaries(b eventBatchMsg) []string {
	var out []string
	for _, e := range b.events {
		out = append(out, e.Summary)
	}
	return out
}

// receive takes the next value from ch, failing the test after five
// seconds.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("nothing came in five seconds")
		var zero T
		return zero
	}
}

// loadsOf names what the messages a command produced loaded, sorted.
func loadsOf(msgs []tea.Msg) []string {
	var out []string
	for _, msg := range msgs {
		switch msg.(type) {
		case tasksLoadedMsg:
			out = append(out, "tasks")
		case agentsLoadedMsg:
			out = append(out, "agents")
		case accessLoadedMsg:
			out = append(out, "access")
		case reviewLoadedMsg:
			out = append(out, "review")
		case approvalsLoadedMsg:
			out = append(out, "approvals")
		case spendLoadedMsg:
			out = append(out, "spend")
		case taskDetailMsg:
			out = append(out, "task")
		}
	}
	slices.Sort(out)
	return out
}

// TestTheForwarderMergesFragmentsPerAgent: an agent's fragments of one kind
// join while nothing else of that agent comes between them, however the
// agents interleave.
func TestTheForwarderMergesFragmentsPerAgent(t *testing.T) {
	f := newEventForwarder()
	first := fragment("opus", ports.ActivityText, "The cookie ")
	first.Timestamp = time.Now().Add(-time.Second)
	f.push(first)
	f.push(fragment("codex", ports.ActivityText, "Looking at "))
	f.push(fragment("opus", ports.ActivityText, "is set."))
	b, _ := f.take()
	if got := summaries(b); !slices.Equal(got, []string{"The cookie is set.", "Looking at "}) {
		t.Errorf("queued %q", got)
	}
	if !b.events[0].Timestamp.Equal(first.Timestamp) || first.Summary != "The cookie " {
		t.Errorf("the merge kept time %v and changed the first event to %q", b.events[0].Timestamp, first.Summary)
	}

	// A stored event is never merged, into or from, whatever its details
	// say; it is not live output.
	stored := toolCall("opus")
	stored.Details = map[string]string{"kind": string(ports.ActivityText)}
	for _, between := range []domain.Event{toolCall("opus"), stored, fragment("opus", ports.ActivityStatus, "working"),
		fragment("opus", ports.ActivityThinking, "hmm")} {
		f.push(fragment("opus", ports.ActivityText, "The cookie "))
		f.push(between)
		f.push(fragment("opus", ports.ActivityText, "is set."))
		if b, _ := f.take(); len(b.events) != 3 {
			t.Errorf("with %q between them the fragments merged: %q", between.Summary, summaries(b))
		}
	}
	f.push(fragment("opus", ports.ActivityTool, "Bash: ls"))
	f.push(fragment("opus", ports.ActivityTool, "Bash: pwd"))
	if b, _ := f.take(); len(b.events) != 2 {
		t.Errorf("two tool calls merged: %q", summaries(b))
	}
	other := fragment("opus", ports.ActivityText, "is set.")
	other.TaskID = "TASK-002"
	f.push(fragment("opus", ports.ActivityText, "The cookie "))
	f.push(other)
	if b, _ := f.take(); len(b.events) != 2 {
		t.Errorf("fragments of two tasks merged: %q", summaries(b))
	}

	f.push(fragment("opus", ports.ActivityText, strings.Repeat("a", maxEntryRunes)))
	f.push(fragment("opus", ports.ActivityText, "bc"))
	if b, _ := f.take(); len(b.events) != 1 || len(b.events[0].Summary) != maxEntryRunes ||
		!strings.HasSuffix(b.events[0].Summary, "abc") {
		t.Errorf("a long merge was not cut from the front to %d runes", maxEntryRunes)
	}
}

// TestTheForwarderDropsActivityFirst: a full queue drops live output first,
// and only then the oldest stored event, which makes the screen read
// everything again.
func TestTheForwarderDropsActivityFirst(t *testing.T) {
	f := newEventForwarder()
	f.push(fragment("opus", ports.ActivityText, "The cookie "))
	f.push(fragment("codex", ports.ActivityText, "Looking at "))
	for i := range 1034 {
		e := toolCall("opus")
		e.Summary = fmt.Sprint(i)
		f.push(e)
	}
	b, _ := f.take()
	if len(b.events) != maxQueuedEvents || b.dropped != 2 || b.lost != 10 || !b.resync {
		t.Fatalf("queued %d, dropped %d, lost %d, resync %v", len(b.events), b.dropped, b.lost, b.resync)
	}
	if first, last := b.events[0].Summary, b.events[len(b.events)-1].Summary; first != "10" || last != "1033" {
		t.Errorf("kept the events from %s to %s, want 10 to 1033", first, last)
	}

	// After a drop, a fragment still merges with its agent's newest event,
	// which has moved up the queue.
	f.push(fragment("opus", ports.ActivityText, "The cookie "))
	f.push(fragment("codex", ports.ActivityText, "Looking at "))
	for range maxQueuedEvents - 1 {
		f.push(toolCall("chair"))
	}
	f.push(fragment("codex", ports.ActivityText, "the code"))
	b, _ = f.take()
	if len(b.events) != maxQueuedEvents || b.events[0].Summary != "Looking at the code" || b.dropped != 1 || b.lost != 0 || b.resync {
		t.Errorf("queued %d from %q, dropped %d, lost %d, resync %v", len(b.events), b.events[0].Summary, b.dropped, b.lost, b.resync)
	}
}

// TestPushAfterCloseIsIgnored: once the program has ended, events are
// dropped and nothing wakes the sender.
func TestPushAfterCloseIsIgnored(t *testing.T) {
	f := newEventForwarder()
	f.push(toolCall("opus"))
	receive(t, f.wake)
	f.close()
	f.push(toolCall("opus"))
	if b, ok := f.take(); ok {
		t.Errorf("after close the queue holds %q", summaries(b))
	}
	select {
	case <-f.wake:
		t.Error("a push after close woke the sender")
	default:
	}
}

// TestTheForwarderSendsWhatCameWhileTheScreenWasBusy: while the program
// takes one batch, the events published meanwhile queue up and go as the
// next batch; stop ends the sender.
func TestTheForwarderSendsWhatCameWhileTheScreenWasBusy(t *testing.T) {
	f := newEventForwarder()
	sending, batches := make(chan struct{}), make(chan eventBatchMsg)
	stop := make(chan struct{})
	// The program is busy until the test takes the batch.
	go f.run(func(msg tea.Msg) { sending <- struct{}{}; batches <- msg.(eventBatchMsg) }, stop)
	f.push(toolCall("opus"))
	receive(t, sending)
	f.push(toolCall("codex"))
	f.push(toolCall("chair"))
	if b := receive(t, batches); !slices.Equal(summaries(b), []string{"opus Bash: go test"}) {
		t.Errorf("first batch %q", summaries(b))
	}
	receive(t, sending)
	if b := receive(t, batches); !slices.Equal(summaries(b), []string{"codex Bash: go test", "chair Bash: go test"}) {
		t.Errorf("second batch %q", summaries(b))
	}
	close(stop)
	receive(t, f.done)
}

// TestAResyncReloadsEverything: a batch that lost stored events reads
// everything the screen shows again, the task at once even while a load
// that events asked for runs. That read covers the events of the batch,
// so once it is back no other is due.
func TestAResyncReloadsEverything(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m, _ = event(m)
	n, cmd := m.Update(eventBatchMsg{events: []domain.Event{toolCall("opus")}, resync: true, dropped: 2, lost: 3})
	m = n.(Model)
	msgs := results(cmd)
	want := []string{"access", "agents", "approvals", "review", "spend", "task", "tasks"}
	if got := loadsOf(msgs); !slices.Equal(got, want) {
		t.Errorf("a resync loaded %v, want %v", got, want)
	}
	if !strings.Contains(m.statusLine, "dropped 5 events; reloaded") {
		t.Errorf("status %q", m.statusLine)
	}
	for _, msg := range msgs {
		if _, ok := msg.(taskDetailMsg); ok {
			if _, again := m.Update(msg); again != nil {
				t.Errorf("after the resync's read another is due: %v", results(again))
			}
		}
	}
}

// TestAResyncWithoutATaskReadsNoTask: with no task chosen there is no
// task to read again.
func TestAResyncWithoutATaskReadsNoTask(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m.currentTaskID = ""
	_, cmd := m.Update(eventBatchMsg{resync: true, lost: 1})
	if got := loadsOf(results(cmd)); slices.Contains(got, "task") {
		t.Errorf("a resync with no task loaded %v", got)
	}
}

// TestDroppedLiveOutputIsReported: a batch that dropped live output says
// so, and reads nothing again: that output was never stored.
func TestDroppedLiveOutputIsReported(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	n, cmd := m.Update(eventBatchMsg{dropped: 5})
	if status := n.(Model).statusLine; !strings.Contains(status, "5 lines of live output were dropped") {
		t.Errorf("status %q", status)
	}
	if msgs := results(cmd); len(msgs) != 0 {
		t.Errorf("dropped output started loads: %v", msgs)
	}
}

// TestABatchAppliesItsEventsInOrder: the events of a batch reach the
// screen in the order they were published.
func TestABatchAppliesItsEventsInOrder(t *testing.T) {
	m := populatedModel(newFakeService())
	n, _ := m.Update(eventBatchMsg{events: []domain.Event{
		fragment("codex", ports.ActivityText, "The cookie "), toolCall("opus"),
		fragment("codex", ports.ActivityText, "is set."),
	}})
	m = n.(Model)
	if buf := m.activity["codex"]; buf == nil || len(buf.entries) != 1 || buf.entries[0].text != "The cookie is set." {
		t.Errorf("codex's output reads %+v", buf)
	}
	if len(m.globalEvents) != 1 || m.globalEvents[0].Type != domain.EvtToolCall {
		t.Errorf("the stored events seen: %+v", m.globalEvents)
	}
}

// TestLiveOutputStartsTheSpinner: live output starts the screen's clock,
// alone or in a batch.
func TestLiveOutputStartsTheSpinner(t *testing.T) {
	out := fragment("codex", ports.ActivityText, "The cookie ")
	for _, msg := range []tea.Msg{domainEventMsg(out), eventBatchMsg{events: []domain.Event{out}}} {
		n, cmd := populatedModel(newFakeService()).Update(msg)
		if !n.(Model).tickerActive || !slices.ContainsFunc(results(cmd), func(msg tea.Msg) bool { _, ok := msg.(tickMsg); return ok }) {
			t.Errorf("live output as %T did not start the clock", msg)
		}
	}
}

// TestABatchStartsEachLoadOnce: twenty events that each ask for the task
// and the approvals read each once.
func TestABatchStartsEachLoadOnce(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	var b eventBatchMsg
	for range 20 {
		e := toolCall("opus")
		e.Details = map[string]string{"approval": "q1"}
		b.events = append(b.events, e)
	}
	_, cmd := m.Update(b)
	if got := loadsOf(results(cmd)); !slices.Equal(got, []string{"approvals", "task"}) {
		t.Errorf("the batch loaded %v, want the approvals and the task once each", got)
	}
	if n := svc.callCount("TaskMessages"); n != 1 {
		t.Errorf("the batch read the task %d times", n)
	}
}

// TestEachEventLoadsWhatItChanges: each event reads again what it says
// has changed, and nothing else.
func TestEachEventLoadsWhatItChanges(t *testing.T) {
	ev := func(typ domain.EventType, task domain.TaskID, details map[string]string) domain.Event {
		return domain.Event{Type: typ, TaskID: task, AgentID: "opus", Details: details}
	}
	approval := map[string]string{"approval": "q1"}
	cases := []struct {
		ev   domain.Event
		want []string
	}{
		{ev(domain.EvtAgentMessageSent, "TASK-001", nil), []string{"task"}},
		{ev(domain.EvtAgentMessageSent, "TASK-009", nil), nil},
		{ev(domain.EvtAgentStarted, "", nil), []string{"agents"}},
		{ev(domain.EvtAgentStarted, "TASK-001", nil), []string{"agents", "task"}},
		{ev(domain.EvtAgentStarted, "TASK-009", nil), nil},
		{ev(domain.EvtAccessLevel, "", nil), []string{"access"}},
		{ev(domain.EvtReviewMode, "", nil), []string{"review"}},
		{ev(domain.EvtToolApproval, "TASK-009", nil), []string{"approvals"}},
		{ev(domain.EvtToolCall, "TASK-009", approval), []string{"approvals"}},
		{ev(domain.EvtToolBlocked, "TASK-009", approval), []string{"approvals"}},
		{ev(domain.EvtToolCall, "TASK-009", nil), nil},
		{ev(domain.EvtAgentUsage, "TASK-009", nil), []string{"spend"}},
		{ev(domain.EvtLimitReached, "TASK-009", nil), []string{"spend"}},
		{ev(domain.EvtRunQueued, "TASK-009", nil), nil},
	}
	for _, typ := range []domain.EventType{domain.EvtTaskCreated, domain.EvtTaskStateChanged, domain.EvtTaskPaused,
		domain.EvtTaskResumed, domain.EvtTaskCancelled, domain.EvtTaskCompleted, domain.EvtTaskFailed,
		domain.EvtRunFailed, domain.EvtTaskReopened} {
		cases = append(cases, struct {
			ev   domain.Event
			want []string
		}{ev(typ, "TASK-009", nil), []string{"tasks"}})
	}
	for _, typ := range []domain.EventType{domain.EvtAgentRegistered, domain.EvtAgentStopped,
		domain.EvtAgentStateChanged, domain.EvtAgentFailed} {
		cases = append(cases, struct {
			ev   domain.Event
			want []string
		}{ev(typ, "", nil), []string{"agents"}})
	}
	for _, c := range cases {
		m := populatedModel(newFakeService())
		_, cmd := m.Update(domainEventMsg(c.ev))
		if got := loadsOf(results(cmd)); !slices.Equal(got, c.want) {
			t.Errorf("%s of %q loaded %v, want %v", c.ev.Type, c.ev.TaskID, got, c.want)
		}
	}
}
