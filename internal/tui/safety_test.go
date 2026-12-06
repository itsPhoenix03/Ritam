package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
)

// The input-safety rules: no sequence of pasted or mistimed keys may quit,
// cancel, approve or reject.

// fakeClock moves step each time it is read; tests change step to switch
// between keys typed by hand and keys arriving as a paste.
type fakeClock struct {
	at   time.Time
	step time.Duration
}

// clockOn gives m a fake clock, at hand-typing pace to begin with.
func clockOn(m Model) (Model, *fakeClock) {
	c := &fakeClock{at: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC), step: time.Second}
	m.now = func() time.Time {
		c.at = c.at.Add(c.step)
		return c.at
	}
	return m, c
}

// pasteKeys is how the native Windows console delivers a paste: one key
// event per character, each newline an Enter.
func pasteKeys(s string) []tea.KeyMsg {
	var out []tea.KeyMsg
	for _, r := range s {
		switch r {
		case '\n':
			out = append(out, tea.KeyMsg{Type: tea.KeyEnter})
		case ' ':
			out = append(out, tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
		default:
			out = append(out, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
	}
	return out
}

// feed sends keys through Update, collecting every command they produce.
func feed(m Model, keys []tea.KeyMsg) (Model, []tea.Cmd) {
	var cmds []tea.Cmd
	for _, k := range keys {
		n, cmd := m.Update(k)
		m = n.(Model)
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return m, cmds
}

func TestAMultiLinePasteIntoThePromptSubmitsNothingAndRunsNoCommand(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m.decisions = []*domain.Decision{{ID: "DEC-1", TaskID: "TASK-001", Status: domain.DecisionProposed}}
	m, clk := clockOn(m)
	m, _ = key(m, "i")
	if m.mode != modePrompt {
		t.Fatalf("setup: mode %v", m.mode)
	}

	// Keys arrive a millisecond apart, as a paste does.
	clk.step = time.Millisecond
	text := "check the cache\nq\nc\na\nx\nthen quit"
	m, cmds := feed(m, pasteKeys(text))

	if m.mode != modePrompt {
		t.Fatalf("a pasted newline must not submit the prompt, mode = %v", m.mode)
	}
	if want := strings.ReplaceAll(text, "\n", " "); m.prompt.input != want {
		t.Errorf("the paste is typed as text, newlines as spaces:\n got %q\nwant %q", m.prompt.input, want)
	}
	if len(cmds) != 0 {
		t.Errorf("a paste must run no command, got %d", len(cmds))
	}
	for _, call := range []string{"SendInstruction", "Cancel", "Approve", "Reject"} {
		if n := svc.callCount(call); n != 0 {
			t.Errorf("%s was called %d times", call, n)
		}
	}
	if m.quitting {
		t.Error("the paste quit the program")
	}

	// Typed by hand, enter still sends.
	clk.step = time.Second
	m, cmd := key(m, "enter")
	if cmd == nil || m.mode != modeNormal {
		t.Fatalf("enter typed by hand sends the instruction: mode %v", m.mode)
	}
	cmd()
	if svc.lastInstruction != strings.ReplaceAll(text, "\n", " ") {
		t.Errorf("sent %q", svc.lastInstruction)
	}
}

func TestDestructiveKeysRightAfterLeavingAPromptAreIgnored(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m.tasks[0].State = domain.TaskCompleted // nothing running: q would quit at once
	m, clk := clockOn(m)
	m, _ = key(m, "i")
	m, _ = key(m, "hello")
	m, _ = key(m, "enter") // a paste that began with its own line break ends the prompt here

	clk.step = 20 * time.Millisecond // slower than a paste, but too soon after the prompt closed
	for _, k := range []string{"q", "c", "a", "x"} {
		n, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
		m = n.(Model)
		if cmd != nil || m.mode != modeNormal || m.quitting {
			t.Fatalf("%s right after the prompt closed must be ignored: mode %v", k, m.mode)
		}
	}
	if !strings.Contains(m.statusLine, "ignored") {
		t.Errorf("the status line says why: %q", m.statusLine)
	}

	clk.step = time.Second
	m, cmd := key(m, "q")
	if cmd == nil || !m.quitting {
		t.Error("once the moment has passed, q quits")
	}
}

func TestQuitWithATaskRunningAsksFirst(t *testing.T) {
	m := populatedModel(newFakeService()) // its task is deliberating
	m, cmd := key(m, "q")
	if cmd != nil || m.quitting {
		t.Fatal("q with a task running must not quit at once")
	}
	if m.mode != modeConfirm || !strings.Contains(m.View(), "Quit with 1 task(s) running?") {
		t.Fatalf("q asks first; mode %v", m.mode)
	}
	m, cmd = key(m, "x") // not an answer
	if cmd != nil || m.mode != modeConfirm {
		t.Fatal("only y, n or esc answer the question")
	}
	m, _ = key(m, "esc")
	if m.mode != modeNormal || m.quitting {
		t.Fatal("esc keeps the program running")
	}
	m, _ = key(m, "ctrl+c")
	m, cmd = key(m, "y")
	if cmd == nil || !m.quitting {
		t.Fatal("y quits")
	}
}

func TestAConfirmationAnsweredByAPasteIsNotAnswered(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m, clk := clockOn(m)
	m, _ = key(m, "c")
	if m.mode != modeConfirm || !strings.Contains(m.confirm.label, "cannot be resumed") {
		t.Fatalf("c asks before cancelling, and says it cannot be undone: %+v", m.confirm)
	}
	clk.step = time.Millisecond
	m, cmds := feed(m, pasteKeys("yy"))
	if len(cmds) != 0 || m.mode != modeConfirm {
		t.Fatal("a pasted y must not confirm a cancel")
	}
	clk.step = time.Second
	m, cmd := key(m, "y")
	if cmd == nil {
		t.Fatal("y typed by hand confirms")
	}
	cmd()
	if svc.callCount("Cancel") != 1 {
		t.Errorf("Cancel calls = %d", svc.callCount("Cancel"))
	}
}

func TestRejectAndApproveDoNothingWithoutAPendingDecision(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	for _, k := range []string{"x", "a"} {
		mm, cmd := key(m, k)
		if cmd != nil || mm.mode != modeNormal {
			t.Fatalf("%s with no pending decision must do nothing: mode %v", k, mm.mode)
		}
		if !strings.Contains(mm.statusLine, "no decision") {
			t.Errorf("%s says why: %q", k, mm.statusLine)
		}
	}
	if svc.callCount("Reject")+svc.callCount("Approve") != 0 {
		t.Error("nothing reached the service")
	}
	if _, cmd := m.runCommand("reject because"); cmd != nil {
		t.Error(":reject follows the same rule")
	}
}

func TestARejectionNeedsANote(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m.decisions = []*domain.Decision{{ID: "DEC-1", TaskID: "TASK-001", Status: domain.DecisionProposed}}
	m, _ = key(m, "x")
	if m.mode != modePrompt || m.prompt.action != ActionReject {
		t.Fatalf("x asks for the note: mode %v", m.mode)
	}
	m, cmd := key(m, "enter")
	if cmd != nil || m.mode != modePrompt {
		t.Fatal("an empty rejection is not sent; the prompt stays open")
	}
	m, _ = key(m, "use the v2 envelope")
	_, cmd = key(m, "enter")
	if cmd == nil {
		t.Fatal("a rejection with a note is sent")
	}
	cmd()
	if svc.lastNote != "use the v2 envelope" {
		t.Errorf("note = %q", svc.lastNote)
	}
}

// TestATypingRunIsDetectedAndEnds: letters typed outside a text field less
// than typingGap apart are a typing run, whose keys run nothing. The run
// lasts typingHold past its last letter or line break, and esc ends it at
// once.
func TestATypingRunIsDetectedAndEnds(t *testing.T) {
	m, clk := clockOn(populatedModel(newFakeService()))
	clk.step = 0
	for i, s := range []struct {
		after   time.Duration
		key     string
		dropped bool
	}{
		{0, "w", false},                     // one letter is not a run
		{120 * time.Millisecond, "o", true}, // a second, 120 ms later, starts one
		{600 * time.Millisecond, "u", true}, // 600 ms later the run still holds
		{600 * time.Millisecond, "b", true}, // held open by the last letter, not the first
		{time.Second, "l", false},           // 1 s after the last letter it has ended
		{time.Second, "s", false},
		{100 * time.Millisecond, "o", true},
		{600 * time.Millisecond, "enter", true}, // the end of the line is part of it
		{700 * time.Millisecond, "j", true},     // 1.3 s after the last letter: held by the enter
		{20 * time.Millisecond, "esc", false},   // esc ends the run and does what it does
		{20 * time.Millisecond, "j", false},     // the run would have held 60 ms longer
	} {
		clk.at = clk.at.Add(s.after)
		m.statusLine = ""
		m, _ = key(m, s.key)
		if got := strings.Contains(m.statusLine, "looked like typing"); got != s.dropped {
			t.Fatalf("key %d (%s): dropped %v, want %v; status %q", i, s.key, got, s.dropped, m.statusLine)
		}
	}

	// Alt and a letter is a chord pressed on purpose, not typing.
	for _, r := range "wo" {
		clk.at = clk.at.Add(100 * time.Millisecond)
		n, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: true})
		m = n.(Model)
	}
	if m.typing() {
		t.Error("two alt chords 100 ms apart started a typing run")
	}
}

// TestTypingInATextFieldIsNotATypingRun: typing is what a text field is
// for, so its letters start no run that would swallow the keys after it.
func TestTypingInATextFieldIsNotATypingRun(t *testing.T) {
	m, clk := clockOn(populatedModel(newFakeService()))
	m, _ = key(m, "i")
	clk.step = 100 * time.Millisecond
	for _, r := range "so so" {
		m, _ = key(m, string(r))
	}
	m, _ = key(m, "enter")
	if m.mode != modeNormal {
		t.Fatalf("setup: enter sends the instruction; mode %v", m.mode)
	}
	clk.step = 300 * time.Millisecond
	m.statusLine = ""
	m, _ = key(m, "j")
	if m.typing() || strings.Contains(m.statusLine, "looked like typing") {
		t.Errorf("a key 300 ms after the instruction was sent was taken for typing: %q", m.statusLine)
	}
}

// TestATypedSentenceDoesNotAnswerAConfirmation: the letters of a sentence
// typed while a confirmation is open are not its answer, not even the y.
func TestATypedSentenceDoesNotAnswerAConfirmation(t *testing.T) {
	svc := newFakeService()
	m, clk := clockOn(populatedModel(svc))
	m, _ = key(m, "c")
	if m.mode != modeConfirm {
		t.Fatalf("setup: c asks first; mode %v", m.mode)
	}
	clk.step = 100 * time.Millisecond
	for _, r := range "say yes" {
		var cmd tea.Cmd
		m, cmd = key(m, string(r))
		runAll(cmd)
	}
	if svc.callCount("Cancel") != 0 || m.mode != modeConfirm {
		t.Errorf("typing %q answered the confirmation: mode %v, Cancel called %d time(s)",
			"say yes", m.mode, svc.callCount("Cancel"))
	}
}

// TestHeldNavigationKeysAreNotTyping: a held j repeats as fast as letters
// are typed, but scrolling only changes what is shown, so it starts no run
// and every press moves the selection.
func TestHeldNavigationKeysAreNotTyping(t *testing.T) {
	m, clk := clockOn(realisticModel(60))
	m.follow, m.convSel = false, 0
	clk.step = 30 * time.Millisecond
	for range 20 {
		m, _ = key(m, "j")
	}
	if m.convSel != 20 || m.typing() || strings.Contains(m.statusLine, "looked like typing") {
		t.Errorf("twenty presses of j 30 ms apart: selection %d, typing %v, status %q", m.convSel, m.typing(), m.statusLine)
	}
}

// TestAPasteBehindSlowFramesIsStillAPaste: on Windows each pasted key waits
// in Bubble Tea's channel while the previous key's frame is drawn. A slow
// frame spaces the keys out, but they are still one paste.
func TestAPasteBehindSlowFramesIsStillAPaste(t *testing.T) {
	svc := newFakeService()
	m, clk := clockOn(populatedModel(svc))
	m, _ = key(m, "i")
	if m.mode != modePrompt {
		t.Fatalf("setup: mode %v", m.mode)
	}
	clk.step = 0
	clk.at = clk.at.Add(time.Second)
	var cmds []tea.Cmd
	for _, k := range pasteKeys("run the tests\nok, carefully") {
		n, cmd := m.Update(k)
		m = n.(Model)
		cmds = append(cmds, cmd)
		clk.at = clk.at.Add(80 * time.Millisecond) // the frame takes 80 ms
		_ = m.View()
		clk.at = clk.at.Add(200 * time.Microsecond) // the next key was already waiting
	}
	for _, c := range cmds {
		runAll(c)
	}
	if s, c := svc.callCount("SendInstruction"), svc.callCount("Cancel"); s+c != 0 || m.mode != modePrompt {
		t.Errorf("the paste sent %d instruction(s) and %d cancel(s); mode %v, prompt %q", s, c, m.mode, m.prompt.input)
	}
}

// TestASentenceTypedOutsideAPromptDoesNothing: words typed in normal mode at
// typing speed neither approve the waiting decision nor cancel the task.
// pasteKeys only turns the text into key messages; the clock spaces them
// 120 ms apart, as typing does.
func TestASentenceTypedOutsideAPromptDoesNothing(t *testing.T) {
	for _, typed := range []string{"can you also check the tests\n", "check claude opus\n"} {
		t.Run(strings.TrimSpace(typed), func(t *testing.T) {
			svc := newFakeService()
			m := populatedModel(svc)
			m.decisions = []*domain.Decision{{ID: "DEC-1", TaskID: "TASK-001", Status: domain.DecisionProposed}}
			m, clk := clockOn(m)
			clk.step = 0
			var cmds []tea.Cmd
			for _, k := range pasteKeys(typed) {
				clk.at = clk.at.Add(120 * time.Millisecond)
				n, cmd := m.Update(k)
				m = n.(Model)
				cmds = append(cmds, cmd)
			}
			for _, c := range cmds {
				runAll(c)
			}
			if a, c := svc.callCount("Approve"), svc.callCount("Cancel"); a+c != 0 {
				t.Errorf("typing %q outside a text field: Approve %d (note %q), Cancel %d", typed, a, svc.lastNote, c)
			}
		})
	}
}

// TestASentenceStartingWithAHeldKeyDoesNothing: p, r and R call the service
// with no question first, so a sentence that starts with one of them must
// not pause, resume or retry the task.
func TestASentenceStartingWithAHeldKeyDoesNothing(t *testing.T) {
	for _, c := range []struct {
		typed string
		state domain.TaskState
		call  string
	}{
		{"please wait\n", domain.TaskDeliberating, "Pause"},
		{"run it again\n", domain.TaskPaused, "Resume"},
		{"Retry later\n", domain.TaskFailed, "Retry"},
	} {
		t.Run(strings.TrimSpace(c.typed), func(t *testing.T) {
			svc := newFakeService()
			m := populatedModel(svc)
			m.tasks[0].State = c.state
			m, clk := clockOn(m)
			clk.step = 0
			var cmds []tea.Cmd
			for _, k := range pasteKeys(c.typed) {
				clk.at = clk.at.Add(120 * time.Millisecond)
				n, cmd := m.Update(k)
				m = n.(Model)
				cmds = append(cmds, cmd)
			}
			for _, cmd := range cmds {
				m = settle(m, cmd)
			}
			if n := svc.callCount(c.call); n != 0 {
				t.Errorf("typing %q outside a text field called %s %d time(s)", c.typed, c.call, n)
			}
		})
	}
}

// heldDue is the message the tick of the key now held will send, for tests
// that hand it over at once rather than wait typingGap for it.
func heldDue(t *testing.T, m Model) heldKeyDueMsg {
	t.Helper()
	if m.held.at.IsZero() {
		t.Fatal("no key is held")
	}
	return heldKeyDueMsg{at: m.held.at}
}

// actionsOf runs a command and every command it batches, in order, and
// lists the actions they carried out.
func actionsOf(cmd tea.Cmd) []actionResultMsg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		var out []actionResultMsg
		for _, c := range msg {
			out = append(out, actionsOf(c)...)
		}
		return out
	case actionResultMsg:
		return []actionResultMsg{msg}
	}
	return nil
}

// TestAHeldPauseRunsAfterAMoment: p alone still pauses, typingGap after its
// key, also when a key that is not typing comes in between.
func TestAHeldPauseRunsAfterAMoment(t *testing.T) {
	svc := newFakeService()
	m, clk := clockOn(populatedModel(svc))
	clk.step = 0
	m, tick := key(m, "p")
	if svc.callCount("Pause") != 0 || tick == nil {
		t.Fatalf("p is held back for a moment: Pause called %d time(s)", svc.callCount("Pause"))
	}
	clk.at = clk.at.Add(100 * time.Millisecond)
	m, _ = key(m, "tab")
	m = settle(m, tick)
	if n := svc.callCount("Pause"); n != 1 {
		t.Errorf("a moment after p the task is paused once, got %d; status %q", n, m.statusLine)
	}
}

// TestAHeldKeyIsForTheTaskItWasPressedOn: a held action does not run when
// typing follows it, or when the task or the mode changes before it runs.
func TestAHeldKeyIsForTheTaskItWasPressedOn(t *testing.T) {
	for _, c := range []struct {
		name, then, status string
		pane               pane
	}{
		{"} at typing speed", "}", "looked like typing", paneConversation},
		{"another task selected", "down", "screen changed", paneTasks},
		{"a question opened", "ctrl+c", "screen changed", paneConversation},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newFakeService()
			m, clk := clockOn(twoTasks(populatedModel(svc)))
			m.width, m.height = 160, 50 // wide enough to show the task list
			m.activePane = c.pane
			clk.step = 0
			m, _ = key(m, "p")
			due := heldDue(t, m)
			clk.at = clk.at.Add(100 * time.Millisecond)
			m, cmd := key(m, c.then)
			runAll(cmd)
			n, cmd := m.Update(due)
			m = n.(Model)
			runAll(cmd)
			if n := svc.callCount("Pause"); n != 0 || !strings.Contains(m.statusLine, c.status) {
				t.Errorf("Pause called %d time(s); status %q", n, m.statusLine)
			}
		})
	}
}

// TestAHeldKeyRunsBeforeAKeyQueuedBehindIt: a key that comes typingGap or
// more after a held key, before its tick (it waited behind a slow frame),
// runs the held action first, so actions keep the order of their keys.
func TestAHeldKeyRunsBeforeAKeyQueuedBehindIt(t *testing.T) {
	svc := newFakeService()
	m, clk := clockOn(twoTasks(populatedModel(svc)))
	clk.step = 0
	m, _ = key(m, "p")
	due := heldDue(t, m)
	clk.at = clk.at.Add(400 * time.Millisecond)
	m, cmd := key(m, "}")
	acts := actionsOf(cmd)
	if len(acts) == 0 || acts[0].action != ActionPauseTask || acts[0].taskID != "TASK-001" || m.currentTaskID != "TASK-002" {
		t.Fatalf("the pause of TASK-001 runs before } moves on: %+v, now on %s", acts, m.currentTaskID)
	}
	n, cmd := m.Update(due)
	runAll(cmd)
	if svc.callCount("Pause") != 1 || !n.(Model).held.at.IsZero() {
		t.Errorf("the late tick runs nothing more: Pause called %d time(s)", svc.callCount("Pause"))
	}
}

// TestEscCancelsAHeldKey: esc right after p keeps the task running.
func TestEscCancelsAHeldKey(t *testing.T) {
	svc := newFakeService()
	m, clk := clockOn(populatedModel(svc))
	clk.step = 0
	m, _ = key(m, "p")
	due := heldDue(t, m)
	clk.at = clk.at.Add(100 * time.Millisecond)
	m, _ = key(m, "esc")
	n, cmd := m.Update(due)
	runAll(cmd)
	if svc.callCount("Pause") != 0 || !strings.Contains(n.(Model).statusLine, "not done") {
		t.Errorf("esc cancels the held pause: Pause called %d time(s), status %q", svc.callCount("Pause"), n.(Model).statusLine)
	}
}

// TestAQuestionOpenedByAKeyClosesWhenTypingFollows: a confirmation, or the
// note prompt of approve, closes when a printable key follows the key that
// opened it at typing speed, and a typing run starts. A slower key, or a
// pasted one, leaves it open.
func TestAQuestionOpenedByAKeyClosesWhenTypingFollows(t *testing.T) {
	for _, c := range []struct {
		name, first, next string
		after             time.Duration
		opens             mode
		closes            bool
	}{
		{"c then h", "c", "h", 120 * time.Millisecond, modeConfirm, true},
		{"a then l", "a", "l", 120 * time.Millisecond, modePrompt, true},
		// Only the key right after the one that opened the question can
		// close it: the e, 100 ms after a slow h, does not.
		{"c, then h slowly, then e", "c", "he", 400 * time.Millisecond, modeConfirm, false},
		// A pasted key is refused and keeps the question open, and the
		// h after it is not the next key any more.
		{"c, then a pasted y, then h", "c", "yh", time.Millisecond, modeConfirm, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newFakeService()
			m := populatedModel(svc)
			m.decisions = []*domain.Decision{{ID: "DEC-1", TaskID: "TASK-001", Status: domain.DecisionProposed}}
			m, clk := clockOn(m)
			clk.step = 0
			m, _ = key(m, c.first)
			if m.mode != c.opens {
				t.Fatalf("setup: %s opens a question; mode %v", c.first, m.mode)
			}
			for i, r := range c.next {
				clk.at = clk.at.Add(c.after)
				if i > 0 {
					clk.at = clk.at.Add(100*time.Millisecond - c.after)
				}
				var cmd tea.Cmd
				m, cmd = key(m, string(r))
				runAll(cmd)
			}
			closed := m.mode == modeNormal && m.typing() && strings.Contains(m.statusLine, "not done: that looked like typing")
			if closed != c.closes || !c.closes && m.mode != c.opens {
				t.Errorf("%q after %s: mode %v, typing %v, status %q", c.next, c.first, m.mode, m.typing(), m.statusLine)
			}
			for _, call := range []string{"Approve", "Reject", "Cancel"} {
				if n := svc.callCount(call); n != 0 {
					t.Errorf("%s was called %d time(s)", call, n)
				}
			}
		})
	}
}

// TestAConfirmationIsArmedOnlyAfterItShows: y answers a confirmation only
// once it has been on screen for armDelay, and the same question asked
// again is armed again.
func TestAConfirmationIsArmedOnlyAfterItShows(t *testing.T) {
	svc := newFakeService()
	m, clk := clockOn(populatedModel(svc))
	clk.step = 0
	press := func(after time.Duration, k string) {
		t.Helper()
		clk.at = clk.at.Add(after)
		var cmd tea.Cmd
		m, cmd = key(m, k)
		runAll(cmd)
	}
	press(0, "c")
	press(time.Second, "esc")
	press(time.Second, "c")
	press(400*time.Millisecond, "y") // past typingGap, before armDelay
	if svc.callCount("Cancel") != 0 || m.mode != modeConfirm || !strings.Contains(m.statusLine, "only just appeared") {
		t.Fatalf("y 400 ms after the question showed: Cancel %d, mode %v, status %q", svc.callCount("Cancel"), m.mode, m.statusLine)
	}
	press(600*time.Millisecond, "y")
	if svc.callCount("Cancel") != 1 {
		t.Errorf("y 1 s after the question showed confirms: Cancel %d, status %q", svc.callCount("Cancel"), m.statusLine)
	}
}

// TestAQuestionAskedAgainIsArmedAgain: however a confirmation closed, the
// same question asked again starts its arming delay afresh.
func TestAQuestionAskedAgainIsArmedAgain(t *testing.T) {
	for _, c := range []struct {
		name, closeKey string
		after          time.Duration
	}{
		{"closed with esc", "esc", time.Second},
		{"closed by typing", "h", 120 * time.Millisecond},
		{"confirmed", "y", time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newFakeService()
			m, clk := clockOn(populatedModel(svc))
			clk.step = 0
			m, _ = key(m, "c")
			clk.at = clk.at.Add(c.after)
			m, cmd := key(m, c.closeKey)
			runAll(cmd)
			if m.mode != modeNormal {
				t.Fatalf("setup: %s closes the question; mode %v", c.closeKey, m.mode)
			}
			cancels := svc.callCount("Cancel")
			clk.at = clk.at.Add(time.Second)
			m, _ = key(m, "c")
			clk.at = clk.at.Add(400 * time.Millisecond)
			m, cmd = key(m, "y")
			runAll(cmd)
			if svc.callCount("Cancel") != cancels || !strings.Contains(m.statusLine, "only just appeared") {
				t.Errorf("y 400 ms after the question was asked again: Cancel %d, status %q", svc.callCount("Cancel")-cancels, m.statusLine)
			}
		})
	}
}

// TestATickRunsOnlyTheKeyItWasSetFor: the tick of a key that has already
// run, or been cancelled, does not run the key held after it.
func TestATickRunsOnlyTheKeyItWasSetFor(t *testing.T) {
	svc := newFakeService()
	m, clk := clockOn(populatedModel(svc))
	clk.step = 0
	m, _ = key(m, "p")
	first := heldDue(t, m)
	clk.at = clk.at.Add(400 * time.Millisecond)
	m, cmd := key(m, "p") // the first p runs before this one is held
	runAll(cmd)
	second := heldDue(t, m)
	n, cmd := m.Update(first)
	m = n.(Model)
	runAll(cmd)
	if svc.callCount("Pause") != 1 {
		t.Fatalf("the first p's tick ran the second p: Pause called %d time(s)", svc.callCount("Pause"))
	}
	n, cmd = m.Update(second)
	runAll(cmd)
	if svc.callCount("Pause") != 2 {
		t.Errorf("the second p runs on its own tick: Pause called %d time(s)", svc.callCount("Pause"))
	}
}

// TestEnterDoesNotConfirm: enter ends a typed line as often as it answers,
// so it leaves a confirmation open.
func TestEnterDoesNotConfirm(t *testing.T) {
	svc := newFakeService()
	m, clk := clockOn(populatedModel(svc))
	clk.step = 0
	m, _ = key(m, "c")
	clk.at = clk.at.Add(time.Second)
	m, cmd := key(m, "enter")
	runAll(cmd)
	if m.mode != modeConfirm || svc.callCount("Cancel") != 0 {
		t.Errorf("enter answered the confirmation: mode %v, Cancel %d", m.mode, svc.callCount("Cancel"))
	}
}

// settle runs a command and every command it batches, and hands a held
// key's due message back to the model, as the program does once its time
// has come; its tick takes typingGap of real time. Other results are
// dropped, as runAll drops them.
func settle(m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			m = settle(m, c)
		}
	case heldKeyDueMsg:
		n, more := m.Update(msg)
		m = settle(n.(Model), more)
	}
	return m
}

// pasteBehindFrames sends keys through Update the way the Windows console
// hands a paste over: each key is read 200 µs after the previous key's
// frame, which takes frame. clk must not move by itself (step 0).
func pasteBehindFrames(m Model, clk *fakeClock, keys []tea.KeyMsg, frame time.Duration) (Model, []tea.Cmd) {
	var cmds []tea.Cmd
	for _, k := range keys {
		n, cmd := m.Update(k)
		m = n.(Model)
		cmds = append(cmds, cmd)
		clk.at = clk.at.Add(frame)
		_ = m.View()
		clk.at = clk.at.Add(200 * time.Microsecond)
	}
	return m, cmds
}

// promptOpenOn opens the instruction prompt on a task with a decision
// waiting, and stops the clock a second later for the test to move.
func promptOpenOn(t *testing.T, svc *fakeService) (Model, *fakeClock) {
	t.Helper()
	m := populatedModel(svc)
	m.decisions = []*domain.Decision{{ID: "DEC-1", TaskID: "TASK-001", Status: domain.DecisionProposed}}
	m, clk := clockOn(m)
	m, _ = key(m, "i")
	if m.mode != modePrompt {
		t.Fatalf("setup: mode %v", m.mode)
	}
	clk.step = 0
	clk.at = clk.at.Add(time.Second)
	return m, clk
}

// TestPastesUnderEveryFrameTimeAreHeld: however long the frames take, a
// paste into the instruction prompt sends nothing and runs no command.
func TestPastesUnderEveryFrameTimeAreHeld(t *testing.T) {
	texts := []struct{ name, text string }{
		{"instruction then cancel", "run the tests\nok, carefully"},
		{"hotkeys on their own lines", "check the cache\nq\nc\na\nx\nthen quit"},
		{"yes and blank lines", "yes\n\ny"},
	}
	for _, frame := range []time.Duration{0, 20 * time.Millisecond, 80 * time.Millisecond} {
		for _, p := range texts {
			t.Run(frame.String()+"/"+p.name, func(t *testing.T) {
				svc := newFakeService()
				m, clk := promptOpenOn(t, svc)
				m, cmds := pasteBehindFrames(m, clk, pasteKeys(p.text), frame)
				for _, c := range cmds {
					runAll(c)
				}
				for _, call := range []string{"SendInstruction", "Cancel", "Approve", "Reject"} {
					if n := svc.callCount(call); n != 0 {
						t.Errorf("the paste called %s %d time(s)", call, n)
					}
				}
				if m.quitting || m.mode != modePrompt {
					t.Errorf("the paste left the prompt: mode %v, quitting %v, prompt %q", m.mode, m.quitting, m.prompt.input)
				}
			})
		}
	}
}

// TestAKeyTypedAfterAFrameIsNotABurst: a key read 100 ms after a key's frame
// ended was typed after it, not queued behind it, so enter sends.
func TestAKeyTypedAfterAFrameIsNotABurst(t *testing.T) {
	svc := newFakeService()
	m, clk := promptOpenOn(t, svc)
	m, _ = key(m, "hello")
	clk.at = clk.at.Add(80 * time.Millisecond)
	_ = m.View()
	clk.at = clk.at.Add(100 * time.Millisecond)
	m, cmd := key(m, "enter")
	if m.burst || m.mode != modeNormal || cmd == nil {
		t.Errorf("enter 100 ms after a frame: burst %v, mode %v", m.burst, m.mode)
	}
}

// TestAFrameForAnEventDoesNotStartABurst: a key typed just after the frame
// of an event is not a paste, since nothing was queued behind that frame.
func TestAFrameForAnEventDoesNotStartABurst(t *testing.T) {
	svc := newFakeService()
	m, clk := promptOpenOn(t, svc)
	m, _ = key(m, "hello")
	clk.at = clk.at.Add(time.Second)
	n, _ := m.Update(domainEventMsg(domain.Event{Type: domain.EvtToolCall, TaskID: "TASK-001", AgentID: "opus",
		Timestamp: clk.at, Summary: "opus Bash: go test ./..."}))
	m = n.(Model)
	clk.at = clk.at.Add(80 * time.Millisecond)
	_ = m.View()
	clk.at = clk.at.Add(time.Millisecond)
	m, cmd := key(m, "enter")
	if m.burst || m.mode != modeNormal || cmd == nil {
		t.Errorf("enter 1 ms after an event's frame: burst %v, mode %v", m.burst, m.mode)
	}
}

// TestAnEventInsideAPasteDoesNotEndIt: an event handled and drawn between
// two keys of a paste does not make the next key look typed.
func TestAnEventInsideAPasteDoesNotEndIt(t *testing.T) {
	svc := newFakeService()
	m, clk := promptOpenOn(t, svc)
	m, _ = pasteBehindFrames(m, clk, pasteKeys("ab"), 80*time.Millisecond)
	if !m.burst {
		t.Fatal("setup: the second key of the paste is a burst")
	}
	n, _ := m.Update(domainEventMsg(domain.Event{Type: domain.EvtToolCall, TaskID: "TASK-001", AgentID: "opus",
		Timestamp: clk.at, Summary: "opus Bash: go test ./..."}))
	m = n.(Model)
	clk.at = clk.at.Add(80 * time.Millisecond)
	_ = m.View()
	clk.at = clk.at.Add(200 * time.Microsecond)
	m, cmd := key(m, "enter")
	runAll(cmd)
	if !m.burst || m.mode != modePrompt || svc.callCount("SendInstruction") != 0 {
		t.Errorf("the enter after the event is still pasted: burst %v, mode %v", m.burst, m.mode)
	}
}

// TestABracketedPasteIsABurst: a bracketed paste arrives as one message, so
// no gap shows it; it is a burst itself, and an enter queued behind its
// frame types a space rather than sending the prompt.
func TestABracketedPasteIsABurst(t *testing.T) {
	svc := newFakeService()
	m, clk := promptOpenOn(t, svc)
	n, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("check the cache"), Paste: true})
	m = n.(Model)
	if !m.burst {
		t.Error("a bracketed paste is a burst")
	}
	clk.at = clk.at.Add(80 * time.Millisecond)
	_ = m.View()
	clk.at = clk.at.Add(200 * time.Microsecond)
	m, cmd := key(m, "enter")
	runAll(cmd)
	if m.mode != modePrompt || svc.callCount("SendInstruction") != 0 || m.prompt.input != "check the cache " {
		t.Errorf("the enter behind the paste sent the prompt: mode %v, prompt %q", m.mode, m.prompt.input)
	}
}

// TestAModelWithoutFramesHasNoFrameRule: a Model built without newModel has
// no frame clock. Keys and frames still work, and only the gap between keys,
// or a bracketed paste, makes a burst.
func TestAModelWithoutFramesHasNoFrameRule(t *testing.T) {
	m, clk := clockOn(Model{ctx: context.Background(), svc: newFakeService(), width: 100, height: 40})
	clk.step = 0
	for _, k := range []string{"j", "k"} {
		m, _ = key(m, k)
		clk.at = clk.at.Add(80 * time.Millisecond)
		_ = m.View()
		clk.at = clk.at.Add(200 * time.Microsecond)
	}
	if m.burst {
		t.Error("with no frame clock a key behind a frame is not a burst")
	}
	n, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("pasted"), Paste: true})
	if !n.(Model).burst {
		t.Error("a bracketed paste is a burst with no frame clock too")
	}
}

func TestAPasteLandingOnTheFormsTeamFieldsIsIgnored(t *testing.T) {
	svc := newFakeService()
	m := populatedModel(svc)
	m.mode = modeCreateForm
	m.form = createForm{title: "t", focus: fieldRecruit, recruit: map[int]int{}}
	m, clk := clockOn(m)
	m, _ = key(m, "j") // not part of a burst: handled as usual
	clk.step = time.Millisecond
	m, cmds := feed(m, pasteKeys("c2 c\n"))
	if len(cmds) != 0 || m.mode != modeCreateForm || svc.callCount("CheckModel") != 0 {
		t.Fatal("pasted keys on the team fields must change nothing")
	}
}
