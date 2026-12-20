package domain

import (
	"slices"
	"time"
)

// LaneState is where a lane stands. A lane is made active; landing a
// change from it, a refresh that conflicts, its task's end and its removal
// move it on.
type LaneState string

const (
	// LaneActive is a lane its agent may work in.
	LaneActive LaneState = "active"
	// LaneLanding has a change being applied from it to the workspace. It
	// is not removed while it is: the landing reads it.
	LaneLanding LaneState = "landing"
	// LaneConflicted was refreshed with a landed change that conflicts with
	// its own; its agent must resolve the conflict.
	LaneConflicted LaneState = "conflicted"
	// LaneFinished belongs to a task that ended. It is kept for lanes.keep,
	// for the human to look at, before it is removed.
	LaneFinished LaneState = "finished"
	// LaneRemoved was deleted. The record is kept, and a lane made again for
	// the same task and agent takes it over.
	LaneRemoved LaneState = "removed"
)

// laneTransitions is how a lane's state may move. Only a landing holds a
// lane: every other state may be removed, and a removed lane may be made
// again. A landing ends back in active, or in conflicted.
var laneTransitions = map[LaneState][]LaneState{
	LaneActive:     {LaneLanding, LaneConflicted, LaneFinished, LaneRemoved},
	LaneLanding:    {LaneActive, LaneConflicted},
	LaneConflicted: {LaneActive, LaneLanding, LaneFinished, LaneRemoved},
	LaneFinished:   {LaneActive, LaneRemoved},
	LaneRemoved:    {LaneActive},
}

// CanTransitionLane reports whether a lane may move from one state to the
// other. Staying in the same state is not a move, and a state this build
// does not know can move nowhere.
func CanTransitionLane(from, to LaneState) bool {
	if from == to {
		return false
	}
	return slices.Contains(laneTransitions[from], to)
}

// Lane is one agent's private working copy of the workspace for one task,
// at <workspace>/.ritam/lanes/<task>/<agent>. What the agent changes is the
// lane's difference from its baseline: the snapshot of what the lane was
// given when it was made.
type Lane struct {
	TaskID  TaskID  `json:"taskId"`
	AgentID AgentID `json:"agentId"`
	// Root is the workspace the lane is a copy of.
	Root string `json:"root"`
	// Path is the lane's folder, absolute.
	Path string `json:"path"`
	// Baseline is the file, absolute, that holds the baseline snapshot
	// (gzip-compressed JSON).
	Baseline  string    `json:"baseline"`
	State     LaneState `json:"state"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// Version is the stored revision this copy was read at (see
	// Task.Version); an update written from an older one is refused.
	Version int64 `json:"-"`
}

// Clone returns a copy of the lane.
func (l *Lane) Clone() *Lane {
	if l == nil {
		return nil
	}
	cp := *l
	return &cp
}
