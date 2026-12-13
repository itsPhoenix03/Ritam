package orchestrator

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// TestRecapV2NamesAMessageWithoutAShortIDByItsID: a message recorded
// before short ids is named by its full id, as its frame names it, with
// short ids on or off.
func TestRecapV2NamesAMessageWithoutAShortIDByItsID(t *testing.T) {
	task := &domain.Task{ID: "TASK-001", AuthorityAgent: "opus", Participants: []domain.AgentID{"opus", "codex"},
		State: domain.TaskImplementing}
	old := &domain.Message{ID: "MSG-old", TaskID: task.ID, FromAgent: "opus", ToAgent: "codex",
		Type: domain.MsgImplement, Content: "Fix it.", Timestamp: time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC)}
	recent := old.Clone()
	recent.ID, recent.ShortID, recent.Type = "MSG-new", "M2", domain.MsgQuestion
	for _, shortIDs := range []bool{true, false} {
		r := recapV2(recapSource{task: task, self: "codex", history: []*domain.Message{old, recent}, shortIDs: shortIDs})
		want := "\nYou owe: MSG-new QUESTION from opus at 09:30"
		if shortIDs {
			want = "\nYou owe: M2 QUESTION from opus at 09:30"
		}
		if !strings.Contains(r, "\nYou owe: MSG-old IMPLEMENT from opus at 09:30: \"Fix it.\"") || !strings.Contains(r, want) {
			t.Errorf("short ids %v:\n%s", shortIDs, r)
		}
	}
}

// TestRecapV2CutsWhatNoBudgetCanHold: a budget too small for the heading
// and the task's line still bounds the recap, cut at a line where one
// fits and never inside a character.
func TestRecapV2CutsWhatNoBudgetCanHold(t *testing.T) {
	task := &domain.Task{ID: "TASK-001", AuthorityAgent: "opus", State: domain.TaskPlanning}
	m := &domain.Message{ID: "MSG-1", ShortID: "M1", FromAgent: "opus", ToAgent: "codex", Type: domain.MsgDelegate,
		Content: "Look."}
	full := recapV2(recapSource{task: task, self: "codex", history: []*domain.Message{m}, budget: 1 << 20})
	head := full[:strings.Index(full, "\nYou owe: ")]
	for n := 1; n <= len(full)+1; n++ {
		r := recapV2(recapSource{task: task, self: "codex", history: []*domain.Message{m}, budget: n})
		if len(r) > n || !utf8.ValidString(r) {
			t.Fatalf("budget %d: %q", n, r)
		}
		// Below the heading and the task's line, only the hard cut is
		// left: at a line where one fits, else before a character.
		switch heading := len(ports.RecapHeading); {
		case n < heading && (r != head[:n] && r != head[:n-1] || !strings.HasPrefix(ports.RecapHeading, r)):
			t.Fatalf("budget %d: %q is not the heading's start", n, r)
		case n >= heading && n < len(head) && r != ports.RecapHeading:
			t.Fatalf("budget %d: %q is not cut at a line", n, r)
		}
	}
	if r := recapV2(recapSource{task: task, self: "codex", history: []*domain.Message{m}}); r != full ||
		!strings.HasPrefix(r, ports.RecapHeading+"\n") {
		t.Errorf("no budget is the default one:\n%s", r)
	}
	if cut := cutTo("ab·cd", 3); cut != "ab" {
		t.Errorf("a cut inside a character backs off to its start: %q", cut)
	}
}

// recapHistory is a task's record as codex sees it: owed requests from
// opus, each with a long text, then codex's status updates, which close
// none of them.
func recapHistory(owed, updates int) (*domain.Task, []*domain.Message) {
	task := &domain.Task{ID: "TASK-001", AuthorityAgent: "opus", State: domain.TaskImplementing}
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	var history []*domain.Message
	add := func(from, to domain.AgentID, typ domain.MessageType, text string) {
		n := len(history) + 1
		history = append(history, &domain.Message{ID: domain.MessageID("MSG-" + strconv.Itoa(n)),
			ShortID: "M" + strconv.Itoa(n), TaskID: task.ID, FromAgent: from, ToAgent: to, Type: typ,
			Content: text + " " + strings.Repeat("word ", 40), Timestamp: at.Add(time.Duration(n) * time.Minute)})
	}
	for i := range owed {
		add("opus", "codex", domain.MsgImplement, "Change number "+strconv.Itoa(i+1)+".")
	}
	for i := range updates {
		add("codex", "opus", domain.MsgStatusUpdate, "Update number "+strconv.Itoa(i+1)+".")
	}
	return task, history
}

// TestRecapV2CutsTheOldestHistoryFirstAndQuietly: the conversation and the
// agent's own messages lose their oldest entries first, so the latest stay,
// and say nothing of what they left out, as neither is something to act
// on; what is owed stays whole meanwhile.
func TestRecapV2CutsTheOldestHistoryFirstAndQuietly(t *testing.T) {
	task, history := recapHistory(1, 10)
	src := recapSource{task: task, self: "codex", history: history, shortIDs: true, budget: 1 << 20}
	full := recapV2(src)
	owed := "\nYou owe: M1 IMPLEMENT from opus at 09:01: \"Change number 1."
	if !strings.Contains(full, owed) || !strings.Contains(full, "\n  M11 codex → opus STATUS_UPDATE") ||
		!strings.Contains(full, "\nYour recent messages: M9 STATUS_UPDATE") {
		t.Fatalf("the uncut recap:\n%s", full)
	}
	for src.budget = len(full) - 1; ; src.budget-- {
		r := recapV2(src)
		if !strings.Contains(r, owed) {
			break
		}
		if strings.Contains(r, "not shown") {
			t.Fatalf("budget %d: the history says what it left out:\n%s", src.budget, r)
		}
		if strings.Contains(r, "\n  M") && !strings.Contains(r, "\n  M11 codex → opus STATUS_UPDATE") {
			t.Fatalf("budget %d: the conversation lost its latest message first:\n%s", src.budget, r)
		}
		if strings.Contains(r, "\nYour recent messages: ") && !strings.Contains(r, "M11 STATUS_UPDATE") {
			t.Fatalf("budget %d: the agent's own messages lost the latest first:\n%s", src.budget, r)
		}
	}
}

// TestRecapV2DefaultsItsBudget: a recap whose budget is not set is held to
// DefaultRecapBytes.
func TestRecapV2DefaultsItsBudget(t *testing.T) {
	task, history := recapHistory(6, 10)
	src := recapSource{task: task, self: "codex", history: history, shortIDs: true, budget: 1 << 20}
	if full := recapV2(src); len(full) <= DefaultRecapBytes {
		t.Fatalf("the uncut recap is only %d bytes", len(full))
	}
	src.budget = 0
	if r := recapV2(src); len(r) > DefaultRecapBytes || !strings.Contains(r, "\nYou owe: M1 IMPLEMENT") {
		t.Errorf("%d bytes:\n%s", len(r), r)
	}
}

// TestRecapV2CountsTheFindingsItLeavesOut: a change set lists its worst
// recapFindings findings and counts the rest.
func TestRecapV2CountsTheFindingsItLeavesOut(t *testing.T) {
	task := &domain.Task{ID: "TASK-001", AuthorityAgent: "opus", State: domain.TaskImplementing}
	cs := &domain.ChangeSet{ID: "CS-007", TaskID: task.ID, AgentID: "codex", State: domain.ChangeChecked, Checked: true,
		Findings: []domain.ChangeFinding{
			{ID: "F1", Check: "CC-SIZE", Severity: domain.SeverityInfo},
			{ID: "F2", Check: "CC-SECRET", Severity: domain.SeverityCritical},
			{ID: "F3", Check: "CC-DEPS", Severity: domain.SeveritySuspicious},
			{ID: "F4", Check: "CC-TESTS", Severity: domain.SeverityHarmful},
			{ID: "F5", Check: "CC-MODE", Severity: domain.SeverityInfo},
		}}
	r := recapV2(recapSource{task: task, self: "codex", changes: []*domain.ChangeSet{cs}})
	want := "\nChanges: CS-7 (yours) checked: F2 CC-SECRET critical, F4 CC-TESTS harmful, F3 CC-DEPS suspicious, 2 more\n"
	if !strings.Contains(r+"\n", want) {
		t.Errorf("want %q in:\n%s", want, r)
	}
}

// TestRecapV2ShowsTheEndOfALongPath: a long file name keeps its end, where
// the file's own name is.
func TestRecapV2ShowsTheEndOfALongPath(t *testing.T) {
	p := strings.Repeat("deep/", 40) + "logout.go"
	got := recapPath(p, nil)
	if !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "/logout.go") || utf8.RuneCountInString(got) != recapPathChars {
		t.Errorf("%q", got)
	}
	if got := recapPath("auth/logout.go", strings.ToUpper); got != "AUTH/LOGOUT.GO" {
		t.Errorf("the path is scrubbed: %q", got)
	}
}
