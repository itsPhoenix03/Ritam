package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// knowledgeFillers share no word with the terms searched for here, so
// that no term is in half the entries or more, where it would weigh
// almost nothing.
func knowledgeFillers(t *testing.T, s *ports.Storage) {
	t.Helper()
	for i, body := range []string{"The build cache is cleared nightly.", "Release notes are written by hand.",
		"The benchmark runs for ten seconds.", "Format with clang-format first."} {
		if err := s.Knowledge.Put(ctx(), &domain.KnowledgeEntry{ID: domain.KnowledgeID(fmt.Sprintf("F%d", i)),
			Category: domain.KnowledgeAgentNote, TaskID: "T", Title: "Filler", Body: body, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
}

func putKnowledge(t *testing.T, s *ports.Storage, id domain.KnowledgeID, task domain.TaskID, title, body string) *domain.KnowledgeEntry {
	t.Helper()
	e := &domain.KnowledgeEntry{ID: id, Category: domain.KnowledgeInvestigation, TaskID: task, Title: title, Body: body,
		CreatedAt: time.Now()}
	if err := s.Knowledge.Put(ctx(), e); err != nil {
		t.Fatal(err)
	}
	return e
}

func rankIDs(t *testing.T, r ports.KnowledgeRepository, task domain.TaskID, terms ...string) []domain.KnowledgeID {
	t.Helper()
	hits, err := r.Rank(ctx(), domain.KnowledgeRankQuery{TaskID: task, Terms: terms})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if h.Score <= 0 {
			t.Errorf("%s scored %v; a found entry scores above zero", h.Entry.ID, h.Score)
		}
	}
	return hitIDs(hits)
}

// TestConformance_KnowledgeRank: Rank finds the entries of the task and the
// project-wide ones that hold a term, in title or body, never another
// task's; the title counts more than the body; and what it returns is a
// copy.
func TestConformance_KnowledgeRank(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		knowledgeFillers(t, s)
		// TITLE is the older, so only its title match puts it first.
		putKnowledge(t, s, "TITLE", "T", "Cookie bravo", "alpha charlie delta")
		time.Sleep(2 * time.Millisecond)
		putKnowledge(t, s, "BODY", "T", "Alpha bravo", "cookie charlie delta")
		putKnowledge(t, s, "GLOBAL", "", "Policy", "Every cookie is Secure.")
		putKnowledge(t, s, "OTHER", "U", "Cookie", "cookie cookie cookie")
		putKnowledge(t, s, "UNRELATED", "T", "Heap", "Two heaps.")
		got := rankIDs(t, s.Knowledge, "T", "cookie")
		if len(got) != 3 || got[0] != "TITLE" || !slices.Contains(got, "BODY") || !slices.Contains(got, "GLOBAL") {
			t.Errorf("got %v, want TITLE first, then BODY and GLOBAL; never OTHER or UNRELATED", got)
		}
		if got := rankIDs(t, s.Knowledge, "T", "zebra"); len(got) != 0 {
			t.Errorf("a word no entry holds found %v", got)
		}
		if got := rankIDs(t, s.Knowledge, "T"); len(got) != 0 {
			t.Errorf("no terms found %v", got)
		}
		if got := rankIDs(t, s.Knowledge, "", "cookie"); !slices.Equal(got, []domain.KnowledgeID{"GLOBAL"}) {
			t.Errorf("with no task, only the project-wide entries: %v", got)
		}
		if got := rankIDs(t, s.Knowledge, "U", "cookie"); len(got) != 2 || got[0] != "OTHER" {
			t.Errorf("task U: %v", got)
		}
		// An identifier is a phrase: its words together, in order.
		putKnowledge(t, s, "FILE", "T", "Handler", "It is in logout.go now.")
		putKnowledge(t, s, "APART", "T", "Handler two", "logout, then go")
		if got := rankIDs(t, s.Knowledge, "T", "logout.go"); !slices.Equal(got, []domain.KnowledgeID{"FILE"}) {
			t.Errorf("logout.go found %v", got)
		}
		hits, _ := s.Knowledge.Rank(ctx(), domain.KnowledgeRankQuery{TaskID: "T", Terms: []string{"cookie"}})
		hits[0].Entry.Title = "changed"
		if e, _ := s.Knowledge.Get(ctx(), "TITLE"); e.Title != "Cookie bravo" {
			t.Errorf("a ranked entry shares the stored one: %q", e.Title)
		}
	})
}

// TestFTSKeptInSyncOnUpdate: what Rank finds follows every update and
// delete: an entry is found by its new words, not its old ones, under its
// new task, and not at all once deleted. In SQLite the index holds exactly
// one row per entry, with the entry's title and body.
func TestFTSKeptInSyncOnUpdate(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		knowledgeFillers(t, s)
		e := putKnowledge(t, s, "K1", "T", "Alpha", "zebra")
		if got := rankIDs(t, s.Knowledge, "T", "zebra"); !slices.Equal(got, []domain.KnowledgeID{"K1"}) {
			t.Fatalf("after the put: %v", got)
		}
		e.Title, e.Body = "Bravo", "giraffe"
		if err := s.Knowledge.Update(ctx(), e); err != nil {
			t.Fatal(err)
		}
		if got := rankIDs(t, s.Knowledge, "T", "zebra"); len(got) != 0 {
			t.Errorf("found by the words it no longer holds: %v", got)
		}
		if got := rankIDs(t, s.Knowledge, "T", "alpha"); len(got) != 0 {
			t.Errorf("found by the title it no longer has: %v", got)
		}
		if got := rankIDs(t, s.Knowledge, "T", "giraffe", "bravo"); !slices.Equal(got, []domain.KnowledgeID{"K1"}) {
			t.Errorf("not found by its new words: %v", got)
		}
		e.TaskID = "U"
		if err := s.Knowledge.Update(ctx(), e); err != nil {
			t.Fatal(err)
		}
		if got := rankIDs(t, s.Knowledge, "T", "giraffe"); len(got) != 0 {
			t.Errorf("found under the task it left: %v", got)
		}
		if got := rankIDs(t, s.Knowledge, "U", "giraffe"); !slices.Equal(got, []domain.KnowledgeID{"K1"}) {
			t.Errorf("not found under its new task: %v", got)
		}
		if err := s.Knowledge.Delete(ctx(), "K1"); err != nil {
			t.Fatal(err)
		}
		if got := rankIDs(t, s.Knowledge, "U", "giraffe"); len(got) != 0 {
			t.Errorf("found once deleted: %v", got)
		}
	})

	db := openKnowledgeDB(t)
	s := db.Storage()
	knowledgeFillers(t, s)
	e := putKnowledge(t, s, "K1", "T", "Alpha", "zebra")
	checkIndex(t, db)
	e.Title, e.Body, e.Category, e.TaskID = "Bravo", "giraffe", domain.KnowledgeDecision, "U"
	if err := s.Knowledge.Update(ctx(), e); err != nil {
		t.Fatal(err)
	}
	checkIndex(t, db)
	if err := s.Knowledge.Delete(ctx(), "K1"); err != nil {
		t.Fatal(err)
	}
	checkIndex(t, db)
}

func openKnowledgeDB(t *testing.T) *SQLite {
	t.Helper()
	db, err := OpenSQLite(filepath.Join(t.TempDir(), "ritam.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// checkIndex fails unless the full-text index holds exactly one row per
// entry, keyed by its seq, with its id, task, category, title and body.
func checkIndex(t *testing.T, db *SQLite) {
	t.Helper()
	index := map[int64]string{}
	rows, err := db.db.Query(`SELECT rowid, entry_id, task_id, category, title, body FROM knowledge_fts`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var seq int64
		var id, task, cat, title, body string
		if err := rows.Scan(&seq, &id, &task, &cat, &title, &body); err != nil {
			t.Fatal(err)
		}
		index[seq] = fmt.Sprint(id, "|", task, "|", cat, "|", title, "|", body)
	}
	_ = rows.Close()
	want := map[int64]string{}
	rows, err = db.db.Query(`SELECT seq, data FROM knowledge`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var seq int64
		var data string
		if err := rows.Scan(&seq, &data); err != nil {
			t.Fatal(err)
		}
		var e domain.KnowledgeEntry
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			t.Fatal(err)
		}
		want[seq] = fmt.Sprint(e.ID, "|", e.TaskID, "|", e.Category, "|", e.Title, "|", e.Body)
	}
	_ = rows.Close()
	if fmt.Sprint(index) != fmt.Sprint(want) {
		t.Errorf("the index disagrees with the entries:\nindex   %v\nentries %v", index, want)
	}
}

// TestFTSRowsWrittenInTheEntrysTransaction: the index is written in the
// transaction that writes the entry. A transaction that fails leaves no
// row behind and takes none away, whatever it put, updated or deleted; one
// that commits leaves the index as its writes left the entries; and inside
// it, Rank sees its own writes.
func TestFTSRowsWrittenInTheEntrysTransaction(t *testing.T) {
	errBoom := errors.New("boom")
	backends(t, func(t *testing.T, s *ports.Storage) {
		knowledgeFillers(t, s)
		kept := putKnowledge(t, s, "KEPT", "T", "Alpha", "zebra")
		err := s.WithTx(ctx(), func(tx *ports.Storage) error {
			putKnowledge(t, tx, "NEW", "T", "Bravo", "giraffe")
			changed := *kept
			changed.Body = "okapi"
			if err := tx.Knowledge.Update(ctx(), &changed); err != nil {
				return err
			}
			if got := rankIDs(t, tx.Knowledge, "T", "giraffe", "okapi"); len(got) != 2 {
				t.Errorf("inside the transaction its writes are not found: %v", got)
			}
			if err := tx.Knowledge.Delete(ctx(), "F0"); err != nil {
				return err
			}
			return errBoom
		})
		if !errors.Is(err, errBoom) {
			t.Fatalf("WithTx = %v", err)
		}
		if got := rankIDs(t, s.Knowledge, "T", "giraffe", "okapi"); len(got) != 0 {
			t.Errorf("a rolled-back write is found: %v", got)
		}
		if got := rankIDs(t, s.Knowledge, "T", "zebra", "cache"); len(got) != 2 {
			t.Errorf("a rolled-back update or delete took an entry away: %v", got)
		}
		if err := s.WithTx(ctx(), func(tx *ports.Storage) error {
			putKnowledge(t, tx, "NEW", "T", "Bravo", "giraffe")
			return tx.Knowledge.Delete(ctx(), "KEPT")
		}); err != nil {
			t.Fatal(err)
		}
		if got := rankIDs(t, s.Knowledge, "T", "giraffe", "zebra"); !slices.Equal(got, []domain.KnowledgeID{"NEW"}) {
			t.Errorf("after the commit: %v", got)
		}
	})

	db := openKnowledgeDB(t)
	s := db.Storage()
	knowledgeFillers(t, s)
	_ = s.WithTx(ctx(), func(tx *ports.Storage) error {
		putKnowledge(t, tx, "NEW", "T", "Bravo", "giraffe")
		_ = tx.Knowledge.Delete(ctx(), "F1")
		return errBoom
	})
	checkIndex(t, db)
	if err := s.WithTx(ctx(), func(tx *ports.Storage) error {
		putKnowledge(t, tx, "NEW", "T", "Bravo", "giraffe")
		return tx.Knowledge.Delete(ctx(), "F1")
	}); err != nil {
		t.Fatal(err)
	}
	checkIndex(t, db)
}

// TestKnowledgeRankTermsAreOnlyText: a term is text to find, a phrase of
// its words, whatever it holds: no quote, OR, NEAR, prefix star, column
// filter or parenthesis in it is read as search syntax, and none of them
// makes the search fail.
func TestKnowledgeRankTermsAreOnlyText(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		knowledgeFillers(t, s)
		putKnowledge(t, s, "SECRET", "T", "Secret plan", "nothing here")
		putKnowledge(t, s, "SECRETARY", "T", "Notes", "the secretary is out")
		putKnowledge(t, s, "ZZZ", "T", "Sleep", "zzz")
		putKnowledge(t, s, "NEAR", "T", "Words", "alpha then some words then beta")
		putKnowledge(t, s, "PHRASE", "T", "Quote", `she said "or zzz" twice`)
		for _, tc := range []struct {
			term string
			want []domain.KnowledgeID
		}{
			{"title:secret", nil}, // a column filter would find SECRET
			{"secre*", nil},       // a prefix would find SECRET and SECRETARY
			{`" OR "zzz`, []domain.KnowledgeID{"PHRASE"}}, // OR would find ZZZ
			{"NEAR(alpha beta, 10)", nil},                 // NEAR would find NEAR
			{`"`, nil}, {"*", nil}, {"(", nil}, {")", nil}, {"^", nil}, {":", nil}, {"-", nil}, {"", nil},
			{"secret) OR (zzz", nil},
			{"^secret", []domain.KnowledgeID{"SECRET"}},
			{"secret", []domain.KnowledgeID{"SECRET"}},
		} {
			hits, err := s.Knowledge.Rank(ctx(), domain.KnowledgeRankQuery{TaskID: "T", Terms: []string{tc.term}})
			if err != nil {
				t.Errorf("%q: %v", tc.term, err)
				continue
			}
			if got := hitIDs(hits); !slices.Equal(got, tc.want) && (len(got) != 0 || len(tc.want) != 0) {
				t.Errorf("%q found %v, want %v", tc.term, got, tc.want)
			}
		}
		// Several hostile terms at once, beside a plain one, find what the
		// plain one finds (" OR " is the word or, which only PHRASE holds,
		// so the order may differ).
		want := rankIDs(t, s.Knowledge, "T", "zzz")
		got := rankIDs(t, s.Knowledge, "T", `"`, "title:secret", "zzz", `" OR "`)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) || len(want) != 2 {
			t.Errorf("found %v, want %v", got, want)
		}
	})
	if got := ftsQuery([]string{`a"b`, "c d", `"`}); got != `"a""b" OR "c d" OR """"` {
		t.Errorf("ftsQuery = %s", got)
	}
}

// TestSQLiteRankFailsWithoutTheIndex: a ranking the index cannot answer
// is an error, never an empty answer that would send an agent nothing.
func TestSQLiteRankFailsWithoutTheIndex(t *testing.T) {
	db := openKnowledgeDB(t)
	s := db.Storage()
	putKnowledge(t, s, "K1", "T", "Alpha", "zebra")
	if _, err := db.db.Exec(`DROP TABLE knowledge_fts`); err != nil {
		t.Fatal(err)
	}
	if hits, err := s.Knowledge.Rank(ctx(), domain.KnowledgeRankQuery{TaskID: "T", Terms: []string{"zebra"}}); err == nil {
		t.Errorf("Rank without its index = %v, nil", hits)
	}
}

// beforeKnowledgeIndex is the schema version before knowledge was indexed
// for ranking.
const beforeKnowledgeIndex = 11

// TestSQLiteUpgradesToIndexKnowledge: a database made before the index
// upgrades with every entry it held indexed, and keeps indexing the
// entries written after.
func TestSQLiteUpgradesToIndexKnowledge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:beforeKnowledgeIndex] {
		if _, err := raw.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, beforeKnowledgeIndex)); err != nil {
		t.Fatal(err)
	}
	old := []*domain.KnowledgeEntry{
		{ID: "OLD1", Category: domain.KnowledgeDecision, TaskID: "T", Title: "Cookie path", Body: "Clear it with Path=/."},
		{ID: "OLD2", Category: domain.KnowledgeInvestigation, TaskID: "", Title: "Heap", Body: "The zebra heap."},
		{ID: "OLD3", Category: domain.KnowledgeInvestigation, TaskID: "U", Title: "Other", Body: "zebra"},
	}
	for _, e := range old {
		data, err := encode(e)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`INSERT INTO knowledge(id, task_id, agent_id, category, data) VALUES (?, ?, '', ?, ?)`,
			string(e.ID), string(e.TaskID), string(e.Category), data); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw.Close()

	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := db.Storage()
	checkIndex(t, db)
	if n, err := db.Changes(ctx()); err != nil || n == 0 {
		t.Errorf("the entries indexed by the upgrade are changes, as other upgrades' rows are: %d %v", n, err)
	}
	if got := rankIDs(t, s.Knowledge, "T", "cookie"); !slices.Equal(got, []domain.KnowledgeID{"OLD1"}) {
		t.Errorf("an entry stored before the upgrade is not found: %v", got)
	}
	if got := rankIDs(t, s.Knowledge, "T", "zebra"); !slices.Equal(got, []domain.KnowledgeID{"OLD2"}) {
		t.Errorf("the project-wide entry stored before the upgrade: %v", got)
	}
	putKnowledge(t, s, "NEW", "T", "Cookie jar", "A cookie written after the upgrade.")
	if got := rankIDs(t, s.Knowledge, "T", "cookie"); len(got) != 2 {
		t.Errorf("an entry written after the upgrade: %v", got)
	}
	checkIndex(t, db)
	var version int
	if err := db.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("schema version %d %v, want %d", version, err, len(migrations))
	}
}

// TestSQLiteNewDatabaseReadsAsUnchanged: the rows the full-text index
// writes as a new database is made are not changes, so a backup is not
// taken of a database nobody has written to; a write is one.
func TestSQLiteNewDatabaseReadsAsUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := db.Changes(ctx()); err != nil || n != 0 {
		t.Errorf("a new database has %d changes, %v", n, err)
	}
	putKnowledge(t, db.Storage(), "K1", "T", "Alpha", "zebra")
	if n, _ := db.Changes(ctx()); n == 0 {
		t.Error("an entry written is not a change")
	}
	_ = db.Close()
	db, err = OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n, err := db.Changes(ctx()); err != nil || n != 0 {
		t.Errorf("a database opened again has %d changes, %v", n, err)
	}
}
