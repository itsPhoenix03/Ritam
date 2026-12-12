package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// TestShortIDsSequentialPerTask: each task's messages are numbered M1, M2,
// ... in the order they are recorded, each task on its own. A message that
// is not recorded -- its id taken, or its transaction rolled back -- gives
// its number back, and a short id finds its message only in its own task.
func TestShortIDsSequentialPerTask(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		now := time.Now()
		msg := func(id domain.MessageID, task domain.TaskID) *domain.Message {
			return &domain.Message{ID: id, TaskID: task, FromAgent: "opus", ToAgent: "codex", Type: domain.MsgQuestion,
				Content: string(id), Timestamp: now}
		}
		appendAll := func(ms ...*domain.Message) {
			t.Helper()
			for _, m := range ms {
				if err := s.Messages.Append(c, m); err != nil {
					t.Fatal(err)
				}
			}
		}
		a1, a2, b1 := msg("MSG-A1", "A"), msg("MSG-A2", "A"), msg("MSG-B1", "B")
		appendAll(a1, b1, a2)
		if a1.ShortID != "M1" || a2.ShortID != "M2" || b1.ShortID != "M1" {
			t.Fatalf("numbered per task: %s %s %s", a1.ShortID, a2.ShortID, b1.ShortID)
		}

		if err := s.Messages.Append(c, msg("MSG-A1", "A")); !errors.Is(err, ports.ErrAlreadyExists) {
			t.Fatalf("the same id twice: %v", err)
		}
		boom := errors.New("boom")
		if err := s.WithTx(c, func(tx *ports.Storage) error {
			if err := tx.Messages.Append(c, msg("MSG-GONE", "A")); err != nil {
				return err
			}
			return boom
		}); !errors.Is(err, boom) {
			t.Fatalf("the transaction: %v", err)
		}
		a3 := msg("MSG-A3", "A")
		appendAll(a3)
		if a3.ShortID != "M3" {
			t.Fatalf("a message not recorded gives its number back: the next is %s, want M3", a3.ShortID)
		}

		got, err := s.Messages.GetByShortID(c, "A", "M2")
		if err != nil || got.ID != "MSG-A2" || got.ShortID != "M2" {
			t.Fatalf("M2 of A: %v %+v", err, got)
		}
		if got, err := s.Messages.Get(c, "MSG-B1"); err != nil || got.ShortID != "M1" {
			t.Fatalf("the short id is stored with the message: %v %+v", err, got)
		}
		for _, miss := range []struct {
			task  domain.TaskID
			short string
		}{{"B", "M2"}, {"A", "M9"}, {"A", ""}, {"C", "M1"}} {
			if _, err := s.Messages.GetByShortID(c, miss.task, miss.short); !errors.Is(err, ports.ErrNotFound) {
				t.Errorf("%s of %s: %v, want not found", miss.short, miss.task, err)
			}
		}
		list, _ := s.Messages.ListByTask(c, "A")
		var shorts []string
		for _, m := range list {
			shorts = append(shorts, m.ShortID)
		}
		if !slices.Equal(shorts, []string{"M1", "M2", "M3"}) {
			t.Fatalf("the task's history: %v", shorts)
		}
	})
}

// TestConformance_RefsRoundTrip: the messages a message refers to come back
// in the order it named them, and a message naming none has none.
func TestConformance_RefsRoundTrip(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		m := &domain.Message{ID: "MSG-1", TaskID: "T", FromAgent: "opus", ToAgent: "codex", Type: domain.MsgDelegate,
			Content: "Look at both.", Timestamp: time.Now(), Refs: []domain.MessageID{"MSG-9", "MSG-3"}}
		plain := &domain.Message{ID: "MSG-2", TaskID: "T", FromAgent: "codex", ToAgent: "opus", Type: domain.MsgAnswer,
			Content: "Done.", Timestamp: time.Now()}
		for _, x := range []*domain.Message{m, plain} {
			if err := s.Messages.Append(c, x); err != nil {
				t.Fatal(err)
			}
		}
		m.Refs[0] = "mutated"
		got, err := s.Messages.Get(c, "MSG-1")
		if err != nil || !slices.Equal(got.Refs, []domain.MessageID{"MSG-9", "MSG-3"}) {
			t.Fatalf("refs: %v %+v", err, got)
		}
		if got, _ := s.Messages.Get(c, "MSG-2"); got.Refs != nil {
			t.Fatalf("no refs: %+v", got.Refs)
		}
	})
}

// beforeShortIDs is the schema version before messages had short ids.
const beforeShortIDs = 6

// TestSQLiteUpgradesMessagesRecordedBeforeShortIDs: a message recorded
// before the upgrade keeps no short id, and the task's next message is M1.
func TestSQLiteUpgradesMessagesRecordedBeforeShortIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:beforeShortIDs] {
		if _, err := raw.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, beforeShortIDs)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO messages(id, task_id, from_agent, to_agent, type, content, timestamp,
		requires_response, in_reply_to, round, metadata) VALUES
		('MSG-OLD', 'T', 'opus', 'codex', 'QUESTION', 'Before.', '2026-12-01T10:00:00Z', 0, '', 0, '')`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := db.Storage()
	old, err := s.Messages.Get(ctx(), "MSG-OLD")
	if err != nil || old.ShortID != "" || old.Refs != nil || old.Content != "Before." {
		t.Fatalf("an old message after the upgrade: %v %+v", err, old)
	}
	m := &domain.Message{ID: "MSG-NEW", TaskID: "T", FromAgent: "codex", ToAgent: "opus", Type: domain.MsgAnswer,
		Content: "After.", Timestamp: time.Now()}
	if err := s.Messages.Append(ctx(), m); err != nil || m.ShortID != "M1" {
		t.Fatalf("the first message after the upgrade: %v %q", err, m.ShortID)
	}
	if got, err := s.Messages.GetByShortID(ctx(), "T", "M1"); err != nil || got.ID != "MSG-NEW" {
		t.Fatalf("M1: %v %+v", err, got)
	}
	if _, err := s.Messages.GetByShortID(ctx(), "T", ""); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("no short id finds no old message: %v", err)
	}
}
