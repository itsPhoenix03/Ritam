package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

func sampleLane(task domain.TaskID, agent domain.AgentID) *domain.Lane {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	path := "/ws/.ritam/lanes/" + string(task) + "/" + string(agent)
	return &domain.Lane{TaskID: task, AgentID: agent, Root: "/ws", Path: path, Baseline: path + ".baseline.json.gz",
		State: domain.LaneActive, CreatedAt: at, UpdatedAt: at}
}

// TestConformance_LanesRoundTripInOrder: a lane comes back as it was
// stored and as it was updated, one per task and agent; an update from a
// stale copy is refused; a task's lanes, and all lanes, come back in the
// order they were made; and what a caller holds is a copy.
func TestConformance_LanesRoundTripInOrder(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		b := sampleLane("T", "b")
		if err := s.Lanes.Create(c, b); err != nil || b.Version != 1 {
			t.Fatalf("create: %v, version %d", err, b.Version)
		}
		if err := s.Lanes.Create(c, sampleLane("T", "b")); !errors.Is(err, ports.ErrAlreadyExists) {
			t.Fatalf("the same task and agent twice: %v", err)
		}
		for _, l := range []*domain.Lane{sampleLane("OTHER", "b"), sampleLane("T", "a")} {
			if err := s.Lanes.Create(c, l); err != nil {
				t.Fatal(err)
			}
		}
		b.Path = "mutated"
		got, err := s.Lanes.Get(c, "T", "b")
		if err != nil || got.Path != "/ws/.ritam/lanes/T/b" || got.Version != 1 || got.Root != "/ws" ||
			got.Baseline != "/ws/.ritam/lanes/T/b.baseline.json.gz" || got.State != domain.LaneActive ||
			!got.CreatedAt.Equal(b.CreatedAt) || !got.UpdatedAt.Equal(b.UpdatedAt) {
			t.Fatalf("a stored lane is a copy of what was stored: %v %+v", err, got)
		}

		got.State, got.UpdatedAt = domain.LaneLanding, got.UpdatedAt.Add(time.Minute)
		stale := got.Clone()
		if err := s.Lanes.Update(c, got); err != nil || got.Version != 2 {
			t.Fatalf("update: %v, version %d", err, got.Version)
		}
		stale.State = domain.LaneRemoved
		if err := s.Lanes.Update(c, stale); !errors.Is(err, ports.ErrConflict) {
			t.Fatalf("an update from a stale copy: %v", err)
		}
		again, err := s.Lanes.Get(c, "T", "b")
		if err != nil || again.State != domain.LaneLanding || again.Version != 2 || !again.UpdatedAt.Equal(got.UpdatedAt) {
			t.Fatalf("the update is kept, the stale one is not: %v %+v", err, again)
		}
		if err := s.Lanes.Update(c, sampleLane("T", "nobody")); !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("updating a lane never stored: %v", err)
		}
		if _, err := s.Lanes.Get(c, "T", "nobody"); !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("a lane never stored: %v", err)
		}
		if _, err := s.Lanes.Get(c, "OTHER", "a"); !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("a lane is its task's and its agent's: %v", err)
		}

		list, err := s.Lanes.ListByTask(c, "T")
		if err != nil || len(list) != 2 || list[0].AgentID != "b" || list[1].AgentID != "a" ||
			list[0].State != domain.LaneLanding || list[0].Version != 2 || list[1].Version != 1 {
			t.Fatalf("a task's lanes in the order they were made, as updated: %v %+v", err, list)
		}
		list[0].State = domain.LaneRemoved
		if again, _ := s.Lanes.Get(c, "T", "b"); again.State != domain.LaneLanding {
			t.Fatal("a listed lane is a copy")
		}
		all, err := s.Lanes.List(c)
		if err != nil || len(all) != 3 || all[0].TaskID != "T" || all[1].TaskID != "OTHER" || all[2].AgentID != "a" {
			t.Fatalf("every lane in the order they were made: %v %+v", err, all)
		}
		if none, err := s.Lanes.ListByTask(c, "NONE"); err != nil || none == nil || len(none) != 0 {
			t.Fatalf("a task with no lanes: %v %#v", err, none)
		}
	})
}

// TestConformance_LanesRollBack: a lane stored, or updated, in a
// transaction that failed is not kept.
func TestConformance_LanesRollBack(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		kept := sampleLane("T", "kept")
		if err := s.Lanes.Create(c, kept); err != nil {
			t.Fatal(err)
		}
		boom := errors.New("boom")
		err := s.WithTx(c, func(tx *ports.Storage) error {
			if err := tx.Lanes.Create(c, sampleLane("T", "gone")); err != nil {
				return err
			}
			l, err := tx.Lanes.Get(c, "T", "kept")
			if err != nil {
				return err
			}
			l.State = domain.LaneRemoved
			if err := tx.Lanes.Update(c, l); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("WithTx: %v", err)
		}
		list, _ := s.Lanes.ListByTask(c, "T")
		if len(list) != 1 || list[0].AgentID != "kept" || list[0].State != domain.LaneActive || list[0].Version != 1 {
			t.Fatalf("what the failed transaction did is undone: %+v", list)
		}
		if err := s.Lanes.Create(c, sampleLane("T", "gone")); err != nil {
			t.Fatalf("a lane rolled back can be stored again: %v", err)
		}
	})
}

// beforeLanes is the schema version before lanes were kept.
const beforeLanes = 9

// TestSQLiteUpgradesToKeepLanes: a database made before lanes were kept
// upgrades with what it held intact, and keeps lanes after.
func TestSQLiteUpgradesToKeepLanes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:beforeLanes] {
		if _, err := raw.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, beforeLanes)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO sequences(name, n) VALUES ('verification', 3)`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := db.Storage()
	if n, err := s.VerificationRuns.NextSequence(ctx()); err != nil || n != 4 {
		t.Fatalf("what the database held before is kept: %d %v", n, err)
	}
	if err := s.Lanes.Create(ctx(), sampleLane("T", "a")); err != nil {
		t.Fatal(err)
	}
	if list, err := s.Lanes.List(ctx()); err != nil || len(list) != 1 {
		t.Fatalf("a lane stored after the upgrade: %v %+v", err, list)
	}
	var version int
	if err := db.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("schema version %d %v, want %d", version, err, len(migrations))
	}
}
