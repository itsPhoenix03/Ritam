package domain

import (
	"encoding/json"
	"testing"
	"time"
)

// TestLaneTransitions: only a landing holds a lane, so every other state
// may be removed; a removed lane may be made again; a landing ends in
// active or conflicted; and nothing moves to where it is, or from a state
// this build does not know.
func TestLaneTransitions(t *testing.T) {
	all := []LaneState{LaneActive, LaneLanding, LaneConflicted, LaneFinished, LaneRemoved}
	allowed := map[[2]LaneState]bool{}
	for from, tos := range map[LaneState][]LaneState{
		LaneActive:     {LaneLanding, LaneConflicted, LaneFinished, LaneRemoved},
		LaneLanding:    {LaneActive, LaneConflicted},
		LaneConflicted: {LaneActive, LaneLanding, LaneFinished, LaneRemoved},
		LaneFinished:   {LaneActive, LaneRemoved},
		LaneRemoved:    {LaneActive},
	} {
		for _, to := range tos {
			allowed[[2]LaneState{from, to}] = true
		}
	}
	for _, from := range all {
		for _, to := range all {
			if got := CanTransitionLane(from, to); got != allowed[[2]LaneState{from, to}] {
				t.Errorf("%s -> %s: %v", from, to, got)
			}
		}
		if CanTransitionLane("unknown", from) || CanTransitionLane(from, "unknown") {
			t.Errorf("an unknown state moves nowhere, %s", from)
		}
	}
	if CanTransitionLane(LaneLanding, LaneRemoved) || CanTransitionLane(LaneLanding, LaneFinished) {
		t.Error("a landing lane is neither removed nor finished")
	}
}

// TestLaneJSONAndClone: a lane is stored as its JSON document without its
// version, which the store keeps beside it, and a clone is a copy.
func TestLaneJSONAndClone(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	l := &Lane{TaskID: "TASK-001", AgentID: "codex-1", Root: "/ws", Path: "/ws/.ritam/lanes/TASK-001/codex-1",
		Baseline: "/ws/.ritam/lanes/TASK-001/codex-1.baseline.json.gz", State: LaneActive, CreatedAt: at,
		UpdatedAt: at, Version: 3}
	data, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var back Lane
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.Version != 0 {
		t.Errorf("the version is not part of the document: %s", data)
	}
	back.Version = l.Version
	if back != *l {
		t.Errorf("round trip: %+v, want %+v", back, *l)
	}
	cp := l.Clone()
	cp.State = LaneRemoved
	if l.State != LaneActive || (*Lane)(nil).Clone() != nil {
		t.Error("a clone is a copy")
	}
}
