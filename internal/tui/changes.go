package tui

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Change sets, the commands: :changes lists the task's, :diff shows one as
// its patch, and :revert undoes one, after asking. The list and the patch
// are shown as a page in place of the help: the whole body, scrolled by
// the scroll keys, closed by any other key.

// textPage is a text shown in place of the help (Model.page).
type textPage struct {
	title string
	lines []line
}

var (
	diffAddStyle = lipgloss.NewStyle().Foreground(colorGreen)
	diffDelStyle = lipgloss.NewStyle().Foreground(colorRed)
)

type changesMsg struct {
	task domain.TaskID
	sets []*domain.ChangeSet
	err  error
}

type diffMsg struct {
	id         domain.ChangeSetID
	text, path string
	err        error
}

type revertMsg struct {
	id     domain.ChangeSetID
	report ports.RevertReport
	err    error
}

func listChangesCmd(ctx context.Context, svc ports.Service, id domain.TaskID) tea.Cmd {
	return func() tea.Msg {
		sets, err := svc.ListChanges(ctx, id)
		return changesMsg{task: id, sets: sets, err: err}
	}
}

func diffCmd(ctx context.Context, svc ports.Service, id domain.ChangeSetID) tea.Cmd {
	return func() tea.Msg {
		text, path, err := svc.ChangeDiff(ctx, id)
		return diffMsg{id: id, text: text, path: path, err: err}
	}
}

func revertCmd(ctx context.Context, svc ports.Service, id domain.ChangeSetID, force bool) tea.Cmd {
	return func() tea.Msg {
		r, err := svc.RevertChange(ctx, id, force)
		return revertMsg{id: id, report: r, err: err}
	}
}

// changeCommand runs the verbs changes, diff and revert.
func (m Model) changeCommand(verb, rest string) (Model, tea.Cmd) {
	switch verb {
	case "changes":
		t := m.currentTask()
		if t == nil {
			m.setStatus("no task selected")
			return m, nil
		}
		m.setStatus("listing the change sets of %s...", t.ID)
		return m, listChangesCmd(m.ctx, m.svc, t.ID)
	case "diff":
		id, ok := domain.ParseChangeSetID(rest)
		if !ok {
			m.setStatus("usage: diff <CS-7>")
			return m, nil
		}
		m.setStatus("making the patch of %s...", id)
		return m, diffCmd(m.ctx, m.svc, id)
	}
	args := strings.Fields(rest)
	force := len(args) == 2 && args[1] == "--force"
	id, ok := domain.ParseChangeSetID(strings.Join(args[:min(len(args), 1)], ""))
	if !ok || len(args) > 2 || len(args) == 2 && !force {
		m.setStatus("usage: revert <CS-7> [--force]")
		return m, nil
	}
	label := fmt.Sprintf("Revert %s? Its files go back to how they were before it; a file changed since is left as it is.", id)
	if force {
		label = fmt.Sprintf("Revert %s, overwriting the files changed since? What was changed in them since is lost.", id)
	}
	return m.askConfirm(confirmState{action: ActionRevertChange, change: id, force: force, label: label}), nil
}

// openPage shows lines in place of the help, from the top. A result that
// arrives while the human types elsewhere is not pushed over it.
func (m Model) openPage(title string, lines []line) Model {
	if m.mode != modeNormal && m.mode != modeHelp {
		m.setStatus("%s is ready: run the command again when you are done here", title)
		return m
	}
	m.page = &textPage{title: title, lines: lines}
	m.mode = modeHelp
	m.setScroll(paneConversation, 0)
	return m
}

func (m Model) showChanges(msg changesMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		m.setError(msg.err)
		return m, nil
	}
	lines := []line{{st("Change sets of "+string(msg.task), sectionHeaderStyle)},
		{st(":diff CS-n shows one as a patch, :revert CS-n undoes it", dimStyle)}, blank()}
	if len(msg.sets) == 0 {
		lines = append(lines, line{st("None yet: no writing turn of this task changed a file.", dimStyle)})
	}
	for _, cs := range msg.sets {
		who := string(cs.AgentID)
		if cs.External() {
			who = "(between turns)"
		}
		added, removed := cs.Lines()
		l := line{st(fitWidth(string(cs.ID), 8), emphStyle), st(fitWidth(who, 17), bodyStyle),
			st(fitWidth(string(cs.State), 11), bodyStyle), txt(fmt.Sprintf("%3d files  +%d −%d", len(cs.Files), added, removed))}
		if cs.Note != "" {
			l = append(l, st("  "+cs.Note, dimStyle))
		}
		lines = append(lines, l)
	}
	m.setStatus("%d change sets in %s", len(msg.sets), msg.task)
	return m.openPage("changes", lines), nil
}

func (m Model) showDiff(msg diffMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		m.setError(msg.err)
		return m, nil
	}
	lines := []line{{st("written to "+msg.path, dimStyle)}, blank()}
	for _, l := range strings.Split(strings.TrimSuffix(msg.text, "\n"), "\n") {
		l = strings.TrimSuffix(l, "\r")
		style := bodyStyle
		switch {
		case strings.HasPrefix(l, "--- "), strings.HasPrefix(l, "+++ "):
			style = labelStyle
		case strings.HasPrefix(l, "@@"):
			style = sectionHeaderStyle
		case strings.HasPrefix(l, "+"):
			style = diffAddStyle
		case strings.HasPrefix(l, "-"):
			style = diffDelStyle
		case strings.HasPrefix(l, "#"), strings.HasPrefix(l, `\`):
			style = dimStyle
		}
		lines = append(lines, line{st(l, style)})
	}
	m.setStatus("the patch of %s", msg.id)
	return m.openPage("diff "+string(msg.id), lines), nil
}

func (m Model) showReverted(msg revertMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		m.setError(msg.err)
		return m, nil
	}
	r := msg.report
	var skipped []string
	for _, p := range r.Skipped {
		skipped = append(skipped, fmt.Sprintf("%s (%s)", p, r.Reason[p]))
	}
	switch {
	case r.Reverted() == 0:
		m.setStatus("nothing of %s was reverted: %s", msg.id, strings.Join(skipped, ", "))
	case len(skipped) > 0:
		m.setStatus("reverted %s in part: %d restored, %d removed; left: %s", msg.id, len(r.Restored), len(r.Removed),
			strings.Join(skipped, ", "))
	default:
		m.setStatus("reverted %s: %d restored, %d removed", msg.id, len(r.Restored), len(r.Removed))
	}
	return m, nil
}
