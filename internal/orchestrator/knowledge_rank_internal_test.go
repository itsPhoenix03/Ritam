package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/knowledge"
	"ritam/internal/logging"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// rankSpy is a knowledge repository that counts the rankings asked of it
// and fails those fail says to, as a broken full-text index would.
type rankSpy struct {
	ports.KnowledgeRepository
	mu    sync.Mutex
	calls int
	fail  func(call int) bool
}

var errBrokenIndex = errors.New("fts: the index is broken")

func (s *rankSpy) Rank(ctx context.Context, q domain.KnowledgeRankQuery) ([]domain.KnowledgeHit, error) {
	s.mu.Lock()
	s.calls++
	failing := s.fail != nil && s.fail(s.calls)
	s.mu.Unlock()
	if failing {
		return nil, errBrokenIndex
	}
	return s.KnowledgeRepository.Rank(ctx, q)
}

func (s *rankSpy) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// newRankRig is newKnowledgeRig with the knowledge ranked through spy.
func newRankRig(t *testing.T, comm Communication, spy *rankSpy) *knowledgeRig {
	t.Helper()
	gw := &boardGateway{}
	store := storage.NewInMemory()
	spy.KnowledgeRepository = store.Knowledge
	kn := knowledge.New(spy)
	o := New(Deps{Storage: *store, Agents: gw, Communication: comm, Knowledge: kn})
	task := &domain.Task{ID: "TASK-1", Title: "Fix the logout cookie", AuthorityAgent: "opus",
		Participants: []domain.AgentID{"opus", "codex", "sonnet"}, AgentUsage: map[domain.AgentID]domain.AgentUsage{}}
	o.openInbox(task.ID)
	return &knowledgeRig{boardRig: &boardRig{t: t, o: o, gw: gw, task: task, ib: o.inbox(task.ID)}, kn: kn}
}

// attached is the knowledge attachKnowledge gives a message saying query,
// as it is routed.
func (r *knowledgeRig) attached(query string) string {
	m := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "opus", ToAgent: "codex",
		Type: domain.MsgQuestion, Content: query}
	r.o.attachKnowledge(context.Background(), r.task, m)
	return m.Metadata["knowledge"]
}

// TestRankedKnowledgeIsTheMostRelevant: with ranking on, an entry is found
// by the words a delivery shares with it, as it is handed over and as it
// is routed; the plain search finds it only by the delivery's whole text.
func TestRankedKnowledgeIsTheMostRelevant(t *testing.T) {
	const query = "Why does the logout keep the session cookie?"
	for _, dedup := range []bool{true, false} {
		r := newRankRig(t, Communication{KnowledgeDedup: dedup, KnowledgeRanking: true}, &rankSpy{})
		r.put("Logout cookie path", "The logout handler clears the session cookie with the wrong path.")
		r.put("Order book", "Price levels live in a sorted vector.")
		// Without dedup the knowledge is found as the message is routed.
		if k := r.ask("codex", query).Metadata["knowledge"]; dedup &&
			(!strings.Contains(k, "Logout cookie path") || strings.Contains(k, "Order book")) {
			t.Errorf("handed over with\n%s", k)
		}
		if k := r.attached(query); !strings.Contains(k, "Logout cookie path") || strings.Contains(k, "Order book") {
			t.Errorf("dedup %v: routed with\n%s", dedup, k)
		}
	}
	// A turn whose messages say nothing is given the knowledge of the
	// task's title, "Fix the logout cookie".
	r := newRankRig(t, Communication{KnowledgeDedup: true, KnowledgeRanking: true}, &rankSpy{})
	r.put("Logout cookie path", "The logout handler clears the session cookie with the wrong path.")
	r.put("Order book", "Price levels live in a sorted vector.")
	if k := r.ask("codex", " ").Metadata["knowledge"]; !strings.Contains(k, "Logout cookie path") || strings.Contains(k, "Order book") {
		t.Errorf("a turn that says nothing is handed\n%s", k)
	}

	spy := &rankSpy{}
	r = newRankRig(t, Communication{KnowledgeDedup: true}, spy)
	r.put("Logout cookie path", "The logout handler clears the session cookie with the wrong path.")
	if k := r.ask("codex", query).Metadata["knowledge"]; k != "" {
		t.Errorf("with ranking off the whole text is searched for, and found nowhere:\n%s", k)
	}
	if k := r.attached(query); k != "" {
		t.Errorf("with ranking off the routed message's whole text is searched for:\n%s", k)
	}
	if spy.count() != 0 {
		t.Errorf("with ranking off the index was asked %d times", spy.count())
	}
}

// TestRankedKnowledgeCoversEveryMessageOfATurn: a turn that carries
// several messages is given the knowledge relevant to each of them.
func TestRankedKnowledgeCoversEveryMessageOfATurn(t *testing.T) {
	ctx := context.Background()
	r := newRankRig(t, Communication{KnowledgeDedup: true, KnowledgeRanking: true}, &rankSpy{})
	r.put("Logout cookie path", "The logout handler clears the session cookie with the wrong path.")
	r.put("Order book", "Price levels live in a sorted vector.")
	r.put("Release notes", "Written by hand for every tag.")
	var msgs []*domain.Message
	for _, text := range []string{"Is the logout cookie cleared?", "How is the order book kept?"} {
		msgs = append(msgs, &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "opus",
			ToAgent: "codex", Type: domain.MsgQuestion, Content: text, Timestamp: time.Now()})
	}
	r.o.deliverInbox(ctx, r.task, batchingAdapter{}, "codex", msgs, sentBoard{}, false)
	k := r.gw.at(r.gw.count() - 1).Metadata["knowledge"]
	if !strings.Contains(k, "Logout cookie path") || !strings.Contains(k, "Order book") || strings.Contains(k, "Release notes") {
		t.Errorf("the turn's knowledge:\n%s", k)
	}
}

// TestRankedKnowledgeFallsBackToTodaysSearch: when the ranking fails, the
// knowledge is searched for as before, as the turn is handed over and as
// the message is routed, and never left out; the failure is logged; and
// the session's held entries still count.
func TestRankedKnowledgeFallsBackToTodaysSearch(t *testing.T) {
	entries := func(r *knowledgeRig) {
		for _, x := range []string{"A", "B", "C"} {
			r.put("Heap "+x, "The heap, part "+x+".")
		}
	}
	plain := newKnowledgeRig(t, Communication{KnowledgeDedup: true})
	entries(plain)
	want := plain.turn("codex", "heap").Metadata["knowledge"]
	if strings.Count(want, "- [INVESTIGATION]") != 3 {
		t.Fatalf("the plain search finds:\n%s", want)
	}

	always := func(int) bool { return true }
	r := newRankRig(t, Communication{KnowledgeDedup: true, KnowledgeRanking: true}, &rankSpy{fail: always})
	var logged bytes.Buffer
	r.o.log = &logging.Logger{Logger: slog.New(slog.NewTextHandler(&logged, nil))}
	entries(r)
	if got := r.turn("codex", "heap").Metadata["knowledge"]; got != want {
		t.Errorf("a failed ranking sends\n%s\nnot what the plain search finds:\n%s", got, want)
	}
	if !strings.Contains(logged.String(), "rank knowledge") || !strings.Contains(logged.String(), errBrokenIndex.Error()) {
		t.Errorf("the failed ranking is not logged:\n%s", logged.String())
	}
	if got := r.turn("codex", "heap").Metadata[ports.KnowledgeNewMetadataKey]; got != ports.KnowledgeNothingNew {
		t.Errorf("the fallback repeats what the session holds: %q", got)
	}

	r = newRankRig(t, Communication{KnowledgeRanking: true}, &rankSpy{fail: always})
	entries(r)
	plain = newKnowledgeRig(t, Communication{})
	entries(plain)
	if got, want := r.attached("heap"), plain.attached("heap"); got != want || want == "" {
		t.Errorf("a failed ranking as the message is routed attaches\n%s\nnot\n%s", got, want)
	}

	// Only the ranking for what the session does not hold fails: the
	// whole turn's knowledge is found as before, the new entries too.
	r = newRankRig(t, Communication{KnowledgeDedup: true, KnowledgeRanking: true, KnowledgeLimit: 1}, &rankSpy{})
	r.put("Heap A", "The heap, part A.")
	r.turn("codex", "heap") // codex holds A
	r.put("Heap B", "The heap, part B.")
	failSecond := &rankSpy{fail: func(n int) bool { return n == 2 }}
	failSecond.KnowledgeRepository = r.o.storage.Knowledge
	r.o.Knowledge = knowledge.New(failSecond)
	if fresh := r.ask("codex", "heap").Metadata[ports.KnowledgeNewMetadataKey]; !strings.Contains(fresh, "Heap B") {
		t.Errorf("the failed ranking of the new entries did not send B, found as before:\n%q", fresh)
	}
	if failSecond.count() != 2 {
		t.Errorf("the index was asked %d times, want twice", failSecond.count())
	}
}

// TestRankedKnowledgeAppliesSeenLimitAndBudgetOnce: the ranking leaves out
// what the session holds before it keeps to the limit, so a turn that
// continues a session gets the next entries, never fewer; a prompt that
// opens a session still gets the best; and the byte budget is spent once,
// as the entries are written, cutting one entry at most.
func TestRankedKnowledgeAppliesSeenLimitAndBudgetOnce(t *testing.T) {
	r := newRankRig(t, Communication{KnowledgeDedup: true, KnowledgeRanking: true, KnowledgeLimit: 2}, &rankSpy{})
	for _, x := range []string{"A", "B", "C", "D", "E"} {
		r.put("Heap "+x, "The heap.")
	}
	// Equally relevant, so the newest first: E, D, C, B, A.
	first := r.turn("codex", "heap")
	if k := first.Metadata["knowledge"]; strings.Count(k, "- [INVESTIGATION]") != 2 || !strings.Contains(k, "Heap E") || !strings.Contains(k, "Heap D") {
		t.Fatalf("the first turn carries the best two:\n%s", k)
	}
	second := r.turn("codex", "heap")
	if fresh := second.Metadata[ports.KnowledgeNewMetadataKey]; strings.Count(fresh, "- [INVESTIGATION]") != 2 ||
		!strings.Contains(fresh, "Heap C") || !strings.Contains(fresh, "Heap B") {
		t.Errorf("the second turn carries the next two the session does not hold:\n%s", fresh)
	}
	if k := second.Metadata["knowledge"]; !strings.Contains(k, "Heap E") || !strings.Contains(k, "Heap D") {
		t.Errorf("a prompt that opens a session would be shown the best two:\n%s", k)
	}
	if fresh := r.turn("codex", "heap").Metadata[ports.KnowledgeNewMetadataKey]; strings.Count(fresh, "- [INVESTIGATION]") != 1 ||
		!strings.Contains(fresh, "Heap A") {
		t.Errorf("the third turn carries the one left:\n%s", fresh)
	}
	if fresh := r.turn("codex", "heap").Metadata[ports.KnowledgeNewMetadataKey]; fresh != ports.KnowledgeNothingNew {
		t.Errorf("the fourth turn repeats knowledge: %q", fresh)
	}

	body := "The heap " + strings.Repeat("x", 300)
	whole := len("- [INVESTIGATION] Heap A\n  " + body + "\n")
	budget := whole + 150
	r = newRankRig(t, Communication{KnowledgeDedup: true, KnowledgeRanking: true, KnowledgeBytes: budget}, &rankSpy{})
	r.put("Heap A", body)
	r.put("Heap B", body)
	r.put("Heap C", body)
	k := r.turn("codex", "heap").Metadata["knowledge"]
	if len(k) > budget || strings.Count(k, "cut to fit") != 1 || !strings.HasPrefix(k, "- [INVESTIGATION] Heap C\n  "+body+"\n") ||
		!strings.Contains(k, "Heap B") || strings.Contains(k, "Heap A") {
		t.Errorf("C whole, then B cut once to fit %d bytes, and nothing after:\n%s", budget, k)
	}
	if fresh := r.turn("codex", "heap").Metadata[ports.KnowledgeNewMetadataKey]; !strings.HasPrefix(fresh, "- [INVESTIGATION] Heap B\n  "+body+"\n") {
		t.Errorf("the cut entry is offered again, whole now that it comes first:\n%s", fresh)
	}
}

// TestRankedKnowledgeLeavesOutTheTaskAndTheMessageItself: the task's own
// entry, which every prompt states, and the entries recorded from the
// messages a turn carries are not shown as its knowledge, as it is handed
// over or as a message is routed (a message handed over again in a later
// run was recorded before it); an entry recorded from another message is.
func TestRankedKnowledgeLeavesOutTheTaskAndTheMessageItself(t *testing.T) {
	ctx := context.Background()
	for _, comm := range []Communication{{KnowledgeDedup: true, KnowledgeRanking: true}, {KnowledgeRanking: true}} {
		r := newRankRig(t, comm, &rankSpy{})
		if _, err := r.kn.Put(ctx, &domain.KnowledgeEntry{Category: domain.KnowledgeTask, TaskID: r.task.ID,
			Title: taskKnowledgeTitle(r.task), Body: "Logged-out users keep the logout cookie."}); err != nil {
			t.Fatal(err)
		}
		other := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "sonnet", ToAgent: "opus",
			Type: domain.MsgAnswer, Content: "The logout cookie path is /api.", Timestamp: time.Now()}
		r.o.recordKnowledge(ctx, other)
		var msgs []*domain.Message
		for _, text := range []string{"The logout cookie is cleared.", "The cookie path is wrong."} {
			m := &domain.Message{ID: domain.NewMessageID(), TaskID: r.task.ID, FromAgent: "opus", ToAgent: "codex",
				Type: domain.MsgAnswer, Content: text, Timestamp: time.Now()}
			r.o.recordKnowledge(ctx, m)
			msgs = append(msgs, m)
		}
		check := func(how, k string, carried ...*domain.Message) {
			t.Helper()
			if !strings.Contains(k, string(other.ID)) || strings.Contains(k, "Logged-out users") {
				t.Errorf("%+v, %s: the other message's entry is not shown, or the task's is:\n%s", comm, how, k)
			}
			for _, m := range carried {
				if strings.Contains(k, string(m.ID)) {
					t.Errorf("%+v, %s: the message carried is shown as its own knowledge:\n%s", comm, how, k)
				}
			}
		}
		if r.o.knowledgeAtHandOver() {
			r.o.deliverInbox(ctx, r.task, batchingAdapter{}, "codex", msgs, sentBoard{}, false)
			check("combined", r.gw.at(r.gw.count() - 1).Metadata["knowledge"], msgs...)
		}
		m := msgs[0].Clone()
		r.o.attachKnowledge(ctx, r.task, m)
		check("routed", m.Metadata["knowledge"], m)
	}
}
