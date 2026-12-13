package storage

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

func sampleChangeSet(id domain.ChangeSetID, task domain.TaskID, agent domain.AgentID) *domain.ChangeSet {
	now := time.Now()
	files := []domain.FileChange{
		{Path: "a.go", Op: domain.FileModified, OldHash: "sha256:01", NewHash: "sha256:02", OldSize: 3, NewSize: 4,
			OldMode: 0o644, NewMode: 0o644, Added: 2, Removed: 1},
		{Path: "b/c.txt", Op: domain.FileAdded, NewHash: "sha256:03", NewSize: 9, NewMode: 0o644, Added: 1},
	}
	return &domain.ChangeSet{ID: id, TaskID: task, TurnID: "TURN-1", AgentID: agent, Root: "/ws", Files: files,
		Hash: domain.ChangeSetHash(files), State: domain.ChangeCaptured, CreatedAt: now, UpdatedAt: now}
}

// TestConformance_ChangeSetsRoundTripInOrder: a change set comes back as it
// was stored, a task's come back in the order they were made, and the ids
// are numbered by a sequence of their own.
func TestConformance_ChangeSetsRoundTripInOrder(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		for i := 1; i <= 2; i++ {
			if n, err := s.ChangeSets.NextSequence(c); err != nil || n != i {
				t.Fatalf("sequence %d: %d %v", i, n, err)
			}
		}
		if n, _ := s.Tasks.NextSequence(c); n != 1 {
			t.Fatalf("the change-set sequence is its own, the task one is at %d", n)
		}
		first := sampleChangeSet("CS-002", "T", "codex")
		if err := s.ChangeSets.Create(c, first); err != nil || first.Version != 1 {
			t.Fatalf("create: %v, version %d", err, first.Version)
		}
		if err := s.ChangeSets.Create(c, sampleChangeSet("CS-002", "T", "codex")); !errors.Is(err, ports.ErrAlreadyExists) {
			t.Fatalf("the same id twice: %v", err)
		}
		ext := sampleChangeSet("CS-001", "T", "")
		ext.TurnID, ext.Note = "", "interrupted turn of codex"
		if err := s.ChangeSets.Create(c, ext); err != nil {
			t.Fatal(err)
		}
		_ = s.ChangeSets.Create(c, sampleChangeSet("CS-003", "OTHER", "opus"))
		first.Files[0].Path = "mutated"

		got, err := s.ChangeSets.Get(c, "CS-002")
		if err != nil {
			t.Fatal(err)
		}
		want := sampleChangeSet("CS-002", "T", "codex")
		if got.ID != want.ID || got.TaskID != "T" || got.AgentID != "codex" || got.TurnID != "TURN-1" ||
			got.Root != "/ws" || got.Hash != want.Hash || got.State != domain.ChangeCaptured || got.Version != 1 ||
			len(got.Files) != 2 || got.Files[0] != want.Files[0] || got.Files[1] != want.Files[1] ||
			!got.CreatedAt.Equal(first.CreatedAt) {
			t.Fatalf("round trip lost data:\n got %+v\nwant %+v", got, want)
		}
		got.Files[0].Path = "mutated"
		if again, _ := s.ChangeSets.Get(c, "CS-002"); again.Files[0].Path != "a.go" {
			t.Fatal("a returned change set shares its files with the store")
		}
		if _, err := s.ChangeSets.Get(c, "CS-404"); !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("an unknown change set: %v", err)
		}

		list, err := s.ChangeSets.ListByTask(c, "T")
		if err != nil || len(list) != 2 || list[0].ID != "CS-002" || list[1].ID != "CS-001" {
			t.Fatalf("a task's change sets come back in the order they were made: %v %+v", err, list)
		}
		if !list[1].External() || list[1].Note != "interrupted turn of codex" || list[1].Version != 1 {
			t.Fatalf("an external change set: %+v", list[1])
		}
		if none, _ := s.ChangeSets.ListByTask(c, "NONE"); len(none) != 0 {
			t.Fatalf("a task with no change sets: %+v", none)
		}
	})
}

// TestConformance_AChangeSetUpdateFromAStaleCopyIsRefused: two copies read
// at the same version; the second write would undo the first, so it is
// refused, and the record keeps the first.
func TestConformance_AChangeSetUpdateFromAStaleCopyIsRefused(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		if err := s.ChangeSets.Create(c, sampleChangeSet("CS-001", "T", "codex")); err != nil {
			t.Fatal(err)
		}
		a, _ := s.ChangeSets.Get(c, "CS-001")
		b, _ := s.ChangeSets.Get(c, "CS-001")
		a.State, a.Patch = domain.ChangeReverted, "p.patch"
		if err := s.ChangeSets.Update(c, a); err != nil || a.Version != 2 {
			t.Fatalf("update: %v, version %d", err, a.Version)
		}
		b.State = domain.ChangeApproved
		if err := s.ChangeSets.Update(c, b); !errors.Is(err, ports.ErrConflict) {
			t.Fatalf("a stale copy was written: %v", err)
		}
		got, _ := s.ChangeSets.Get(c, "CS-001")
		if got.State != domain.ChangeReverted || got.Patch != "p.patch" || got.Version != 2 {
			t.Fatalf("the record must keep the first write: %+v", got)
		}
		if err := s.ChangeSets.Update(c, got); err != nil || got.Version != 3 {
			t.Fatalf("a copy read at the current version: %v, version %d", err, got.Version)
		}
		if err := s.ChangeSets.Update(c, sampleChangeSet("CS-404", "T", "")); !errors.Is(err, ports.ErrNotFound) {
			t.Fatalf("updating an unknown change set: %v", err)
		}
	})
}

// TestConformance_ChangeSetsTakePartInTransactions: a change set created,
// and one updated, inside a transaction that fails are both undone, the
// sequence number included.
func TestConformance_ChangeSetsTakePartInTransactions(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		if err := s.ChangeSets.Create(c, sampleChangeSet("CS-001", "T", "codex")); err != nil {
			t.Fatal(err)
		}
		err := s.WithTx(c, func(tx *ports.Storage) error {
			if _, err := tx.ChangeSets.NextSequence(c); err != nil {
				return err
			}
			if err := tx.ChangeSets.Create(c, sampleChangeSet("CS-002", "T", "codex")); err != nil {
				return err
			}
			cs, err := tx.ChangeSets.Get(c, "CS-001")
			if err != nil {
				return err
			}
			cs.State = domain.ChangeReverted
			if err := tx.ChangeSets.Update(c, cs); err != nil {
				return err
			}
			if list, _ := tx.ChangeSets.ListByTask(c, "T"); len(list) != 2 {
				t.Errorf("a transaction reads its own writes: %d", len(list))
			}
			return errBoom
		})
		if !errors.Is(err, errBoom) {
			t.Fatal(err)
		}
		list, _ := s.ChangeSets.ListByTask(c, "T")
		if len(list) != 1 || list[0].State != domain.ChangeCaptured || list[0].Version != 1 {
			t.Fatalf("a rolled-back transaction left change sets behind: %+v", list)
		}
		if n, _ := s.ChangeSets.NextSequence(c); n != 1 {
			t.Fatalf("the rolled-back sequence number must be handed out again, got %d", n)
		}
	})
}

// TestConformance_ATurnKeepsItsChangeSet: the turn record names the change
// set it made.
func TestConformance_ATurnKeepsItsChangeSet(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		turn := &domain.Turn{ID: "TURN-1", TaskID: "T", AgentID: "codex", StartedAt: time.Now()}
		if err := s.Turns.Create(c, turn); err != nil {
			t.Fatal(err)
		}
		turn.ChangeSet = "CS-007"
		if err := s.Turns.Update(c, turn); err != nil {
			t.Fatal(err)
		}
		list, _ := s.Turns.ListByTask(c, "T")
		if len(list) != 1 || list[0].ChangeSet != "CS-007" {
			t.Fatalf("the turn lost its change set: %+v", list)
		}
	})
}

// TestConformance_AChangeSetKeepsItsFindings: the findings of the checks,
// stored with a versioned update, come back as they were, waived ones
// included, with the hash unchanged; a copy read back does not share them
// with the store.
func TestConformance_AChangeSetKeepsItsFindings(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		if err := s.ChangeSets.Create(c, sampleChangeSet("CS-001", "T", "codex")); err != nil {
			t.Fatal(err)
		}
		cs, _ := s.ChangeSets.Get(c, "CS-001")
		findings := []domain.ChangeFinding{
			{ID: "F1", Check: "CC-SECRET", Severity: domain.SeverityHarmful, Path: "a.go", Line: 2,
				Message: "Contains what looks like a live API token.", Rule: "content.api-tokens", Waived: "a test key"},
			{ID: "F2", Check: "CC-READ", Severity: domain.SeverityHarmful, Path: "b/c.txt", Message: "Could not read it."},
		}
		cs.State, cs.Findings = domain.ChangeChecked, slices.Clone(findings)
		if err := s.ChangeSets.Update(c, cs); err != nil {
			t.Fatal(err)
		}
		cs.Findings[0].Waived = "changed after the write"
		got, err := s.ChangeSets.Get(c, "CS-001")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Findings, findings) || got.State != domain.ChangeChecked ||
			got.Hash != sampleChangeSet("CS-001", "T", "codex").Hash {
			t.Fatalf("the findings did not come back as stored: %+v", got)
		}
		got.Findings[1].Message = "mutated"
		if again, _ := s.ChangeSets.Get(c, "CS-001"); again.Findings[1].Message != "Could not read it." {
			t.Fatal("a returned change set shares its findings with the store")
		}
	})
}

// TestConformance_AChangeSetKeepsWhatItsChecksNeed: the folder counts taken
// when it was recorded, and whether its checks have run, come back as they
// were stored, and a copy read back does not share the counts with the
// store.
func TestConformance_AChangeSetKeepsWhatItsChecksNeed(t *testing.T) {
	backends(t, func(t *testing.T, s *ports.Storage) {
		c := ctx()
		cs := sampleChangeSet("CS-001", "T", "codex")
		cs.FolderFiles = map[string]int{".": 2, "src/old": 9}
		if err := s.ChangeSets.Create(c, cs); err != nil {
			t.Fatal(err)
		}
		cs, _ = s.ChangeSets.Get(c, "CS-001")
		if cs.Checked {
			t.Fatal("a change set is stored unchecked")
		}
		cs.Checked = true
		if err := s.ChangeSets.Update(c, cs); err != nil {
			t.Fatal(err)
		}
		got, err := s.ChangeSets.Get(c, "CS-001")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Checked || !maps.Equal(got.FolderFiles, map[string]int{".": 2, "src/old": 9}) {
			t.Fatalf("did not come back as stored: %+v", got)
		}
		got.FolderFiles["src/old"] = 1
		if again, _ := s.ChangeSets.Get(c, "CS-001"); again.FolderFiles["src/old"] != 9 {
			t.Fatal("a returned change set shares its folder counts with the store")
		}
	})
}
