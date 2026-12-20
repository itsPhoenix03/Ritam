package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCommunicationDefaults: short ids are shown, a message that asks
// nothing waits for its recipient's next turn for up to ten minutes, the
// recap is the structured one within 2000 bytes, the team board shows what
// changed with the full board every ten deliveries, a pure
// acknowledgement of at most 160 bytes is delivered to nobody, a resumed
// session is shown only the knowledge it has not been shown, at most six
// entries in 1500 bytes, ranked by relevance, and ritam.example.yaml says
// so.
func TestCommunicationDefaults(t *testing.T) {
	if c := Default().Communication; !c.ShortIDs || !c.Passive || c.MaxPassiveAge != 10*time.Minute ||
		c.Recap != RecapV2 || c.RecapBytes != 2000 || !c.DeltaBoard || c.BoardFullEvery != 10 ||
		!c.DropAcks || c.AckMaxBytes != 160 ||
		c.BatchBoundary != 2*time.Second || c.Settle != 0 || c.MaxSettle != 2*time.Second ||
		!c.KnowledgeDedup || c.KnowledgeLimit != 6 || c.KnowledgeBytes != 1500 || !c.KnowledgeRanking {
		t.Errorf("defaults %+v", c)
	}
	if err := Default().Validate(); err != nil {
		t.Errorf("the defaults are valid: %v", err)
	}
	example, err := Load(filepath.Join("..", "..", "ritam.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if example.Communication != Default().Communication {
		t.Errorf("ritam.example.yaml shows the defaults: %+v", example.Communication)
	}
}

// TestCommunicationInvalidValuesAreRefused: a value that is not a switch,
// a wait that is not a positive duration, a recap that is neither v1 nor
// v2, a recap budget out of its bounds, or a key misspelt, stops the start
// with the key named.
func TestCommunicationInvalidValuesAreRefused(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"communication: {shortIds: maybe}", "cannot unmarshal"},
		{"communication: {shortIDs: false}", "shortIds"},
		{"communication: {passive: maybe}", "cannot unmarshal"},
		{"communication: {maxPassiveAge: 0s}", "communication.maxPassiveAge"},
		{"communication: {maxPassiveAge: -1m}", "communication.maxPassiveAge"},
		{"communication: {maxPassiveAge: soon}", "soon"},
		{"communication: {recap: v3}", `communication.recap must be v1 or v2, got "v3"`},
		{"communication: {recap: V2}", `communication.recap must be v1 or v2, got "V2"`},
		{"communication: {recap: ''}", `communication.recap must be v1 or v2, got ""`},
		{"communication: {recapBytes: 499}", "communication.recapBytes must be 500 to 100000, got 499"},
		{"communication: {recapBytes: 0}", "communication.recapBytes must be 500 to 100000, got 0"},
		{"communication: {recapBytes: -2000}", "communication.recapBytes must be 500 to 100000, got -2000"},
		{"communication: {recapBytes: 100001}", "communication.recapBytes must be 500 to 100000, got 100001"},
		{"communication: {recapBytes: lots}", "cannot unmarshal"},
		{"communication: {recapbytes: 900}", "recapbytes"},
		{"communication: {deltaBoard: maybe}", "cannot unmarshal"},
		{"communication: {deltaboard: false}", "deltaboard"},
		{"communication: {boardFullEvery: 0}", "communication.boardFullEvery"},
		{"communication: {boardFullEvery: -3}", "communication.boardFullEvery"},
		{"communication: {boardFullEvery: often}", "cannot unmarshal"},
		{"communication: {dropAcks: maybe}", "cannot unmarshal"},
		{"communication: {dropacks: false}", "dropacks"},
		{"communication: {ackMaxBytes: 0}", "communication.ackMaxBytes must be 1 to 1000, got 0"},
		{"communication: {ackMaxBytes: -5}", "communication.ackMaxBytes must be 1 to 1000, got -5"},
		{"communication: {ackMaxBytes: 1001}", "communication.ackMaxBytes must be 1 to 1000, got 1001"},
		{"communication: {ackMaxBytes: short}", "cannot unmarshal"},
		{"communication: {batchBoundary: -1s}", "communication.batchBoundary must be 0 (off) to 1m0s, got -1s"},
		{"communication: {batchBoundary: 61s}", "communication.batchBoundary must be 0 (off) to 1m0s, got 1m1s"},
		{"communication: {batchBoundary: soon}", "cannot unmarshal"},
		{"communication: {maxSettle: 0s}", "communication.maxSettle must be positive and at most 1m0s, got 0s"},
		{"communication: {maxSettle: 2m}", "communication.maxSettle must be positive and at most 1m0s, got 2m0s"},
		{"communication: {settle: -1ms}", "communication.settle must be 0 (off) to maxSettle (2s), got -1ms"},
		{"communication: {settle: 3s}", "communication.settle must be 0 (off) to maxSettle (2s), got 3s"},
		{"communication: {knowledgeDedup: maybe}", "cannot unmarshal"},
		{"communication: {knowledgededup: false}", "knowledgededup"},
		{"communication: {knowledgeLimit: 0}", "communication.knowledgeLimit must be 1 to 50, got 0"},
		{"communication: {knowledgeLimit: -1}", "communication.knowledgeLimit must be 1 to 50, got -1"},
		{"communication: {knowledgeLimit: 51}", "communication.knowledgeLimit must be 1 to 50, got 51"},
		{"communication: {knowledgeLimit: many}", "cannot unmarshal"},
		{"communication: {knowledgeBytes: 199}", "communication.knowledgeBytes must be 0 (no bound) or 200 to 100000, got 199"},
		{"communication: {knowledgeBytes: -1}", "communication.knowledgeBytes must be 0 (no bound) or 200 to 100000, got -1"},
		{"communication: {knowledgeBytes: 100001}", "communication.knowledgeBytes must be 0 (no bound) or 200 to 100000, got 100001"},
		{"communication: {knowledgeBytes: lots}", "cannot unmarshal"},
		{"communication: {knowledgeRanking: maybe}", "cannot unmarshal"},
		{"communication: {knowledgeranking: false}", "knowledgeranking"},
	} {
		p := filepath.Join(t.TempDir(), "ritam.yaml")
		if err := os.WriteFile(p, []byte(tc.yaml+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadLayers(p)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error saying %q", tc.yaml, err, tc.want)
		}
	}
	for _, ok := range []string{"communication: {recap: v1, recapBytes: 500}", "communication: {recap: v2, recapBytes: 100000}",
		"communication: {ackMaxBytes: 1}", "communication: {ackMaxBytes: 1000}",
		"communication: {batchBoundary: 0s, settle: 2s, maxSettle: 2s}", "communication: {batchBoundary: 1m, maxSettle: 1m}",
		"communication: {knowledgeLimit: 1, knowledgeBytes: 0}", "communication: {knowledgeLimit: 50, knowledgeBytes: 200}",
		"communication: {knowledgeBytes: 100000}"} {
		p := filepath.Join(t.TempDir(), "ritam.yaml")
		if err := os.WriteFile(p, []byte(ok+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadLayers(p); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

// TestAProjectMaySetCommunicationEitherWay: the communication settings are
// not limits. A project turning short ids or the structured recap off
// where the global settings have them on is kept, as is the other way
// round, and so is a larger or a smaller recap budget; nothing is held.
// The same goes for passive deliveries and how long one may wait.
func TestAProjectMaySetCommunicationEitherWay(t *testing.T) {
	for _, tc := range []struct {
		global, project string
		want            CommunicationConfig
	}{
		{"communication: {shortIds: true}\n", "communication: {shortIds: false}\n",
			CommunicationConfig{ShortIDs: false, Passive: true, MaxPassiveAge: DefaultMaxPassiveAge, Recap: RecapV2, RecapBytes: 2000,
				DeltaBoard: true, BoardFullEvery: DefaultBoardFullEvery, DropAcks: true, AckMaxBytes: DefaultAckMaxBytes,
				BatchBoundary: DefaultBatchBoundary, MaxSettle: DefaultMaxSettle,
				KnowledgeDedup: true, KnowledgeLimit: DefaultKnowledgeLimit, KnowledgeBytes: DefaultKnowledgeBytes,
				KnowledgeRanking: true}},
		{"communication: {shortIds: false}\n", "communication: {shortIds: true}\n",
			CommunicationConfig{ShortIDs: true, Passive: true, MaxPassiveAge: DefaultMaxPassiveAge, Recap: RecapV2, RecapBytes: 2000,
				DeltaBoard: true, BoardFullEvery: DefaultBoardFullEvery, DropAcks: true, AckMaxBytes: DefaultAckMaxBytes,
				BatchBoundary: DefaultBatchBoundary, MaxSettle: DefaultMaxSettle,
				KnowledgeDedup: true, KnowledgeLimit: DefaultKnowledgeLimit, KnowledgeBytes: DefaultKnowledgeBytes,
				KnowledgeRanking: true}},
		{"communication: {recap: v2, recapBytes: 1000}\n", "communication: {recap: v1, recapBytes: 4000}\n",
			CommunicationConfig{ShortIDs: true, Passive: true, MaxPassiveAge: DefaultMaxPassiveAge, Recap: RecapV1, RecapBytes: 4000,
				DeltaBoard: true, BoardFullEvery: DefaultBoardFullEvery, DropAcks: true, AckMaxBytes: DefaultAckMaxBytes,
				BatchBoundary: DefaultBatchBoundary, MaxSettle: DefaultMaxSettle,
				KnowledgeDedup: true, KnowledgeLimit: DefaultKnowledgeLimit, KnowledgeBytes: DefaultKnowledgeBytes,
				KnowledgeRanking: true}},
		{"communication: {recap: v1, recapBytes: 4000}\n", "communication: {recap: v2, recapBytes: 1000}\n",
			CommunicationConfig{ShortIDs: true, Passive: true, MaxPassiveAge: DefaultMaxPassiveAge, Recap: RecapV2, RecapBytes: 1000,
				DeltaBoard: true, BoardFullEvery: DefaultBoardFullEvery, DropAcks: true, AckMaxBytes: DefaultAckMaxBytes,
				BatchBoundary: DefaultBatchBoundary, MaxSettle: DefaultMaxSettle,
				KnowledgeDedup: true, KnowledgeLimit: DefaultKnowledgeLimit, KnowledgeBytes: DefaultKnowledgeBytes,
				KnowledgeRanking: true}},
	} {
		cfg, held := restrictChangesFrom(t, tc.global, tc.project)
		if len(held) != 0 || cfg.Communication != tc.want {
			t.Errorf("%s then %s: held %v, %+v", tc.global, tc.project, held, cfg.Communication)
		}
	}
	for _, tc := range []struct {
		global, project string
		passive         bool
		age             time.Duration
	}{
		{"communication: {passive: true, maxPassiveAge: 10m}\n", "communication: {passive: false, maxPassiveAge: 1h}\n", false, time.Hour},
		{"communication: {passive: false, maxPassiveAge: 10m}\n", "communication: {passive: true, maxPassiveAge: 1m}\n", true, time.Minute},
	} {
		cfg, held := restrictChangesFrom(t, tc.global, tc.project)
		if c := cfg.Communication; len(held) != 0 || c.Passive != tc.passive || c.MaxPassiveAge != tc.age {
			t.Errorf("%s then %s: held %v, communication %+v", tc.global, tc.project, held, c)
		}
	}
	// The team board as changes, and how often the full one comes, either
	// way too.
	for _, tc := range []struct {
		global, project string
		delta           bool
		every           int
	}{
		{"communication: {deltaBoard: true, boardFullEvery: 10}\n", "communication: {deltaBoard: false, boardFullEvery: 50}\n", false, 50},
		{"communication: {deltaBoard: false, boardFullEvery: 10}\n", "communication: {deltaBoard: true, boardFullEvery: 1}\n", true, 1},
	} {
		cfg, held := restrictChangesFrom(t, tc.global, tc.project)
		if c := cfg.Communication; len(held) != 0 || c.DeltaBoard != tc.delta || c.BoardFullEvery != tc.every {
			t.Errorf("%s then %s: held %v, communication %+v", tc.global, tc.project, held, c)
		}
	}
	// Whether acknowledgements are dropped, and how long one may be,
	// either way too.
	for _, tc := range []struct {
		global, project string
		drop            bool
		max             int
	}{
		{"communication: {dropAcks: true, ackMaxBytes: 160}\n", "communication: {dropAcks: false, ackMaxBytes: 900}\n", false, 900},
		{"communication: {dropAcks: false, ackMaxBytes: 160}\n", "communication: {dropAcks: true, ackMaxBytes: 20}\n", true, 20},
	} {
		cfg, held := restrictChangesFrom(t, tc.global, tc.project)
		if c := cfg.Communication; len(held) != 0 || c.DropAcks != tc.drop || c.AckMaxBytes != tc.max {
			t.Errorf("%s then %s: held %v, communication %+v", tc.global, tc.project, held, c)
		}
	}
	// The batch boundary and the settle window, either way too.
	for _, tc := range []struct {
		global, project        string
		boundary, settle, most time.Duration
	}{
		{"communication: {batchBoundary: 2s}\n", "communication: {batchBoundary: 0s, settle: 300ms, maxSettle: 1s}\n",
			0, 300 * time.Millisecond, time.Second},
		{"communication: {batchBoundary: 0s, settle: 1s}\n", "communication: {batchBoundary: 5s, settle: 0s}\n",
			5 * time.Second, 0, 2 * time.Second},
	} {
		cfg, held := restrictChangesFrom(t, tc.global, tc.project)
		if c := cfg.Communication; len(held) != 0 || c.BatchBoundary != tc.boundary || c.Settle != tc.settle || c.MaxSettle != tc.most {
			t.Errorf("%s then %s: held %v, communication %+v", tc.global, tc.project, held, c)
		}
	}
	// Whether knowledge is shown once per session, and how much of it a
	// delivery may carry, either way too.
	for _, tc := range []struct {
		global, project string
		dedup           bool
		limit, bytes    int
	}{
		{"communication: {knowledgeDedup: true, knowledgeLimit: 6, knowledgeBytes: 1500}\n",
			"communication: {knowledgeDedup: false, knowledgeLimit: 20, knowledgeBytes: 0}\n", false, 20, 0},
		{"communication: {knowledgeDedup: false, knowledgeLimit: 6, knowledgeBytes: 0}\n",
			"communication: {knowledgeDedup: true, knowledgeLimit: 2, knowledgeBytes: 400}\n", true, 2, 400},
	} {
		cfg, held := restrictChangesFrom(t, tc.global, tc.project)
		if c := cfg.Communication; len(held) != 0 || c.KnowledgeDedup != tc.dedup || c.KnowledgeLimit != tc.limit || c.KnowledgeBytes != tc.bytes {
			t.Errorf("%s then %s: held %v, communication %+v", tc.global, tc.project, held, c)
		}
	}
	// Whether knowledge is ranked, either way too: it changes which
	// entries a prompt carries, not what an agent may do.
	for _, tc := range []struct {
		global, project string
		ranking         bool
	}{
		{"communication: {knowledgeRanking: true}\n", "communication: {knowledgeRanking: false}\n", false},
		{"communication: {knowledgeRanking: false}\n", "communication: {knowledgeRanking: true}\n", true},
	} {
		cfg, held := restrictChangesFrom(t, tc.global, tc.project)
		if c := cfg.Communication; len(held) != 0 || c.KnowledgeRanking != tc.ranking {
			t.Errorf("%s then %s: held %v, communication %+v", tc.global, tc.project, held, c)
		}
	}
}

// TestExplainShowsCommunication: config check lists each communication
// setting with its value and where it came from.
func TestExplainShowsCommunication(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	_ = os.MkdirAll(root, 0o700)
	global, project := filepath.Join(dir, "global.yaml"), filepath.Join(root, "ritam.yaml")
	_ = os.WriteFile(global, []byte("communication: {shortIds: true, recapBytes: 3000}\n"), 0o600)
	_ = os.WriteFile(project, []byte("communication: {shortIds: false, passive: false, maxPassiveAge: 5m, recap: v1, "+
		"deltaBoard: false, boardFullEvery: 4, dropAcks: false, ackMaxBytes: 300, "+
		"batchBoundary: 0s, settle: 250ms, maxSettle: 1s, knowledgeDedup: false, knowledgeLimit: 3, knowledgeRanking: false}\n"), 0o600)
	g, err := LoadLayers(global)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadLayers(global, project)
	if err != nil {
		t.Fatal(err)
	}
	held := cfg.RestrictProject(g, root)
	settings, err := Explain(cfg, []Layer{{"global", global}, {"project", project}}, held, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"communication.shortIds":       {"false", "project (" + project + ")"},
		"communication.passive":        {"false", "project (" + project + ")"},
		"communication.maxPassiveAge":  {"5m0s", "project (" + project + ")"},
		"communication.recap":          {"v1", "project (" + project + ")"},
		"communication.recapBytes":     {"3000", "global (" + global + ")"},
		"communication.deltaBoard":     {"false", "project (" + project + ")"},
		"communication.boardFullEvery": {"4", "project (" + project + ")"},
		"communication.dropAcks":       {"false", "project (" + project + ")"},
		"communication.ackMaxBytes":    {"300", "project (" + project + ")"},
		"communication.batchBoundary":  {"0s", "project (" + project + ")"},
		"communication.settle":         {"250ms", "project (" + project + ")"},
		"communication.maxSettle":      {"1s", "project (" + project + ")"},
		"communication.knowledgeDedup": {"false", "project (" + project + ")"},
		"communication.knowledgeLimit": {"3", "project (" + project + ")"},
		"communication.knowledgeBytes": {"1500", ""},
	}
	want["communication.knowledgeRanking"] = [2]string{"false", "project (" + project + ")"}
	for _, s := range settings {
		if w, ok := want[s.Key]; ok {
			if s.Value != w[0] || s.Source != w[1] {
				t.Errorf("%s = %q from %q, want %q from %q", s.Key, s.Value, s.Source, w[0], w[1])
			}
			delete(want, s.Key)
		}
	}
	for k := range want {
		t.Errorf("%s is not listed", k)
	}
}
