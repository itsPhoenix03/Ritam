package tui

import (
	"slices"
	"sync"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// maxQueuedEvents is the most events that wait for the screen. Three
// agents streaming publish about 40 activity events a second, and merging
// keeps one queued fragment per agent, so the queue fills only with other
// events, while the screen is stuck for many seconds. The number is
// reasoned, not measured.
const maxQueuedEvents = 1024

// eventBatchMsg hands the program the events published since the last
// batch, oldest first.
type eventBatchMsg struct {
	events []domain.Event
	// dropped counts the live-output events dropped because the queue was
	// full. They were never stored, so they are gone for good.
	dropped int
	// lost counts the stored events dropped because the queue was full, and
	// resync says that some were: everything shown is read again, which
	// brings them back.
	lost   int
	resync bool
}

// eventForwarder queues the events the bus publishes and hands them to the
// program in batches. The bus calls its handlers synchronously, and
// Program.Send waits until the program takes the message, which it does
// only once it has drawn the frame of the one before. Sent from the
// publisher's goroutine, each event would make the run loop, the review of
// every tool call and every approval question wait for the screen, and a
// slow screen could make a hook time out and refuse a call nobody looked
// at.
type eventForwarder struct {
	mu    sync.Mutex
	queue []domain.Event
	// last is the queue index of each agent's newest event, which is the
	// only one a fragment of that agent may merge into.
	last    map[domain.AgentID]int
	dropped int
	lost    int
	closed  bool
	// wake has room for one signal: the queue may hold something.
	wake chan struct{}
	// done is closed when run returns.
	done chan struct{}
}

// newEventForwarder returns an empty forwarder. Nothing reaches the program
// until run is started.
func newEventForwarder() *eventForwarder {
	return &eventForwarder{
		last: map[domain.AgentID]int{},
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
}

// push queues e for the program. It is the bus's handler: it never blocks
// and never calls into the program.
func (f *eventForwarder) push(e domain.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	if !f.merge(e) {
		if len(f.queue) >= maxQueuedEvents {
			f.dropOne()
		}
		f.queue = append(f.queue, e)
		f.last[e.AgentID] = len(f.queue) - 1
	}
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// merge joins a fragment of an agent's live output to that agent's newest
// queued event, when that is a fragment of the same kind for the same task,
// as the screen would join them (appendTask). It looks at the agent's
// newest event, not the queue's last: agents stream at once, so their
// fragments interleave. Any other event of the agent queued in between, a
// tool call or a status line, ends the run.
//
// The merged event is a new value that keeps the first fragment's time and
// its Details map, which the other subscribers share and nothing writes.
func (f *eventForwarder) merge(e domain.Event) bool {
	kind := ports.ActivityKind(e.Details["kind"])
	if e.Type != domain.EvtAgentActivity || !isFragmentKind(kind) {
		return false
	}
	i, ok := f.last[e.AgentID]
	if !ok {
		return false
	}
	prev := f.queue[i]
	if prev.Type != domain.EvtAgentActivity || ports.ActivityKind(prev.Details["kind"]) != kind || prev.TaskID != e.TaskID {
		return false
	}
	prev.Summary = trimRunesFront(prev.Summary+e.Summary, maxEntryRunes)
	f.queue[i] = prev
	return true
}

// dropOne makes room for one more event. Live output goes first: it was
// never stored, and losing some costs the least. When none is queued, the
// oldest event goes, and the screen must read everything again.
func (f *eventForwarder) dropOne() {
	i := slices.IndexFunc(f.queue, func(e domain.Event) bool { return e.Type == domain.EvtAgentActivity })
	if i >= 0 {
		f.dropped++
	} else {
		i = 0
		f.lost++
	}
	f.queue = slices.Delete(f.queue, i, i+1)
	clear(f.last)
	for j, e := range f.queue {
		f.last[e.AgentID] = j
	}
}

// take swaps the queue out as a batch; ok is false when nothing waits. A
// drop only makes room for an event, so the queue is never empty when
// something was dropped.
func (f *eventForwarder) take() (b eventBatchMsg, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queue) == 0 {
		return eventBatchMsg{}, false
	}
	b = eventBatchMsg{events: f.queue, dropped: f.dropped, lost: f.lost, resync: f.lost > 0}
	f.queue, f.dropped, f.lost = nil, 0, 0
	clear(f.last)
	return b, true
}

// run hands the queued events to send, in batches, until stop is closed.
// send is the program's Send, which waits while the program is busy: the
// queue grows meanwhile, instead of the publishers waiting.
func (f *eventForwarder) run(send func(tea.Msg), stop <-chan struct{}) {
	defer close(f.done)
	for {
		select {
		case <-stop:
			return
		case <-f.wake:
		}
		if b, ok := f.take(); ok {
			send(b)
		}
	}
}

// close stops taking events and drops what is queued.
func (f *eventForwarder) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	f.queue, f.dropped, f.lost = nil, 0, 0
	clear(f.last)
}
