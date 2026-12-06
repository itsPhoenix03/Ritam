package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// The review's side of the TUI: the tool calls waiting for the human's
// approval, and the review mode in the settings tab.
//
// A call waiting for approval opens a prompt at the bottom once no key has
// come for openIdle: y allows it, n refuses it, esc leaves it for later (A
// brings it back). Until it opens, and while it is put off, the header says
// that calls wait. y and n answer only a call that has been on screen for
// armDelay, and not from inside a paste or a typed sentence (the key gate,
// input.go). A call is refused anyway if nobody answers in time. The mode
// is set with :review auto|manual and shown at the top of the settings tab.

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
func (m Model) answerRefused(a ports.Approval, k string) string {
	switch {
	case m.burst:
		return "it came with pasted text; press it again"
	case !m.armed(approvalSubject(a)):
		return "the call had only just appeared; read it, then press " + strings.ToLower(k)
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

// approvalLines is the bottom strip while a call waits.
func (m Model) approvalLines(inner int) []line {
	if len(m.approvals) == 0 {
		return nil
	}
	a := m.approvals[0]
	g := gl()
	what := a.Tool
	if a.Summary != "" {
		what += ": " + a.Summary
	}
	head := fmt.Sprintf("%s asks to run %s", a.Agent, what)
	if len(m.approvals) > 1 {
		head += fmt.Sprintf("  (1 of %d)", len(m.approvals))
	}
	var out []line
	for i, l := range wrapWords(head, maxInt(8, inner-2)) {
		p := txt("  ")
		if i == 0 {
			p = st(g.caret+" ", warnStyle)
		}
		out = append(out, line{p, st(l, warnStyle)})
	}
	why := strings.Join(a.Reasons, "; ")
	if left := time.Until(a.Deadline).Round(time.Second); left > 0 {
		why += fmt.Sprintf(" "+dot()+" refused in %s if unanswered", left)
	}
	if a.Task != "" {
		why = string(a.Task) + " " + dot() + " " + why
	}
	for _, l := range wrapWords(why, maxInt(8, inner-2)) {
		out = append(out, line{txt("  "), st(l, dimStyle)})
	}
	return out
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
