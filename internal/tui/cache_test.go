package tui

import (
	"fmt"
	"math"
	"reflect"
	"runtime"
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

// allocated is what one call of f allocates.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestTheOpenRequestsFollowTheHistory: the ledger kept between frames is
// the domain ledger of the messages loaded last, and only the requests
// still waiting count as open. A question you ask shows as waiting until a
// load brings its answer.
func TestTheOpenRequestsFollowTheHistory(t *testing.T) {
	m := realisticModel(12)
	check := func(step string, open int) {
		t.Helper()
		ledger := domain.BuildLedger(m.messages)
		if got := m.ledger(); !reflect.DeepEqual(got, ledger) {
			t.Errorf("%s: the kept ledger has %d requests, the messages' %d", step, len(got), len(ledger))
		}
		if got := m.openRequests(); len(got) != open || !reflect.DeepEqual(got, domain.OpenRequests(ledger)) {
			t.Errorf("%s: %d requests open, want %d", step, len(got), open)
		}
	}
	load := func(msg *domain.Message) {
		n, _ := m.Update(taskDetailMsg{taskID: "TASK-001", messages: append(slices.Clone(m.messages), msg), events: m.events})
		m = n.(Model)
	}
	check("every question answered", 0)
	if len(m.ledger()) == 0 {
		t.Fatal("setup: no requests")
	}
	last := m.messages[len(m.messages)-1].Timestamp
	load(&domain.Message{ID: "Q", TaskID: "TASK-001", FromAgent: domain.HumanAgentID, ToAgent: "gemini",
		Type: domain.MsgQuestion, Content: "is the replay safe?", RequiresResponse: true, Timestamp: last.Add(time.Second)})
	check("you asked", 1)
	if screen := stripANSI(m.View()); !strings.Contains(screen, "waiting on gemini") {
		t.Errorf("your question is not shown as waiting:\n%s", screen)
	}
	load(&domain.Message{ID: "A", TaskID: "TASK-001", FromAgent: "gemini", ToAgent: domain.HumanAgentID,
		Type: domain.MsgAnswer, Content: "yes", InReplyTo: "Q", Timestamp: last.Add(2 * time.Second)})
	check("answered", 0)
}

// TestTheThinkingEntriesFollowTheAgents: the entries are built again when
// the agent at work changes, even when the new one began at the same
// moment, and when the same agent begins again at another moment.
func TestTheThinkingEntriesFollowTheAgents(t *testing.T) {
	m := realisticModel(12)
	m.liveSince = map[string]time.Time{}
	since := m.messages[len(m.messages)-1].Timestamp.Add(5 * time.Second)
	work := func(id domain.AgentID, at time.Time) {
		agents := slices.Clone(m.agents)
		for i := range agents {
			agents[i].State = domain.AgentStateIdle
			if agents[i].ID == id {
				agents[i].State = domain.AgentStateWorking
			}
		}
		m.agents = agents
		m.liveSince[liveKey(m.currentTaskID, id)] = at
	}
	check := func(step string, id domain.AgentID, at time.Time) {
		t.Helper()
		var got []convItem
		for _, it := range m.convItems() {
			if it.working != "" {
				got = append(got, it)
			}
		}
		if len(got) != 1 || got[0].working != id || !got[0].at.Equal(at) {
			t.Errorf("%s: the thinking entries are %+v, want %s's since %v", step, got, id, at)
		}
	}
	work("chair", since)
	check("chair at work", "chair", since)
	work("codex", since)
	check("codex at work from the same moment", "codex", since)
	work("codex", since.Add(3*time.Second))
	check("codex at work again, later", "codex", since.Add(3*time.Second))
}

// TestTheKeptLinesAreThoseOfTheText: the cache hands out what laying a
// message out now would give: when the glyphs change between counting the
// owners and drawing the lines, for the same message told at more length,
// and for the inspector at another width.
func TestTheKeptLinesAreThoseOfTheText(t *testing.T) {
	saved := asciiOnly
	t.Cleanup(func() { asciiOnly = saved })
	m := realisticModel(12)
	inner, _ := m.paneBox(paneConversation)
	yours := m.messages[0]
	if !strings.HasSuffix(youLines(yours, inner)[maxYouLines-1], gl().ellipsis) {
		t.Fatal("setup: your question fits; it must end in an ellipsis")
	}

	asciiOnly = true
	m.convView(inner)
	asciiOnly = false
	if got, want := m.shownText(yours, inner), messageShown(yours, inner); !slices.Equal(got, want) {
		t.Errorf("lines laid out with other glyphs: %q, want %q", got, want)
	}

	short := &domain.Message{ID: "S", FromAgent: domain.HumanAgentID, ToAgent: "codex", Content: "check the retry path"}
	longer := *short
	longer.Content += ", then the dedupe table, and tell me what each of them does with a replayed delivery"
	m.shownText(short, inner)
	if got, want := m.shownText(&longer, inner), messageShown(&longer, inner); !slices.Equal(got, want) {
		t.Errorf("the longer text shows %q, want %q", got, want)
	}

	report := m.messages[1]
	m.messageMarkdown(report, 50)
	if got, want := m.messageMarkdown(report, 80), renderMarkdown(report.Content, 80); plainLines(got) != plainLines(want) {
		t.Errorf("the inspector at 80 columns shows the report laid out for 50")
	}
}

// TestTheOwnersOfAShortReplyMatchTheRender: an agent's reply to you is
// counted as the prose it is shown as, not as text written by you: a short
// reply in a few markdown lines takes as many rows as it shows. The long
// rule in it is dropped from the prose but would wrap over two rows of
// the raw text, so the two counts differ.
func TestTheOwnersOfAShortReplyMatchTheRender(t *testing.T) {
	m := realisticModel(6)
	m.messages = append(m.messages, &domain.Message{ID: "R", TaskID: "TASK-001", FromAgent: "codex",
		ToAgent: domain.HumanAgentID, Type: domain.MsgAnswer,
		Content:   "**yes**, it is\n\n" + strings.Repeat("-", 120) + "\n\n- checked twice\n- replayed once",
		Timestamp: time.Now()})
	if n := len(forYouLines(m.messages[len(m.messages)-1], 100)); n != 1 {
		t.Fatalf("the reply shows %d lines, want 1", n)
	}
	items := m.convItems()
	_, want := m.convLines(items, 100)
	if got := convOwners(items, 100); !slices.Equal(got, want) {
		t.Errorf("convOwners counts %d lines, the render %d", len(got), len(want))
	}
}

// TestALongTokenOfYoursCostsLittlePerFrame: your own message, laid out
// once, adds little to each frame after, as a message to you does
// (TestALongTokenCostsLittlePerFrame).
func TestALongTokenOfYoursCostsLittlePerFrame(t *testing.T) {
	m := withToken(200_000)
	tok := m.messages[len(m.messages)-1]
	tok.FromAgent, tok.ToAgent, tok.Type = domain.HumanAgentID, m.agents[0].ID, domain.MsgQuestion
	without, with := bytesPerView(realisticModel(250)), bytesPerView(m)
	if with > without+256<<10 {
		t.Errorf("a frame with a 200 KB token of yours allocates %d bytes, %d more than without", with, with-without)
	}
}

// TestYourMessagesShowAsYouWroteThem: the conversation shows your own
// messages as written, markdown markers and all; only an agent's are read
// as markdown.
func TestYourMessagesShowAsYouWroteThem(t *testing.T) {
	m := populatedModel(newFakeService())
	m.messages = append(m.messages, &domain.Message{ID: "Y", TaskID: "TASK-001", FromAgent: domain.HumanAgentID,
		ToAgent: "opus", Type: domain.MsgQuestion, Content: "keep **v2** and `retry`", Timestamp: time.Now()})
	if screen := stripANSI(m.View()); !strings.Contains(screen, "keep **v2** and `retry`") {
		t.Errorf("your message is not shown as you wrote it:\n%s", screen)
	}
}

// TestAReloadLaysOutOnlyTheNewMessages: a load brings new pointers for the
// messages already shown, and the lines kept for them are used again, so
// the first frame after it lays out only the message it added.
func TestAReloadLaysOutOnlyTheNewMessages(t *testing.T) {
	m := realisticModel(1000)
	_ = m.View()
	msgs := make([]*domain.Message, 0, len(m.messages)+1)
	for _, msg := range m.messages {
		c := *msg
		msgs = append(msgs, &c)
	}
	msgs = append(msgs, &domain.Message{ID: "NEW", TaskID: "TASK-001", FromAgent: "codex", ToAgent: domain.HumanAgentID,
		Type: domain.MsgAnswer, Content: "done", Timestamp: time.Now()})
	n, _ := m.Update(taskDetailMsg{taskID: "TASK-001", messages: msgs, events: m.events})
	reloaded := n.(Model)
	fresh := reloaded
	fresh.cache = newViewCache()
	again, anew := allocated(func() { _ = reloaded.View() }), allocated(func() { _ = fresh.View() })
	if again > anew/2 {
		t.Errorf("the first frame after a reload allocates %d bytes, %.0f%% of the %d of a frame laid out anew",
			again, 100*float64(again)/float64(anew), anew)
	}
}

// TestTheEventsTabFollowsTheAgentsColours: the events tab colours an agent
// by its place in the team, so a load that reorders the team draws the
// lines again.
func TestTheEventsTabFollowsTheAgentsColours(t *testing.T) {
	t.Cleanup(withColourProfile(termenv.ANSI256))
	m := handPaced(realisticModel(60))
	m.center = tabEvents
	sameAsFresh(t, m, "events")
	agents := slices.Clone(m.agents)
	// Neither is the chair, which always takes the first colour.
	agents[1], agents[2] = agents[2], agents[1]
	n, _ := m.Update(agentsLoadedMsg{taskID: "TASK-001", agents: agents})
	m = n.(Model)
	sameAsFresh(t, m, "codex and gemini swapped")
}

// TestTheInspectorKeepsTheLastMessagesRead: the inspector keeps the
// markdown of the messages read last, and the oldest goes first.
func TestTheInspectorKeepsTheLastMessagesRead(t *testing.T) {
	m := realisticModel(30)
	for _, msg := range m.messages[:mdEntries+2] {
		m.messageMarkdown(msg, 50)
	}
	var kept, want []domain.MessageID
	for _, e := range m.cache.md {
		kept = append(kept, e.key.id)
	}
	for _, msg := range m.messages[2 : mdEntries+2] {
		want = append(want, msg.ID)
	}
	if !slices.Equal(kept, want) {
		t.Errorf("the inspector keeps %v, want %v", kept, want)
	}
}

// TestMovingTheSelectionCostDoesNotGrowWithHistory: j and a click in the
// conversation take the line owners from the cache, so, like a frame, they
// cost about the same in a long task as in a short one.
func TestMovingTheSelectionCostDoesNotGrowWithHistory(t *testing.T) {
	acts := []struct {
		name string
		act  func(Model)
	}{
		{"j", func(m Model) { m.moveConvSelection(1) }},
		{"a click", func(m Model) { m.clickCenter(2) }},
	}
	for _, a := range acts {
		cost := func(n int) uint64 {
			m := realisticModel(n)
			m.follow, m.convSel = false, len(m.convItems())/2
			_ = m.View()
			a.act(m)
			return allocated(func() { a.act(m) })
		}
		if small, large := cost(250), cost(2000); large > 2*small+64<<10 {
			t.Errorf("%s in 2000 messages allocates %d bytes, %.1f times the %d of 250",
				a.name, large, float64(large)/float64(small), small)
		}
	}
}

// TestAFrameCostsTheSameWhateverTheHistory: once the cache is filled, a
// frame of a long task allocates about what a frame of a short one does,
// whichever inspector it shows. What grows with the history (the entries,
// their owners, the request ledger) is built once per load, not per frame,
// and that holds for the header's and the inspectors' open requests too.
func TestAFrameCostsTheSameWhateverTheHistory(t *testing.T) {
	for _, s := range []inspectSubject{inspectMessage, inspectTask, inspectAgent} {
		cost := func(n int) uint64 { return bytesPerView(realisticModel(n).inspectNow(s)) }
		small, large := cost(250), cost(2000)
		t.Logf("inspector %v: %d bytes at 250 messages, %d at 2000", s, small, large)
		if large > small+64<<10 {
			t.Errorf("inspector %v: a frame of 2000 messages allocates %d bytes, %d more than one of 250",
				s, large, large-small)
		}
	}
}

// TestAMoreRowDoesNotWriteIntoTheKeptEvents: the events tab scrolled up ends
// with a "more" row, which must not land in the lines kept for the next
// frame: scrolled back down, the tab shows its events.
func TestAMoreRowDoesNotWriteIntoTheKeptEvents(t *testing.T) {
	m := handPaced(realisticModel(60))
	m.center = tabEvents
	m.setScroll(paneConversation, 3)
	_ = m.View()
	m.setScroll(paneConversation, 0)
	sameAsFresh(t, m, "scrolled back down")
}
