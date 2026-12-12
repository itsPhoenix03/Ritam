package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
)

// Navigation: what j/k, the arrows, page up/down, enter and the mouse do.
//
// One rule everywhere: in a list (tasks, agents, the conversation, the
// decisions tab) the keys move the selection, and the inspector follows it;
// in text (the inspector, the activity and event logs, the help) they scroll.
// The mouse follows the same rule for whichever pane it is over, and a click
// on a tab switches to it.

// wheelStep is how many lines one notch of the wheel scrolls text.
const wheelStep = 3

// navigate moves by n steps in pane p, positive meaning up / earlier.
func (m Model) navigate(p pane, n int) (Model, tea.Cmd) {
	if m.isListPane(p) {
		switch p {
		case paneAgents:
			m = m.moveAgentCursor(-n)
			return m.inspectNow(inspectAgent), nil
		case paneTasks:
			mm, cmd := m.moveTaskSelection(-n)
			return mm.inspectNow(inspectTask), cmd
		}
		switch m.centerOrDefault() {
		case tabDecisions:
			return m.moveDecisionSelection(-n), nil
		case tabTeam:
			return m.moveModelSelection(-n), nil
		case tabSettings:
			return m.moveLevelSelection(-n), nil
		}
		return m.moveConvSelection(-n), nil
	}

	before := m.scrollOf(p)
	m = m.scrollPane(p, n)
	if m.scrollOf(p) == before {
		// A key that silently does nothing reads as a broken key. Say why.
		if p == paneConversation && !m.anchorTop(p) && n < 0 {
			m.setStatus("at the newest line")
		} else {
			m.setStatus("nothing more to scroll in %s", p)
		}
	}
	return m, nil
}

// inspectNow points the inspector at a subject, starting it from the top
// when what it shows changes.
func (m Model) inspectNow(s inspectSubject) Model {
	before := m.inspectKey()
	m.inspect = s
	if m.inspectKey() != before {
		m.setScroll(paneInspector, 0)
	}
	return m
}

// moveConvSelection moves the conversation selection by delta entries.
// Moving off the newest entry stops following; arriving back on it resumes.
func (m Model) moveConvSelection(delta int) Model {
	before := m.inspectKey()
	items := m.convItems()
	if len(items) == 0 {
		m.setStatus("no messages yet")
		return m
	}
	cur := m.convSelected(items)
	next := clampInt(cur+delta, 0, len(items)-1)
	if next == cur && delta != 0 {
		if delta > 0 {
			m.setStatus("at the newest message")
		} else {
			m.setStatus("at the first message")
		}
	}
	m.convSel = next
	m.follow = next == newestEntry(items)
	// Store the offset that keeps the selection on screen, so the window
	// stays put while the selection moves inside it.
	inner, rows := m.paneBox(paneConversation)
	_, owners := m.convView(inner)
	first, last := -1, -1
	for i, o := range owners {
		if o == next {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	m.setScroll(paneConversation, followSelection(m.scrollOf(paneConversation), first, last, rows, len(owners)))
	m.inspect = inspectMessage
	if m.inspectKey() != before {
		m.setScroll(paneInspector, 0)
	}
	return m
}

// moveDecisionSelection moves the decisions-tab selection.
func (m Model) moveDecisionSelection(delta int) Model {
	if len(m.decisions) == 0 {
		m.setStatus("no decisions yet")
		return m
	}
	m.decisionSel = clampInt(m.decisionSelected()+delta, 0, len(m.decisions)-1)
	m.inspect = inspectDecision
	m.setScroll(paneInspector, 0)
	return m
}

// moveTaskSelection moves the task-list selection and loads the task.
func (m Model) moveTaskSelection(delta int) (Model, tea.Cmd) {
	if len(m.tasks) == 0 {
		m.setStatus("no tasks")
		return m, nil
	}
	return m.selectTask(clampInt(m.currentTaskIndex()+delta, 0, len(m.tasks)-1))
}

// selectTask makes task idx current and loads its detail.
func (m Model) selectTask(idx int) (Model, tea.Cmd) {
	if idx < 0 || idx >= len(m.tasks) || m.tasks[idx].ID == m.currentTaskID {
		return m, nil
	}
	return m.selectTaskID(m.tasks[idx].ID)
}

// selectTaskID makes task id current and loads what is shown of it. Every
// change of the current task goes through here, so the roster and the
// conversation are always reloaded for the task they now describe.
func (m Model) selectTaskID(id domain.TaskID) (Model, tea.Cmd) {
	m.currentTaskID = id
	m.conversationScroll = 0
	m.follow = true
	m.convSel = 0
	m.decisionSel = 0
	m.paneScroll = nil
	m, detail := m.reloadDetail()
	return m, tea.Batch(detail, loadAgentsCmd(m.ctx, m.svc, m.currentTaskID))
}

// reloadDetail asks for the current task's messages, events and decisions,
// numbering the request so an older answer cannot overwrite a newer one.
// It loads at once: navigation and the results of the human's actions call
// it. Events that come while this load runs wait for it (reloadDetailSoon).
func (m Model) reloadDetail() (Model, tea.Cmd) {
	m.detailSeq++
	m.detailInFlight, m.detailBusy, m.detailStale = m.detailSeq, true, false
	return m, loadTaskDetailCmd(m.ctx, m.svc, m.currentTaskID, m.detailSeq)
}

// reloadGap is the least time between a task load that events asked for and
// the next one. A load reads the whole history over the store's only
// connection, so loads back to back would keep the orchestrator's writes
// waiting.
const reloadGap = 100 * time.Millisecond

// reloadDetailSoon is reloadDetail for events. While a load runs it only
// notes that one more is needed, so a burst of events costs two loads, not
// one per event.
func (m Model) reloadDetailSoon() (Model, tea.Cmd) {
	if m.detailBusy {
		m.detailStale = true
		return m, nil
	}
	return m.reloadDetail()
}

// detailDone runs for every taskDetailMsg, before it is applied. When the
// load that events waited for is back and more events came meanwhile, it
// schedules one more load, reloadGap later. Only the newest load ends the
// wait: one asked for earlier may have read the store before the events
// that came since.
func (m Model) detailDone(seq int) (Model, tea.Cmd) {
	if seq == 0 || seq != m.detailInFlight {
		return m, nil
	}
	m.detailInFlight = 0
	if !m.detailStale {
		m.detailBusy = false
		return m, nil
	}
	return m, tea.Tick(reloadGap, func(time.Time) tea.Msg { return detailDueMsg{} })
}

// moveAgentCursor moves the roster selection, clamped.
func (m Model) moveAgentCursor(delta int) Model {
	if n := len(m.rosterIdents()); n > 0 {
		m.agentCursor = clampInt(m.agentCursor+delta, 0, n-1)
	}
	return m
}

// open is enter: read the selected thing. From a list it moves focus to the
// inspector (or, on a narrow screen, to the inspector tab); on the decision
// box it shows the decision there.
func (m Model) open() Model {
	p := m.scrollTarget()
	switch p {
	case paneDecision:
		m = m.inspectNow(inspectDecision)
	case paneAgents:
		m = m.inspectNow(inspectAgent)
	case paneTasks:
		m = m.inspectNow(inspectTask)
	case paneInspector:
		m.zoom = !m.zoom
		return m
	}
	if m.layout() == layoutNarrow {
		m.center = tabInspector
		m.activePane = paneConversation
		return m
	}
	return m.focusPane(paneInspector)
}

// ---------------------------------------------------------------------------
// Mouse
// ---------------------------------------------------------------------------

// handleMouse routes a mouse event to the pane under the pointer.
func (m Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if m.mode != modeNormal && m.mode != modeHelp {
		return m, nil
	}
	if msg.Action != tea.MouseActionPress {
		return m, nil
	}
	p, row, ok := m.paneAt(msg.X, msg.Y)
	if !ok {
		return m, nil
	}
	tabBar := p == paneConversation && row == -2 && m.mode == modeNormal && !m.zoom
	if p == paneConversation {
		p = m.centerTarget()
	}

	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		step := wheelStep
		if m.isListPane(p) {
			step = 1
		}
		if msg.Button == tea.MouseButtonWheelDown {
			step = -step
		}
		return m.navigate(p, step)

	case tea.MouseButtonLeft:
		if m.mode == modeHelp {
			return m, nil
		}
		if tabBar {
			if t, ok := m.tabAt(msg.X); ok {
				m.center = t
				m.activePane = paneConversation
			}
			return m, nil
		}
		m = m.focusPane(p)
		if row < 0 {
			return m, nil
		}
		switch p {
		case paneAgents:
			if i := m.rosterRowOwner(row); i >= 0 {
				m.agentCursor = i
			}
			return m.inspectNow(inspectAgent), nil
		case paneTasks:
			idx := m.taskOffset(m.boxRows(paneTasks)) + row
			if idx < len(m.tasks) {
				mm, cmd := m.selectTask(idx)
				return mm.inspectNow(inspectTask), cmd
			}
		case paneDecision:
			return m.inspectNow(inspectDecision), nil
		case paneConversation:
			return m.clickCenter(row), nil
		}
	}
	return m, nil
}

// clickCenter selects the conversation entry or decision drawn at a row.
func (m Model) clickCenter(row int) Model {
	inner, rows := m.paneBox(paneConversation)
	switch m.centerOrDefault() {
	case tabConversation:
		items, owners := m.convView(inner)
		r := m.convOffset(items, owners, rows) + row
		if r < len(owners) && owners[r] >= 0 {
			return m.moveConvSelection(owners[r] - m.convSelected(items))
		}
	case tabSettings:
		all, owners := m.settingsLines(inner)
		first, last := -1, -1
		for i, o := range owners {
			if o == m.levelSel && o >= 0 {
				if first < 0 {
					first = i
				}
				last = i
			}
		}
		r := followSelection(m.scrollOf(paneConversation), first, last, rows, len(all)) + row
		if r < len(owners) && owners[r] >= 0 {
			m.levelSel = owners[r]
		}
		return m
	case tabTeam:
		all, owners := m.teamLines(inner)
		first, last := -1, -1
		sel := clampInt(m.modelSel, 0, maxInt(0, len(m.modelList())-1))
		for i, o := range owners {
			if o == sel && o >= 0 {
				if first < 0 {
					first = i
				}
				last = i
			}
		}
		r := followSelection(m.scrollOf(paneConversation), first, last, rows, len(all)) + row
		if r < len(owners) && owners[r] >= 0 {
			m.modelSel = owners[r]
		}
		return m
	case tabDecisions:
		_, owners := m.decisionListLines(inner)
		sel := m.decisionSelected()
		first, last := -1, -1
		for i, o := range owners {
			if o == sel && sel >= 0 {
				if first < 0 {
					first = i
				}
				last = i
			}
		}
		r := followSelection(m.scrollOf(paneConversation), first, last, rows, len(owners)) + row
		if r < len(owners) && owners[r] >= 0 {
			return m.moveDecisionSelection(owners[r] - sel)
		}
	}
	return m
}

// focusPane makes p the keyboard target; a pane shown as a centre tab is
// focused by focusing the centre.
func (m Model) focusPane(p pane) Model {
	if p != paneConversation && m.hostedInCenter(p) {
		m.activePane = paneConversation
		return m
	}
	for _, v := range m.visiblePanes() {
		if v == p {
			m.activePane = p
			return m
		}
	}
	return m
}

// boxRows is the number of interior rows pane p is drawn with.
func (m Model) boxRows(p pane) int {
	_, rows := m.paneBox(p)
	return rows
}

// rosterRowOwner maps a clicked row inside the roster to its agent, or -1.
func (m Model) rosterRowOwner(row int) int {
	inner, rows := m.paneBox(paneAgents)
	_, owners := m.agentRoster(inner)
	r := m.rosterOffset(owners, rows) + row
	if row >= 0 && r < len(owners) {
		return owners[r]
	}
	return -1
}
