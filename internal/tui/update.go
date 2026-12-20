package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Update satisfies tea.Model. It is intentionally thin: key handling in
// modeNormal funnels through dispatch(Action); the form/prompt modes have
// their own small, self-contained key handlers because they need to accept
// arbitrary text input rather than single-key actions.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	if m.frames != nil {
		// The next frame follows this message: the key gate needs to know
		// whether a key was handled just before it (frameClock).
		_, m.frames.lastWasKey = msg.(tea.KeyMsg)
	}
	mm, ok := next.(Model)
	if !ok || !(mm.needsModels() || mm.formNeedsModels()) {
		return next, cmd
	}
	// The team tab lists the models; fetch them the first time it shows.
	mm.modelsLoading = true
	return mm, tea.Batch(cmd, loadModelsCmd(mm.ctx, mm.svc))
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case modelsLoadedMsg:
		m.modelsLoading = false
		m.models, m.modelsErr = msg.models, msg.err
		if msg.models == nil && msg.err == nil {
			m.models = []ports.ModelInfo{}
		}
		return m, nil

	case modelCheckedMsg:
		return m.applyModelCheck(msg), nil

	case accessLoadedMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		return m.applyAccess(msg.info), nil

	case reviewLoadedMsg:
		if msg.err == nil {
			m.review, m.reviewLoaded = msg.info, true
		}
		return m, nil

	case verifyApprovedMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		m.review, m.reviewLoaded = msg.info, true
		m.setStatus("approved the verification command %s on this machine: its command line is pinned, and the code "+
			"it runs is the project's, which runs in the sandbox", msg.name)
		return m, nil

	case reviewChangedMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		m.review, m.reviewLoaded = msg.info, true
		if msg.info.Mode == "auto" {
			m.setStatus("review mode auto: %s", msg.info.Warning)
		} else {
			m.setStatus("review mode manual: every command now waits for your approval")
		}
		return m, nil

	case approvalsLoadedMsg:
		return m.applyApprovals(msg.list).retryApprovalsLater()

	case approvalRetryMsg:
		m.approvalRetrying = false
		return m.showApprovals(m.approvals).retryApprovalsLater()

	case approvalAnsweredMsg:
		if msg.err != nil {
			m.setError(msg.err)
		} else if msg.allow {
			m.setStatus("allowed %s's %s", msg.approval.Agent, msg.approval.Tool)
		} else {
			m.setStatus("refused %s's %s", msg.approval.Agent, msg.approval.Tool)
		}
		return m, loadApprovalsCmd(m.ctx, m.svc)

	case spendLoadedMsg:
		m.spendToday, m.spendErr = msg.spend, msg.err
		return m, nil

	case accessChangedMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		narrowed := accessNarrowed(m.access, msg.info)
		m = m.applyAccess(msg.info)
		m.levelSel = int(msg.info.Level)
		when := "applies from each agent's next turn"
		if narrowed {
			when = "a running turn may run no more commands, and each agent's next turn starts with this"
		}
		m.setStatus("access level %s, commands: %s: %s", msg.info.Level, listOrNone(msg.info.Commands), when)
		return m, nil

	case teamChangedMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		m.setStatus("%s", msg.status)
		// The builders the settings tab names may have changed too, and an
		// approval or a dismissal changes the held recruits.
		return m, tea.Batch(loadAgentsCmd(m.ctx, m.svc, m.currentTaskID), loadAccessCmd(m.ctx, m.svc),
			loadHeldRecruitsCmd(m.ctx, m.svc))

	case heldRecruitsMsg:
		m.heldRecruits = msg.held
		return m, nil

	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tea.KeyMsg:
		m = m.noteKey(msg)
		if !m.held.at.IsZero() {
			// A key's action is held back (R3c): what comes next decides it.
			switch {
			case msg.Type == tea.KeyEsc:
				m.held = heldKey{}
				m.setStatus("not done")
				return m, nil
			case printable(msg) && within(m.held.at, m.keyAt, typingGap):
				m.held = heldKey{}
				return m.typedOver(), nil
			case m.keyAt.Sub(m.held.at) >= typingGap:
				// This key waited behind a slow frame while the held action
				// fell due: run that first, so actions keep the order of
				// their keys.
				first, cmd := m.runHeld()
				next, more := first.(Model).handleKey(msg)
				return next, tea.Batch(cmd, more)
			}
		}
		return m.handleKey(msg)

	case heldKeyDueMsg:
		if m.held.at.IsZero() || !m.held.at.Equal(msg.at) {
			return m, nil // cancelled, or a later key is held now
		}
		return m.runHeld()

	case agentsLoadedMsg:
		if msg.taskID != m.currentTaskID {
			// Loaded for a task no longer shown: its states are not this
			// task's. Whatever changed the task has asked for its own.
			return m, nil
		}
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		m.agents = msg.agents
		m = m.trackLive(msg.agents)
		return m.startTickerIfNeeded()

	case tickMsg:
		if !m.wantsTicker() {
			// Nothing left to animate or to clock; let the ticker die rather
			// than rescheduling, per startTickerIfNeeded's contract.
			m.tickerActive = false
			return m, nil
		}
		m.spinnerFrame++
		// Rolling the throughput window here rather than only on new activity
		// is what makes a quiet minute actually decay to zero on screen
		// instead of freezing at the last busy sample.
		m.met.advance(time.Time(msg))
		return m, tickCmd(m.anyAgentWorking())

	case exportDoneMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		m.setStatus("%s", msg)
		return m, nil

	case tasksLoadedMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		m.tasks = msg.tasks
		var cmds []tea.Cmd
		// Only when nothing is selected: a list fetched just before a task was
		// created can arrive after it, without it, and must not move the human
		// off the task they were just shown.
		if m.currentTaskID == "" && len(m.tasks) > 0 {
			var sel tea.Cmd
			m, sel = m.selectTaskID(firstToShow(m.tasks))
			cmds = append(cmds, sel)
		}
		// A live task drives the header's elapsed clock even with every agent
		// momentarily idle, so the ticker is (re)armed here too.
		m, tick := m.startTickerIfNeeded()
		if tick != nil {
			cmds = append(cmds, tick)
		}
		return m, tea.Batch(cmds...)

	case taskDetailMsg:
		m, again := m.detailDone(msg.seq)
		return m.applyTaskDetail(msg), again

	case detailDueMsg:
		m.detailBusy = false
		if m.currentTaskID == "" {
			return m, nil
		}
		return m.reloadDetail()

	case taskCreatedMsg:
		return m.taskCreated(msg)

	case changesMsg:
		return m.showChanges(msg)
	case diffMsg:
		return m.showDiff(msg)
	case revertMsg:
		return m.showReverted(msg)

	case actionResultMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		m.setStatus("%s ok for %s", msg.action, msg.taskID)
		if msg.taskID != m.currentTaskID {
			return m, loadTasksCmd(m.ctx, m.svc)
		}
		m, detail := m.reloadDetail()
		return m, tea.Batch(loadTasksCmd(m.ctx, m.svc), detail)

	case eventBatchMsg:
		return m.applyBatch(msg)

	case domainEventMsg:
		next, asked, cmd := m.applyEvent(domain.Event(msg))
		next, load := next.startLoads(asked)
		return next, tea.Batch(cmd, load)
	}

	return m, nil
}

// loads names what events ask to read again. A batch of events is applied
// first and read after, so that it reads each thing once (startLoads).
type loads uint8

const (
	readTasks loads = 1 << iota
	readAgents
	readAccess
	readReview
	readApprovals
	readSpend
	readDetail
)

// applyEvent applies one event to the model and reports what it asks to
// read again. Live output starts the screen's clock itself (cmd).
func (m Model) applyEvent(ev domain.Event) (Model, loads, tea.Cmd) {
	// AgentActivity is the one event type that is never persisted (see
	// ports.AgentActivity's doc comment) and arrives roughly every
	// 80ms per active agent. It must not flow into the durable event
	// log, and it must not trigger a task-detail reload -- doing either
	// would mean hitting Service on every text fragment of every
	// streaming agent, for data that TaskEvents/TaskMessages do not
	// even contain.
	if ev.Type == domain.EvtAgentActivity {
		next, cmd := m.applyAgentActivity(ev)
		return next.(Model), 0, cmd
	}

	m.globalEvents = append(m.globalEvents, ev)
	if len(m.globalEvents) > maxGlobalEvents {
		m.globalEvents = m.globalEvents[len(m.globalEvents)-maxGlobalEvents:]
	}
	if failureEvent(ev) {
		m.met.recordError(eventTime(ev))
	}
	var asked loads
	if ev.TaskID == m.currentTaskID && m.currentTaskID != "" {
		asked |= readDetail
	}
	switch ev.Type {
	case domain.EvtTaskCreated, domain.EvtTaskStateChanged, domain.EvtTaskPaused,
		domain.EvtTaskResumed, domain.EvtTaskCancelled, domain.EvtTaskCompleted,
		domain.EvtTaskFailed, domain.EvtRunFailed, domain.EvtTaskReopened:
		asked |= readTasks
	case domain.EvtAgentRegistered, domain.EvtAgentStarted, domain.EvtAgentStopped,
		domain.EvtAgentStateChanged, domain.EvtAgentFailed:
		// The agent pane's state dot and the spinner both read
		// m.agents, so a lifecycle change needs a fresh copy.
		if ev.TaskID == "" || ev.TaskID == m.currentTaskID {
			asked |= readAgents
		}
	case domain.EvtAccessLevel:
		asked |= readAccess
	case domain.EvtReviewMode:
		asked |= readReview
		// A task's review policy or an agent's role on it changed: both are
		// kept with the task, which the roster and the inspector read.
		if ev.Details["change"] != "" {
			asked |= readTasks
		}
	case domain.EvtToolApproval, domain.EvtToolCall, domain.EvtToolBlocked:
		if reviewEvent(ev) {
			asked |= readApprovals
		}
	case domain.EvtAgentUsage, domain.EvtLimitReached:
		asked |= readSpend
	case domain.EvtRunQueued:
		m = m.markQueued(ev.TaskID, true)
		if ev.TaskID == m.currentTaskID {
			m.setStatus("%s is queued: it starts when a running task ends (p pauses it)", ev.TaskID)
		}
	case domain.EvtRunStarted, domain.EvtRunUnqueued:
		m = m.markQueued(ev.TaskID, false)
	case domain.EvtReviewGateBlocked:
		// A change no agent is left to review waits for the human, whatever
		// task is on screen: nothing else asks for it.
		if ev.Details["ask"] == "human" {
			m.setStatus("%s: %s", ev.TaskID, ev.Summary)
		}
	}
	return m, asked, nil
}

// startLoads starts each load asked for once. The current task is read
// through reloadDetailSoon: events that come while it is read cost one
// more read, not one each.
func (m Model) startLoads(asked loads) (Model, tea.Cmd) {
	var cmds []tea.Cmd
	if asked&readDetail != 0 {
		var detail tea.Cmd
		m, detail = m.reloadDetailSoon()
		cmds = append(cmds, detail)
	}
	if asked&readTasks != 0 {
		cmds = append(cmds, loadTasksCmd(m.ctx, m.svc))
	}
	if asked&readAgents != 0 {
		cmds = append(cmds, loadAgentsCmd(m.ctx, m.svc, m.currentTaskID))
	}
	if asked&readAccess != 0 {
		cmds = append(cmds, loadAccessCmd(m.ctx, m.svc))
	}
	if asked&readReview != 0 {
		cmds = append(cmds, loadReviewCmd(m.ctx, m.svc))
	}
	if asked&readApprovals != 0 {
		cmds = append(cmds, loadApprovalsCmd(m.ctx, m.svc))
	}
	if asked&readSpend != 0 {
		cmds = append(cmds, loadSpendCmd(m.ctx, m.svc))
	}
	return m, tea.Batch(cmds...)
}

// applyBatch applies the events the forwarder queued, in order, and starts
// each load they ask for once. A batch that lost stored events reads
// everything shown again, which brings them back from the store; the task
// at once, since a load already running may have read it before the lost
// events were stored.
func (m Model) applyBatch(b eventBatchMsg) (Model, tea.Cmd) {
	var asked loads
	var cmds []tea.Cmd
	for _, ev := range b.events {
		var more loads
		var cmd tea.Cmd
		m, more, cmd = m.applyEvent(ev)
		asked |= more
		cmds = append(cmds, cmd)
	}
	switch {
	case b.resync:
		m.setStatus("the screen fell behind and dropped %d events; reloaded", b.dropped+b.lost)
		asked = readTasks | readAgents | readAccess | readReview | readApprovals | readSpend
		if m.currentTaskID != "" {
			var detail tea.Cmd
			m, detail = m.reloadDetail()
			cmds = append(cmds, detail)
		}
	case b.dropped > 0:
		m.setStatus("%d lines of live output were dropped while the screen was busy", b.dropped)
	}
	m, load := m.startLoads(asked)
	return m, tea.Batch(append(cmds, load)...)
}

// applyTaskDetail takes a loaded task in: its messages, events, decisions
// and backlog.
func (m Model) applyTaskDetail(msg taskDetailMsg) Model {
	if msg.taskID != m.currentTaskID {
		// Stale response for a task we've since navigated away from.
		return m
	}
	if msg.seq != 0 {
		if msg.seq < m.detailShown {
			// Overtaken by a newer reload already on screen.
			return m
		}
		m.detailShown = msg.seq
	}
	if msg.err != nil {
		m.setError(msg.err)
		return m
	}
	_, wasPending := m.pendingDecision()
	m.messages = msg.messages
	m.events = msg.events
	m.decisions = msg.decisions
	m.backlog = msg.backlog
	// A decision that starts waiting on the human is put in front of
	// them: the run holds until they answer it.
	if _, pending := m.pendingDecision(); pending && !wasPending {
		m = m.inspectNow(inspectDecision)
	}
	return m
}

// handleKey handles a key that noteKey has stamped. A question that the key
// before it opened closes when this key looks like typing (R3b); otherwise
// the key goes to the active mode, and the gate notes whether it left a
// text field (R2) or opened a question (R3b).
func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.closesAsTyping(msg) {
		m.mode, m.confirm, m.prompt = modeNormal, confirmState{}, promptState{}
		m.inputSelected = false
		m.openedByKey, m.armSubject = time.Time{}, ""
		return m.typedOver(), nil
	}
	wasText, wasNormal := m.mode.isText(), m.mode == modeNormal
	next, cmd := m.updateKey(msg)
	mm, ok := next.(Model)
	if !ok {
		return next, cmd
	}
	if wasText && !mm.mode.isText() {
		mm.leftTextAt = mm.keyAt
	}
	// Only a key opens a question this way; one opened by dispatch or the
	// palette has no openedByKey.
	mm.openedByKey = time.Time{}
	if wasNormal && mm.asksByKey() {
		mm.openedByKey = mm.keyAt
	}
	return mm, cmd
}

// updateKey routes one key press to the active mode's handler.
func (m Model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch m.mode {
	case modeCreateForm:
		return m.updateCreateForm(msg)
	case modePrompt:
		return m.updatePrompt(msg)
	case modeCommand:
		return m.updateCommandLine(msg)
	case modeConfirm:
		if m.typing() {
			return m.dropTyped(msg), nil
		}
		return m.updateConfirm(msg)
	case modeApproval:
		if m.typing() {
			return m.dropTyped(msg), nil
		}
		return m.updateApproval(msg)
	case modeHelp:
		// The reference is longer than most terminals, so the scroll keys
		// keep working inside it; any other key closes it.
		if a, _, ok := lookupAction(msg.String()); ok && isScrollAction(a) {
			return m.dispatch(a, 0)
		}
		m.mode, m.page = modeNormal, nil
		return m, nil
	}
	if m.typing() {
		// A sentence typed outside a text field: its letters are not
		// commands. Esc has already ended the run (noteTyping), so it gets
		// here only outside one.
		return m.dropTyped(msg), nil
	}
	action, arg, ok := lookupAction(msg.String())
	if !ok {
		return m, nil
	}
	if isDestructive(action) && m.guarded() {
		m.setStatus("ignored %s: it came with pasted text or right after a text field closed; press it again", msg.String())
		return m, nil
	}
	if holdsBack(action) {
		// It acts a moment later, unless typing follows (R3c).
		return m.holdKey(action, arg)
	}
	return m.dispatch(action, arg)
}

// updateConfirm handles the answer to a confirmation: y does it, esc or n
// does not, and any other key leaves the question open. Enter does not
// confirm: it ends a line typed in the wrong place as often as it answers.
func (m Model) updateConfirm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "n", "N":
		m.mode = modeNormal
		m.armSubject = ""
		m.setStatus("not done")
		return m, nil
	case "y", "Y":
		if m.burst {
			// A confirmation answered by a paste is not an answer.
			m.setStatus("ignored %s: it came with pasted text; press y to confirm", msg.String())
			return m, nil
		}
		if !m.armed(confirmSubject(m.confirm)) {
			m.setStatus("ignored %s: the question had only just appeared; read it, then press y", msg.String())
			return m, nil
		}
		c := m.confirm
		m.mode = modeNormal
		m.confirm = confirmState{}
		m.armSubject = ""
		return m.confirmed(c)
	}
	return m, nil
}

// askConfirm opens a confirmation for an action, armed from now (R4): y
// answers it only once it has been on screen for armDelay.
func (m Model) askConfirm(c confirmState) Model {
	m.mode = modeConfirm
	m.confirm = c
	m.inputSelected = false
	return m.arm(confirmSubject(c))
}

// confirmSubject names a confirmation as the question y answers, for
// arming (R4).
func confirmSubject(c confirmState) string { return "confirm:" + c.label }

// confirmed carries out a confirmed action.
func (m Model) confirmed(c confirmState) (Model, tea.Cmd) {
	switch c.action {
	case ActionQuit:
		m.quitting = true
		return m, tea.Quit
	case ActionCancelTask:
		m.setStatus("cancelling %s...", c.taskID)
		return m, cancelCmd(m.ctx, m.svc, c.taskID, c.reason)
	case ActionRevertChange:
		m.setStatus("reverting %s...", c.change)
		return m, revertCmd(m.ctx, m.svc, c.change, c.force)
	}
	return m, nil
}

// runningTasks counts the tasks whose run quitting would stop.
func (m Model) runningTasks() int {
	n := 0
	for _, t := range m.tasks {
		if !t.State.IsTerminal() && t.State != domain.TaskPaused {
			n++
		}
	}
	return n
}

// requestQuit quits, first asking when tasks are running: quitting stops
// their agents mid-turn.
func (m Model) requestQuit() (Model, tea.Cmd) {
	if n := m.runningTasks(); n > 0 {
		return m.askConfirm(confirmState{action: ActionQuit, label: fmt.Sprintf(
			"Quit with %d task(s) running? Their agents are stopped mid-turn; resume the tasks (r) next time.", n)}), nil
	}
	m.quitting = true
	return m, tea.Quit
}

// retry brings the selected task back if it FAILED. FAILED used to be
// terminal, with nothing on screen to do about it.
func (m Model) retry() (Model, tea.Cmd) {
	t := m.currentTask()
	switch {
	case t == nil:
		m.setStatus("no task selected")
		return m, nil
	case t.State != domain.TaskFailed:
		m.setStatus("%s is %s: only a failed task can be retried", t.ID, t.State)
		return m, nil
	}
	m.setStatus("retrying %s...", t.ID)
	return m, retryCmd(m.ctx, m.svc, t.ID)
}

// requestCancel asks before cancelling the selected task: a cancelled task
// can never be resumed or reopened.
func (m Model) requestCancel(reason string) (Model, tea.Cmd) {
	t := m.currentTask()
	if t == nil {
		m.setStatus("no task selected")
		return m, nil
	}
	if t.State.IsTerminal() {
		m.setStatus("%s is already %s", t.ID, t.State)
		return m, nil
	}
	return m.askConfirm(confirmState{action: ActionCancelTask, taskID: t.ID, reason: reason, label: fmt.Sprintf(
		"Cancel %s? A cancelled task cannot be resumed or reopened (p pauses it instead).", t.ID)}), nil
}

// requestVerdict starts approving or rejecting the pending decision. Both
// mean something only while a decision waits on the human, so otherwise
// they do nothing and say why. With a note given (the ":" command) the
// verdict is sent; without one a prompt asks for it: optional for an
// approval, required for a rejection, which has to tell the authority what
// to change.
func (m Model) requestVerdict(a Action, note string, given bool) (Model, tea.Cmd) {
	t := m.currentTask()
	if t == nil {
		m.setStatus("no task selected")
		return m, nil
	}
	d, ok := m.pendingDecision()
	if !ok {
		m.setStatus("nothing to %s: no decision of %s waits on you", verbOf(a), t.ID)
		return m, nil
	}
	note = strings.TrimSpace(note)
	if given && (a == ActionApprove || note != "") {
		return m.sendVerdict(a, t.ID, note)
	}
	label := "approve " + string(d.ID) + ", optional note:"
	if a == ActionReject {
		label = "reject " + string(d.ID) + ", what must change (required):"
	}
	m.mode = modePrompt
	m.inputSelected = false
	m.prompt = promptState{action: a, label: label, taskID: t.ID}
	return m, nil
}

// sendVerdict sends an approval or a rejection.
func (m Model) sendVerdict(a Action, id domain.TaskID, note string) (Model, tea.Cmd) {
	if a == ActionReject {
		m.setStatus("rejecting %s...", id)
		return m, rejectCmd(m.ctx, m.svc, id, note)
	}
	m.setStatus("approving %s...", id)
	return m, approveCmd(m.ctx, m.svc, id, note)
}

func verbOf(a Action) string {
	if a == ActionReject {
		return "reject"
	}
	return "approve"
}

// firstToShow picks the task shown at start: the newest one still open,
// which is the one most likely being worked on, else the newest. The list
// is in creation order, so the oldest task used to be shown, often a
// finished one from days before.
func firstToShow(tasks []*domain.Task) domain.TaskID {
	for i := len(tasks) - 1; i >= 0; i-- {
		if !tasks[i].State.IsTerminal() {
			return tasks[i].ID
		}
	}
	return tasks[len(tasks)-1].ID
}

// beginCreate records a task creation about to be submitted, so its result
// can tell whether the human is still where the submit left them.
func (m Model) beginCreate() (Model, int) {
	m.createSeq++
	m.awaitCreate = m.createSeq
	m.createFrom = m.currentTaskID
	return m, m.createSeq
}

// taskCreated applies a creation's result.
//
// Like every result of a background command it may update data and the
// status line, but never the mode, the field being edited or the task on
// screen: it can land while the human is typing an instruction to another
// task, and taking the screen from them there turns the rest of their typing
// into hotkeys. The one exception is the submit path itself: the new task is
// shown when the human is still where the submit left them (normal mode, the
// same task on screen, no newer creation since), or when nothing is shown.
func (m Model) taskCreated(msg taskCreatedMsg) (Model, tea.Cmd) {
	awaited := msg.seq != 0 && msg.seq == m.awaitCreate
	onPath := m.mode == modeNormal && ((awaited && m.currentTaskID == m.createFrom) || m.currentTaskID == "")
	if awaited {
		m.awaitCreate = 0
	}
	if msg.err != nil {
		m.setError(msg.err)
		return m, nil
	}
	if msg.task == nil {
		return m, loadTasksCmd(m.ctx, m.svc)
	}
	known := false
	for _, t := range m.tasks {
		known = known || t.ID == msg.task.ID
	}
	if !known {
		// Shown at once rather than after the list reloads.
		m.tasks = append(append([]*domain.Task(nil), m.tasks...), msg.task)
	}
	if !onPath {
		m.setStatus("created and started %s ({ and } switch tasks)", msg.task.ID)
		return m, loadTasksCmd(m.ctx, m.svc)
	}
	m, sel := m.selectTaskID(msg.task.ID)
	m.setStatus("created and started %s", msg.task.ID)
	return m, tea.Batch(loadTasksCmd(m.ctx, m.svc), sel)
}

// applyAgentActivity folds one AgentActivity event into the target agent's
// buffer. Activity for an agent id the TUI does not know about is dropped
// rather than causing a lookup failure: adapters are allowed to race ahead
// of Agents() during startup/shutdown, and this stream is best-effort
// display only, never something the orchestrator depends on being seen.
func (m Model) applyAgentActivity(ev domain.Event) (tea.Model, tea.Cmd) {
	if _, ok := m.agentByID(ev.AgentID); !ok {
		return m, nil
	}
	kind := ports.ActivityKind(ev.Details["kind"])
	at := eventTime(ev)
	m.activityFor(ev.AgentID).appendTask(kind, ev.Summary, at, ev.TaskID)
	if kind == ports.ActivityTool {
		m.met.recordTool(at)
	}
	// A CLI that dies reports it as a status line, and no EvtAgentFailed need
	// follow, so failures seen only as activity would never reach the errors
	// series. (When both arrive the failure counts twice; undercounting a
	// failing run is the worse error.)
	if kind == ports.ActivityStatus && isFailureStatus(ev.Summary) {
		m.met.recordError(at)
	}
	return m.startTickerIfNeeded()
}

// isFailureStatus reports whether an activity status line reports a failure.
func isFailureStatus(s string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "failed:")
}

// eventTime returns an event's timestamp, substituting now for the zero value.
// Adapters are allowed to omit it, and an unstamped event sorted to the epoch
// would sit at the top of the merged stream forever.
func eventTime(ev domain.Event) time.Time {
	if ev.Timestamp.IsZero() {
		return time.Now()
	}
	return ev.Timestamp
}

// pageStep is how many lines page-up/page-down move.
const pageStep = 10

// paneContentLines is how many display lines a text pane holds, so
// scrolling stops at its last line instead of running into empty space.
func (m Model) paneContentLines(p pane) int {
	if m.mode == modeHelp {
		return len(m.helpLines())
	}
	inner, _ := m.paneBox(p)
	switch p {
	case paneInspector:
		_, lines := m.inspectorContent(inner)
		return len(lines)
	case paneAgent:
		if id, ok := m.focusedAgentID(); ok {
			if buf, ok := m.activity[id]; ok {
				return buf.countIn(m.scopeFor(id)) * 6
			}
		}
		return 0
	case paneConversation:
		switch m.centerOrDefault() {
		case tabActivity:
			return len(m.streamLines(m.mergedStream(), inner))
		case tabEvents:
			return len(m.eventLines(inner))
		}
	}
	return 0
}

// maxScroll is the largest useful offset for a text pane: for a
// top-anchored one, the offset that brings its last line to the bottom.
func (m Model) maxScroll(p pane) int {
	n := m.paneContentLines(p)
	if m.anchorTop(p) {
		_, rows := m.paneBox(p)
		n -= rows
	}
	return maxInt(0, n)
}

// scrollActive scrolls the pane the keys act on.
func (m Model) scrollActive(delta int) Model { return m.scrollPane(m.scrollTarget(), delta) }

// scrollPane moves text pane p by delta lines (positive = towards earlier
// content), clamped to its content.
func (m Model) scrollPane(p pane, delta int) Model {
	cur := m.scrollOf(p)
	top := m.anchorTop(p)
	if top {
		// Earlier content is a smaller offset in a top-anchored pane.
		delta = -delta
	}
	next := clampInt(cur+delta, 0, m.maxScroll(p))
	// Scrolling a log back means the reader wants to stay there; arriving
	// back at the newest line means they have caught up.
	if p == paneConversation && !top && m.mode == modeNormal {
		m.follow = next == 0
	}
	m.setScroll(p, next)
	return m
}

// dispatch is the single place normal-mode Actions turn into model changes
// and/or commands that call ports.Service. Every action the keymap can
// produce is handled here. arg carries keyBinding.Arg for the one action
// that needs it (ActionFocusAgent); every other action ignores it.
func (m Model) dispatch(a Action, arg int) (tea.Model, tea.Cmd) {
	switch a {
	case ActionQuit:
		return m.requestQuit()

	case ActionApprovals:
		return m.openApprovals()
	case ActionHelp:
		m.mode, m.page = modeHelp, nil
		return m, nil

	case ActionCreateTask:
		m.mode = modeCreateForm
		// The team starts empty: the human picks it under Recruit and ticks
		// the authority among the participants (formteam.go).
		m.form = createForm{recruit: map[int]int{}}
		return m, nil

	case ActionNextTask, ActionPrevTask:
		if len(m.tasks) == 0 {
			m.setStatus("no tasks")
			return m, nil
		}
		step := 1
		if a == ActionPrevTask {
			step = -1
		}
		idx := (m.currentTaskIndex() + step + len(m.tasks)) % len(m.tasks)
		return m.selectTask(idx)

	case ActionInspectDecisions:
		m.center, m.activePane, m.zoom = tabDecisions, paneConversation, false
		m.decisionSel = len(m.decisions) - 1
		if len(m.decisions) > 0 {
			m = m.inspectNow(inspectDecision)
		}
		return m, nil

	case ActionInspectEvents:
		m.center, m.activePane, m.zoom = tabEvents, paneConversation, false
		return m, nil

	case ActionNextPane:
		return m.cycleActivePane(1), nil

	case ActionPrevPane:
		return m.cycleActivePane(-1), nil

	case ActionNextTab:
		m.zoom = false
		m.activePane = paneConversation
		return m.cycleCenterTab(1), nil

	case ActionPrevTab:
		m.zoom = false
		m.activePane = paneConversation
		return m.cycleCenterTab(-1), nil

	case ActionCursorUp:
		return m.moveAgentCursor(-1).inspectNow(inspectAgent), nil

	case ActionCursorDown:
		return m.moveAgentCursor(+1).inspectNow(inspectAgent), nil

	case ActionInspect:
		if m.scrollTarget() == paneConversation && m.centerOrDefault() == tabTeam {
			return m.startRecruit(), nil
		}
		if m.scrollTarget() == paneConversation && m.centerOrDefault() == tabSettings {
			return m.chooseLevel(domain.AccessLevels[clampInt(m.levelSel, 0, len(domain.AccessLevels)-1)])
		}
		return m.open(), nil

	case ActionBack:
		switch {
		case m.zoom:
			m.zoom = false
		case m.focusedAgent >= 0:
			return m.setFocus(0)
		case m.activeOrDefault() != paneConversation:
			m.activePane = paneConversation
		}
		return m, nil

	case ActionToggleFollow:
		m.follow = !m.follow
		if m.follow {
			// Re-pinning also snaps back to the newest line.
			m.setScroll(paneConversation, 0)
			if m.centerOrDefault() == tabConversation {
				m = m.inspectNow(inspectMessage)
			}
		}
		m.setStatus("follow %s", onOff(m.follow))
		return m, nil

	case ActionToggleThinking:
		m.showThinking = !m.showThinking
		m.setStatus("agent thinking %s", onOff(m.showThinking))
		return m, nil

	case ActionToggleInspector:
		// v zooms the inspector to the whole body, for reading a long
		// message or decision, and back.
		m.zoom = !m.zoom
		if m.zoom {
			m.setStatus("reading in full: j/k scroll, v or esc returns")
		}
		return m, nil

	case ActionToggleHelpBar:
		m.showHelpBar = !m.showHelpBar
		return m, nil

	case ActionCommand:
		m.mode = modeCommand
		m.cmd = commandState{history: m.cmd.history, histIdx: len(m.cmd.history)}
		return m, nil

	case ActionFilter:
		m.mode = modeCommand
		m.cmd = commandState{
			input:   "filter ",
			history: m.cmd.history,
			histIdx: len(m.cmd.history),
		}
		return m, nil

	// Scrolling acts on the active pane, whichever that is. Every visible
	// pane is scrollable; previously only the conversation and a focused
	// agent were, so content elsewhere could not be reached at all.
	// j/k, the arrows and page up/down all go through navigate, which moves
	// the selection in a list pane and scrolls everywhere else.
	case ActionScrollUp:
		return m.navigate(m.scrollTarget(), +1)

	case ActionScrollDown:
		return m.navigate(m.scrollTarget(), -1)

	case ActionPageUp:
		return m.navigate(m.scrollTarget(), +pageStep)

	case ActionPageDown:
		return m.navigate(m.scrollTarget(), -pageStep)

	// "Oldest" and "newest" are ends of the content, not of the offset scale,
	// so which extreme they map to depends on which end the pane is anchored
	// at (see anchorsTop).
	case ActionScrollTop:
		p := m.scrollTarget()
		if m.isListPane(p) {
			return m.navigate(p, 1<<20)
		}
		v := m.maxScroll(p)
		if m.anchorTop(p) {
			v = 0
		}
		m.setScroll(p, v)
		if p == paneConversation && v > 0 {
			m.follow = false
		}
		return m, nil

	case ActionScrollBottom:
		p := m.scrollTarget()
		if m.isListPane(p) {
			return m.navigate(p, -(1 << 20))
		}
		v := 0
		if m.anchorTop(p) {
			v = m.maxScroll(p)
		}
		m.setScroll(p, v)
		return m, nil

	case ActionFocusAgent:
		return m.setFocus(arg)

	// Pause and resume are single-key, immediate human overrides: each maps
	// straight onto one ports.Service call and can be undone by the other.
	// Cancel cannot be undone, so it asks first; approve and reject answer a
	// pending decision, so they act only while one waits, and take a note.
	case ActionPauseTask:
		t := m.currentTask()
		if t == nil {
			m.setStatus("no task selected")
			return m, nil
		}
		m.setStatus("pausing %s...", t.ID)
		return m, pauseCmd(m.ctx, m.svc, t.ID, domain.PauseReasonHuman)

	case ActionResumeTask:
		t := m.currentTask()
		if t == nil {
			m.setStatus("no task selected")
			return m, nil
		}
		m.setStatus("resuming %s...", t.ID)
		return m, resumeCmd(m.ctx, m.svc, t.ID)

	case ActionRetryTask:
		return m.retry()

	case ActionCancelTask:
		return m.requestCancel("")

	case ActionApprove, ActionReject:
		return m.requestVerdict(a, "", false)

	case ActionSendInstruction:
		t := m.currentTask()
		if t == nil {
			m.setStatus("no task selected")
			return m, nil
		}
		if len(t.Participants) == 0 {
			m.setStatus("task has no participants to instruct")
			return m, nil
		}
		label := "Instruction (tab=change recipient, enter=send, esc=cancel)"
		if t.State == domain.TaskCompleted {
			// Its agents have stopped; sending will reopen the task and
			// resume their sessions, so say so before the human types.
			label = "Follow-up, reopens " + string(t.ID) + " (tab=change recipient, enter=send, esc=cancel)"
		}
		m.mode = modePrompt
		m.prompt = promptState{
			action:       ActionSendInstruction,
			label:        label,
			taskID:       t.ID,
			participants: t.Participants,
		}
		return m, nil
	}

	// Anything reaching here is a recognised Action with no behaviour wired
	// up yet in this phase.
	// TODO(phase-next): wire remaining actions (e.g. artifact inspection,
	// knowledge search UI) once the corresponding panes exist.
	m.setStatus("%s: not implemented in this phase", a)
	return m, nil
}

// updateCommandLine handles key input while the ":" command line is active.
func (m Model) updateCommandLine(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.pastedBreak(msg) {
		m.cmd.input, m.inputSelected = typeSpace(m.cmd.input, m.inputSelected), false
		return m, nil
	}
	switch msg.String() {
	case "esc":
		m.mode = modeNormal
		m.inputSelected = false
		m.setStatus("cancelled")
		return m, nil

	case "enter":
		input := m.cmd.input
		m.mode = modeNormal
		m.inputSelected = false
		mm, cmd := m.runCommand(input)
		return mm, cmd

	case "tab":
		return m.completeCommand(), nil

	case "down":
		if n := len(matchCommands(m.cmd.input)); n > 0 {
			m.cmd.selected = (m.cmd.selected + 1) % n
		}
		return m, nil

	case "up":
		if n := len(matchCommands(m.cmd.input)); n > 0 {
			m.cmd.selected = (m.cmd.selected - 1 + n) % n
		}
		return m, nil

	case "ctrl+p":
		// History walks on ctrl+p/ctrl+n so up/down can stay on the menu.
		if m.cmd.histIdx > 0 {
			m.cmd.histIdx--
			m.cmd.input = m.cmd.history[m.cmd.histIdx]
		}
		return m, nil

	case "ctrl+n":
		if m.cmd.histIdx < len(m.cmd.history)-1 {
			m.cmd.histIdx++
			m.cmd.input = m.cmd.history[m.cmd.histIdx]
		} else {
			m.cmd.histIdx = len(m.cmd.history)
			m.cmd.input = ""
		}
		return m, nil

	}

	if v, sel, ok := editField(m.cmd.input, m.inputSelected, msg); ok {
		m.cmd.input, m.inputSelected = v, sel
		m.cmd.selected = 0
		return m, nil
	}
	m.inputSelected = false
	return m, nil
}

// updateCreateForm handles key input while the new-task form is active.
func (m Model) updateCreateForm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.burst && m.form.focus >= fieldRecruit {
		// Pasted text landing on the team fields would change counts (digits),
		// start paid model checks (c), tick the authority (space) and submit
		// (enter). None of it is meant.
		m.setStatus("ignored pasted keys: paste into the title or the description")
		return m, nil
	}
	if m.pastedBreak(msg) && (m.form.focus == 0 || m.form.focus == 1) {
		field := &m.form.title
		if m.form.focus == 1 {
			field = &m.form.description
		}
		*field, m.inputSelected = typeSpace(*field, m.inputSelected), false
		return m, nil
	}
	switch msg.String() {
	case "esc":
		m.mode = modeNormal
		m.inputSelected = false
		m.setStatus("task creation cancelled")
		return m, nil

	case "tab":
		m.form.focus = (m.form.focus + 1) % formFields
		m.inputSelected = false
		return m, nil

	case "shift+tab":
		m.inputSelected = false
		m.form.focus--
		if m.form.focus < 0 {
			m.form.focus = formFields - 1
		}
		return m, nil

	case "enter":
		m.inputSelected = false
		if m.form.focus < fieldRecruit {
			m.form.focus++
			return m, nil
		}
		return m.submitCreateForm()
	}

	if m.form.focus == fieldRecruit && msg.String() == "c" {
		if entries := m.recruitEntries(); len(entries) > 0 {
			mi := entries[clampInt(m.form.recruitCursor, 0, len(entries)-1)]
			if mi.ID == "" {
				m.setStatus("%s runs its CLI's default model; nothing to check", mi.Provider)
				return m, nil
			}
			return m.checking(mi)
		}
		return m, nil
	}
	if m.form.focus >= fieldRecruit {
		return m.updateFormTeam(msg), nil
	}

	// Title and description are text fields.
	if m.form.focus == 0 || m.form.focus == 1 {
		field := &m.form.title
		if m.form.focus == 1 {
			field = &m.form.description
		}
		if v, sel, ok := editField(*field, m.inputSelected, msg); ok {
			*field, m.inputSelected = v, sel
			return m, nil
		}
		m.inputSelected = false
	}
	return m, nil
}

// submitCreateForm validates and fires the CreateTask command.
func (m Model) submitCreateForm() (tea.Model, tea.Cmd) {
	if m.form.title == "" {
		m.setStatus("title is required")
		return m, nil
	}
	// Participants are the existing agents in m.agents order (so the order
	// is deterministic) with the authority once, then the recruits. The
	// authority may itself be a recruit.
	if n := len(m.formMembers()); n < 2 {
		m.setStatus("recruit at least two agents: the authority needs somebody to delegate to")
		return m, nil
	}
	authority, participants, recruits := m.formSubmission()
	if authority == "" {
		m.setStatus("tick one participant as the authority")
		return m, nil
	}

	in := ports.CreateTaskInput{
		Title:        m.form.title,
		Description:  m.form.description,
		Authority:    authority,
		Participants: participants,
		Builder:      m.formBuilder(),
	}
	m.mode = modeNormal
	m, seq := m.beginCreate()
	if len(recruits) > 0 {
		m.setStatus("recruiting %d agent(s) and creating the task...", len(recruits))
		return m, createTaskWithRecruitsCmd(m.ctx, m.svc, in, recruits, seq)
	}
	m.setStatus("creating task...")
	return m, createTaskCmd(m.ctx, m.svc, in, seq)
}

// updatePrompt handles key input for the text prompt used by
// pause/cancel/approve/reject/send-instruction.
func (m Model) updatePrompt(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.pastedBreak(msg) {
		m.prompt.input, m.inputSelected = typeSpace(m.prompt.input, m.inputSelected), false
		return m, nil
	}
	switch msg.String() {
	case "esc":
		m.mode = modeNormal
		m.inputSelected = false
		m.setStatus("cancelled")
		return m, nil

	case "tab":
		if m.prompt.action == ActionSendInstruction && len(m.prompt.participants) > 0 {
			m.prompt.targetIdx = (m.prompt.targetIdx + 1) % len(m.prompt.participants)
		}
		return m, nil

	case "enter":
		m.inputSelected = false
		return m.submitPrompt()
	}

	if v, sel, ok := editField(m.prompt.input, m.inputSelected, msg); ok {
		m.prompt.input, m.inputSelected = v, sel
		return m, nil
	}
	m.inputSelected = false
	return m, nil
}

// submitPrompt handles the only prompt currently wired up: send-instruction,
// which needs both free-text content and a chosen recipient and so cannot
// have a sane one-key default the way pause/cancel/approve/reject do.
func (m Model) submitPrompt() (tea.Model, tea.Cmd) {
	p := m.prompt
	m.mode = modeNormal
	if p.action == ActionSetAccess {
		return m.confirmLevel(p)
	}
	if p.action == ActionApprove || p.action == ActionReject {
		note := strings.TrimSpace(p.input)
		if p.action == ActionReject && note == "" {
			// The authority is asked to change its decision; with no note it
			// cannot know what to change. Keep the prompt open.
			m.mode = modePrompt
			m.setStatus("a rejection needs a note: say what must change")
			return m, nil
		}
		return m.sendVerdict(p.action, p.taskID, note)
	}
	if p.action == ActionRecruit {
		name := strings.TrimSpace(p.input)
		if name == "" {
			m.setStatus("a recruit needs a name")
			return m, nil
		}
		m.setStatus("recruiting %s...", name)
		return m, recruitCmd(m.ctx, m.svc, ports.RecruitInput{
			Name: domain.AgentID(name), Provider: p.recruit.Provider, Model: p.recruit.ID})
	}
	if p.action != ActionSendInstruction {
		return m, nil
	}
	if len(p.participants) == 0 {
		m.setStatus("no recipient available")
		return m, nil
	}
	to := p.participants[p.targetIdx]
	return m.instruct(p.taskID, to, p.input)
}

// instruct sends a human message to one agent. To a running task that is an
// instruction; to a completed one it is a follow-up, which reopens the task
// and resumes the agents' own sessions -- the agents of a finished task have
// stopped, and a plain instruction would have nobody to reach.
func (m Model) instruct(id domain.TaskID, to domain.AgentID, content string) (Model, tea.Cmd) {
	for _, t := range m.tasks {
		if t.ID == id && t.State == domain.TaskCompleted {
			m.setStatus("reopening %s with a follow-up to %s...", id, to)
			return m, followUpCmd(m.ctx, m.svc, id, to, content)
		}
	}
	m.setStatus("sending instruction to %s...", to)
	return m, sendInstructionCmd(m.ctx, m.svc, id, to, content)
}

// setFocus expands agent n to fill the whole body, or returns to the split
// view for any out-of-range n -- including 0, which is what the "0" and "esc"
// bindings pass.
//
// n is the number the roster prints beside the agent (1-based, the "1".."9"
// keys): the roster as displayed, the task's participants in roster order.
// It used to index the whole team, which the roster does not show, so with a
// larger team a key opened an agent that was not on the task.
func (m Model) setFocus(n int) (tea.Model, tea.Cmd) {
	idents := m.rosterIdents()
	if n <= 0 || n > len(idents) {
		if m.focusedAgent >= 0 {
			m.setStatus("back to split view")
		}
		m.focusedAgent = -1
		return m, nil
	}
	m.focusedAgent = idents[n-1].index
	m.focusScroll = 0
	m.setStatus("focused on %s (0 or esc to return)", m.agents[m.focusedAgent].ID)
	return m, nil
}

// typedText extracts the text a key event contributes to a text field.
//
// It reads the runes rather than msg.String(): String() decorates the key
// ("alt+x", "[pasted text]") and would type that decoration into the field.
// It only accepts KeyRunes/KeySpace, and on Windows an unmapped key without a
// character (Ctrl, Alt, Caps Lock, Win) arrives as KeyRunes{0}, which used to
// be stored verbatim -- a title of "test\x00 2" later made the agent CLI fail
// to start, because a NUL cannot be passed in an argv.
func typedText(msg tea.KeyMsg) string {
	if msg.Type != tea.KeyRunes && msg.Type != tea.KeySpace {
		return ""
	}
	return sanitizeText(msg.Runes)
}

// sanitizeText keeps only printable text. Control characters (including NUL)
// and other non-printing runes such as zero-width format characters are
// dropped. Tab and newline become a single space and carriage returns vanish,
// so a multi-line paste into the single-line title still reads as one line
// instead of losing its word breaks.
func sanitizeText(rs []rune) string {
	var b strings.Builder
	for _, r := range rs {
		switch {
		case r == '\n' || r == '\t' || r == ' ':
			b.WriteByte(' ')
		case unicode.IsControl(r) || !unicode.IsPrint(r):
			// Dropped. Non-ASCII spaces (NBSP and friends) also land here:
			// they are not IsPrint, and a lookalike space is not worth keeping.
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// typeSpace types the space a pasted line break or tab stands for: the
// fields are single-line, and sanitizeText turns a pasted newline into a
// space too, so both paths read the same.
func typeSpace(value string, selected bool) string {
	if selected {
		return " "
	}
	return value + " "
}

// trimLastRune removes the last rune of s, respecting UTF-8 boundaries.
func trimLastRune(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	return string(r[:len(r)-1])
}
