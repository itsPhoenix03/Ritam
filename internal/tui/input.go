package tui

import (
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"ritam/internal/domain"
)

// Text fields: the instruction prompt, the ":" command line and the new-task
// form.
//
// What the human types is shown in full, wrapped over as many rows as it
// needs (up to a cap, past which it scrolls with the end in view), rather
// than clipped to one line: an instruction is often a paragraph, and you
// should be able to read all of it before sending it. Editing is append-only
// at the end, plus three whole-field keys so a long text never needs a
// hundred backspaces:
//
//	ctrl+a  select all: typing replaces it, backspace clears it
//	ctrl+u  clear the field
//	ctrl+w  delete the last word

// The paste defence.
//
// Where the terminal supports bracketed paste, a paste arrives as one key
// message and is typed as text. The native Windows console does not: it
// delivers a paste as one key event per character, each newline an Enter, so
// a multi-line paste into the instruction prompt used to send its first line
// and run the rest as hotkeys (q quits, c cancels). These rules stop that:
//
//   - keys arriving closer together than burstGap are a paste, not typing:
//     in a text field Enter and Tab type a space instead of submitting or
//     moving on, and destructive commands are ignored;
//   - so is a key read less than burstGap after a frame that followed a key
//     or a paste: it had been queued behind that frame, however long the
//     frame took (queuedBehindFrame);
//   - for textGuard after a text mode is left, the destructive single-key
//     commands (quit, cancel, approve, reject) are ignored, in case the text
//     ended early and what follows was meant as text.
//
// They are R1 and R2 of the key gate, below, which adds typing runs and
// arming.
const (
	// burstGap is far below the gap between two keys typed by hand (tens of
	// milliseconds at the fastest) and well above the gap between the key
	// events of one paste, which are handled back to back. While frames are
	// fast, the gap between two pasted keys stays under it; while they are
	// slow, every pasted key waits a whole frame, and the frame rule
	// (queuedBehindFrame) catches what the gap no longer shows.
	burstGap = 15 * time.Millisecond
	// textGuard is about the time it takes to notice a prompt has closed.
	textGuard = 150 * time.Millisecond
	// typingGap: the letters of a sentence typed by hand come 50 to 250 ms
	// apart. Reading a question and answering it takes longer than that.
	typingGap = 300 * time.Millisecond
	// typingHold: a run outlasts the pause between two words, so the next
	// word does not count as a fresh start.
	typingHold = 800 * time.Millisecond
	// armDelay is about the time it takes to notice a new question and read
	// its first line.
	armDelay = 600 * time.Millisecond
	// openIdle: the approval prompt does not open under keys being typed.
	openIdle = time.Second
)

// The key gate. Every key is classified before it is handled, by these
// rules:
//
//   - R1, a burst: a bracketed paste, a key less than burstGap after the
//     previous one, or a key read less than burstGap after a frame that
//     followed a key or a burst, is part of a paste (above).
//   - R2: for textGuard after a text field closes, quit, cancel, approve and
//     reject are ignored (guarded).
//   - R3, a typing run: two typed keys less than typingGap apart start a
//     run, each typed key holds it open for typingHold, and esc ends it.
//     During a run, normal mode drops every key but esc, and the approval
//     prompt and confirmations drop their answers. Someone typing a
//     sentence outside a text field meant it for a text field: its letters
//     are not commands, and a y or n inside it is not an answer.
//   - R3b: a question that a key opened (a confirmation, or the note prompt
//     of approve or reject) closes when a printable key follows that key at
//     typing speed, and a typing run starts: the first key began a word.
//   - R3c: p, r and R, which call the service with nothing asked first, act
//     typingGap after their key; a printable key or esc in that time
//     cancels them, and they run only for the task and mode they were
//     pressed in.
//   - R4, arming: y and n answer a call, and y a confirmation, only once it
//     has been on screen for armDelay, counted again whenever the call in
//     front changes, so a key meant for one call never answers the next.
//   - R5: a waiting call opens the approval prompt only after openIdle
//     without a key, so the prompt never opens under the human's fingers.
//
// A typed key is a printable character that is not bound to a harmless
// action. Keys in a text field never start or extend a run: typing there is
// what the field is for.

// frameClock records when the last frame finished and whether a key was
// handled just before it. A key read right after a slow frame waited
// behind it in the input channel.
type frameClock struct {
	done       time.Time
	lastWasKey bool
}

// stampFrame records that a frame has just finished.
func (m Model) stampFrame() {
	if m.frames != nil {
		m.frames.done = m.clock()
	}
}

// clock is the time the paste defence reads.
func (m Model) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// noteKey stamps the key about to be handled, decides whether it is part
// of a burst (R1), and tracks typing runs (R3).
func (m Model) noteKey(msg tea.KeyMsg) Model {
	now := m.clock()
	// A bracketed paste arrives as one message, so no gap shows it; it is
	// a burst itself, and the keys queued behind its frame join it.
	prev := m.burst
	m.burst = msg.Paste || within(m.lastKeyAt, now, burstGap) || m.queuedBehindFrame(now, prev)
	m.lastKeyAt, m.keyAt = now, now
	return m.noteTyping(msg)
}

// queuedBehindFrame reports whether a key read at now had been waiting while
// the last frame was drawn: it is read less than burstGap after that frame
// finished, and that frame followed a key, or a burst was already under way.
//
// The Windows console hands a paste over one key at a time, and each key
// waits in Bubble Tea's unbuffered channel while the previous key's Update
// and View run. A slow frame spaces the keys of a paste by the frame's
// length, far more than burstGap; only the end of the frame shows that they
// were queued. A frame that followed anything else (an event, a tick) proves
// nothing on its own: a key typed by hand often lands just after one.
func (m Model) queuedBehindFrame(now time.Time, inBurst bool) bool {
	f := m.frames
	return f != nil && (f.lastWasKey || inBurst) && within(f.done, now, burstGap)
}

// within reports whether now is less than d after t. A zero t, or a clock
// that went backwards, is never within.
func within(t, now time.Time, d time.Duration) bool {
	return !t.IsZero() && now.Sub(t) >= 0 && now.Sub(t) < d
}

// noteTyping tracks typing runs (R3): letters typed outside a text field
// less than typingGap apart are a sentence meant for a text field, not
// commands.
func (m Model) noteTyping(msg tea.KeyMsg) Model {
	switch {
	case m.mode.isText():
		return m
	case msg.Type == tea.KeyEsc:
		m.typingUntil = time.Time{}
		return m
	case msg.Type == tea.KeyEnter:
		// The end of a typed line is part of it, so it does not end the run.
		if m.typing() {
			m.typingUntil = m.keyAt.Add(typingHold)
		}
		return m
	case !typedKey(msg):
		return m
	}
	if m.typing() || within(m.lastTypedAt, m.keyAt, typingGap) {
		m.typingUntil = m.keyAt.Add(typingHold)
	}
	m.lastTypedAt = m.keyAt
	return m
}

// typing reports whether the key being handled falls inside a typing run.
// A clock that went backwards keeps the run going, which drops keys rather
// than letting them through.
func (m Model) typing() bool { return m.keyAt.Before(m.typingUntil) }

// printable reports whether a key is a printable character without Alt.
func printable(msg tea.KeyMsg) bool {
	return !msg.Alt && typedText(msg) != ""
}

// typedKey reports whether a key is a typed key: a printable character,
// without Alt, that is not bound to a harmless action.
func typedKey(msg tea.KeyMsg) bool {
	if !printable(msg) {
		return false
	}
	a, _, bound := lookupAction(msg.String())
	return !bound || !harmless(a)
}

// asksByKey reports whether the mode is a question that a single key opens:
// a confirmation, or the note prompt of approve or reject.
func (m Model) asksByKey() bool {
	return m.mode == modeConfirm ||
		m.mode == modePrompt && (m.prompt.action == ActionApprove || m.prompt.action == ActionReject)
}

// closesAsTyping reports whether msg closes the question that the key before
// it opened (R3b). A printable key at typing speed means that the first key
// began a word. A burst is left to R1, which refuses it and keeps the
// question open. Any printable key counts, the harmless ones too: in "check"
// the h closes the question that c opened.
func (m Model) closesAsTyping(msg tea.KeyMsg) bool {
	return m.asksByKey() && printable(msg) && !m.burst && within(m.openedByKey, m.keyAt, typingGap)
}

// typedOver starts a typing run at the key being handled, and says that
// what the key before it began was not done (R3b, R3c).
func (m Model) typedOver() Model {
	m.lastTypedAt, m.typingUntil = m.keyAt, m.keyAt.Add(typingHold)
	m.setStatus("not done: that looked like typing; pause, then press the key again")
	return m
}

// heldKey is a single-key action held back for typingGap (R3c), so that the
// first letter of a sentence typed outside a text field does not run.
type heldKey struct {
	action Action
	arg    int
	task   domain.TaskID // the action is for this task only
	at     time.Time
}

// heldKeyDueMsg runs the held action, unless a later key cancelled it.
type heldKeyDueMsg struct{ at time.Time }

// holdsBack reports whether R3c holds a: these actions call the service at
// once and ask nothing first.
func holdsBack(a Action) bool {
	return a == ActionPauseTask || a == ActionResumeTask || a == ActionRetryTask
}

// holdKey holds the action of the key being handled back for typingGap.
func (m Model) holdKey(a Action, arg int) (Model, tea.Cmd) {
	at := m.keyAt // the tick must not read the model
	m.held = heldKey{action: a, arg: arg, task: m.currentTaskID, at: at}
	return m, tea.Tick(typingGap, func(time.Time) tea.Msg { return heldKeyDueMsg{at: at} })
}

// runHeld runs the held action now, unless the screen changed since its
// key: the action was meant for that task, in normal mode.
func (m Model) runHeld() (tea.Model, tea.Cmd) {
	h := m.held
	m.held = heldKey{}
	if m.mode != modeNormal || m.currentTaskID != h.task {
		m.setStatus("not done: the screen changed before it ran")
		return m, nil
	}
	return m.dispatch(h.action, h.arg)
}

// harmless reports whether an action only changes what is shown. People
// hold these keys down, so they neither start nor extend a typing run.
func harmless(a Action) bool {
	switch a {
	case ActionCursorUp, ActionCursorDown,
		ActionNextPane, ActionPrevPane, ActionNextTab, ActionPrevTab,
		ActionNextTask, ActionPrevTask, ActionFocusAgent,
		ActionToggleFollow, ActionToggleThinking, ActionToggleHelpBar, ActionToggleInspector,
		ActionInspectDecisions, ActionInspectEvents, ActionHelp:
		return true
	}
	return isScrollAction(a)
}

// dropTyped ignores a key that came inside a typing run, and says so.
func (m Model) dropTyped(msg tea.KeyMsg) Model {
	m.setStatus("ignored %s: that looked like typing; pause, then press it again", msg.String())
	return m
}

// arm starts the arming delay for the question y and n would now answer.
// Arming the same question again keeps the first time, so a reload does
// not restart the delay.
func (m Model) arm(subject string) Model {
	if subject != m.armSubject {
		m.armSubject, m.armedAt = subject, m.clock()
	}
	return m
}

// armed reports whether subject had been on screen for armDelay when the
// key being handled arrived. A clock that went backwards arms nothing.
func (m Model) armed(subject string) bool {
	return subject == m.armSubject && m.keyAt.Sub(m.armedAt) >= armDelay
}

// guarded reports whether a destructive single-key command arriving now must
// be ignored: it came within a paste, or just after a text field closed.
func (m Model) guarded() bool {
	if m.burst {
		return true
	}
	return !m.leftTextAt.IsZero() && m.keyAt.Sub(m.leftTextAt) < textGuard
}

// isDestructive reports whether an action ends or decides something that
// cannot be taken back with a key.
func isDestructive(a Action) bool {
	switch a {
	case ActionQuit, ActionCancelTask, ActionApprove, ActionReject:
		return true
	}
	return false
}

// pastedBreak reports whether a key that would submit or leave a text field
// (Enter, Tab) is part of a paste, and so is text: a line break or a tab in
// what was pasted.
func (m Model) pastedBreak(msg tea.KeyMsg) bool {
	if !m.burst {
		return false
	}
	switch msg.String() {
	case "enter", "tab", "shift+tab", "ctrl+j":
		return true
	}
	return false
}

// keyLegend joins key hints with the separator dot (ASCII under RITAM_ASCII).
func keyLegend(hints ...string) string {
	return strings.Join(hints, " "+dot()+" ")
}

// inputHelp is the key legend shown beside a text field.
func inputHelp() string {
	return keyLegend("ctrl+a select all", "ctrl+u clear", "ctrl+w word")
}

// editField applies one key press to a text field holding value. selected is
// whether the whole value is selected (ctrl+a). It returns the new value and
// selection, and whether the key was a text-editing key at all; any other
// key leaves the value alone and clears the selection.
func editField(value string, selected bool, msg tea.KeyMsg) (string, bool, bool) {
	switch msg.String() {
	case "ctrl+a":
		return value, value != "", true
	case "ctrl+u":
		return "", false, true
	case "ctrl+w":
		if selected {
			return "", false, true
		}
		return deleteLastWord(value), false, true
	case "backspace", "delete":
		if selected {
			return "", false, true
		}
		return trimLastRune(value), false, true
	}
	if text := typedText(msg); text != "" {
		if selected {
			return text, false, true
		}
		return value + text, false, true
	}
	return value, false, false
}

// deleteLastWord removes the last word of s and the spaces after it.
func deleteLastWord(s string) string {
	r := []rune(s)
	i := len(r)
	for i > 0 && unicode.IsSpace(r[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(r[i-1]) {
		i--
	}
	return string(r[:i])
}

// wrapInput lays value out over rows of at most width columns, breaking at
// spaces where it can, with the caret at the end when focused. It returns at
// most maxRows rows -- the last ones, where the caret is -- and how many
// earlier rows were left out.
func wrapInput(value string, width, maxRows int, focused bool) ([]string, int) {
	if width < 2 {
		width = 2
	}
	caret := ""
	if focused {
		caret = gl().cursor
	}
	rows := wrapKeepingSpaces(value+caret, width)
	if maxRows > 0 && len(rows) > maxRows {
		hidden := len(rows) - maxRows
		return rows[hidden:], hidden
	}
	return rows, 0
}

// wrapKeepingSpaces wraps s at width, preferring to break after a space, and
// never drops or merges characters: what is shown is exactly what was typed.
// Widths are in columns, so a row of CJK text holds half as many characters.
func wrapKeepingSpaces(s string, width int) []string {
	if s == "" {
		return []string{""}
	}
	var rows []string
	for !fits(s, width) {
		head, _ := splitWidth(s, width)
		// Break after the last space in the second half of the row, if any.
		if i := strings.LastIndexByte(head, ' '); i >= 0 && textWidth(head[:i+1]) > width/2 {
			head = head[:i+1]
		}
		rows = append(rows, head)
		s = s[len(head):]
	}
	return append(rows, s)
}

// inputLines renders a text field: prefix on the first row, the wrapped value
// beside it, continuation rows indented to line up under the value. When the
// value needs more than maxRows, the first row says how many are hidden
// above and the rest show the end, where the caret is.
func inputLines(prefix line, value string, width, maxRows int, focused, selected bool) []line {
	indent := prefix.width()
	rows, hidden := wrapInput(value, width-indent, maxRows, focused)
	if hidden > 0 && maxRows > 1 {
		rows, hidden = wrapInput(value, width-indent, maxRows-1, focused)
	}
	sty := bodyStyle
	if selected {
		sty = reverseStyle
	}
	pad := line{txt(strings.Repeat(" ", indent))}
	out := make([]line, 0, len(rows)+1)
	if hidden > 0 {
		out = append(out, append(append(line{}, prefix...), st(gl().ellipsis+" "+itoa(hidden)+" earlier line(s)", dimStyle)))
		prefix = pad
	}
	for i, r := range rows {
		p := pad
		if i == 0 {
			p = prefix
		}
		out = append(out, append(append(line{}, p...), st(r, sty)))
	}
	return out
}

// inputBoxHeight is the bottom strip's height: the box around however many
// rows the text being typed needs.
func (m Model) inputBoxHeight() int {
	w, _ := m.screenSize()
	if m.mode == modeApproval {
		// All of the call: chromeBudget decides how much of it the screen holds.
		_, legend := approvalLegend(w-2, false)
		return len(m.approvalLines(w-2)) + len(legend) + 2
	}
	if m.mode != modeCommand && m.mode != modePrompt && m.mode != modeConfirm {
		return promptHeight
	}
	return maxInt(promptHeight, len(m.inputBodyLines(w-2))+2)
}

// maxInputRows caps how tall the bottom input strip may grow: a third of the
// screen, so the conversation stays in view while you write.
func (m Model) maxInputRows() int {
	_, h := m.screenSize()
	return maxInt(1, minInt(12, h/3))
}

// inputBodyLines is the bottom strip's content in prompt and command modes.
func (m Model) inputBodyLines(inner int) []line {
	g := gl()
	caret := st(g.caret+" ", lipgloss.NewStyle().Foreground(colorGreen))
	switch m.mode {
	case modeCommand:
		return inputLines(line{caret, st(":", sectionHeaderStyle)}, m.cmd.input, inner, m.maxInputRows(), true, m.inputSelected)
	case modePrompt:
		head := m.prompt.label
		if m.prompt.action == ActionSendInstruction && len(m.prompt.participants) > 0 {
			head = "to " + string(m.prompt.participants[m.prompt.targetIdx])
		}
		return inputLines(line{caret, st(head+" ", dimStyle)}, m.prompt.input, inner, m.maxInputRows(), true, m.inputSelected)
	case modeConfirm:
		var out []line
		for i, l := range wrapWords(m.confirm.label, maxInt(8, inner-2)) {
			p := txt("  ")
			if i == 0 {
				p = st(g.caret+" ", warnStyle)
			}
			out = append(out, line{p, st(l, warnStyle)})
		}
		return out
	}
	return nil
}
