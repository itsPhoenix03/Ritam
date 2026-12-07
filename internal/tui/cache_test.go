package tui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/muesli/termenv"

	"ritam/internal/domain"
)

// sameAsFresh fails the test when m's View differs from the View of a copy
// with an empty cache. A frame can differ from the next by the clock alone
// (a second ticking over between the two), so a difference counts only when
// it holds three times running; a stale cache holds every time.
func sameAsFresh(t *testing.T, m Model, step string) {
	t.Helper()
	var got, want string
	for range 3 {
		fresh := m
		fresh.cache = newViewCache()
		if got, want = m.View(), fresh.View(); got == want {
			return
		}
	}
	t.Fatalf("%s: the cache changed the screen:\n%s\nwant\n%s", step, stripANSI(got), stripANSI(want))
}

// TestTheCacheNeverChangesWhatIsShown: through loads, resizes, the filter,
// the selection, the glyphs, an agent starting to work and the events tab,
// every frame drawn with the cache is the frame drawn without it. Colour is
// on, so that a change of the agents' colours shows.
func TestTheCacheNeverChangesWhatIsShown(t *testing.T) {
	saved := asciiOnly
	t.Cleanup(func() { asciiOnly = saved })
	t.Cleanup(withColourProfile(termenv.ANSI256))
	m := handPaced(realisticModel(120))
	for i := range m.agents {
		m.agents[i].State = domain.AgentStateIdle
	}
	load := func(step string, msgs []*domain.Message, events []domain.Event) {
		t.Helper()
		n, _ := m.Update(taskDetailMsg{taskID: "TASK-001", messages: msgs, events: events})
		m = n.(Model)
		sameAsFresh(t, m, step)
	}
	sameAsFresh(t, m, "first frame")
	sameAsFresh(t, m, "second frame")

	// The selection, back through more messages than the inspector keeps.
	m.follow = false
	m.convSel = len(m.convItems()) - 1
	for i := range 12 {
		m, _ = key(m, "k")
		sameAsFresh(t, m, fmt.Sprintf("k %d", i+1))
	}
	m, _ = key(m, "j")
	sameAsFresh(t, m, "j")

	// New messages, one an open question to an agent, and new events.
	last := m.messages[len(m.messages)-1].Timestamp
	at := func(s int) time.Time { return last.Add(time.Duration(s) * time.Second) }
	load("a load", append(slices.Clone(m.messages),
		&domain.Message{ID: "N1", TaskID: "TASK-001", FromAgent: domain.HumanAgentID, ToAgent: m.agents[0].ID,
			Type: domain.MsgQuestion, Content: strings.Repeat("is the replay safe? ", 12), Timestamp: at(1)},
		&domain.Message{ID: "N2", TaskID: "TASK-001", FromAgent: m.agents[1].ID, ToAgent: domain.HumanAgentID,
			Type: domain.MsgAnswer, Content: "**yes**, it is\n\n- checked twice", Timestamp: at(2)}),
		append(slices.Clone(m.events), domain.Event{ID: "EN", Type: domain.EvtCheckpoint, TaskID: "TASK-001",
			Timestamp: at(3), Summary: "checkpoint after the replay"}))
	m.follow = true
	sameAsFresh(t, m, "following the load")

	// A load that changes only a message between the first and the last,
	// and then the same message again with a longer text.
	msgs := slices.Clone(m.messages)
	mid := len(msgs) - 2
	msgs[mid] = &domain.Message{ID: "R1", TaskID: "TASK-001", FromAgent: m.agents[2].ID, ToAgent: domain.HumanAgentID,
		Type: domain.MsgAnswer, Content: "a different answer", Timestamp: msgs[mid].Timestamp}
	load("a message replaced", msgs, m.events)
	// Selected, so that the inspector shows it too.
	m = selectMessage(t, m, "R1")
	sameAsFresh(t, m, "the replaced message selected")
	msgs = slices.Clone(msgs)
	again := *msgs[mid]
	again.Content += ", told at more length"
	msgs[mid] = &again
	load("the same message, longer", msgs, m.events)
	m.follow = true

	// A list that grows in place keeps its backing array.
	grown := make([]*domain.Message, len(m.messages), len(m.messages)+4)
	copy(grown, m.messages)
	load("messages with room to grow", grown, m.events)
	load("messages grown in place", append(grown, nil, &domain.Message{ID: "N3", TaskID: "TASK-001",
		FromAgent: m.agents[0].ID, ToAgent: domain.HumanAgentID, Type: domain.MsgAnswer, Content: "grown",
		Timestamp: at(4)}), m.events)

	n, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = n.(Model)
	sameAsFresh(t, m, "narrower")

	m.streamFilter = m.agents[1].ID
	sameAsFresh(t, m, "filtered")
	m.streamFilter = ""
	sameAsFresh(t, m, "filter cleared")

	// A list in the inspector, whose bullet is a glyph.
	m = selectMessage(t, m, "N2")
	asciiOnly = !saved
	sameAsFresh(t, m, "other glyphs")
	asciiOnly = saved
	sameAsFresh(t, m, "glyphs back")
	m.follow = true

	agents := slices.Clone(m.agents)
	agents[0].State = domain.AgentStateWorking
	n, _ = m.Update(agentsLoadedMsg{taskID: "TASK-001", agents: agents})
	m = n.(Model)
	if !slices.ContainsFunc(m.convItems(), func(it convItem) bool { return it.working == agents[0].ID }) {
		t.Fatal("setup: the agent has no thinking entry")
	}
	sameAsFresh(t, m, "an agent working")
	m.liveSince[liveKey(m.currentTaskID, agents[0].ID)] = at(-30)
	sameAsFresh(t, m, "its turn begun at another time")

	// The events tab, scrolled up so that its window ends before the last
	// line and a "more" row follows it.
	m.center = tabEvents
	sameAsFresh(t, m, "events")
	m.setScroll(paneConversation, 3)
	sameAsFresh(t, m, "events scrolled")
	sameAsFresh(t, m, "events scrolled, again")
	m.setScroll(paneConversation, 0)
	load("new events", m.messages, append(slices.Clone(m.events), domain.Event{ID: "EN2",
		Type: domain.EvtToolCall, TaskID: "TASK-001", AgentID: m.agents[0].ID, Timestamp: at(5), Summary: "go vet"}))
	roomy := make([]domain.Event, len(m.events), len(m.events)+4)
	copy(roomy, m.events)
	load("events with room to grow", m.messages, roomy)
	load("events grown in place", m.messages, append(roomy, domain.Event{ID: "EN3", Type: domain.EvtCheckpoint,
		TaskID: "TASK-001", Timestamp: at(6), Summary: "checkpoint after go test"}))
	agents = slices.Clone(m.agents)
	agents[0], agents[1] = agents[1], agents[0]
	n, _ = m.Update(agentsLoadedMsg{taskID: "TASK-001", agents: agents})
	m = n.(Model)
	sameAsFresh(t, m, "the agents in another order")
	n, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	m = n.(Model)
	sameAsFresh(t, m, "events, narrower")
	asciiOnly = !saved
	sameAsFresh(t, m, "events, other glyphs")
	asciiOnly = saved
	m.center = tabConversation
	sameAsFresh(t, m, "the conversation after the events' loads")
}

// selectMessage selects the conversation entry of the message id.
func selectMessage(t *testing.T, m Model, id domain.MessageID) Model {
	t.Helper()
	i := slices.IndexFunc(m.convItems(), func(it convItem) bool { return it.msg != nil && it.msg.ID == id })
	if i < 0 {
		t.Fatalf("setup: no entry for %s", id)
	}
	m.follow, m.convSel = false, i
	return m
}

// TestConvOwnersMatchTheRender: the owners counted without rendering, and
// those the cache counts from the lines it keeps, are the render's, line by
// line.
func TestConvOwnersMatchTheRender(t *testing.T) {
	m := realisticModel(300)
	// A final decision to everyone shows its text too.
	m.messages = append(m.messages, &domain.Message{ID: "FD", TaskID: "TASK-001", FromAgent: m.agents[0].ID,
		Type: domain.MsgFinalDecision, Content: strings.Repeat("ship the v2 envelope with the retry header. ", 9),
		Timestamp: time.Now()})
	items := m.convItems()
	for _, inner := range []int{60, 100, 160} {
		_, want := m.convLines(items, inner)
		if got := convOwners(items, inner); !slices.Equal(got, want) {
			t.Errorf("inner %d: convOwners has %d lines, the render %d, or they differ", inner, len(got), len(want))
		}
		cached, owners := m.convView(inner)
		if !slices.Equal(owners, want) || len(cached) != len(items) {
			t.Errorf("inner %d: the cache's owners have %d lines, the render %d, or they differ", inner, len(owners), len(want))
		}
	}
}

// withToken is realisticModel(250) with a message to the human that holds
// one word of n bytes.
func withToken(n int) Model {
	m := realisticModel(250)
	m.messages = append(m.messages, &domain.Message{ID: "TOK", TaskID: "TASK-001", FromAgent: m.agents[0].ID,
		ToAgent: domain.HumanAgentID, Type: domain.MsgAnswer, Content: strings.Repeat("QUJD", n/4),
		Timestamp: time.Now()})
	return m
}

// TestALongTokenCostsLittlePerFrame: a 50 KB token in a message to the
// human, laid out once, adds little to each frame after.
func TestALongTokenCostsLittlePerFrame(t *testing.T) {
	without, with := bytesPerView(realisticModel(250)), bytesPerView(withToken(50_000))
	if with > without+256<<10 {
		t.Errorf("a frame with a 50 KB token allocates %d bytes, %d more than without", with, with-without)
	}
}

// TestTheFirstFrameWithALongTokenIsQuick: the first frame with a 200 KB
// token takes less than eight times as long as with a 50 KB one: laying a
// token out is linear in its length.
func TestTheFirstFrameWithALongTokenIsQuick(t *testing.T) {
	first := func(n int) time.Duration {
		best := time.Duration(math.MaxInt64)
		for range 3 {
			m := withToken(n)
			start := time.Now()
			_ = m.View()
			best = min(best, time.Since(start))
		}
		return best
	}
	small, large := first(50_000), first(200_000)
	if large > 8*small {
		t.Errorf("the first frame with a 200 KB token took %v, %.1f times the %v with 50 KB",
			large, float64(large)/float64(small), small)
	}
}

// TestEqualTimesKeepTheirOrder: entries with the same time keep the order
// of their sources: messages as listed, then events, then working entries.
// There are enough of them, out of order, for an unstable sort to show.
func TestEqualTimesKeepTheirOrder(t *testing.T) {
	m := realisticModel(0)
	at := time.Now().Add(-time.Minute)
	var early, late, evEarly, evLate []string
	for i := range 40 {
		id, when := fmt.Sprintf("M%02d", i), at
		if i%2 == 1 {
			when = at.Add(-time.Second)
			early = append(early, id)
		} else {
			late = append(late, id)
		}
		m.messages = append(m.messages, &domain.Message{ID: domain.MessageID(id), TaskID: "TASK-001",
			FromAgent: "chair", ToAgent: "codex", Type: domain.MsgQuestion, Timestamp: when})
		id, when = fmt.Sprintf("E%02d", i), at
		if i%3 == 0 {
			when = at.Add(-2 * time.Second)
			evEarly = append(evEarly, id)
		} else {
			evLate = append(evLate, id)
		}
		m.events = append(m.events, domain.Event{ID: domain.EventID(id), Type: domain.EvtCheckpoint,
			TaskID: "TASK-001", Timestamp: when})
	}
	working := []convItem{{at: at, working: "gemini"}}
	var got []string
	for _, it := range m.buildConvItems(working) {
		switch {
		case it.msg != nil:
			got = append(got, string(it.msg.ID))
		case it.ev != nil:
			got = append(got, string(it.ev.ID))
		default:
			got = append(got, string(it.working))
		}
	}
	want := slices.Concat(evEarly, early, late, evLate, []string{"gemini"})
	if !slices.Equal(got, want) {
		t.Errorf("order %v,\nwant %v", got, want)
	}
}

// TestTheCacheKeepsLittle: the shown lines are kept only for messages
// still in the history, the inspector's markdown for the last few
// messages, and a message without an ID is never taken for another.
func TestTheCacheKeepsLittle(t *testing.T) {
	m := realisticModel(60)
	inner, _ := m.paneBox(paneConversation)
	m.convView(inner)
	all := len(m.cache.shown)
	if all == 0 {
		t.Fatal("setup: nothing kept")
	}
	m.messages = slices.Clone(m.messages[30:])
	m.convView(inner)
	if kept := len(m.cache.shown); kept == 0 || kept >= all {
		t.Errorf("after half the messages went: %d of %d entries kept", kept, all)
	}
	for _, msg := range m.messages[:mdEntries+2] {
		if got, want := m.messageMarkdown(msg, 50), renderMarkdown(msg.Content, 50); plainLines(got) != plainLines(want) {
			t.Errorf("%s: the markdown differs from a fresh render", msg.ID)
		}
	}
	if len(m.cache.md) != mdEntries || m.cache.md[mdEntries-1].key.id != m.messages[mdEntries+1].ID {
		t.Errorf("the inspector's markdown: %d entries, the newest last", len(m.cache.md))
	}
	a := &domain.Message{FromAgent: domain.HumanAgentID, ToAgent: "codex", Content: "first text"}
	b := &domain.Message{FromAgent: domain.HumanAgentID, ToAgent: "codex", Content: "other text"}
	if x, y := m.shownText(a, inner), m.shownText(b, inner); slices.Equal(x, y) {
		t.Errorf("two messages without an ID share their lines: %q", x)
	}
	if x, y := m.messageMarkdown(a, 50), m.messageMarkdown(b, 50); plainLines(x) == plainLines(y) {
		t.Errorf("two messages without an ID share their markdown: %q", plainLines(x))
	}
}
