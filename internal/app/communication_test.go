package app

import (
	"testing"
	"time"

	"ritam/internal/config"
	"ritam/internal/logging"
	"ritam/internal/orchestrator"
)

// TestTheShortIDsSwitchReachesTheOrchestrator: communication.shortIds is
// how the orchestrator shows messages, on by default and off when the
// settings say so.
func TestTheShortIDsSwitchReachesTheOrchestrator(t *testing.T) {
	for _, on := range []bool{true, false} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		cfg.Communication.ShortIDs = on
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication().ShortIDs; got != on {
			t.Errorf("shortIds %v reached the orchestrator as %v", on, got)
		}
		_ = sys.Close()
	}
}

// TestThePassiveSettingsReachTheOrchestrator: communication.passive and
// communication.maxPassiveAge are how the orchestrator decides which
// deliveries wait for a turn, on with ten minutes by default and as the
// settings say otherwise.
func TestThePassiveSettingsReachTheOrchestrator(t *testing.T) {
	for _, tc := range []struct {
		on  bool
		age time.Duration
	}{
		{true, config.Default().Communication.MaxPassiveAge},
		{false, time.Minute},
	} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		cfg.Communication.Passive = tc.on
		cfg.Communication.MaxPassiveAge = tc.age
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication(); got.Passive != tc.on || got.MaxPassiveAge != tc.age {
			t.Errorf("passive %v for %s reached the orchestrator as %+v", tc.on, tc.age, got)
		}
		_ = sys.Close()
	}
	if age := config.Default().Communication.MaxPassiveAge; age != 10*time.Minute {
		t.Errorf("default wait %s", age)
	}
}

// TestTheRecapSettingsReachTheOrchestrator: communication.recap and
// recapBytes are what the orchestrator recaps a task with: the structured
// recap within 2000 bytes by default, and what the settings say otherwise.
func TestTheRecapSettingsReachTheOrchestrator(t *testing.T) {
	for _, tc := range []struct {
		recap string
		bytes int
	}{{"", 0}, {config.RecapV1, 900}, {config.RecapV2, 5000}} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		want := orchestrator.Communication{ShortIDs: true, Passive: true,
			MaxPassiveAge: config.DefaultMaxPassiveAge, Recap: orchestrator.RecapV2, RecapBytes: 2000,
			DeltaBoard: true, BoardFullEvery: config.DefaultBoardFullEvery,
			DropAcks: true, AckMaxBytes: config.DefaultAckMaxBytes,
			BatchBoundary: config.DefaultBatchBoundary, MaxSettle: config.DefaultMaxSettle,
			KnowledgeDedup: true, KnowledgeLimit: config.DefaultKnowledgeLimit, KnowledgeBytes: config.DefaultKnowledgeBytes,
			KnowledgeRanking: true}
		if tc.recap != "" {
			cfg.Communication.Recap, cfg.Communication.RecapBytes = tc.recap, tc.bytes
			want.Recap, want.RecapBytes = tc.recap, tc.bytes
		}
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication(); got != want {
			t.Errorf("%+v reached the orchestrator as %+v", cfg.Communication, got)
		}
		_ = sys.Close()
	}
}

// TestTheBoardSettingsReachTheOrchestrator: communication.deltaBoard and
// communication.boardFullEvery are how the orchestrator shows the team
// board, on with a full board every ten deliveries by default and as the
// settings say otherwise.
func TestTheBoardSettingsReachTheOrchestrator(t *testing.T) {
	for _, tc := range []struct {
		on    bool
		every int
	}{
		{true, config.Default().Communication.BoardFullEvery},
		{false, 3},
	} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		cfg.Communication.DeltaBoard = tc.on
		cfg.Communication.BoardFullEvery = tc.every
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication(); got.DeltaBoard != tc.on || got.BoardFullEvery != tc.every {
			t.Errorf("deltaBoard %v every %d reached the orchestrator as %+v", tc.on, tc.every, got)
		}
		_ = sys.Close()
	}
	if every := config.Default().Communication.BoardFullEvery; every != 10 {
		t.Errorf("default full board every %d deliveries", every)
	}
}

// TestTheAckSettingsReachTheOrchestrator: communication.dropAcks and
// communication.ackMaxBytes are how the orchestrator treats a pure
// acknowledgement, dropped within 160 bytes by default and as the
// settings say otherwise.
func TestTheAckSettingsReachTheOrchestrator(t *testing.T) {
	for _, tc := range []struct {
		drop bool
		max  int
	}{
		{true, config.Default().Communication.AckMaxBytes},
		{false, 400},
	} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		cfg.Communication.DropAcks = tc.drop
		cfg.Communication.AckMaxBytes = tc.max
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication(); got.DropAcks != tc.drop || got.AckMaxBytes != tc.max {
			t.Errorf("dropAcks %v ackMaxBytes %d reached the orchestrator as %+v", tc.drop, tc.max, got)
		}
		_ = sys.Close()
	}
	if c := config.Default().Communication; !c.DropAcks || c.AckMaxBytes != 160 {
		t.Errorf("default acknowledgements: %+v", c)
	}
}

// TestTheBatchSettingsReachTheOrchestrator: communication.batchBoundary,
// communication.settle and communication.maxSettle are how long the
// orchestrator holds a turn for the rest of a reply or for more messages:
// 2s, off and 2s by default, and as the settings say otherwise.
func TestTheBatchSettingsReachTheOrchestrator(t *testing.T) {
	d := config.Default().Communication
	for _, tc := range []struct{ boundary, settle, most time.Duration }{
		{d.BatchBoundary, d.Settle, d.MaxSettle},
		{0, 300 * time.Millisecond, time.Second},
	} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		cfg.Communication.BatchBoundary, cfg.Communication.Settle, cfg.Communication.MaxSettle = tc.boundary, tc.settle, tc.most
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication(); got.BatchBoundary != tc.boundary || got.Settle != tc.settle || got.MaxSettle != tc.most {
			t.Errorf("batchBoundary %s settle %s maxSettle %s reached the orchestrator as %+v", tc.boundary, tc.settle, tc.most, got)
		}
		_ = sys.Close()
	}
	if d.BatchBoundary != 2*time.Second || d.Settle != 0 || d.MaxSettle != 2*time.Second {
		t.Errorf("default batching: %+v", d)
	}
}

// TestTheKnowledgeSettingsReachTheOrchestrator: communication.
// knowledgeDedup, knowledgeLimit and knowledgeBytes are how the
// orchestrator shows project knowledge: once per session, six entries in
// 1500 bytes by default, and as the settings say otherwise.
func TestTheKnowledgeSettingsReachTheOrchestrator(t *testing.T) {
	d := config.Default().Communication
	for _, tc := range []struct {
		dedup        bool
		limit, bytes int
	}{
		{d.KnowledgeDedup, d.KnowledgeLimit, d.KnowledgeBytes},
		{false, 12, 0},
	} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		cfg.Communication.KnowledgeDedup, cfg.Communication.KnowledgeLimit, cfg.Communication.KnowledgeBytes = tc.dedup, tc.limit, tc.bytes
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication(); got.KnowledgeDedup != tc.dedup || got.KnowledgeLimit != tc.limit || got.KnowledgeBytes != tc.bytes {
			t.Errorf("knowledgeDedup %v knowledgeLimit %d knowledgeBytes %d reached the orchestrator as %+v", tc.dedup, tc.limit, tc.bytes, got)
		}
		_ = sys.Close()
	}
	if !d.KnowledgeDedup || d.KnowledgeLimit != 6 || d.KnowledgeBytes != 1500 {
		t.Errorf("default knowledge: %+v", d)
	}
	// communication.knowledgeRanking is whether the knowledge is ranked by
	// relevance: on by default, and off when the settings say so.
	if !d.KnowledgeRanking {
		t.Error("knowledge ranking is off by default")
	}
	for _, ranking := range []bool{true, false} {
		cfg := config.Default()
		cfg.Storage.Backend = "memory"
		cfg.Workspace.Root = t.TempDir()
		cfg.Communication.KnowledgeRanking = ranking
		sys, err := Build(cfg, logging.NewDiscard())
		if err != nil {
			t.Fatal(err)
		}
		if got := sys.Orchestrator.Communication(); got.KnowledgeRanking != ranking {
			t.Errorf("knowledgeRanking %v reached the orchestrator as %+v", ranking, got)
		}
		_ = sys.Close()
	}
}
