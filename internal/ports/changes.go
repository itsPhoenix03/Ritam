package ports

import (
	"context"
	"errors"

	"ritam/internal/domain"
)

// ChangeMonitor records what each turn of an agent that may write changes
// in the workspace. An adapter opens a ChangeTurn before its CLI runs and
// ends it once the CLI and everything it started have exited, whatever the
// outcome.
type ChangeMonitor interface {
	// BeginTurn snapshots what a write-enabled turn may change. For a
	// read-only turn (scope.Writes false), or with capture turned off, it
	// returns a ChangeTurn that records nothing. With changes.serializeWriters
	// it first waits until no other write-enabled turn runs in the same
	// workspace, or ctx ends. Changes found in the workspace since the last
	// turn are stored as an external change set, never the agent's.
	//
	// An error means the turn cannot be recorded, and the adapter must not
	// run it.
	BeginTurn(ctx context.Context, scope TurnScope) (ChangeTurn, error)
}

// ChangeTurn is one turn as the change monitor sees it.
type ChangeTurn interface {
	// End snapshots again, stores a change set when anything changed, and
	// releases the writer lock. It returns nil when nothing changed. Only
	// the first call does anything; later calls return its result.
	End(ctx context.Context) (*domain.ChangeSet, error)
}

// ChangeSetRepository persists change sets (domain.ChangeSet).
type ChangeSetRepository interface {
	// Create stores a new change set at Version 1 and sets cs.Version to it.
	// An id already stored is ErrAlreadyExists.
	Create(ctx context.Context, cs *domain.ChangeSet) error
	Get(ctx context.Context, id domain.ChangeSetID) (*domain.ChangeSet, error)
	// Update writes cs only if the stored change set is still at
	// cs.Version, and then sets cs.Version to the new one; one that moved on
	// is ErrConflict (see TaskRepository.Update).
	Update(ctx context.Context, cs *domain.ChangeSet) error
	// ListByTask returns a task's change sets in the order they were made.
	ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.ChangeSet, error)
	// NextSequence returns the next number for a "CS-00N" id.
	NextSequence(ctx context.Context) (int, error)
}

// ChangeChecker runs the automated checks on a stored change set.
type ChangeChecker interface {
	// Check runs every check on the whole of the change set and returns
	// what they found, numbered. It does not store them. An error means the
	// checks did not run on all of it, and nothing may be concluded from
	// them.
	Check(ctx context.Context, id domain.ChangeSetID) ([]domain.ChangeFinding, error)
}

// ChangeService is what the human does with change sets: list a task's,
// read one as a unified diff, revert one, approve one and waive a finding.
type ChangeService interface {
	// ListChanges lists a task's change sets in the order they were made.
	ListChanges(ctx context.Context, id domain.TaskID) ([]*domain.ChangeSet, error)
	// ChangePatch writes the change set's unified diff as an artifact of
	// its task, in the workspace's .ritam folder, and returns its path.
	// The diff is made again from the contents the snapshots kept each
	// time, never read back from the file, which an agent can write.
	ChangePatch(ctx context.Context, id domain.ChangeSetID) (path string, err error)
	// ChangeDiff is ChangePatch that also returns the diff's text, to show.
	ChangeDiff(ctx context.Context, id domain.ChangeSetID) (text, path string, err error)
	// RevertChange puts the files of a change set back as they were before
	// it. A file changed since is left as it is unless force is set; a file
	// of which no copy was kept is always left. Its author is told.
	RevertChange(ctx context.Context, id domain.ChangeSetID, force bool) (RevertReport, error)
	// ApproveChange records the human's approval of a change set as it
	// stands, with a note: it passes the change set's review gate, whatever
	// its reviewers said, and its human gate. A newer change by its author
	// to one of its files makes the approval stale, as it does an agent's.
	ApproveChange(ctx context.Context, id domain.ChangeSetID, note string) error
	// WaiveFinding lets one finding of a change set ("F2") pass its checks
	// gate. The reason is required, and recorded with the finding.
	WaiveFinding(ctx context.Context, id domain.ChangeSetID, finding, reason string) error
}

// RevertReport is what a revert did, file by file.
type RevertReport struct {
	// Restored are the files given back their content from before the
	// change, Removed the files the change had added.
	Restored, Removed []string
	// Skipped are the files left as they are, Reason why, by path.
	Skipped []string
	Reason  map[string]string
}

// Reverted counts the files the revert put back as they were.
func (r RevertReport) Reverted() int { return len(r.Restored) + len(r.Removed) }

// ChangeLander lands a lane's change set in the workspace. Nothing calls
// it on its own: whoever decides that a change lands (the review gate, the
// authority or the human) calls it once the change set is approved.
type ChangeLander interface {
	// LandChange applies change set id, an approved change set of a lane,
	// to the workspace, merged three ways with what the workspace gained
	// since the lane was made, through a journal: whole or not at all. A
	// file that conflicts, a protected path, a binary or too large file
	// changed on both sides, or a file that changed while the landing ran
	// lands nothing, leaves the change set conflicted and tells its
	// author; the error then wraps ErrLandConflict, and the report says
	// why, file by file. A change set that is not a lane's, or is not
	// approved, is refused and stays as it is.
	LandChange(ctx context.Context, id domain.ChangeSetID) (LandReport, error)
}

// ErrLandConflict is a landing that found the change in conflict with the
// workspace: nothing of it was landed, and the change set is conflicted.
var ErrLandConflict = errors.New("the change conflicts with the workspace, and nothing of it was landed")

// LandReport is what a landing did, file by file, or why it did nothing.
type LandReport struct {
	// Written are the files given the lane's version, Merged those given
	// the lane's change merged with the workspace's own, Removed those the
	// lane deleted, and Already those the workspace held as the landing
	// leaves them. All are empty when nothing landed.
	Written, Merged, Removed, Already []string
	// Conflicts are the files that kept the change from landing. When
	// there is any, nothing of the change was landed.
	Conflicts []string
	// Skipped are the files a landing never writes, which do not keep the
	// rest from landing: .gitignore ignores them, so no copy was kept.
	Skipped []string
	// Reason says why, by path, for each conflict and each file skipped.
	Reason map[string]string
	// Journal names the journal left for the human when a landing that had
	// to be taken back stopped part-way: the workspace holds some of the
	// change. "" otherwise.
	Journal string
}

// Landed counts the files the landing brought to the lane's change.
func (r LandReport) Landed() int {
	return len(r.Written) + len(r.Merged) + len(r.Removed) + len(r.Already)
}

// LaneRepository persists lanes (domain.Lane), one per task and agent.
type LaneRepository interface {
	// Create stores a new lane at Version 1 and sets l.Version to it. A
	// lane of the same task and agent already stored is ErrAlreadyExists.
	Create(ctx context.Context, l *domain.Lane) error
	// Get returns the lane of agent on task, or ErrNotFound.
	Get(ctx context.Context, task domain.TaskID, agent domain.AgentID) (*domain.Lane, error)
	// Update writes l only if the stored lane is still at l.Version, and
	// then sets l.Version to the new one; one that moved on is ErrConflict
	// (see TaskRepository.Update), one never stored ErrNotFound.
	Update(ctx context.Context, l *domain.Lane) error
	// ListByTask returns a task's lanes in the order they were made.
	ListByTask(ctx context.Context, task domain.TaskID) ([]*domain.Lane, error)
	// List returns every lane in the order they were made.
	List(ctx context.Context) ([]*domain.Lane, error)
}

// LaneManager makes, removes and clears away lanes: each write-enabled
// agent's private copy of the workspace for one task, under
// .ritam/lanes/<task>/<agent>.
type LaneManager interface {
	// Create gives agent a lane on task: a copy of every file a snapshot of
	// the workspace sees, never sharing storage with it, and the snapshot as
	// the lane's baseline. A lane the agent already has on the task, and
	// not removed, is ErrAlreadyExists.
	Create(ctx context.Context, task domain.TaskID, agent domain.AgentID) (*domain.Lane, error)
	// Remove retires agent's lane on task and deletes its folder. It is
	// refused with ErrLaneLanding while a change is landing from it.
	Remove(ctx context.Context, task domain.TaskID, agent domain.AgentID) error
	// GC removes the lanes of tasks that ended at least lanes.keep ago, and
	// what removed lanes left behind, and reports how many lanes it
	// removed.
	GC(ctx context.Context) (removed int, err error)
}

// LaneProvider places an agent's turns on a task: in its lane, when lanes
// are on and it writes there, or in the workspace.
type LaneProvider interface {
	// LaneFor returns the absolute folder of agent's lane on task, or ""
	// when the turn runs in the workspace. A lane the agent has on the
	// task is its folder for the task's whole life, even for a turn that
	// does not write. With none, a lane is made only when wants is set:
	// the agent may write on the task. An error means the turn must not
	// run, never that it may run in the workspace instead.
	LaneFor(ctx context.Context, task domain.TaskID, agent domain.AgentID, wants bool) (string, error)
	// Mirror copies file, which the agent must read, from the workspace's
	// .ritam/artifacts/<task>/ into its lane's .ritam/inbox/<task>/, and
	// returns the path to give the agent: the copy, or file itself when
	// the agent has no lane on the task.
	Mirror(ctx context.Context, task domain.TaskID, agent domain.AgentID, file string) (string, error)
}

// ErrLaneLanding refuses removing a lane while a change is landing from it:
// the landing reads the lane's files.
var ErrLaneLanding = errors.New("a change is landing from the lane")
