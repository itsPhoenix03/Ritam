package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// The review's side of the TUI: the tool calls waiting for the human's
// approval, and the review mode in the settings tab.
//
// A call waiting for approval opens a prompt at the bottom once no key has
// come for openIdle. It shows the whole call, which j and k scroll and v
// shows over the whole screen: y allows it once its last line has been on
// screen, n refuses it, esc leaves it for later (A brings it back). Until
// it opens, and while it is put off, the header says that calls wait. y
// and n answer only a call that has been on screen for armDelay, and not
// from inside a paste or a typed sentence (the key gate, input.go). A call
// is refused anyway if nobody answers in time. The mode is set with
// :review auto|manual and shown at the top of the settings tab.

type reviewLoadedMsg struct {
	info ports.ReviewInfo
	err  error
}

type reviewChangedMsg struct {
	info ports.ReviewInfo
	err  error
}

type approvalsLoadedMsg struct{ list []ports.Approval }

// approvalRetryMsg asks to try again to open a prompt that was held back
// while keys were coming (R5).
type approvalRetryMsg struct{}

// answeredCall is a call this model has answered. The service can still
// list it for a moment: a list loaded before the answer took effect may
// arrive after it.
type answeredCall struct {
	id       string
	deadline time.Time
}

type approvalAnsweredMsg struct {
	approval ports.Approval
	allow    bool
	err      error
}

func loadReviewCmd(ctx context.Context, svc ports.Service) tea.Cmd {
	return func() tea.Msg {
		info, err := svc.Review(ctx)
		return reviewLoadedMsg{info: info, err: err}
	}
}

func setReviewModeCmd(ctx context.Context, svc ports.Service, mode string) tea.Cmd {
	return func() tea.Msg {
		info, err := svc.SetReviewMode(ctx, mode)
		return reviewChangedMsg{info: info, err: err}
	}
}

func loadApprovalsCmd(ctx context.Context, svc ports.Service) tea.Cmd {
	return func() tea.Msg { return approvalsLoadedMsg{list: svc.PendingApprovals(ctx)} }
}

func answerApprovalCmd(ctx context.Context, svc ports.Service, a ports.Approval, allow bool) tea.Cmd {
	return func() tea.Msg {
		err := svc.AnswerApproval(ctx, a.ID, allow, "")
		return approvalAnsweredMsg{approval: a, allow: allow, err: err}
	}
}

// reviewEvent reports whether an event changes the waiting approvals.
func reviewEvent(ev domain.Event) bool {
	switch ev.Type {
	case domain.EvtToolApproval:
		return true
	case domain.EvtToolCall, domain.EvtToolBlocked:
		return ev.Details["approval"] != ""
	}
	return false
}

// applyApprovals takes a loaded list of the waiting calls in. The calls
// this model has answered are left out, so a list loaded before an answer
// took effect does not put the answered call in front again. An answered
// call is forgotten once a loaded list no longer holds it, or once its
// deadline has passed.
func (m Model) applyApprovals(list []ports.Approval) Model {
	if len(m.answered) == 0 {
		return m.showApprovals(list)
	}
	now := m.clock()
	listed := make(map[string]bool, len(list))
	for _, a := range list {
		listed[a.ID] = true
	}
	// A new slice, never written in place: older copies of the model share
	// the old one. A call without a deadline is held back until the service
	// stops listing it, rather than shown again at once.
	var still []answeredCall
	hide := make(map[string]bool, len(m.answered))
	for _, c := range m.answered {
		if listed[c.id] && (c.deadline.IsZero() || now.Before(c.deadline)) {
			still = append(still, c)
			hide[c.id] = true
		}
	}
	m.answered = still
	shown := make([]ports.Approval, 0, len(list))
	for _, a := range list {
		if !hide[a.ID] {
			shown = append(shown, a)
		}
	}
	return m.showApprovals(shown)
}

// showApprovals shows list as the waiting calls. It opens the prompt from
// normal mode once the keyboard has been quiet for openIdle, and holds it
// back while keys are coming (R5); it arms the call in front whenever that
// call changes (R4); it closes the prompt when no call is left.
//
// The prompt opens by itself, on a background result, although such a
// result may not otherwise change the mode: a waiting call blocks its agent
// and is refused at its deadline, so the human must see it. R4 and R5 make
// that safe: the prompt does not open under keys being typed, and a key
// that comes before the human can have read the call answers nothing.
func (m Model) showApprovals(list []ports.Approval) Model {
	m.approvals = list
	m.approvalDeferred = false
	switch {
	case len(list) == 0:
		if m.mode == modeApproval {
			m.mode = modeNormal
			m.armSubject = ""
		}
		m.approvalsLater = false
	case m.mode == modeApproval:
		m = m.arm(approvalSubject(list[0]))
	case m.mode == modeNormal && !m.approvalsLater && m.keyboardQuiet():
		m.mode = modeApproval
		m.inputSelected = false
		m = m.arm(approvalSubject(list[0]))
	case m.mode == modeNormal && !m.approvalsLater:
		m.approvalDeferred = true
		m.setStatus("%d tool call(s) wait for your approval: the prompt opens when you stop typing; A opens it now", len(list))
	default:
		m.setStatus("%d tool call(s) wait for your approval: esc, then A", len(list))
	}
	return m
}

// keyboardQuiet reports whether no key has come for openIdle (R5). A clock
// that went backwards is not quiet.
func (m Model) keyboardQuiet() bool {
	return m.lastKeyAt.IsZero() || m.clock().Sub(m.lastKeyAt) >= openIdle
}

// retryApprovalsLater asks to try again in openIdle to open a prompt that
// was held back, unless a retry is already on its way.
func (m Model) retryApprovalsLater() (Model, tea.Cmd) {
	if !m.approvalDeferred || m.approvalRetrying {
		return m, nil
	}
	m.approvalRetrying = true
	return m, tea.Tick(openIdle, func(time.Time) tea.Msg { return approvalRetryMsg{} })
}

// approvalSubject names a waiting call as the question y and n answer, for
// arming (R4).
func approvalSubject(a ports.Approval) string { return "approval:" + a.ID }

// updateApproval handles a key while a call waits for approval.
func (m Model) updateApproval(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(m.approvals) == 0 {
		m.mode = modeNormal
		m.armSubject = ""
		return m, nil
	}
	a := m.approvals[0]
	switch k := msg.String(); k {
	case "y", "Y", "n", "N":
		if why := m.answerRefused(a, k); why != "" {
			m.setStatus("ignored %s: %s", k, why)
			return m, nil
		}
		allow := k == "y" || k == "Y"
		m = m.tookAnswer(a)
		if allow {
			m.setStatus("allowing %s's %s...", a.Agent, a.Tool)
		} else {
			m.setStatus("refusing %s's %s...", a.Agent, a.Tool)
		}
		return m, answerApprovalCmd(m.ctx, m.svc, a, allow)
	case "j", "down":
		return m.scrollApproval(1, 0), nil
	case "k", "up":
		return m.scrollApproval(-1, 0), nil
	case "pgdown":
		return m.scrollApproval(0, 1), nil
	case "pgup":
		return m.scrollApproval(0, -1), nil
	case "v":
		pos := m.approvalPosFor(a)
		pos.full = !pos.full
		m.approvalAt = pos
		return m, nil
	case "esc":
		m.mode = modeNormal
		m.approvalsLater = true
		// A arms the prompt afresh: the human has looked away from it.
		m.armSubject = ""
		m.setStatus("%d tool call(s) wait for your approval; A brings them back (refused if unanswered in time)", len(m.approvals))
	}
	return m, nil
}

// answerRefused says why the key k (y or n) must not answer the call a in
// front, or returns "" when it may: a key that came with pasted text was
// not pressed for this call (R1), and neither was one that came before the
// call had been on screen for armDelay (R4), such as a second y meant for
// the call before it.
//
// y allows only what the human has seen whole: a call they have not had on
// screen to its end, one cut short or known only by its summary, or one on
// a terminal too small to show what is laid out can only be refused.
func (m Model) answerRefused(a ports.Approval, k string) string {
	switch {
	case m.burst:
		return "it came with pasted text; press it again"
	case !m.armed(approvalSubject(a)):
		return "the call had only just appeared; read it, then press " + strings.ToLower(k)
	case k == "n" || k == "N":
		return ""
	case a.Input == "":
		return "only a summary of this call is available; it can only be refused (n)"
	case a.InputCut:
		return "the call is too long to show whole and was cut; it can only be refused (n)"
	case m.width < minWidth || m.height < minHeight:
		return fmt.Sprintf("the terminal is smaller than %dx%d, so part of the call is cut off; "+
			"make it larger, or refuse (n)", minWidth, minHeight)
	case !m.seenWhole(a):
		return "scroll to the end of the call first (j, pgdn or v)"
	}
	return ""
}

// tookAnswer records that the call a in front was answered: it leaves the
// list, it stays out of lists loaded before the answer took effect, and
// the next call is armed afresh.
func (m Model) tookAnswer(a ports.Approval) Model {
	m.answered = append(slices.Clip(m.answered), answeredCall{id: a.ID, deadline: a.Deadline})
	m.approvals = m.approvals[1:]
	if len(m.approvals) == 0 {
		m.mode = modeNormal
		m.armSubject = ""
		return m
	}
	return m.arm(approvalSubject(m.approvals[0]))
}

// openApprovals brings the approval prompt back. The call in front is
// armed from now: the human may not have read it.
func (m Model) openApprovals() (Model, tea.Cmd) {
	m.approvalsLater = false
	if len(m.approvals) == 0 {
		m.setStatus("no tool call waits for your approval")
		return m, loadApprovalsCmd(m.ctx, m.svc)
	}
	m.mode = modeApproval
	m.inputSelected = false
	return m.arm(approvalSubject(m.approvals[0])), nil
}

// approvalsWaiting is the header row for calls that wait while the prompt
// is not open: put off with esc, or held back while keys were coming.
func (m Model) approvalsWaiting() (line, bool) {
	if len(m.approvals) == 0 || m.mode == modeApproval {
		return nil, false
	}
	l := line{st(fmt.Sprintf(" %d TOOL CALL(S) WAIT FOR YOU ", len(m.approvals)), badgeWarnStyle), txt("  ")}
	l = append(l, attentionKey("A", "approve or refuse")...)
	if left := time.Until(m.approvals[0].Deadline).Round(time.Second); left > 0 {
		l = append(l, st("refused in "+left.String(), dimStyle))
	}
	return l, true
}

// The approval prompt shows the whole call, as it will run: the human's
// consent covers what they saw, so nothing is collapsed, clipped or masked.
// The box at the bottom is a window onto the call's lines; j, k, pgdn and
// pgup scroll it, v fills the screen with it, and y allows the call only
// once its last line has been on screen.

// approvalPos is where the human is in the call in front of the approval
// prompt. It belongs to that call: another call in front starts at the top,
// unseen, in the strip.
type approvalPos struct {
	id     string
	scroll int  // the first line shown
	seen   bool // the last line has been on screen
	full   bool // the call fills the screen (v)
}

// approvalPosFor is where the human is in a, the call in front.
func (m Model) approvalPosFor(a ports.Approval) approvalPos {
	if m.approvalAt.id != a.ID {
		return approvalPos{id: a.ID}
	}
	return m.approvalAt
}

// approvalFull reports whether the call in front fills the screen (v).
func (m Model) approvalFull() bool {
	return m.mode == modeApproval && len(m.approvals) > 0 && m.approvalPosFor(m.approvals[0]).full
}

// approvalMemo keeps the rows of the call in front between frames. An input
// can be 256 KiB, and a frame lays the box out several times (the budget,
// the geometry, the box itself), so it is wrapped once.
type approvalMemo struct {
	key  approvalKey
	rows []line
}

// approvalKey is what a call's rows are built from.
type approvalKey struct {
	head, text string
	width      int
	ascii      bool
}

// approvalLines is what the approval box shows of the call in front, for a
// box inner columns wide: the call, a note when it can only be refused, and
// the reason row (its task, why it is asked, its place in the queue and
// when it is refused).
func (m Model) approvalLines(inner int) []line {
	if len(m.approvals) == 0 {
		return nil
	}
	a := m.approvals[0]
	width := maxInt(8, inner-2)
	out := slices.Clip(m.callRows(a, width))
	note := ""
	switch {
	case a.Input == "":
		note = "only a summary of this call is available: it can only be refused"
	case a.InputCut:
		note = "the call is too long to show whole and was cut here: it can only be refused"
	}
	if note != "" {
		for _, l := range wrapWords(note, width) {
			out = append(out, line{txt("  "), st(l, errorStyle)})
		}
	}
	var why []string
	if a.Task != "" {
		why = append(why, string(a.Task))
	}
	if len(a.Reasons) > 0 {
		why = append(why, strings.Join(a.Reasons, "; "))
	}
	if len(m.approvals) > 1 {
		why = append(why, fmt.Sprintf("1 of %d", len(m.approvals)))
	}
	if left := time.Until(a.Deadline).Round(time.Second); left > 0 {
		why = append(why, fmt.Sprintf("refused in %s if unanswered", left))
	}
	if len(why) > 0 {
		for _, l := range wrapWords(strings.Join(why, " "+dot()+" "), width) {
			out = append(out, line{txt("  "), st(l, dimStyle)})
		}
	}
	return out
}

// callRows is the call a laid out in rows width columns wide, through the
// memo when the model has one. A service that sends no input leaves only
// the summary to show.
func (m Model) callRows(a ports.Approval, width int) []line {
	text := a.Input
	if text == "" {
		text = a.Summary
	}
	key := approvalKey{head: fmt.Sprintf("%s asks to run %s: ", a.Agent, a.Tool), text: text, width: width, ascii: asciiOnly}
	memo := m.approvalMemo
	if memo != nil && memo.key == key {
		return memo.rows
	}
	rows := layCall(key.head, text, width)
	if memo != nil {
		memo.key, memo.rows = key, rows
	}
	return rows
}

// layCall lays out what a call runs: the head and the first line of text,
// then each further line on rows of its own. A line too long for its row
// goes on in the next, with an arrow in the gutter, so a wrapped line never
// passes for a line of its own: in a shell, a line break starts a new
// command. Spaces are kept as they are, and characters that could hide
// something are shown as escapes (showControls).
func layCall(head, text string, width int) []line {
	g := gl()
	var out []line
	for i, src := range strings.Split(text, "\n") {
		if i == 0 {
			src = head + src
		}
		for j, row := range wrapKeepingSpaces(showControls(src), width) {
			gutter := txt("  ")
			switch {
			case j > 0:
				gutter = st(padWidth(g.arrow, 2), dimStyle)
			case i == 0:
				gutter = st(g.caret+" ", warnStyle)
			}
			out = append(out, line{gutter, st(row, warnStyle)})
		}
	}
	return out
}

// showControls returns s with every character that could hide or change
// what the screen shows replaced by a visible escape, dropping nothing: C0
// controls but the line break, DEL and C1 as \xNN, a byte that is not UTF-8
// as \xNN of the byte, and format characters (the zero-width ones and the
// bidirectional overrides), line and paragraph separators and spaces other
// than the plain space as \u{NNNN}. A terminal could act on a control, an
// override could reorder what follows it, and a lookalike space is no word
// break to a shell.
func showControls(s string) string {
	if utf8.ValidString(s) && !strings.ContainsFunc(s, hidesText) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case !hidesText(r):
			b.WriteString(s[i : i+size])
		case r <= 0x9f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			fmt.Fprintf(&b, `\u{%04x}`, r)
		}
		i += size
	}
	return b.String()
}

// hidesText reports whether r could hide or change what is shown (see
// showControls). The line break is not one: the box shows it as one.
func hidesText(r rune) bool {
	return r < 0x20 && r != '\n' || r >= 0x7f && r <= 0x9f || unicode.Is(unicode.Cf, r) ||
		unicode.In(r, unicode.Zl, unicode.Zp) || r != ' ' && unicode.Is(unicode.Zs, r)
}

// approvalLegend is the approval box's key legend for a box inner columns
// wide: inlaid in the top border when it fits there, otherwise rows pinned
// at the bottom of the box, so that it is never cut. scrolls adds the
// scroll keys, for a call longer than its window.
func approvalLegend(inner int, scrolls bool) (border string, rows []line) {
	hints := []string{"y allow", "n refuse", "v read all", "esc later"}
	if scrolls {
		hints = append(hints, "j/k scroll")
	}
	// The top border holds a corner, a dash, the legend between spaces, a
	// dash and a corner (borderRow).
	if legend := keyLegend(hints...); textWidth(legend)+4 <= inner {
		return legend, nil
	}
	for _, r := range packHints(hints, maxInt(8, inner-2)) {
		rows = append(rows, line{txt("  "), st(r, dimStyle)})
	}
	return "", rows
}

// packHints lays key hints out on rows at most width columns wide, never
// breaking one.
func packHints(hints []string, width int) []string {
	var rows []string
	row := ""
	for _, h := range hints {
		switch next := row + " " + dot() + " " + h; {
		case row == "":
			row = h
		case textWidth(next) <= width:
			row = next
		default:
			rows = append(rows, row)
			row = h
		}
	}
	return append(rows, row)
}

// approvalFrame is the approval box laid out on the screen: the call's
// lines, the window of them shown, and the legend.
type approvalFrame struct {
	lines  []line
	window int // how many lines show at once
	scroll int // the first line shown
	border string
	legend []line
}

// end reports whether the window shows the call's last line.
func (f approvalFrame) end() bool { return f.scroll+f.window >= len(f.lines) }

// layoutApproval lays the approval box out in height rows of width columns.
func (m Model) layoutApproval(width, height int) approvalFrame {
	inner := width - 2
	f := approvalFrame{lines: m.approvalLines(inner)}
	f.border, f.legend = approvalLegend(inner, false)
	if len(f.lines) > height-2-len(f.legend) {
		f.border, f.legend = approvalLegend(inner, true)
	}
	f.window = maxInt(1, height-2-len(f.legend))
	if len(m.approvals) > 0 {
		f.scroll = clampInt(m.approvalPosFor(m.approvals[0]).scroll, 0, maxInt(0, len(f.lines)-f.window))
	}
	return f
}

// approvalBox is the approval box's size on this screen: the strip's share
// of the rows, or every row but the header's when the call fills the
// screen.
func (m Model) approvalBox() (width, height int) {
	width, height = m.screenSize()
	if m.approvalFull() {
		return width, height - 1
	}
	_, _, promptH, _ := m.chromeBudget(height)
	return width, promptH
}

// approvalRows draws the approval box: the window onto the call, a mark on
// its last row when lines are hidden below, and the legend.
func (m Model) approvalRows(width, height int) []string {
	f := m.layoutApproval(width, height)
	last := minInt(len(f.lines), f.scroll+f.window)
	body := slices.Clone(f.lines[f.scroll:last])
	if more := len(f.lines) - last; more > 0 && len(body) > 0 {
		tag := fmt.Sprintf(" %s %d more", gl().down, more)
		room := maxInt(0, width-2-textWidth(tag))
		body[len(body)-1] = line{raw(body[len(body)-1].render(room), room), st(tag, dimStyle)}
	}
	for len(body) < f.window {
		body = append(body, blank())
	}
	accent := colorYellow
	return renderBox(boxSpec{active: true, accent: &accent, right: f.border}, append(body, f.legend...), width, height)
}

// scrollApproval moves the window onto the call in front by lines and by
// pages, keeping it on the call, and notes when the last line has been on
// screen.
func (m Model) scrollApproval(lines, pages int) Model {
	a := m.approvals[0]
	pos := m.approvalPosFor(a)
	f := m.layoutApproval(m.approvalBox())
	f.scroll = clampInt(f.scroll+lines+pages*maxInt(1, f.window-1), 0, maxInt(0, len(f.lines)-f.window))
	pos.scroll, pos.seen = f.scroll, pos.seen || f.end()
	m.approvalAt = pos
	return m
}

// seenWhole reports whether the call a in front has had its last line on
// screen: the window shows it now, or the human scrolled to it.
func (m Model) seenWhole(a ports.Approval) bool {
	return m.approvalPosFor(a).seen || m.layoutApproval(m.approvalBox()).end()
}

// reviewLines is the REVIEW section at the top of the settings tab.
func (m Model) reviewLines(inner int) []line {
	var out []line
	para := func(text string, style lipgloss.Style) {
		for _, w := range wrapWords(text, maxInt(10, inner-2)) {
			out = append(out, line{txt("  "), st(w, style)})
		}
	}
	r := m.review
	where := ""
	if r.File != "" {
		where = " " + dot() + " saved to " + r.File
	}
	out = append(out, line{st("REVIEW", sectionHeaderStyle), st("  who approves the agents' tool calls"+where, dimStyle)})
	if !m.reviewLoaded {
		return append(out, line{st("  loading...", dimStyle)})
	}
	for _, mode := range []struct{ name, text string }{
		{"auto", "ritam's rules decide: harmful calls are refused, suspicious ones are asked about"},
		{"manual", "you approve every command as well"},
	} {
		row := line{txt("    "), st(fitWidth(mode.name, 9), emphStyle), st(mode.text, dimStyle)}
		if mode.name == r.Mode {
			row = row.join(st("  "+gl().done+" current", lipgloss.NewStyle().Foreground(colorGreen)))
		}
		out = append(out, row)
	}
	if r.Mode == "auto" && r.Warning != "" {
		para(r.Warning, warnStyle)
	}
	if !r.Active {
		para("The scripted agents call no tools, so the review is idle until real agents run.", dimStyle)
	}
	if r.HeldBack != "" {
		para("held back: "+r.HeldBack, warnStyle)
	}
	var yours []string
	for _, l := range []struct {
		verb string
		list []string
	}{{"deny", r.Deny}, {"ask", r.Ask}, {"protect", r.Protect}} {
		for _, p := range l.list {
			yours = append(yours, l.verb+" "+p)
		}
	}
	if len(yours) > 0 {
		para("your rules: "+strings.Join(yours, "  "+dot()+"  "), bodyStyle)
	}
	if len(r.Hooks) > 0 {
		para("your hooks: "+strings.Join(r.Hooks, ", "), bodyStyle)
	}
	switch r.CLIHooks {
	case "on", "native":
		what := "none found"
		if len(r.CLIHookNames) > 0 {
			what = strings.Join(r.CLIHookNames, ", ")
		}
		para("your Claude Code hooks (review.cliHooks: "+r.CLIHooks+"): "+what, bodyStyle)
		if r.CLIHooks == "native" {
			para("native: your pre-tool hooks run in the CLI, where one that answers allow, or rewrites the call, "+
				"gets it past ritam's review", warnStyle)
		}
	}
	if r.CLIHooksErr != "" {
		para("your Claude Code hooks could not be read, so they stay out: "+r.CLIHooksErr, warnStyle)
	}
	if len(r.HeldHooks) > 0 {
		para("this project's hooks, not run until you approve them on this machine (:hooks approve <name>); they "+
			"run outside any sandbox, as you, so read the script first: "+strings.Join(r.HeldHooks, ", "), warnStyle)
	}
	if len(r.HeldVerify) > 0 {
		para("this project's verification commands, not run until you approve them on this machine "+
			"(:verify approve <name>); an approval pins the command line, and the code it runs is the project's, "+
			"which runs in the sandbox: "+strings.Join(r.HeldVerify, "; "), warnStyle)
	}
	out = append(out, line{st(fmt.Sprintf("  :review auto | :review manual "+dot()+" a call waits %s for your answer", r.AskTimeout), dimStyle)})
	return append(out, blank())
}

// reviewCommand runs :review [auto|manual].
func (m Model) reviewCommand(rest string) (Model, tea.Cmd) {
	mode := strings.ToLower(strings.TrimSpace(rest))
	if mode == "" {
		m.center, m.activePane, m.zoom = tabSettings, paneConversation, false
		if m.reviewLoaded {
			m.setStatus("review mode %s (:review auto|manual changes it)", m.review.Mode)
		}
		return m, loadReviewCmd(m.ctx, m.svc)
	}
	if mode != "auto" && mode != "manual" {
		m.setStatus("review mode %q: use auto or manual", mode)
		return m, nil
	}
	m.setStatus("switching the review to %s...", mode)
	return m, setReviewModeCmd(m.ctx, m.svc, mode)
}

// hooksCommand runs :hooks [approve <name>].
func (m Model) hooksCommand(rest string) (Model, tea.Cmd) {
	verb, name, _ := strings.Cut(strings.TrimSpace(rest), " ")
	name = strings.TrimSpace(name)
	switch {
	case verb == "" || verb == "list":
		m.center, m.activePane, m.zoom = tabSettings, paneConversation, false
		return m, loadReviewCmd(m.ctx, m.svc)
	case verb == "approve" && name != "":
		m.setStatus("approving the hook %s...", name)
		return m, approveHookCmd(m.ctx, m.svc, name)
	}
	m.setStatus("usage: :hooks approve <name> (the settings tab lists this project's held hooks)")
	return m, nil
}

func approveHookCmd(ctx context.Context, svc ports.Service, name string) tea.Cmd {
	return func() tea.Msg {
		info, err := svc.ApproveHook(ctx, name)
		return reviewChangedMsg{info: info, err: err}
	}
}

// verifyApprovedMsg is the outcome of :verify approve.
type verifyApprovedMsg struct {
	name string
	info ports.ReviewInfo
	err  error
}

// verifyCommand runs :verify approve <name>.
func (m Model) verifyCommand(rest string) (Model, tea.Cmd) {
	verb, name, _ := strings.Cut(strings.TrimSpace(rest), " ")
	name = strings.TrimSpace(name)
	switch {
	case verb == "" || verb == "list":
		m.center, m.activePane, m.zoom = tabSettings, paneConversation, false
		return m, loadReviewCmd(m.ctx, m.svc)
	case verb == "approve" && name != "":
		m.setStatus("approving the verification command %s...", name)
		return m, approveVerifyCmd(m.ctx, m.svc, name)
	}
	m.setStatus("usage: :verify approve <name> (the settings tab lists this project's held verification commands)")
	return m, nil
}

func approveVerifyCmd(ctx context.Context, svc ports.Service, name string) tea.Cmd {
	return func() tea.Msg {
		info, err := svc.ApproveVerify(ctx, name)
		return verifyApprovedMsg{name: name, info: info, err: err}
	}
}
