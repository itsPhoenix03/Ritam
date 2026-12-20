package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// TestACapturedChangeIsShownInTheConversation: what an agent changed in the
// workspace, or what changed between turns, is what the human reviews, so
// it has a line in the conversation as well as the stream; it is no
// failure.
func TestACapturedChangeIsShownInTheConversation(t *testing.T) {
	e := domain.Event{Type: domain.EvtChangeCaptured, Summary: "codex changed 2 files (+3 −1) in CS-001"}
	if !streamShowsEvent(e) || !convShowsEvent(e) || isFailureEvent(e.Type) {
		t.Error("a change set is shown in the stream and the conversation, not as a failure")
	}
}

// TestWhatTheChecksFoundIsShownAsBadAsItIs: a change set's checks have a
// line in the conversation, as its capture has; a critical outcome, which
// paused the task, and checks that could not run are failures, and any
// other outcome a warning.
func TestWhatTheChecksFoundIsShownAsBadAsItIs(t *testing.T) {
	checked := func(worst domain.Severity) domain.Event {
		return domain.Event{Type: domain.EvtChangeChecked, Summary: "CS-001 checked",
			Details: map[string]string{"changeSet": "CS-001", "worst": string(worst)}}
	}
	failed := domain.Event{Type: domain.EvtChangeCheckFailed, Summary: "CS-001 could not be checked"}
	for _, c := range []struct {
		e       domain.Event
		failure bool
	}{
		{checked(domain.SeverityCritical), true},
		{checked(domain.SeverityHarmful), false},
		{checked(domain.SeveritySuspicious), false},
		{checked(domain.SeverityNone), false},
		{checked("bogus"), true},
		{failed, true},
	} {
		_, sty := convEventText(c.e)
		want := warnStyle.GetForeground()
		if c.failure {
			want = colorRed
		}
		if !streamShowsEvent(c.e) || !convShowsEvent(c.e) || failureEvent(c.e) != c.failure || sty.GetForeground() != want {
			t.Errorf("%s %s: failure %v, colour %v", c.e.Type, c.e.Details["worst"], failureEvent(c.e), sty.GetForeground())
		}
	}
	if !failureEvent(domain.Event{Type: domain.EvtChangeConflicted}) || failureEvent(domain.Event{Type: domain.EvtChangeCaptured}) {
		t.Error("other events are failures as their type says")
	}
}

// The change set methods of the fake service: one change set, its patch,
// and a revert that restores its one file.

func (f *fakeService) ListChanges(_ context.Context, id domain.TaskID) ([]*domain.ChangeSet, error) {
	f.record("ListChanges")
	return []*domain.ChangeSet{
		{ID: "CS-001", TaskID: id, AgentID: "codex", State: domain.ChangeCaptured,
			Files: []domain.FileChange{{Path: "a.go", Op: domain.FileModified, Added: 2, Removed: 1}}},
		{ID: "CS-002", TaskID: id, State: domain.ChangeCaptured, Note: "the human's revert of CS-001",
			Files: []domain.FileChange{{Path: "a.go", Op: domain.FileModified, Added: 1, Removed: 2}}},
	}, nil
}

func (f *fakeService) ChangePatch(_ context.Context, id domain.ChangeSetID) (string, error) {
	f.record("ChangePatch")
	return "ws/.ritam/artifacts/TASK-001/" + string(id) + ".patch", nil
}

func (f *fakeService) ChangeDiff(_ context.Context, id domain.ChangeSetID) (string, string, error) {
	f.record("ChangeDiff")
	return "# codex changed 1 file (+1 −1) in CS-001\n--- a/a.go\n+++ b/a.go\n@@ -1,1 +1,1 @@\n-old\n+new\n",
		"ws/.ritam/artifacts/TASK-001/" + string(id) + ".patch", nil
}

func (f *fakeService) RevertChange(_ context.Context, id domain.ChangeSetID, force bool) (ports.RevertReport, error) {
	f.record("RevertChange")
	if force {
		f.record("RevertChange --force")
	}
	return ports.RevertReport{Restored: []string{"a.go"}, Skipped: []string{"b.go"},
		Reason: map[string]string{"b.go": "changed since " + string(id)}}, nil
}

func (f *fakeService) ApproveChange(_ context.Context, id domain.ChangeSetID, note string) error {
	f.record("ApproveChange " + string(id) + " " + note)
	return nil
}

func (f *fakeService) WaiveFinding(_ context.Context, id domain.ChangeSetID, finding, reason string) error {
	f.record("WaiveFinding " + string(id) + " " + finding + " " + reason)
	return nil
}

// run runs a command's tea.Cmd and hands its message back to the model.
func runResult(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		t.Fatal("the command does nothing")
	}
	next, _ := m.Update(cmd())
	return next.(Model)
}

// TestTheChangeCommands: :changes lists the task's change sets and :diff
// shows one's patch, each as a page in place of the help that any key
// closes, after which the help is the help again.
func TestTheChangeCommands(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	mm, cmd := m.runCommand("changes")
	m = runResult(t, mm, cmd)
	if m.mode != modeHelp || m.page == nil || m.page.title != "changes" {
		t.Fatalf("the list is a page: mode %v page %+v", m.mode, m.page)
	}
	view := m.View()
	for _, want := range []string{"Change sets of TASK-001", "CS-001", "codex", "captured", "+2 −1", "(between turns)",
		"the human's revert of CS-001"} {
		if !strings.Contains(view, want) {
			t.Errorf("the list shows %q:\n%s", want, view)
		}
	}
	m, _ = key(m, "x")
	if m.mode != modeNormal || m.page != nil {
		t.Fatal("any other key closes the page")
	}
	mm, cmd = m.runCommand("diff cs-1")
	m = runResult(t, mm, cmd)
	view = m.View()
	if m.page == nil || m.page.title != "diff CS-001" || !strings.Contains(view, "+new") || !strings.Contains(view, "-old") ||
		!strings.Contains(view, "written to ws/.ritam/artifacts/TASK-001/CS-001.patch") {
		t.Fatalf("the patch is a page:\n%s", view)
	}
	m, _ = key(m, "q")
	m, _ = key(m, "?")
	if m.page != nil || !strings.Contains(plainLines(m.helpLines()), "Commands (:)") {
		t.Error("the help is the help again")
	}
	m, _ = key(m, "x")
	for _, bad := range []string{"diff", "diff CS-x", "revert", "revert CS-1 --fast", "revert CS-1 CS-2 --force"} {
		mm, cmd := m.runCommand(bad)
		if cmd != nil || mm.mode != modeNormal || !strings.Contains(mm.statusLine, "usage:") {
			t.Errorf("%q: says how to use it: %q", bad, mm.statusLine)
		}
	}
}

// TestRevertAsksFirst: :revert asks before it changes any file, and says
// what forcing loses; once confirmed it reverts, and the status tells what
// was restored and what was left, and why.
func TestRevertAsksFirst(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m, clk := clockOn(m)
	m, cmd := m.runCommand("revert CS-7 --force")
	if cmd != nil || m.mode != modeConfirm || m.confirm.change != "CS-007" || !m.confirm.force ||
		!strings.Contains(m.confirm.label, "is lost") {
		t.Fatalf("a revert asks first: %+v", m.confirm)
	}
	if svc.callCount("RevertChange") != 0 {
		t.Fatal("nothing is reverted before the answer")
	}
	clk.step = time.Second
	m, cmd = key(m, "y")
	m = runResult(t, m, cmd)
	if svc.callCount("RevertChange --force") != 1 {
		t.Error("forced as asked")
	}
	if !strings.Contains(m.statusLine, "reverted CS-007 in part: 1 restored, 0 removed; left: b.go (changed since CS-007)") {
		t.Errorf("status %q", m.statusLine)
	}
	m, _ = m.runCommand("revert 7")
	if m.confirm.force || !strings.Contains(m.confirm.label, "left as it is") {
		t.Errorf("not forced: %+v", m.confirm)
	}
}

// TestRevertEventsAreShown: a revert, and one that stopped part-way, have a
// line in the conversation; the one that stopped is a failure.
func TestRevertEventsAreShown(t *testing.T) {
	rev := domain.Event{Type: domain.EvtChangeReverted, Summary: "the human reverted CS-001 (2 files)"}
	conf := domain.Event{Type: domain.EvtChangeConflicted, Summary: "the revert of CS-001 stopped"}
	if !convShowsEvent(rev) || !convShowsEvent(conf) || isFailureEvent(rev.Type) || !isFailureEvent(conf.Type) {
		t.Error("reverts are shown; a stopped one as a failure")
	}
}

// TestTheGateCommands: :approve-change approves a change set, with the
// note given or none, and :waive waives one finding, with its reason; each
// says how to use it when something is missing, and calls nothing then.
func TestTheGateCommands(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	mm, cmd := m.runCommand(`approve-change cs-7 "looks fine"`)
	m = runResult(t, mm, cmd)
	if svc.callCount("ApproveChange CS-007 looks fine") != 1 || !strings.Contains(m.statusLine, "approve_change ok") {
		t.Errorf("approved with its note: %q", m.statusLine)
	}
	mm, cmd = m.runCommand("approve-change 7")
	m = runResult(t, mm, cmd)
	if svc.callCount("ApproveChange CS-007 ") != 1 {
		t.Error("a note is not required")
	}
	mm, cmd = m.runCommand("waive CS-7 f2 the folder is meant to go")
	m = runResult(t, mm, cmd)
	if svc.callCount("WaiveFinding CS-007 F2 the folder is meant to go") != 1 ||
		!strings.Contains(m.statusLine, "waive_finding ok") {
		t.Errorf("waived with its reason: %q", m.statusLine)
	}
	for _, bad := range []string{"approve-change", "approve-change F2", "waive", "waive CS-7", "waive CS-7 F2",
		"waive CS-7 F2 \"\"", "waive CS-7 2 why", "waive F2 CS-7 why", "waive CS-x F2 why"} {
		mm, cmd := m.runCommand(bad)
		if cmd != nil || !strings.Contains(mm.statusLine, "usage:") {
			t.Errorf("%q: says how to use it: %q", bad, mm.statusLine)
		}
	}
}

// TestGateEventsAreShown: a verdict on a change, reviews gone stale and a
// decision held back by its gates each have a line in the conversation.
func TestGateEventsAreShown(t *testing.T) {
	for _, tp := range []domain.EventType{domain.EvtChangeReviewed, domain.EvtReviewStale, domain.EvtReviewGateBlocked} {
		if !convShowsEvent(domain.Event{Type: tp}) {
			t.Errorf("%s is not shown", tp)
		}
	}
}

// TestTheHumanIsAskedToReviewWhatNoAgentCan: a change set no agent is left
// to review puts the human's way through on the status line, whichever
// task is on screen; a decision held back by its gates does not, as the
// conversation shows it; and a review asked of an agent has a line in the
// conversation.
func TestTheHumanIsAskedToReviewWhatNoAgentCan(t *testing.T) {
	m := populatedModel(newFakeService())
	held := domain.Event{Type: domain.EvtReviewGateBlocked, TaskID: "TASK-001",
		Summary: "FINAL_DECISION waits for its gates: CS-001 waits for 1 review (asked sonnet)",
		Details: map[string]string{"gate": "review", "status": "pending", "changeSets": "CS-001"}}
	mm, _ := m.Update(domainEventMsg(held))
	m = mm.(Model)
	if strings.Contains(m.statusLine, "CS-001") {
		t.Errorf("a held decision is put on the status line: %q", m.statusLine)
	}
	ask := domain.Event{Type: domain.EvtReviewGateBlocked, TaskID: "TASK-002",
		Summary: "CS-004 needs a review and no agent can give it: :approve-change CS-4, or add a reviewer " +
			"(:reviewers TASK-002 add <agent>)",
		Details: map[string]string{"gate": "review", "status": "pending", "changeSets": "CS-004", "ask": "human"}}
	mm, _ = m.Update(domainEventMsg(ask))
	m = mm.(Model)
	if want := "TASK-002: " + ask.Summary; m.statusLine != want {
		t.Errorf("status %q, want %q", m.statusLine, want)
	}
	if !convShowsEvent(domain.Event{Type: domain.EvtChangeReviewRequested}) {
		t.Error("a review asked of an agent is not shown")
	}
}
