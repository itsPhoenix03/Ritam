package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// The recap an agent gets when it has no memory of the task: the first
// time it is contacted mid-way through, or when its session was lost and is
// being rebuilt. RecapV1 is the transcript of the last messages it was party
// to (attachRecap). RecapV2 is where the task stands: its state, the
// decisions, what the agent owes and waits on, its latest messages, its
// change sets, and the latest of the conversation, in a few lines built
// from the record, within a byte budget. Fifteen raw messages said who
// talked; they did not say what is still owed, and an agent rebuilt in the
// middle of an exchange had to work that out from a transcript cut short.

// The recaps communication.recap chooses between (Communication.Recap).
const (
	RecapV1 = "v1"
	RecapV2 = "v2"
)

// DefaultRecapBytes bounds a RecapV2 recap when no bound is set.
const DefaultRecapBytes = 2000

// How much of each part a RecapV2 recap starts from, before its budget
// cuts it, and how much of each text it quotes. They are the newest of
// each: what an agent picking the task up needs first is what happened
// last.
const (
	recapConversation      = 6
	recapConversationChars = 200
	recapOwnMessages       = 3
	recapOwnChars          = 60
	recapRequestChars      = 160
	recapDecisions         = 3
	recapDecisionChars     = 120
	recapChangeSets        = 5
	recapFindings          = 3
	recapPathChars         = 80
)

// attachRecapV2 gives the recipient where the task stands (recapV2), for
// an agent that starts or rebuilds its session; the adapters drop it on a
// resumed turn, as they do the transcript.
func (o *Orchestrator) attachRecapV2(ctx context.Context, t *domain.Task, m *domain.Message) {
	history, err := o.storage.Messages.ListByTask(ctx, t.ID)
	if err != nil {
		o.log.Warn("build recap", "taskId", string(t.ID), "error", err)
		return
	}
	src := recapSource{task: t, self: m.ToAgent, skip: m.ID, history: history, shortIDs: o.comm.ShortIDs,
		budget: o.comm.RecapBytes, scrub: o.scrub}
	// A part that cannot be read is left out, and the rest is still worth
	// having: the messages, which say what is owed, were read.
	if o.storage.Decisions != nil {
		if src.decisions, err = o.storage.Decisions.ListByTask(ctx, t.ID); err != nil {
			o.log.Warn("read the decisions for a recap", "taskId", string(t.ID), "error", err)
		}
	}
	if o.storage.ChangeSets != nil {
		if src.changes, err = o.storage.ChangeSets.ListByTask(ctx, t.ID); err != nil {
			o.log.Warn("read the change sets for a recap", "taskId", string(t.ID), "error", err)
		}
	}
	r := recapV2(src)
	if r == "" {
		return
	}
	if m.Metadata == nil {
		m.Metadata = map[string]string{}
	}
	m.Metadata[ports.RecapMetadataKey] = r
}

// recapSource is what a RecapV2 recap is built from: the task's record as
// it stands, and for whom.
type recapSource struct {
	task *domain.Task
	self domain.AgentID
	// skip is the message being delivered, which the agent reads in full
	// below the recap.
	skip      domain.MessageID
	history   []*domain.Message
	decisions []*domain.Decision
	changes   []*domain.ChangeSet
	shortIDs  bool
	budget    int
	// scrub takes the planted secrets out of a path from a change set's
	// record, which, unlike a message, nothing refused for holding one.
	scrub func(string) string
}

// recapV2 is the recap of src.task for src.self, or "" when the agent was
// party to nothing yet. The same record gives the same bytes: everything in
// it is read from the record in the record's order, and times are clock
// times, not ages that change while the delivery waits.
//
// It holds only what the agent was party to, in every part, as the
// transcript does: a supporting agent sees the messages to or from it and
// the broadcasts; the decisions made by a FINAL_DECISION it was sent; what
// it owes and waits on among those messages; and the change sets it made
// or was asked to review, with their findings. The authority, responsible
// for the whole task, sees all of it. A message refused for carrying a
// planted secret is in no part, and an old note recorded as the human's is
// shown as the orchestrator's.
//
// Everything an agent or the human wrote -- message text, decisions, file
// names, findings -- is quoted on one line (recapQuote, recapPath, oneLine),
// so no line of it can pass for one of the recap's, a frame or a reply
// header. When the recap is over its budget, the conversation goes first,
// then the agent's own messages, the change sets and the decisions; what
// it waits on and, last, what it owes are cut only when nothing else is
// left. Each part the agent may have to act on says how much it left out.
func recapV2(src recapSource) string {
	authority := src.self == src.task.AuthorityAgent
	var seen []*domain.Message
	seenIDs := map[domain.MessageID]bool{}
	for _, h := range src.history {
		if h == nil || h.ID == src.skip || h.Metadata[domain.MetaHoneytoken] != "" {
			continue
		}
		if !authority && h.FromAgent != src.self && h.ToAgent != src.self && h.ToAgent != domain.BroadcastAgentID {
			continue
		}
		seen = append(seen, h)
		seenIDs[h.ID] = true
	}
	decisions := src.seenDecisions(seen, authority)
	changes := src.seenChanges(seen, authority)
	if len(seen) == 0 && len(decisions) == 0 && len(changes) == 0 {
		return ""
	}

	// quoted are the messages whose text a part above has quoted: a part
	// below names them without quoting them again. The parts below are cut
	// first, so what they point to is still there.
	quoted := map[domain.MessageID]bool{}
	owe := &recapPart{label: "You owe", newestFirst: true}
	wait := &recapPart{label: "You wait on", newestFirst: true}
	for _, r := range domain.OpenRequests(domain.BuildLedger(src.history)) {
		q := r.Message
		if !seenIDs[q.ID] {
			continue
		}
		switch {
		case q.ToAgent == src.self:
			owe.entries = append(owe.entries, src.owed(q))
		case q.FromAgent == src.self:
			wait.entries = append(wait.entries, fmt.Sprintf("%s %s to %s at %s: %s", src.id(q), q.Type, q.ToAgent,
				clock(q), recapQuote(q.Content, recapRequestChars)))
		default:
			continue
		}
		quoted[q.ID] = true
	}
	decided := &recapPart{label: "Decisions", inline: " · "}
	for _, d := range decisions {
		decided.entries = append(decided.entries, fmt.Sprintf("%s %s at %s: %s", d.ID,
			oneLine(strings.ToLower(string(d.Status))), d.Timestamp.Format("15:04"),
			recapQuote(d.Decision, recapDecisionChars)))
		for _, h := range seen {
			if h.Type == domain.MsgFinalDecision && h.FromAgent == d.Author && decisionText(h) == d.Decision {
				quoted[h.ID] = true
			}
		}
	}
	own := &recapPart{label: "Your recent messages", inline: " · ", quiet: true}
	var mine []*domain.Message
	for _, h := range seen {
		if h.FromAgent == src.self {
			mine = append(mine, h)
		}
	}
	for _, h := range newest(mine, recapOwnMessages) {
		own.entries = append(own.entries, fmt.Sprintf("%s %s%s", src.id(h), h.Type, quote(h, quoted, recapOwnChars, " ")))
		quoted[h.ID] = true
	}
	changed := &recapPart{label: "Changes", inline: "; "}
	for _, cs := range changes {
		changed.entries = append(changed.entries, recapChange(cs, src.self, src.scrub))
	}
	talk := &recapPart{label: "Recent conversation", quiet: true, of: len(seen)}
	for _, h := range newest(seen, recapConversation) {
		talk.entries = append(talk.entries, fmt.Sprintf("%s %s → %s %s%s", src.id(h), sender(h), h.ToAgent, h.Type,
			quote(h, quoted, recapConversationChars, ": ")))
	}

	head := fmt.Sprintf("%s\nTask: %s · authority %s · created %s · messages you were party to: %d\n",
		ports.RecapHeading, src.task.State, src.task.AuthorityAgent, src.task.CreatedAt.Format("15:04"), len(seen))
	layout := []*recapPart{decided, owe, wait, own, changed, talk}
	render := func() string {
		var b strings.Builder
		b.WriteString(head)
		for _, p := range layout {
			p.write(&b)
		}
		return strings.TrimRight(b.String(), "\n")
	}
	budget := src.budget
	if budget <= 0 {
		budget = DefaultRecapBytes
	}
	text := render()
	for _, p := range []*recapPart{talk, own, changed, decided, wait, owe} {
		for len(text) > budget && p.drop() {
			text = render()
		}
	}
	return cutTo(text, budget)
}

// seenDecisions are the task's decisions src.self may be shown, oldest
// first, the newest recapDecisions of them: every one for the authority,
// and for another agent those made by a FINAL_DECISION it was party to,
// which are known by their author and text (decisionText). A superseded
// decision is left out: the one that replaced it says where things stand.
func (src recapSource) seenDecisions(seen []*domain.Message, authority bool) []*domain.Decision {
	type made struct {
		author domain.AgentID
		text   string
	}
	sent := map[made]bool{}
	for _, h := range seen {
		if h.Type != domain.MsgFinalDecision {
			continue
		}
		sent[made{h.FromAgent, decisionText(h)}] = true
	}
	var out []*domain.Decision
	for _, d := range src.decisions {
		if d == nil || d.Status == domain.DecisionSuperseded {
			continue
		}
		if authority || sent[made{d.Author, d.Decision}] {
			out = append(out, d)
		}
	}
	return newest(out, recapDecisions)
}

// seenChanges are the task's change sets src.self may be shown, oldest
// first, the newest recapChangeSets of them: every one for the authority;
// for another agent, those it made and those it was asked to review. A
// change set made between turns is no agent's, and the authority's alone,
// as its findings are told to the authority alone.
func (src recapSource) seenChanges(seen []*domain.Message, authority bool) []*domain.ChangeSet {
	asked := map[domain.ChangeSetID]bool{}
	for _, h := range seen {
		if id, ok := domain.ReviewRequestOf(h); ok && h.ToAgent == src.self {
			asked[id] = true
		}
	}
	var out []*domain.ChangeSet
	for _, cs := range src.changes {
		if cs == nil {
			continue
		}
		if authority || cs.AgentID == src.self || asked[cs.ID] {
			out = append(out, cs)
		}
	}
	return newest(out, recapChangeSets)
}

// owed is one request src.self owes, as the recap lists it. A request for
// a review says what answers it, since its text, a list of files, says so
// only at its end.
func (src recapSource) owed(q *domain.Message) string {
	if cs, ok := domain.ReviewRequestOf(q); ok {
		return fmt.Sprintf("%s %s for %s from %s at %s: send a REVIEW with change=%s and a verdict", src.id(q),
			q.Type, cs.Short(), sender(q), clock(q), cs.Short())
	}
	return fmt.Sprintf("%s %s from %s at %s: %s", src.id(q), q.Type, sender(q), clock(q),
		recapQuote(q.Content, recapRequestChars))
}

// decisionText is the text of the decision a FINAL_DECISION makes, as
// proposeDecision records it: its "decision", or without one its content.
func decisionText(m *domain.Message) string {
	if text := m.Metadata["decision"]; text != "" {
		return text
	}
	return m.Content
}

// quote is m's text as a part quotes it, after sep, or a note that a part
// above has quoted it.
func quote(m *domain.Message, quoted map[domain.MessageID]bool, n int, sep string) string {
	if quoted[m.ID] {
		return " (above)"
	}
	return sep + recapQuote(m.Content, n)
}

// id is a message's id as this recipient's frames show it: its short id
// when short ids are on and it has one, its full id otherwise.
func (src recapSource) id(m *domain.Message) string {
	if src.shortIDs && m.ShortID != "" {
		return m.ShortID
	}
	return string(m.ID)
}

// sender is who sent m as the recap names it: a note recorded as the
// human's before the orchestrator had its own id is the orchestrator's.
func sender(m *domain.Message) domain.AgentID {
	if domain.FromOrchestrator(m) {
		return domain.OrchestratorID
	}
	return m.FromAgent
}

func clock(m *domain.Message) string { return m.Timestamp.Format("15:04") }

// recapChange is one change set as the recap lists it: its id, who made
// it, its state, and, while it is not over, what the checks found, the
// worst first.
func recapChange(cs *domain.ChangeSet, self domain.AgentID, scrub func(string) string) string {
	who := string(cs.AgentID)
	switch {
	case cs.External():
		who = "between turns"
	case cs.AgentID == self:
		who = "yours"
	}
	s := fmt.Sprintf("%s (%s) %s", cs.ID.Short(), who, oneLine(string(cs.State)))
	switch {
	case cs.State.IsTerminal():
	case !cs.Checked:
		s += ", not checked yet"
	case len(cs.Findings) == 0:
		s += ", no findings"
	default:
		found := slices.Clone(cs.Findings)
		slices.SortStableFunc(found, func(a, b domain.ChangeFinding) int { return b.Severity.Rank() - a.Severity.Rank() })
		var parts []string
		for i, f := range found {
			if i == recapFindings {
				parts = append(parts, fmt.Sprintf("%d more", len(found)-i))
				break
			}
			p := fmt.Sprintf("%s %s %s", oneLine(f.ID), oneLine(f.Check), oneLine(string(f.Severity)))
			if f.Path != "" {
				p += " " + recapPath(f.Path, scrub)
			}
			if f.Waived != "" {
				p += " (waived)"
			}
			parts = append(parts, p)
		}
		s += ": " + strings.Join(parts, ", ")
	}
	return s
}

// recapPath is a path from a change set's record as the recap shows it:
// with the planted secrets taken out, its last recapPathChars characters,
// and on one line, as a review request writes it (quotedPath).
func recapPath(p string, scrub func(string) string) string {
	if scrub != nil {
		p = scrub(p)
	}
	if r := []rune(p); len(r) > recapPathChars {
		p = "…" + string(r[len(r)-recapPathChars+1:])
	}
	return quotedPath(p)
}

// recapQuote is what an agent or the human wrote as the recap quotes it:
// its words on one line, at most n characters, Go-quoted. A line break in
// it, followed by a line made to look like the recap's own, a message's
// frame or a reply header, then starts no line of the recap, and the
// quotes keep its words apart from the orchestrator's.
func recapQuote(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n]) + "…"
	}
	return strconv.Quote(s)
}

// newest is the last n of items.
func newest[T any](items []T, n int) []T {
	if len(items) > n {
		return items[len(items)-n:]
	}
	return items
}

// recapPart is one part of a RecapV2 recap that its budget may shorten:
// its entries, oldest first, and how many of them the budget left out.
type recapPart struct {
	label   string
	entries []string
	cut     int
	// inline writes the entries on the label's line, joined by it; else
	// each entry is a line of its own.
	inline string
	// newestFirst leaves the newest entries out first, so what has been
	// owed longest stays; the other parts leave out the oldest first.
	newestFirst bool
	// quiet says nothing of what was left out: the conversation and the
	// agent's own messages are history, not something to act on.
	quiet bool
	// of is how many messages the conversation is the last of.
	of int
}

// drop leaves one more entry out, and reports false when none is left.
func (p *recapPart) drop() bool {
	if len(p.entries) == 0 {
		return false
	}
	if p.newestFirst {
		p.entries = p.entries[:len(p.entries)-1]
	} else {
		p.entries = p.entries[1:]
	}
	p.cut++
	return true
}

func (p *recapPart) write(b *strings.Builder) {
	left := ""
	if p.cut > 0 && !p.quiet {
		left = fmt.Sprintf("%d more not shown, for space", p.cut)
		if len(p.entries) == 0 {
			left = fmt.Sprintf("%d not shown, for space", p.cut)
		}
	}
	switch {
	case len(p.entries) == 0 && left == "":
	case len(p.entries) == 0:
		fmt.Fprintf(b, "%s: %s\n", p.label, left)
	case p.of > 0:
		fmt.Fprintf(b, "%s (the last %d of %d messages):\n", p.label, len(p.entries), p.of)
		for _, e := range p.entries {
			fmt.Fprintf(b, "  %s\n", e)
		}
	case p.inline != "":
		entries := p.entries
		if left != "" {
			entries = append(slices.Clone(entries), left)
		}
		fmt.Fprintf(b, "%s: %s\n", p.label, strings.Join(entries, p.inline))
	default:
		for _, e := range p.entries {
			fmt.Fprintf(b, "%s: %s\n", p.label, e)
		}
		if left != "" {
			fmt.Fprintf(b, "%s: %s\n", p.label, left)
		}
	}
}

// cutTo is text at most n bytes long: whole lines where any fit, else its
// first bytes up to a whole character. The budget's cuts leave the heading
// and the task's line; only a budget too small for those reaches here.
func cutTo(text string, n int) string {
	if len(text) <= n {
		return text
	}
	if i := strings.LastIndexByte(text[:n+1], '\n'); i > 0 {
		return text[:i]
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}
