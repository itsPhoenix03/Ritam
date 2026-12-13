package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ChangeSetID identifies a change set: "CS-007", numbered per project from
// the "changeset" sequence.
type ChangeSetID string

// FormatChangeSetID renders a sequential change-set number.
func FormatChangeSetID(n int) ChangeSetID { return ChangeSetID(fmt.Sprintf("CS-%03d", n)) }

// ParseChangeSetID reads a change set's id as the human types it: "CS-7",
// "cs-007" or "7" all name CS-007. It reports false for anything else.
func ParseChangeSetID(s string) (ChangeSetID, bool) {
	s = strings.TrimSpace(s)
	if len(s) >= 3 && strings.EqualFold(s[:3], "CS-") {
		s = s[3:]
	}
	if s == "" || strings.Trim(s, "0123456789") != "" || len(s) > 9 {
		return "", false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return "", false
	}
	return FormatChangeSetID(n), true
}

// Short is the id as the human types it in a command: "CS-7" for CS-007.
// An id not in the CS-n form is returned as it is.
func (id ChangeSetID) Short() string {
	n, ok := strings.CutPrefix(string(id), "CS-")
	if !ok || n == "" || strings.Trim(n, "0123456789") != "" {
		return string(id)
	}
	if n = strings.TrimLeft(n, "0"); n == "" {
		return string(id)
	}
	return "CS-" + n
}

// ChangeState is where a change set stands. Capture leaves it captured; the
// checks, reviews, landing and the human move it on.
type ChangeState string

const (
	// ChangeCaptured is stored, with no checks run yet.
	ChangeCaptured ChangeState = "captured"
	// ChangeChecked has had the automated checks run on it.
	ChangeChecked ChangeState = "checked"
	// ChangeInReview has a review requested.
	ChangeInReview ChangeState = "in-review"
	// ChangeApproved has every gate satisfied.
	ChangeApproved ChangeState = "approved"
	ChangeRejected ChangeState = "rejected"
	// ChangeLanded was applied to the workspace from a lane.
	ChangeLanded   ChangeState = "landed"
	ChangeReverted ChangeState = "reverted"
	// ChangeSuperseded is replaced by a later change set of the same lane.
	ChangeSuperseded ChangeState = "superseded"
	// ChangeConflicted could not be landed or reverted whole.
	ChangeConflicted ChangeState = "conflicted"
)

// IsTerminal reports whether a change set in this state can move no more:
// it was landed, reverted or replaced, and nothing that happens to it later
// may undo that.
func (s ChangeState) IsTerminal() bool {
	switch s {
	case ChangeLanded, ChangeReverted, ChangeSuperseded:
		return true
	}
	return false
}

// changeTransitions is the authoritative table of how a change set's state
// may move. Every state that is not terminal can be reverted, superseded or
// left conflicted by a revert that stopped part-way; a rejected change set
// can still be reverted, since rejecting a change does not take it out of
// the workspace. Only an approved change set is landed.
var changeTransitions = map[ChangeState][]ChangeState{
	ChangeCaptured:   {ChangeChecked, ChangeRejected, ChangeSuperseded, ChangeReverted, ChangeConflicted},
	ChangeChecked:    {ChangeInReview, ChangeRejected, ChangeSuperseded, ChangeReverted, ChangeConflicted},
	ChangeInReview:   {ChangeApproved, ChangeRejected, ChangeSuperseded, ChangeReverted, ChangeConflicted},
	ChangeApproved:   {ChangeLanded, ChangeSuperseded, ChangeReverted, ChangeConflicted},
	ChangeRejected:   {ChangeSuperseded, ChangeReverted, ChangeConflicted},
	ChangeConflicted: {ChangeSuperseded, ChangeReverted},
	ChangeLanded:     {},
	ChangeReverted:   {},
	ChangeSuperseded: {},
}

// CanTransitionChange reports whether a change set may move from one state
// to the other. Staying in the same state is not a move, and a state this
// build does not know can move nowhere.
func CanTransitionChange(from, to ChangeState) bool {
	if from == to {
		return false
	}
	return slices.Contains(changeTransitions[from], to)
}

// ChangeSet is what one turn changed in a folder tree: the files it added,
// modified, deleted or renamed, with their content hashes before and after.
// One with no agent is external: changes found between turns, made by the
// human or a tool, which are never put down to an agent.
type ChangeSet struct {
	ID     ChangeSetID `json:"id"`
	TaskID TaskID      `json:"taskId"`
	// TurnID is the turn that made the change, "" for an external one or
	// one whose turn is not known.
	TurnID  TurnID  `json:"turnId"`
	AgentID AgentID `json:"agentId"` // "" = external
	Lane    string  `json:"lane,omitempty"`
	// Root is the absolute folder the paths are relative to.
	Root  string       `json:"root"`
	Files []FileChange `json:"files"`
	// Hash names exactly what changed (ChangeSetHash): what a review or a
	// verification binds to.
	Hash       string      `json:"hash"`
	State      ChangeState `json:"state"`
	Supersedes ChangeSetID `json:"supersedes,omitempty"`
	// Patch is where the change's unified diff was written, once it was.
	Patch string `json:"patch,omitempty"`
	// Note says how the change set came about when that is not plain: the
	// changes an interrupted turn left behind.
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// Version is the stored revision this copy was read at (see
	// Task.Version); an update written from an older one is refused.
	Version int64 `json:"-"`
	// Findings are what the automated checks found in the change, in the
	// order they are numbered. They are not part of Hash: they say what
	// was found in the change, not what changed, so finding something
	// never makes it a different change to whoever reviewed it.
	Findings []ChangeFinding `json:"findings,omitempty"`
	// Checked is set once the automated checks have run on the whole of
	// the change set and Findings hold what they found. The state alone
	// cannot say so: a change set a revert left conflicted before its
	// checks ran was never checked, and must not pass for one that was.
	Checked bool `json:"checked,omitempty"`
	// FolderFiles counts, for each folder the change deleted a file from,
	// the entries it held directly before the change, so that a check can
	// tell a folder emptied from a few files deleted out of many. The
	// snapshot it was counted from is gone once the turn ends.
	FolderFiles map[string]int `json:"folderFiles,omitempty"`
}

// Clone returns a deep copy of the change set.
func (c *ChangeSet) Clone() *ChangeSet {
	if c == nil {
		return nil
	}
	cp := *c
	cp.Files = slices.Clone(c.Files)
	cp.Findings = slices.Clone(c.Findings)
	cp.FolderFiles = maps.Clone(c.FolderFiles)
	return &cp
}

// Worst is the severity of the change set's worst finding, waived or not,
// and none when it has no findings.
func (c *ChangeSet) Worst() Severity { return WorstSeverity(c.Findings) }

// NeedsReview reports whether the change set's findings call for someone
// to look at it before it is accepted: any finding suspicious or worse,
// waived or not, since a waiver lets a finding pass the gate but does not
// make the change any less worth reading.
func (c *ChangeSet) NeedsReview() bool {
	return c.Worst().Rank() >= SeveritySuspicious.Rank()
}

// WorstSeverity is the severity of the worst of the findings, none for no
// findings. A severity this build does not know counts as critical, as Rank
// says, and is reported as critical so that whoever acts on it need not
// know the name.
func WorstSeverity(findings []ChangeFinding) Severity {
	worst := SeverityNone
	for _, f := range findings {
		if f.Severity.Rank() > worst.Rank() {
			worst = f.Severity
		}
	}
	if _, known := severityRanks[worst]; !known {
		return SeverityCritical
	}
	return worst
}

// External reports whether the change set is no agent's: changes found
// between turns.
func (c *ChangeSet) External() bool { return c.AgentID == "" }

// ChangeSetHash is "sha256:<hex>" over one line per file, sorted: the
// operation, the path, the path it was renamed from, the content hashes and
// the modes before and after, separated by tabs, each path quoted. Quoting
// keeps a tab or a line break in a file name from making two different sets
// of changes hash alike, and the modes and the old path are in it so that a
// change of either is a different change set to whoever reviewed the first.
func ChangeSetHash(files []FileChange) string {
	lines := make([]string, len(files))
	for i, f := range files {
		lines[i] = fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%o\t%o\n", f.Op, strconv.Quote(f.Path), strconv.Quote(f.OldPath),
			f.OldHash, f.NewHash, f.OldMode, f.NewMode)
	}
	slices.Sort(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Summary is the one line an event or a list gives a change set: who
// changed how many files, and lines, in which set.
func (c *ChangeSet) Summary() string {
	added, removed := c.Lines()
	files := fmt.Sprintf("%d files", len(c.Files))
	if len(c.Files) == 1 {
		files = "1 file"
	}
	what := fmt.Sprintf("%s (+%d −%d) in %s", files, added, removed, c.ID)
	switch {
	case !c.External():
		return fmt.Sprintf("%s changed %s", c.AgentID, what)
	case c.Note != "":
		return fmt.Sprintf("changes made between turns: %s; %s", what, c.Note)
	}
	return "changes made between turns: " + what
}

// Details are a change set's facts as event details.
func (c *ChangeSet) Details() map[string]string {
	added, removed := c.Lines()
	d := map[string]string{"changeSet": string(c.ID), "files": strconv.Itoa(len(c.Files)),
		"added": strconv.Itoa(added), "removed": strconv.Itoa(removed), "hash": c.Hash}
	if c.TurnID != "" {
		d["turn"] = string(c.TurnID)
	}
	if c.Note != "" {
		d["note"] = c.Note
	}
	return d
}

// Lines totals the lines the change set's text files gained and lost.
func (c *ChangeSet) Lines() (added, removed int) {
	for _, f := range c.Files {
		added += f.Added
		removed += f.Removed
	}
	return added, removed
}

// FileOp is what a change did to one file.
type FileOp string

const (
	FileAdded    FileOp = "add"
	FileModified FileOp = "modify"
	FileDeleted  FileOp = "delete"
	FileRenamed  FileOp = "rename"
)

// FileChange is what happened to one file, link or other entry between two
// snapshots of a folder tree. A hash is "sha256:<hex>" of the content (of
// the target, for a link), and "" where the entry is absent or its content
// could not be read (a pipe, a link whose target cannot be read). A mode is
// an fs.FileMode. A change of mode alone is a modification with equal
// hashes.
type FileChange struct {
	Path    string `json:"path"`              // slash-separated, relative to the root
	OldPath string `json:"oldPath,omitempty"` // renames
	Op      FileOp `json:"op"`
	OldHash string `json:"oldHash,omitempty"`
	NewHash string `json:"newHash,omitempty"`
	OldSize int64  `json:"oldSize,omitempty"`
	NewSize int64  `json:"newSize,omitempty"`
	OldMode uint32 `json:"oldMode,omitempty"`
	NewMode uint32 `json:"newMode,omitempty"`
	Binary  bool   `json:"binary,omitempty"`
	Added   int    `json:"added,omitempty"` // lines; text files only
	Removed int    `json:"removed,omitempty"`
	// TooLarge is a file of which no copy was kept, on one side at least:
	// it was over changes.maxFileBytes, or its content could not be read
	// back. It cannot be shown or reverted.
	TooLarge bool `json:"tooLarge,omitempty"`
	// Ignored is a file .gitignore ignores, on either side: its hash was
	// taken but no content kept, so there is no diff.
	Ignored bool `json:"ignored,omitempty"`
}

// Severity is how bad a finding is. The names are the review rules' own,
// from least to most: none, info, suspicious, harmful, critical. The rules
// keep theirs as numbers in their own package, which this one, at the
// bottom of the layers, cannot import; and whoever acts on a finding (the
// orchestrator) must be able to tell which is worse without it.
type Severity string

const (
	SeverityNone Severity = "none"
	// SeverityInfo is recorded and shown, nothing more.
	SeverityInfo Severity = "info"
	// SeveritySuspicious needs someone to look: a reviewer or the human.
	SeveritySuspicious Severity = "suspicious"
	// SeverityHarmful holds the change until the human waives it.
	SeverityHarmful Severity = "harmful"
	// SeverityCritical rejects the change and stops the task.
	SeverityCritical Severity = "critical"
)

var severityRanks = map[Severity]int{SeverityNone: 0, SeverityInfo: 1, SeveritySuspicious: 2,
	SeverityHarmful: 3, SeverityCritical: 4}

// Rank orders severities, none lowest and critical highest. A severity this
// build does not know ranks as critical: a damaged record, or one a newer
// build wrote, must never pass for a finding of no weight.
func (s Severity) Rank() int {
	if r, ok := severityRanks[s]; ok {
		return r
	}
	return severityRanks[SeverityCritical]
}

// ChangeFinding is one thing an automated check found in a change set.
type ChangeFinding struct {
	// ID is "F1", "F2" and so on, unique within the change set. The
	// findings are numbered in order of path, line and check, so the same
	// change always gives the same ids.
	ID string `json:"id"`
	// Check is the check that found it: "CC-SECRET".
	Check    string   `json:"check"`
	Severity Severity `json:"severity"`
	// Path is the file, as the change set names it; "" for a finding about
	// the change set as a whole.
	Path string `json:"path"`
	// Line is the line, counted from 1, of the new content the finding is
	// about; 0 for one about the whole file.
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
	// Rule is the review rule that matched, when one did.
	Rule string `json:"rule,omitempty"`
	// Waived is the human's reason for letting the finding pass, once they
	// have.
	Waived string `json:"waived,omitempty"`
}
