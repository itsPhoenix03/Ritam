package tui

import (
	"slices"

	"ritam/internal/domain"
)

// viewCache keeps what is derived from the task's history between frames.
// View runs after every message the program handles (each key, event and
// spinner tick), but the history changes only when a load replaces
// m.messages or m.events, and a loaded message is never edited. Without it,
// every frame sorted the whole conversation, built the request ledger
// several times and wrapped every message to or from the human, so a frame
// of a long task cost tens of milliseconds and megabytes.
//
// Nothing here depends on the clock (relative times, countdowns, spinners),
// the selection, scroll offsets, focus or the active pane: those are worked
// out on every frame, from what is kept here. What it hands out is shared
// with the next frame, so callers must not change it.
//
// The Model holds it through a pointer, shared by every copy, because View
// has a value receiver. Each part is nil until first built.
type viewCache struct {
	ledger *ledgerPart
	items  *itemsPart
	owners *ownersPart
	events *eventsPart

	// The lines the conversation shows of each of your messages and each
	// message to you (youLines, forYouLines), for one inner width and glyph
	// set.
	shownFor shownScope
	shown    map[shownKey][]string

	// renderMarkdown of the messages the inspector showed last, newest last.
	md []mdEntry
}

// newViewCache is an empty cache.
func newViewCache() *viewCache { return &viewCache{} }

// viewCacheOf is m's cache. A Model built without newModel has none, and
// gets an empty one that serves one call and is not kept.
func (m Model) viewCacheOf() *viewCache {
	if m.cache != nil {
		return m.cache
	}
	return newViewCache()
}

// listKey identifies a list of messages or events by its backing array and
// length. A load brings a new list; a list that grows in place (an
// incremental load) keeps its array and gets longer. Holding the array
// keeps it alive, so a new list can never reuse its address. Nothing writes
// into a loaded list.
type listKey[T any] struct {
	data *T // &list[0]
	n    int
}

func keyOf[T any](list []T) listKey[T] {
	if len(list) == 0 {
		return listKey[T]{}
	}
	return listKey[T]{data: &list[0], n: len(list)}
}

// ledgerPart is the request ledger of the messages it names, and the open
// requests in it.
type ledgerPart struct {
	msgs   listKey[*domain.Message]
	ledger []domain.Request
	open   []domain.Request
}

// itemsPart is the conversation's entries (convItems) and what they were
// built from. gen counts the rebuilds, so that owners know which entries
// they were counted from.
type itemsPart struct {
	msgs    listKey[*domain.Message]
	events  listKey[domain.Event]
	filter  domain.AgentID
	working []convItem
	items   []convItem
	gen     int
}

// ownersPart is the entry each conversation line belongs to (convOwners),
// for the entries of one generation at one inner width.
type ownersPart struct {
	gen, inner int
	owners     []int
}

// eventsPart is the events tab's lines (eventLines) and what they were
// built from.
type eventsPart struct {
	events listKey[domain.Event]
	agents listKey[domain.Agent] // a load of the agents replaces the slice
	inner  int
	ascii  bool
	lines  []line
}

// shownScope is what a message's shown lines depend on beside its text.
type shownScope struct {
	inner int
	ascii bool
}

// shownKey names one message's text. Message IDs are unique, and a stored
// message never changes, so its ID and length identify the text across
// loads, which bring new pointers for the same messages.
type shownKey struct {
	id  domain.MessageID
	len int
}

// mdEntry is renderMarkdown of one message at one width.
type mdEntry struct {
	key   mdKey
	lines []line
}

type mdKey struct {
	id    domain.MessageID
	len   int
	width int
	ascii bool
}

// mdEntries is how many rendered messages the cache keeps for the
// inspector: enough to step back and forth between a few.
const mdEntries = 8

// ledger returns the current task's request ledger, built again only when
// the messages change.
func (m Model) ledger() []domain.Request {
	return m.viewCacheOf().ledgerOf(m).ledger
}

// openRequests returns the requests of the ledger still open.
func (m Model) openRequests() []domain.Request {
	return m.viewCacheOf().ledgerOf(m).open
}

func (c *viewCache) ledgerOf(m Model) *ledgerPart {
	if k := keyOf(m.messages); c.ledger == nil || c.ledger.msgs != k {
		ledger := domain.BuildLedger(m.messages)
		c.ledger = &ledgerPart{msgs: k, ledger: ledger, open: domain.OpenRequests(ledger)}
	}
	return c.ledger
}

// convItems returns the current task's conversation, oldest first,
// honouring the agent filter. It is built again only when the history, the
// filter or the working entries change.
func (m Model) convItems() []convItem {
	return m.viewCacheOf().itemsOf(m).items
}

func (c *viewCache) itemsOf(m Model) *itemsPart {
	msgs, events, working := keyOf(m.messages), keyOf(m.events), m.workingItems()
	p := c.items
	if p == nil || p.msgs != msgs || p.events != events || p.filter != m.streamFilter ||
		!slices.EqualFunc(p.working, working, sameWorking) {
		gen := 1
		if p != nil {
			gen = p.gen + 1
		}
		c.items = &itemsPart{msgs: msgs, events: events, filter: m.streamFilter, working: working,
			items: m.buildConvItems(working), gen: gen}
	}
	return c.items
}

// sameWorking reports whether two working entries are the same agent's
// turn, begun at the same moment.
func sameWorking(a, b convItem) bool { return a.working == b.working && a.at.Equal(b.at) }

// convView returns the conversation's entries and, for an inner width, the
// entry each of its lines belongs to (convOwners), from the cache.
func (m Model) convView(inner int) ([]convItem, []int) {
	c := m.viewCacheOf()
	items := c.itemsOf(m)
	if p := c.owners; p == nil || p.gen != items.gen || p.inner != inner {
		c.pruneShown(m)
		scope := shownScope{inner: inner, ascii: asciiOnly}
		owners := ownersOf(items.items, func(msg *domain.Message) int { return len(c.shownOf(msg, scope)) })
		c.owners = &ownersPart{gen: items.gen, inner: inner, owners: owners}
	}
	return items.items, c.owners.owners
}

// shownText returns the lines the conversation shows of msg, one of yours
// or one to you, at an inner width, from the cache.
func (m Model) shownText(msg *domain.Message, inner int) []string {
	return m.viewCacheOf().shownOf(msg, shownScope{inner: inner, ascii: asciiOnly})
}

func (c *viewCache) shownOf(msg *domain.Message, scope shownScope) []string {
	// A message without an ID cannot be told from another of the same
	// length, so it is laid out each time.
	if msg.ID == "" {
		return messageShown(msg, scope.inner)
	}
	if c.shown == nil || c.shownFor != scope {
		c.shown, c.shownFor = map[shownKey][]string{}, scope
	}
	k := shownKey{id: msg.ID, len: len(msg.Content)}
	if l, ok := c.shown[k]; ok {
		return l
	}
	l := messageShown(msg, scope.inner)
	c.shown[k] = l
	return l
}

// pruneShown keeps the shown lines of the messages still in the history
// only, so that the map does not outgrow it.
func (c *viewCache) pruneShown(m Model) {
	keep := make(map[shownKey][]string, len(c.shown))
	for _, msg := range m.messages {
		if msg == nil {
			continue
		}
		k := shownKey{id: msg.ID, len: len(msg.Content)}
		if l, ok := c.shown[k]; ok {
			keep[k] = l
		}
	}
	c.shown = keep
}

// messageShown is what the conversation shows of msg's text: your own
// messages as written, any other as plain prose.
func messageShown(msg *domain.Message, inner int) []string {
	if humanAuthored(msg) {
		return youLines(msg, inner)
	}
	return forYouLines(msg, inner)
}

// eventLines returns the current task's audit log at an inner width, built
// again only when the events, the agents, the width or the glyphs change.
func (m Model) eventLines(inner int) []line {
	c := m.viewCacheOf()
	events, agents := keyOf(m.events), keyOf(m.agents)
	if p := c.events; p == nil || p.events != events || p.agents != agents || p.inner != inner || p.ascii != asciiOnly {
		c.events = &eventsPart{events: events, agents: agents, inner: inner, ascii: asciiOnly,
			lines: m.buildEventLines(inner)}
	}
	return c.events.lines
}

// messageMarkdown returns renderMarkdown of msg's text at a width, for the
// inspector, from the cache.
func (m Model) messageMarkdown(msg *domain.Message, width int) []line {
	if msg.ID == "" {
		return renderMarkdown(msg.Content, width)
	}
	c := m.viewCacheOf()
	k := mdKey{id: msg.ID, len: len(msg.Content), width: width, ascii: asciiOnly}
	for _, e := range c.md {
		if e.key == k {
			return e.lines
		}
	}
	lines := renderMarkdown(msg.Content, width)
	if len(c.md) == mdEntries {
		c.md = slices.Delete(c.md, 0, 1)
	}
	c.md = append(c.md, mdEntry{key: k, lines: lines})
	return lines
}
