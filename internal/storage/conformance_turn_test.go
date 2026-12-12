package storage

import (
	"errors"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// TestConformance_ATurnIsRecordedAtItsStartAndCompletedAtItsEnd: the same
// record on both backends, from hand-over to outcome and usage.
func TestConformance_ATurnIsRecordedAtItsStartAndCompletedAtItsEnd(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		start := time.Now()
		turn := &domain.Turn{ID: "TURN-1", TaskID: "T", AgentID: "codex", Messages: []domain.MessageID{"M1", "M2"}, StartedAt: start}
		if err := s.Turns.Create(c, turn); err != nil {
			t.Fatal(err)
		}
		if err := s.Turns.Create(c, turn); !errors.Is(err, ports.ErrAlreadyExists) {
			t.Fatalf("the same turn recorded twice: %v", err)
		}
		_ = s.Turns.Create(c, &domain.Turn{ID: "TURN-0", TaskID: "T", AgentID: "opus", StartedAt: start})
		turn.Messages[0] = "mutated"

		end := start.Add(time.Minute)
		done := &domain.Turn{ID: "TURN-1", TaskID: "T", AgentID: "codex", Messages: []domain.MessageID{"M1", "M2"},
			StartedAt: start, EndedAt: &end, Outcome: domain.TurnFailed, FailureKind: domain.FailureTimeout,
			CostUSD: 0.25, InputTokens: 100, OutputTokens: 20, CacheReadTokens: 5000}
		if err := s.Turns.Update(c, done); err != nil {
			t.Fatal(err)
		}
		if err := s.Turns.Update(c, &domain.Turn{ID: "TURN-9"}); !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("updating an unknown turn: %v", err)
		}

		list, err := s.Turns.ListByTask(c, "T")
		if err != nil || len(list) != 2 || list[0].ID != "TURN-1" || list[1].ID != "TURN-0" {
			t.Fatalf("turns come back in the order they started: %v %+v", err, list)
		}
		got := list[0]
		if len(got.Messages) != 2 || got.Messages[0] != "M1" || !got.StartedAt.Equal(start) || got.EndedAt == nil ||
			!got.EndedAt.Equal(end) || got.Outcome != domain.TurnFailed || got.FailureKind != domain.FailureTimeout ||
			got.CostUSD != 0.25 || got.InputTokens != 100 || got.OutputTokens != 20 || got.CacheReadTokens != 5000 {
			t.Fatalf("round trip lost data: %+v", got)
		}
		if list[1].EndedAt != nil || list[1].Outcome != domain.TurnRunning || list[1].Messages != nil {
			t.Fatalf("a running turn with no messages: %+v", list[1])
		}
		if other, _ := s.Turns.ListByTask(c, "OTHER"); len(other) != 0 {
			t.Fatalf("another task's turns: %+v", other)
		}
	})
}

func TestConformance_TurnsTakePartInTransactions(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		err := s.WithTx(c, func(tx *ports.Storage) error {
			if err := tx.Turns.Create(c, &domain.Turn{ID: "TURN-1", TaskID: "T", StartedAt: time.Now()}); err != nil {
				return err
			}
			return errBoom
		})
		if !errors.Is(err, errBoom) {
			t.Fatal(err)
		}
		if list, _ := s.Turns.ListByTask(c, "T"); len(list) != 0 {
			t.Error("a rolled-back turn survived")
		}
	})
}

// TestConformance_ATurnKeepsWhatItsPromptWasMadeOf: the prompt's mode,
// bytes, system bytes, bytes by section and brief version, the cache writes,
// how full the context was, whether the turn woke its agent and what its
// reply amounted to come back as written, on both backends.
func TestConformance_ATurnKeepsWhatItsPromptWasMadeOf(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		start := time.Now()
		turn := &domain.Turn{ID: "TURN-1", TaskID: "T", AgentID: "codex", StartedAt: start,
			PromptMode: "turn", PromptBytes: 4297, PromptSystem: 12, BriefVersion: "a1b2c3",
			PromptSections:   map[string]int{"incoming": 126, "rules": 903, "reply_format": 3268},
			CacheWriteTokens: 52, ContextTokens: 30515, ContextWindow: 200000, Passive: true,
			ReplyKind: domain.ReplyNone}
		if err := s.Turns.Create(c, turn); err != nil {
			t.Fatal(err)
		}
		turn.PromptSections["incoming"] = 1 // the store keeps its own copy
		_ = s.Turns.Create(c, &domain.Turn{ID: "TURN-2", TaskID: "T", AgentID: "opus", StartedAt: start})

		list, err := s.Turns.ListByTask(c, "T")
		if err != nil || len(list) != 2 {
			t.Fatalf("%v %+v", err, list)
		}
		got := list[0]
		if got.PromptMode != "turn" || got.PromptBytes != 4297 || got.PromptSystem != 12 || got.BriefVersion != "a1b2c3" ||
			len(got.PromptSections) != 3 || got.PromptSections["incoming"] != 126 || got.PromptSections["rules"] != 903 ||
			got.PromptSections["reply_format"] != 3268 || got.CacheWriteTokens != 52 || got.ContextTokens != 30515 ||
			got.ContextWindow != 200000 || !got.Passive || got.ReplyKind != domain.ReplyNone {
			t.Fatalf("round trip lost data: %+v", got)
		}
		if plain := list[1]; plain.PromptMode != "" || plain.PromptBytes != 0 || len(plain.PromptSections) != 0 ||
			plain.Passive || plain.ReplyKind != domain.ReplyUnknown || plain.ContextTokens != 0 {
			t.Fatalf("a turn with no prompt reported: %+v", plain)
		}

		got.ReplyKind, got.Passive, got.PromptSections = domain.ReplyMessage, false, map[string]int{"board": 631}
		if err := s.Turns.Update(c, got); err != nil {
			t.Fatal(err)
		}
		list, _ = s.Turns.ListByTask(c, "T")
		if u := list[0]; u.ReplyKind != domain.ReplyMessage || u.Passive || len(u.PromptSections) != 1 ||
			u.PromptSections["board"] != 631 {
			t.Fatalf("update lost data: %+v", u)
		}
	})
}
