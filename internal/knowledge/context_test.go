package knowledge

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/storage"
)

// rankBackends runs a test against the knowledge of both stores: the
// memory backend ranks with the in-process scorer, SQLite with its
// full-text index.
func rankBackends(t *testing.T, run func(t *testing.T, s *Store, repo ports.KnowledgeRepository)) {
	t.Helper()
	for _, kind := range []string{"memory", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			s := backendStore(t, kind)
			run(t, s, s.repo)
		})
	}
}

// backendStore is a knowledge store over an empty store of kind, memory
// or sqlite.
func backendStore(t *testing.T, kind string) *Store {
	t.Helper()
	if kind == "memory" {
		return New(storage.NewInMemory().Knowledge)
	}
	db, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "ritam.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return New(db.Storage().Knowledge)
}

// entry is an entry to plant: of task T unless task says otherwise ("-"
// for a project-wide one), an investigation unless cat says otherwise,
// last changed age ago.
type entry struct {
	id          domain.KnowledgeID
	task        domain.TaskID
	cat         domain.KnowledgeCategory
	title, body string
	age         time.Duration
}

// fillers are entries that share no word with any query here: without
// them a term in half the entries or more would weigh almost nothing.
var fillers = []entry{
	{id: "F1", title: "Build cache", body: "The build cache lives in build/obj and is cleared nightly."},
	{id: "F2", title: "Release notes", body: "Release notes are written by hand for every tag."},
	{id: "F3", title: "Benchmarks", body: "The add_cancel benchmark runs for ten seconds."},
	{id: "F4", title: "Code style", body: "Format with clang-format before committing."},
	{id: "F5", title: "CI matrix", body: "Windows, Linux and macOS run on every push."},
	{id: "F6", title: "Logging", body: "Logs rotate daily and keep a week of history."},
}

// plant stores es through repo, with the times they ask for, and returns
// them as stored, by id.
func plant(t *testing.T, repo ports.KnowledgeRepository, es ...entry) map[domain.KnowledgeID]*domain.KnowledgeEntry {
	t.Helper()
	now := time.Now()
	out := map[domain.KnowledgeID]*domain.KnowledgeEntry{}
	for _, e := range es {
		task, cat := e.task, e.cat
		switch task {
		case "":
			task = "T"
		case "-":
			task = ""
		}
		if cat == "" {
			cat = domain.KnowledgeInvestigation
		}
		at := now.Add(-e.age)
		k := &domain.KnowledgeEntry{ID: e.id, TaskID: task, Category: cat, Title: e.title, Body: e.body,
			CreatedAt: at, UpdatedAt: at}
		if err := repo.Put(context.Background(), k); err != nil {
			t.Fatal(err)
		}
		out[e.id] = k
	}
	return out
}

func ids(hits []domain.KnowledgeHit) []domain.KnowledgeID {
	out := make([]domain.KnowledgeID, len(hits))
	for i, h := range hits {
		out[i] = h.Entry.ID
	}
	return out
}

func contextIDs(t *testing.T, s *Store, r ContextRequest) []domain.KnowledgeID {
	t.Helper()
	if r.TaskID == "" {
		r.TaskID = "T"
	}
	hits, err := s.Context(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return ids(hits)
}

// TestContextRanksRelevantFirst: the entry that says most of what the
// delivery says comes first; an entry that says none of it is not sent,
// nor is another task's, however relevant; a project-wide one is.
func TestContextRanksRelevantFirst(t *testing.T) {
	rankBackends(t, func(t *testing.T, s *Store, repo ports.KnowledgeRepository) {
		plant(t, repo, append([]entry{
			{id: "A", title: "Logout cookie path", body: "The logout handler clears the session cookie with Path=/api instead of Path=/."},
			{id: "B", title: "Order book levels", body: "Price levels live in a sorted vector."},
			{id: "C", title: "Login flow", body: "The login flow sets the session cookie once."},
			{id: "G", task: "-", cat: domain.KnowledgeAgentNote, title: "Cookie policy", body: "Every cookie is set with Secure and HttpOnly."},
			{id: "X", task: "U", title: "Logout cookie path", body: "The logout session cookie path, in another task."},
		}, fillers...)...)
		got := contextIDs(t, s, ContextRequest{Text: "Why does logout keep the session cookie? Look at the cookie path in logout.go."})
		if len(got) != 3 || got[0] != "A" || !slices.Contains(got, "C") || !slices.Contains(got, "G") {
			t.Errorf("got %v, want A first, then C and the project-wide G; never B, another task's X or a filler", got)
		}
		if got := contextIDs(t, s, ContextRequest{Text: "the and of it"}); len(got) != 0 {
			t.Errorf("text with no term found %v", got)
		}
	})
}

// TestContextExcludesSeen: an entry the session was shown is not sent
// again unless it changed since; the limit counts only what is sent, so
// the shown entries never use it up.
func TestContextExcludesSeen(t *testing.T) {
	rankBackends(t, func(t *testing.T, s *Store, repo ports.KnowledgeRepository) {
		got := plant(t, repo, append([]entry{
			{id: "A", title: "Logout cookie path", body: "The logout handler clears the session cookie with the wrong path."},
			{id: "C", title: "Login flow", body: "The login flow sets the session cookie once."},
			{id: "D", title: "Cookie jar", body: "The test cookie jar keeps every cookie it is sent."},
		}, fillers...)...)
		text := "logout session cookie path"
		if all := contextIDs(t, s, ContextRequest{Text: text}); len(all) != 3 || all[0] != "A" {
			t.Fatalf("without exclusions: %v", all)
		}
		seen := map[domain.KnowledgeID]time.Time{"A": ChangedAt(got["A"]), "NOPE": time.Now()}
		if ids := contextIDs(t, s, ContextRequest{Text: text, Exclude: seen}); len(ids) != 2 || slices.Contains(ids, "A") {
			t.Errorf("A was shown and has not changed, yet: %v", ids)
		}
		if ids := contextIDs(t, s, ContextRequest{Text: text, Exclude: seen, Limit: 1}); len(ids) != 1 || ids[0] == "A" {
			t.Errorf("the limit is spent before the shown entries are left out: %v", ids)
		}
		changed := map[domain.KnowledgeID]time.Time{"A": ChangedAt(got["A"]).Add(-time.Second)}
		if ids := contextIDs(t, s, ContextRequest{Text: text, Exclude: changed}); len(ids) != 3 || ids[0] != "A" {
			t.Errorf("A changed since it was shown, so it is sent again: %v", ids)
		}
		if ids := contextIDs(t, s, ContextRequest{Text: text, Limit: 2}); !slices.Equal(ids, contextIDs(t, s, ContextRequest{Text: text})[:2]) {
			t.Errorf("the limit keeps the first: %v", ids)
		}
	})
}

// TestContextDedupTitles: of entries whose titles say the same, but for
// case, spacing and punctuation, only the one changed last is sent, even
// when an older one is more relevant; and the older ones stay unsent when
// the session holds the newest.
func TestContextDedupTitles(t *testing.T) {
	rankBackends(t, func(t *testing.T, s *Store, repo ports.KnowledgeRepository) {
		got := plant(t, repo, append([]entry{
			{id: "OLD", title: "Cookie path", body: "The cookie path is /api; the cookie path is wrong.", age: 2 * time.Hour},
			{id: "MID", title: "cookie, path", body: "Still looking at the cookie.", age: time.Hour},
			{id: "NEW", title: "  COOKIE   path!  ", body: "Fixed: the cookie is cleared at /."},
			{id: "OTHER", title: "Cookie paths", body: "A plural title is another title: cookie path."},
		}, fillers...)...)
		ids := contextIDs(t, s, ContextRequest{Text: "cookie path"})
		if len(ids) != 2 || !slices.Contains(ids, "NEW") || !slices.Contains(ids, "OTHER") {
			t.Errorf("got %v, want the newest of the same title, NEW, and OTHER", ids)
		}
		seen := map[domain.KnowledgeID]time.Time{"NEW": ChangedAt(got["NEW"])}
		if ids := contextIDs(t, s, ContextRequest{Text: "cookie path", Exclude: seen}); !slices.Equal(ids, []domain.KnowledgeID{"OTHER"}) {
			t.Errorf("the session holds the newest, so no older one is sent: %v", ids)
		}
		if ids := contextIDs(t, s, ContextRequest{Text: "cookie path", ExcludeTitles: []string{"Cookie paths"}}); !slices.Equal(ids, []domain.KnowledgeID{"NEW"}) {
			t.Errorf("an excluded title is sent: %v", ids)
		}
	})
	for _, tc := range []struct{ a, b string }{
		{"Cookie path", "  cookie   PATH "}, {"Cookie path", "Cookie: path."}, {"Don't retry", "dont retry"},
	} {
		if sameTitle(tc.a) != sameTitle(tc.b) {
			t.Errorf("%q and %q are not the same title: %q, %q", tc.a, tc.b, sameTitle(tc.a), sameTitle(tc.b))
		}
	}
	if sameTitle("Cookie path") == sameTitle("Cookie paths") || sameTitle("C++ build") == sameTitle("C build") {
		t.Error("different titles are taken for the same")
	}
}

// weightCases are clear-cut pairs where one weight alone puts an entry
// first: without it the other entry, which says the delivery's word more
// often, would come first. Each is listed best first, with fillers.
var weightCases = []struct {
	name    string
	entries []entry
	want    []domain.KnowledgeID
}{
	{"the task's own entry before a project-wide one", []entry{
		{id: "GLOBAL", task: "-", title: "Alpha note", body: "cookie cookie alpha"},
		{id: "OWN", title: "Bravo note", body: "cookie bravo bravo"},
	}, []domain.KnowledgeID{"OWN", "GLOBAL"}},
	{"a decision before a note", []entry{
		{id: "NOTE", cat: domain.KnowledgeAgentNote, title: "Alpha note", body: "cookie cookie cookie alpha"},
		{id: "DECISION", cat: domain.KnowledgeDecision, title: "Bravo note", body: "cookie bravo bravo bravo"},
	}, []domain.KnowledgeID{"DECISION", "NOTE"}},
	{"a finding before a newer note", []entry{
		{id: "FINDING", title: "Alpha note", body: "cookie alpha alpha", age: time.Minute},
		{id: "NOTE", cat: domain.KnowledgeAgentNote, title: "Bravo note", body: "cookie bravo bravo"},
	}, []domain.KnowledgeID{"FINDING", "NOTE"}},
	{"a test result before a newer note", []entry{
		{id: "RESULT", cat: domain.KnowledgeTestResult, title: "Alpha note", body: "cookie alpha alpha", age: time.Minute},
		{id: "NOTE", cat: domain.KnowledgeTask, title: "Bravo note", body: "cookie bravo bravo"},
	}, []domain.KnowledgeID{"RESULT", "NOTE"}},
	{"a recent entry before an old one", []entry{
		{id: "OLD", title: "Alpha note", body: "cookie cookie alpha", age: 60 * 24 * time.Hour},
		{id: "RECENT", title: "Bravo note", body: "cookie bravo bravo"},
	}, []domain.KnowledgeID{"RECENT", "OLD"}},
	{"an entry from a clock set back weighs no more than one from now", []entry{
		{id: "FUTURE", title: "Alpha note", body: "cookie alpha alpha", age: -7 * 24 * time.Hour},
		{id: "NOW", title: "Bravo note", body: "cookie cookie bravo"},
	}, []domain.KnowledgeID{"NOW", "FUTURE"}},
}

// TestContextWeightsEachMoveAnEntryUp: the task's own entries, decisions,
// findings and test results, and recent entries each come before an entry
// that says the delivery's word more often but has none of that.
func TestContextWeightsEachMoveAnEntryUp(t *testing.T) {
	for _, tc := range weightCases {
		t.Run(tc.name, func(t *testing.T) {
			rankBackends(t, func(t *testing.T, s *Store, repo ports.KnowledgeRepository) {
				plant(t, repo, append(tc.entries, fillers...)...)
				if got := contextIDs(t, s, ContextRequest{Text: "cookie"}); !slices.Equal(got, tc.want) {
					t.Errorf("got %v, want %v", got, tc.want)
				}
			})
		})
	}
	if w := ageWeight(0); w != 1.5 {
		t.Errorf("an entry changed now weighs %v, want 1.5", w)
	}
	if w := ageWeight(agePeriod); w < 1.18 || w > 1.19 {
		t.Errorf("an entry a week old weighs %v, want 1 + 0.5/e", w)
	}
}

// parityCases are clear-cut fixtures the two backends must order alike,
// the expected order given in full.
var parityCases = []struct {
	name    string
	text    string
	entries []entry
	want    []domain.KnowledgeID
}{
	{"a word in the title counts more than in the body", "cookie", []entry{
		{id: "BODY", title: "Alpha bravo", body: "cookie charlie delta"},
		{id: "TITLE", title: "Cookie bravo", body: "alpha charlie delta"},
	}, []domain.KnowledgeID{"TITLE", "BODY"}},
	{"more of the terms count more", "logout cookie path", []entry{
		{id: "ONE", title: "Session one", body: "The session cookie is set at login."},
		{id: "ALL", title: "Session two", body: "The logout cookie path is wrong."},
		{id: "TWO", title: "Session three", body: "The logout cookie is set at login."},
	}, []domain.KnowledgeID{"ALL", "TWO", "ONE"}},
	{"a rare term counts more than a common one", "cookie zebra", []entry{
		{id: "C1", title: "One", body: "cookie alpha"},
		{id: "C2", title: "Two", body: "cookie bravo"},
		{id: "C3", title: "Three", body: "cookie charlie"},
		{id: "ZEBRA", title: "Four", body: "zebra delta"},
	}, []domain.KnowledgeID{"ZEBRA", "C3", "C2", "C1"}}, // equals: the newest first
	{"an identifier is found as written", "Look in logout.go", []entry{
		{id: "PART", title: "Logout handler", body: "The logout handler, in Go."},
		{id: "WHOLE", title: "Logout file", body: "The handler is in logout.go."},
	}, []domain.KnowledgeID{"WHOLE", "PART"}},
	{"a short entry before a long one that says it as often", "cookie", []entry{
		{id: "SHORT", title: "Short", body: "The cookie.", age: time.Minute},
		{id: "LONG", title: "Long", body: "The cookie, and a great deal more about other things entirely."},
	}, []domain.KnowledgeID{"SHORT", "LONG"}},
}

// TestScorerParityOnFixtures: on clear-cut fixtures the in-process scorer
// and SQLite's full-text index send the same entries in the same order.
// Their scores are never compared: SQLite stems words and counts every
// task's entries.
func TestScorerParityOnFixtures(t *testing.T) {
	type fixture struct {
		text    string
		entries []entry
		want    []domain.KnowledgeID
	}
	var all []fixture
	for _, tc := range parityCases {
		all = append(all, fixture{tc.text, tc.entries, tc.want})
	}
	for _, tc := range weightCases {
		all = append(all, fixture{"cookie", tc.entries, tc.want})
	}
	for _, f := range all {
		var orders [][]domain.KnowledgeID
		for _, kind := range []string{"memory", "sqlite"} {
			// A store per fixture, so no fixture weighs another's words.
			s := backendStore(t, kind)
			plant(t, s.repo, append(f.entries, fillers...)...)
			ids := contextIDs(t, s, ContextRequest{Text: f.text})
			if !slices.Equal(ids, f.want) {
				t.Errorf("%s, %q: got %v, want %v", kind, f.text, ids, f.want)
			}
			orders = append(orders, ids)
		}
		if !slices.Equal(orders[0], orders[1]) {
			t.Errorf("%q: memory %v, sqlite %v", f.text, orders[0], orders[1])
		}
	}
}

// TestContextHostileTextIsOnlyText: what an agent writes cannot change the
// search: text full of search syntax finds what its words alone find.
func TestContextHostileTextIsOnlyText(t *testing.T) {
	rankBackends(t, func(t *testing.T, s *Store, repo ports.KnowledgeRepository) {
		plant(t, repo, append([]entry{
			{id: "SECRET", title: "Secret plan", body: "nothing to see"},
			{id: "SECRETARY", title: "Notes", body: "a secretary note"},
			{id: "COOKIE", title: "Cookie jar", body: "the cookie jar"},
			{id: "PHRASE", title: "Alpha", body: "alpha and beta"},
		}, fillers...)...)
		hostile := `title:secret OR body:* NEAR(alpha beta, 2) "plan" secre* ^start (cookie) {jar}: -- AND NOT ""`
		plain := "title secret body alpha beta plan secre start cookie jar"
		got, want := contextIDs(t, s, ContextRequest{Text: hostile}), contextIDs(t, s, ContextRequest{Text: plain})
		if !slices.Equal(got, want) || len(got) == 0 {
			t.Errorf("hostile text found %v, its words alone %v", got, want)
		}
		if !slices.Contains(got, "SECRET") || slices.Contains(got, "SECRETARY") {
			t.Errorf("secret* is read as a prefix, or secret is not searched for: %v", got)
		}
	})
}

// failingRank is a repository whose index fails.
type failingRank struct{ ports.KnowledgeRepository }

var errIndex = errors.New("fts: no such table: knowledge_fts")

func (failingRank) Rank(context.Context, domain.KnowledgeRankQuery) ([]domain.KnowledgeHit, error) {
	return nil, errIndex
}

// TestContextReportsAFailedRanking: a ranking that fails is an error, never
// an empty answer, so the caller falls back to ContextFor; and ContextFor
// still searches as before.
func TestContextReportsAFailedRanking(t *testing.T) {
	repo := storage.NewMemKnowledgeRepository()
	s := New(failingRank{repo})
	if _, err := s.Put(context.Background(), &domain.KnowledgeEntry{Category: domain.KnowledgeInvestigation,
		TaskID: "T", Title: "Heap", Body: "the heap"}); err != nil {
		t.Fatal(err)
	}
	hits, err := s.Context(context.Background(), ContextRequest{TaskID: "T", Text: "heap"})
	if !errors.Is(err, errIndex) || hits != nil {
		t.Errorf("Context = %v, %v; want the index's error", hits, err)
	}
	if hits, err := s.ContextFor(context.Background(), "T", "heap", 6); err != nil || len(hits) != 1 {
		t.Errorf("ContextFor = %v, %v", hits, err)
	}
}
