package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"ritam/internal/agents/core"
	"ritam/internal/domain"
	"ritam/internal/knowledge"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// knowledgeRig is the board rig with a knowledge store: each turn it hands
// over carries a message whose text is the query the knowledge is found
// for.
type knowledgeRig struct {
	*boardRig
	kn *knowledge.Store
}

func newKnowledgeRig(t *testing.T, comm Communication) *knowledgeRig {
	t.Helper()
	gw := &boardGateway{}
	store := storage.NewInMemory()
	kn := knowledge.New(store.Knowledge)
	o := New(Deps{Storage: *store, Agents: gw, Communication: comm, Knowledge: kn})
	task := &domain.Task{ID: "TASK-1", Title: "Fix the logout cookie", AuthorityAgent: "opus",
		Participants: []domain.AgentID{"opus", "codex", "sonnet"}, AgentUsage: map[domain.AgentID]domain.AgentUsage{}}
	o.openInbox(task.ID)
	return &knowledgeRig{boardRig: &boardRig{t: t, o: o, gw: gw, task: task, ib: o.inbox(task.ID)}, kn: kn}
}

// put records an entry of the task's, later than any before it: entries
// that score the same rank newest first.
func (r *knowledgeRig) put(title, body string) *domain.KnowledgeEntry {
	r.t.Helper()
	time.Sleep(2 * time.Millisecond)
	e, err := r.kn.Put(context.Background(), &domain.KnowledgeEntry{Category: domain.KnowledgeInvestigation,
		TaskID: r.task.ID, Title: title, Body: body})
	if err != nil {
		r.t.Fatal(err)
	}
	return e
}

// ask hands agent a turn whose message is query, and returns what it was
// sent.
func (r *knowledgeRig) ask(agent domain.AgentID, query string) domain.Message {
	r.t.Helper()
	m := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "opus", ToAgent: agent,
		Type: domain.MsgQuestion, Content: query, Timestamp: time.Now()}
	n := r.gw.count()
	r.o.deliverInbox(context.Background(), r.task, nil, agent, []*domain.Message{m}, sentBoard{}, false)
	if r.gw.count() != n+1 {
		r.t.Fatalf("%s was handed %d turns, want 1", agent, r.gw.count()-n)
	}
	return r.gw.at(n)
}

// turn hands agent a turn and completes it as a resumed one.
func (r *knowledgeRig) turn(agent domain.AgentID, query string) domain.Message {
	m := r.ask(agent, query)
	r.complete(agent, ports.PromptTurn)
	return m
}

// resumed and opened are the knowledge m shows in a prompt that continues
// the agent's session, and in one that opens it.
func resumed(m domain.Message) string {
	return section(core.RenderTurn(nil, m, core.Dialect{Marker: "@@ORCH"}, "", domain.RoleImplementer))
}

func opened(m domain.Message) string {
	return section(core.RenderBrief(nil, m, core.Dialect{Marker: "@@ORCH"}, "", domain.RoleImplementer))
}

// section is the knowledge a prompt shows, heading included, or "".
func section(prompt string) string {
	for _, h := range []string{ports.KnowledgeNewHeading, "RELEVANT PROJECT KNOWLEDGE"} {
		if i := strings.Index(prompt, h); i >= 0 {
			rest := prompt[i:]
			if j := strings.Index(rest, "\n\n"); j >= 0 {
				rest = rest[:j]
			}
			return rest
		}
	}
	return ""
}

// TestKnowledgeNotRepeatedInSession: an entry the agent's session was
// shown is not shown again in it; one it was not is shown under the new
// heading; and with nothing new no knowledge is shown at all. A prompt that
// opens a session shows all of it every time.
func TestKnowledgeNotRepeatedInSession(t *testing.T) {
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	r.put("Two-heap design", "Rev 4 has the two-heap design.")
	first := r.turn("codex", "heap")
	if got := resumed(first); !strings.Contains(got, "RELEVANT PROJECT KNOWLEDGE") || !strings.Contains(got, "Two-heap design") {
		t.Fatalf("what the session holds is not known yet, so the first turn shows all of it:\n%s", got)
	}
	if _, ok := first.Metadata[ports.KnowledgeNewMetadataKey]; ok {
		t.Error("the first turn carries knowledge as new while the session is unknown")
	}

	second := r.turn("codex", "heap")
	if second.Metadata[ports.KnowledgeNewMetadataKey] != ports.KnowledgeNothingNew || resumed(second) != "" {
		t.Errorf("the second turn repeats knowledge the session holds: %q\n%s",
			second.Metadata[ports.KnowledgeNewMetadataKey], resumed(second))
	}
	if !strings.Contains(opened(second), "Two-heap design") {
		t.Errorf("a prompt that opens a session must show all the knowledge:\n%s", opened(second))
	}

	r.put("Old heap", "The old heap is gone since rev 3.")
	third := r.turn("codex", "heap")
	got := resumed(third)
	if !strings.HasPrefix(got, ports.KnowledgeNewHeading) || !strings.Contains(got, "Old heap") ||
		strings.Contains(got, "Two-heap design") {
		t.Errorf("the third turn shows only the new entry, under the new heading:\n%s", got)
	}
	if o := opened(third); !strings.Contains(o, "Old heap") || !strings.Contains(o, "Two-heap design") {
		t.Errorf("a prompt that opens a session shows both:\n%s", o)
	}
	if r.turn("codex", "heap").Metadata[ports.KnowledgeNewMetadataKey] != ports.KnowledgeNothingNew {
		t.Error("the fourth turn repeats knowledge")
	}
}

// TestKnowledgeRepeatedAfterUpdate: an entry changed since the session was
// shown it is shown again, as it is now.
func TestKnowledgeRepeatedAfterUpdate(t *testing.T) {
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	e := r.put("Two-heap design", "Rev 4 has the two-heap design.")
	r.turn("codex", "heap")
	time.Sleep(2 * time.Millisecond) // the update is later than the put
	e.Body = "Rev 5 has the two-heap design; rev 4 was reverted."
	if _, err := r.kn.Update(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if got := resumed(r.turn("codex", "heap")); !strings.Contains(got, "rev 4 was reverted") ||
		!strings.HasPrefix(got, ports.KnowledgeNewHeading) {
		t.Errorf("an updated entry must be shown again:\n%s", got)
	}
	if got := r.turn("codex", "heap"); got.Metadata[ports.KnowledgeNewMetadataKey] != ports.KnowledgeNothingNew {
		t.Error("the updated entry is repeated once it was shown")
	}
}

// TestKnowledgeBudgetTruncates: entries are added in the order they rank
// until the budget is spent; the first that does not fit is cut to fit
// and marked as cut, naming the entry, and none after it is added. A cut
// entry is offered again, and once it comes first, when it can never fit
// whole, it counts as shown.
func TestKnowledgeBudgetTruncates(t *testing.T) {
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true, KnowledgeBytes: 300})
	r.put("Heap A", "The heap "+strings.Repeat("a", 100))
	big := r.put("Heap B", "The heap "+strings.Repeat("b", 600))
	r.put("Heap C", "The heap "+strings.Repeat("c", 50))
	m := r.turn("codex", "heap")
	k := m.Metadata["knowledge"]
	if len(k) > 300 {
		t.Errorf("the knowledge is %d bytes, over the budget of 300:\n%s", len(k), k)
	}
	// Equal scores rank the newest first: C, then B, then A.
	if !strings.Contains(k, "Heap C") || !strings.Contains(k, "Heap B") || strings.Contains(k, "Heap A") ||
		!strings.Contains(k, "[cut to fit; the rest of "+string(big.ID)+" is not shown]") {
		t.Fatalf("C whole, then B cut and marked, and nothing after:\n%s", k)
	}
	if strings.Count(k, "b") >= 600 {
		t.Error("B was not cut")
	}
	// B was cut, so it is offered again; now it comes first and is cut
	// again, and A does not fit after it.
	second := r.turn("codex", "heap")
	fresh := second.Metadata[ports.KnowledgeNewMetadataKey]
	if !strings.HasPrefix(fresh, "- [INVESTIGATION] Heap B") || strings.Contains(fresh, "Heap C") || len(fresh) > 300 {
		t.Fatalf("the cut entry comes first in the next turn:\n%s", fresh)
	}
	third := r.turn("codex", "heap")
	if fresh := third.Metadata[ports.KnowledgeNewMetadataKey]; !strings.HasPrefix(fresh, "- [INVESTIGATION] Heap A") {
		t.Errorf("once shown first, the cut entry counts as shown, and A follows:\n%s", fresh)
	}
}

// TestKnowledgeBudgetSkipsAnEntryTooSmallToCut: when what is left of the
// budget holds too little of the next entry to be worth showing, it is not
// shown cut, and counts as not shown; and an entry that could never be cut
// to fit does not keep the entries after it from being shown.
func TestKnowledgeBudgetSkipsAnEntryTooSmallToCut(t *testing.T) {
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	a := r.put("Heap A", "The heap "+strings.Repeat("a", 200))
	b := r.put("Heap B", "The heap "+strings.Repeat("b", 130))
	// Room after B for A's title, the mark of a cut and one byte less of
	// its body than is worth showing.
	r.o.comm.KnowledgeBytes = len("- [INVESTIGATION] Heap B\n  "+b.Body+"\n") + len("- [INVESTIGATION] Heap A\n  ") +
		len(" [cut to fit; the rest of "+string(a.ID)+" is not shown]\n") + minKnowledgeBody - 1
	k := r.turn("codex", "heap").Metadata["knowledge"]
	if !strings.Contains(k, "Heap B") || strings.Contains(k, "Heap A") || strings.Contains(k, "cut to fit") {
		t.Errorf("B whole, and A not shown cut with too little room:\n%s", k)
	}
	if fresh := r.turn("codex", "heap").Metadata[ports.KnowledgeNewMetadataKey]; !strings.HasPrefix(fresh, "- [INVESTIGATION] Heap A") {
		t.Errorf("A was not shown, so the next turn shows it, cut:\n%s", fresh)
	}

	// An entry that fits to the byte is shown whole.
	body := "The heap " + strings.Repeat("e", 200)
	exact := len("- [INVESTIGATION] Heap E\n  " + body + "\n")
	r = newKnowledgeRig(t, Communication{KnowledgeBytes: exact})
	r.put("Heap E", body)
	if k := r.ask("codex", "heap").Metadata["knowledge"]; len(k) != exact || strings.Contains(k, "cut to fit") {
		t.Errorf("an entry of exactly the budget is cut:\n%s", k)
	}

	r = newKnowledgeRig(t, Communication{KnowledgeBytes: 200})
	r.put("Heap C", "The heap, briefly.")
	r.put("Heap "+strings.Repeat("t", 150), "The heap "+strings.Repeat("d", 100))
	if k := r.ask("codex", "heap").Metadata["knowledge"]; !strings.Contains(k, "Heap C") || strings.Contains(k, "ttt") {
		t.Errorf("the entry whose title leaves no room for its body is passed over, and C is shown:\n%s", k)
	}
}

// TestKnowledgeCutKeepsWholeCharacters: an entry is cut between
// characters, never inside one.
func TestKnowledgeCutKeepsWholeCharacters(t *testing.T) {
	for budget := 200; budget < 204; budget++ {
		r := newKnowledgeRig(t, Communication{KnowledgeBytes: budget})
		r.put("Heap", "The heap "+strings.Repeat("\u00e9\u4e2d", 100))
		k := r.ask("codex", "heap").Metadata["knowledge"]
		if !strings.Contains(k, "cut to fit") || !utf8.ValidString(k) || len(k) > budget {
			t.Errorf("budget %d: the cut entry is %d bytes, valid UTF-8 %v:\n%q", budget, len(k), utf8.ValidString(k), k)
		}
	}
}

// TestKnowledgeForWhatTheTurnCarries: a combined turn carries the
// knowledge of all its messages; messages handed over one by one each
// carry their own.
func TestKnowledgeForWhatTheTurnCarries(t *testing.T) {
	ctx := context.Background()
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	r.put("Two-heap design", "Rev 4 has the two-heap design.")
	r.put("Cookie path", "The cookie is cleared with Path=/.")
	msgs := func(to domain.AgentID) []*domain.Message {
		var out []*domain.Message
		for _, q := range []string{"heap", "cookie"} {
			out = append(out, &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "opus", ToAgent: to,
				Type: domain.MsgQuestion, Content: q, Timestamp: time.Now()})
		}
		return out
	}
	n := r.gw.count()
	r.o.deliverInbox(ctx, r.task, nil, "codex", msgs("codex"), sentBoard{}, false)
	if r.gw.count() != n+2 {
		t.Fatalf("one by one, %d turns, want 2", r.gw.count()-n)
	}
	if k := r.gw.at(n).Metadata["knowledge"]; !strings.Contains(k, "Two-heap") || strings.Contains(k, "Cookie") {
		t.Errorf("the first message's turn carries another's knowledge, or not its own:\n%s", k)
	}
	if k := r.gw.at(n + 1).Metadata["knowledge"]; !strings.Contains(k, "Cookie") || strings.Contains(k, "Two-heap") {
		t.Errorf("the second message's turn carries another's knowledge, or not its own:\n%s", k)
	}
	r.o.deliverInbox(ctx, r.task, batchingAdapter{}, "sonnet", msgs("sonnet"), sentBoard{}, false)
	if r.gw.count() != n+3 {
		t.Fatalf("combined, %d turns, want 1", r.gw.count()-n-2)
	}
	if k := r.gw.at(n + 2).Metadata["knowledge"]; !strings.Contains(k, "Two-heap") || !strings.Contains(k, "Cookie") {
		t.Errorf("the combined turn does not carry the knowledge of both its messages:\n%s", k)
	}
}

// batchingAdapter is an adapter that reads several messages in one turn;
// deliverInbox asks it nothing else.
type batchingAdapter struct{ ports.AgentAdapter }

func (batchingAdapter) AcceptsBatches() bool { return true }

// TestKnowledgeNewSessionSeesItAgain: a prompt that opened a session, new
// or rebuilt, leaves the session holding only the knowledge it showed; a
// new run knows nothing of what any session holds.
func TestKnowledgeNewSessionSeesItAgain(t *testing.T) {
	for _, mode := range []string{ports.PromptBrief, ports.PromptRebuilt} {
		r := newKnowledgeRig(t, Communication{KnowledgeDedup: true, KnowledgeLimit: 1})
		r.put("Two-heap design", "Rev 4 has the two-heap design.")
		r.turn("codex", "two-heap") // codex holds the two-heap entry
		r.put("Old heap", "The old heap is gone since rev 3.")
		r.ask("codex", "old heap") // shows only the old heap, the limit being 1
		r.complete("codex", mode)  // in a prompt that opened a new session
		if got := resumed(r.turn("codex", "two-heap")); !strings.Contains(got, "Two-heap design") {
			t.Errorf("%s: the new session was not shown the two-heap entry, and must be now:\n%s", mode, got)
		}
	}
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	r.put("Two-heap design", "Rev 4 has the two-heap design.")
	r.turn("codex", "heap")
	r.o.openInbox(r.task.ID) // a new run
	r.ib = r.o.inbox(r.task.ID)
	if m := r.ask("codex", "heap"); !strings.Contains(resumed(m), "Two-heap design") {
		t.Errorf("a new run shows all the knowledge again:\n%s", resumed(m))
	}
}

// TestKnowledgeFailedTurnNotSeen: a turn that failed, was killed, gave a
// malformed reply or is retried marks nothing as seen: the next turn shows
// all the knowledge, and one still waiting for its usage report marks
// nothing until it comes.
func TestKnowledgeFailedTurnNotSeen(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []domain.FailureKind{domain.FailureCrash, domain.FailureCancelled, domain.FailureMalformed} {
		r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
		r.put("Two-heap design", "Rev 4 has the two-heap design.")
		r.ask("codex", "heap")
		r.o.turnFailure(ctx, r.task.ID, "codex", kind)
		if m := r.ask("codex", "heap"); !strings.Contains(resumed(m), "Two-heap design") {
			t.Errorf("%s: the turn after a failed one shows all the knowledge:\n%s", kind, resumed(m))
		}
	}

	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	r.put("Two-heap design", "Rev 4 has the two-heap design.")
	r.turn("codex", "heap")
	r.ask("codex", "heap")
	ft := r.o.turnFailure(ctx, r.task.ID, "codex", domain.FailureCrash)
	if err := r.o.sendTurn(ctx, r.task, "codex", ft.msg, ft.msg, ft.carried, false, nil); err != nil {
		t.Fatal(err)
	}
	r.complete("codex", ports.PromptTurn)
	if m := r.ask("codex", "heap"); !strings.Contains(resumed(m), "RELEVANT PROJECT KNOWLEDGE") {
		t.Errorf("after a retry the knowledge is all shown:\n%s", resumed(m))
	}

	r = newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	r.put("Two-heap design", "Rev 4 has the two-heap design.")
	r.ask("codex", "heap")
	r.complete("codex", ports.PromptTurn) // codex reports usage after each turn
	r.ask("codex", "heap")
	r.o.closeIdleTurns(ctx, r.task.ID, r.ib) // seen idle, its report still due
	if m := r.ask("codex", "heap"); m.Metadata[ports.KnowledgeNewMetadataKey] == ports.KnowledgeNothingNew {
		t.Error("a turn still waiting for its report marked its knowledge as seen")
	}

	// Once the report comes, the turn's knowledge counts as seen.
	r = newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	r.put("Two-heap design", "Rev 4 has the two-heap design.")
	r.ask("codex", "heap")
	r.complete("codex", ports.PromptTurn)
	r.ask("codex", "heap")
	r.o.closeIdleTurns(ctx, r.task.ID, r.ib)
	r.complete("codex", ports.PromptTurn) // the report of the turn seen idle
	if m := r.ask("codex", "heap"); m.Metadata[ports.KnowledgeNewMetadataKey] != ports.KnowledgeNothingNew {
		t.Errorf("the turn whose report came after it was seen idle did not mark its knowledge seen: %q",
			m.Metadata[ports.KnowledgeNewMetadataKey])
	}
}

// TestKnowledgeOnlyTheLatestTurnDecides: a turn that completes while a
// later one is still under way leaves what the session holds unknown:
// the later turn may yet fail.
func TestKnowledgeOnlyTheLatestTurnDecides(t *testing.T) {
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	r.put("Two-heap design", "Rev 4 has the two-heap design.")
	r.ask("codex", "heap")
	r.ask("codex", "heap")
	r.complete("codex", ports.PromptTurn) // the first of the two
	if m := r.ask("codex", "heap"); !strings.Contains(resumed(m), "RELEVANT PROJECT KNOWLEDGE") {
		t.Errorf("the earlier turn's end decided what the session holds:\n%s", resumed(m))
	}
}

// TestKnowledgeRetryShowsItAll: the retry of a failed turn that carried
// only new knowledge shows all of it: whether the failed turn reached the
// agent is not known.
func TestKnowledgeRetryShowsItAll(t *testing.T) {
	ctx := context.Background()
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	if err := r.o.storage.Tasks.Create(ctx, r.task); err != nil {
		t.Fatal(err)
	}
	r.put("Two-heap design", "Rev 4 has the two-heap design.")
	r.turn("codex", "heap")
	if m := r.ask("codex", "heap"); m.Metadata[ports.KnowledgeNewMetadataKey] != ports.KnowledgeNothingNew {
		t.Fatal("the second turn repeats knowledge")
	}
	n := r.gw.count()
	ft := r.o.turnFailure(ctx, r.task.ID, "codex", domain.FailureOverloaded)
	r.o.retryTurn(ctx, r.task, "codex", &domain.AgentFailure{Kind: domain.FailureOverloaded}, ft, 1, 3, 0, "try again")
	deadline := time.Now().Add(10 * time.Second)
	for r.gw.count() == n {
		if time.Now().After(deadline) {
			t.Fatal("the retry was never sent")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if retry := r.gw.at(n); !strings.Contains(resumed(retry), "Two-heap design") {
		t.Errorf("the retry does not show all the knowledge: %v", retry.Metadata)
	}
}

// TestKnowledgeMemoryPerAgent: what one agent's session holds never
// changes what another is shown.
func TestKnowledgeMemoryPerAgent(t *testing.T) {
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	r.put("Two-heap design", "Rev 4 has the two-heap design.")
	r.turn("codex", "heap")
	r.turn("codex", "heap")
	if got := resumed(r.turn("sonnet", "heap")); !strings.Contains(got, "Two-heap design") {
		t.Errorf("sonnet was never shown the entry:\n%s", got)
	}
	if got := r.turn("sonnet", "heap"); got.Metadata[ports.KnowledgeNewMetadataKey] != ports.KnowledgeNothingNew {
		t.Error("sonnet's second turn repeats the entry")
	}
}

// TestKnowledgeOffIsTodays: with deduplication off and no budget, each
// delivery carries the knowledge attached as its message was routed, as
// before, and nothing is remembered; the limit is six entries.
func TestKnowledgeOffIsTodays(t *testing.T) {
	r := newKnowledgeRig(t, Communication{})
	for i := range 8 {
		r.put("Heap "+string(rune('A'+i)), "The heap, part "+string(rune('A'+i))+".")
	}
	m := &domain.Message{FromAgent: "opus", ToAgent: "codex", Type: domain.MsgQuestion, Content: "heap"}
	r.o.attachKnowledge(context.Background(), r.task, m)
	want := m.Metadata["knowledge"]
	if strings.Count(want, "- [INVESTIGATION]") != 6 {
		t.Fatalf("six entries are attached:\n%s", want)
	}
	m.ID, m.TaskID, m.Timestamp = domain.NewMessageID(), r.task.ID, time.Now()
	for range 2 {
		r.o.deliverInbox(context.Background(), r.task, nil, "codex", []*domain.Message{m.Clone()}, sentBoard{}, false)
		r.complete("codex", ports.PromptTurn)
		got := r.gw.at(r.gw.count() - 1)
		if got.Metadata["knowledge"] != want {
			t.Errorf("the delivery's knowledge is not what was attached:\n%s", got.Metadata["knowledge"])
		}
		if _, ok := got.Metadata[ports.KnowledgeNewMetadataKey]; ok {
			t.Error("new knowledge with the switch off")
		}
	}
	if len(r.ib.knowledge) != 0 || len(r.ib.knowledgeTurn) != 0 {
		t.Errorf("knowledge remembered with the switch off: %v %v", r.ib.knowledge, r.ib.knowledgeTurn)
	}
	r = newKnowledgeRig(t, Communication{KnowledgeLimit: 2})
	for i := range 3 {
		r.put("Heap "+string(rune('A'+i)), "The heap.")
	}
	m = &domain.Message{FromAgent: "opus", ToAgent: "codex", Type: domain.MsgQuestion, Content: "heap"}
	r.o.attachKnowledge(context.Background(), r.task, m)
	if n := strings.Count(m.Metadata["knowledge"], "- [INVESTIGATION]"); n != 2 {
		t.Errorf("knowledgeLimit 2 attached %d entries", n)
	}
}

// TestKnowledgeLimitWithDedup: a delivery carries at most knowledgeLimit
// entries, and the session's held entries do not use up the limit.
func TestKnowledgeLimitWithDedup(t *testing.T) {
	r := newKnowledgeRig(t, Communication{KnowledgeDedup: true, KnowledgeLimit: 2})
	for i := range 5 {
		r.put("Heap "+string(rune('A'+i)), "The heap.")
	}
	first := r.turn("codex", "heap").Metadata["knowledge"]
	if strings.Count(first, "- [INVESTIGATION]") != 2 || !strings.Contains(first, "Heap E") || !strings.Contains(first, "Heap D") {
		t.Fatalf("the first turn carries the two that rank first:\n%s", first)
	}
	fresh := r.turn("codex", "heap").Metadata[ports.KnowledgeNewMetadataKey]
	if strings.Count(fresh, "- [INVESTIGATION]") != 2 || !strings.Contains(fresh, "Heap C") || !strings.Contains(fresh, "Heap B") {
		t.Errorf("the second turn carries the next two the session does not hold:\n%s", fresh)
	}
	// The session now holds all four it was shown, not only the two a new
	// session would have been.
	fresh = r.turn("codex", "heap").Metadata[ports.KnowledgeNewMetadataKey]
	if strings.Count(fresh, "- [INVESTIGATION]") != 1 || !strings.Contains(fresh, "Heap A") {
		t.Errorf("the third turn carries the one entry left:\n%s", fresh)
	}
}

// TestKnowledgeLeavesOutTheMessageItself: the entry recorded from a
// message the turn carries is not shown as its knowledge, with either
// switch on; one recorded from a message it does not carry is.
func TestKnowledgeLeavesOutTheMessageItself(t *testing.T) {
	ctx := context.Background()
	for _, comm := range []Communication{{KnowledgeDedup: true}, {KnowledgeBytes: 1500}, {KnowledgeDedup: true, KnowledgeLimit: 1}} {
		r := newKnowledgeRig(t, comm)
		other := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "sonnet", ToAgent: "opus",
			Type: domain.MsgAnswer, Content: "The heap is two-level since rev 4.", Timestamp: time.Now()}
		r.o.recordKnowledge(ctx, other)
		time.Sleep(2 * time.Millisecond)
		m := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "opus", ToAgent: "codex",
			Type: domain.MsgAnswer, Content: "heap", Timestamp: time.Now()}
		r.o.recordKnowledge(ctx, m)
		r.o.deliverInbox(ctx, r.task, nil, "codex", []*domain.Message{m}, sentBoard{}, false)
		k := r.gw.at(r.gw.count() - 1).Metadata["knowledge"]
		if strings.Contains(k, string(m.ID)) || !strings.Contains(k, string(other.ID)) {
			t.Errorf("%+v: the message carried is shown as its own knowledge, or the other is not:\n%s", comm, k)
		}
	}
}
