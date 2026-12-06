package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// The settings tab: the workspace's access level, which says what agents may
// run beyond editing files, and the command list the middle levels use.
//
// Select a level and press enter (or :access <0-3>). Lowering applies at
// once; raising asks you to type yes first, because more access is more risk
// and the tab says plainly how much. :allow and :disallow edit the command
// list. Every change is saved to the project's settings and recorded in the
// events of every open task. A raise applies from each agent's next turn; a
// lowering also stops the commands of turns already running.

// accessLoadedMsg carries the workspace's access settings.
type accessLoadedMsg struct {
	info ports.AccessInfo
	err  error
}

// accessChangedMsg reports a change of the access settings.
type accessChangedMsg struct {
	info ports.AccessInfo
	err  error
}

func loadAccessCmd(ctx context.Context, svc ports.Service) tea.Cmd {
	return func() tea.Msg {
		info, err := svc.Access(ctx)
		return accessLoadedMsg{info: info, err: err}
	}
}

func setAccessCmd(ctx context.Context, svc ports.Service, in ports.AccessChange) tea.Cmd {
	return func() tea.Msg {
		info, err := svc.SetAccess(ctx, in)
		return accessChangedMsg{info: info, err: err}
	}
}

// applyAccess records loaded or changed access settings.
func (m Model) applyAccess(info ports.AccessInfo) Model {
	m.access, m.accessLoaded = info, true
	return m
}

// accessNarrowed reports whether a change took something away: a lower
// level, or a command taken off the list. Running turns then may run no
// more commands.
func accessNarrowed(was, now ports.AccessInfo) bool {
	return now.Level < was.Level ||
		slices.ContainsFunc(was.Commands, func(c string) bool { return !slices.Contains(now.Commands, c) })
}

// listOrNone renders a command list for the status line.
func listOrNone(cmds []string) string {
	if len(cmds) == 0 {
		return "none"
	}
	return strings.Join(cmds, ", ")
}

// unsandboxedRunners are the agents that would run commands with no
// sandbox: none unless the global settings allow it.
func unsandboxedRunners(a ports.AccessInfo) []domain.AgentID {
	if !a.AllowUnsandboxed {
		return nil
	}
	return a.Unsandboxed
}

// accessRisk says plainly what raising to a level hands the agents, naming
// those that would run commands with no sandbox.
func accessRisk(l domain.AccessLevel, cmds []string, unsandboxed []domain.AgentID) string {
	list := "nothing (no commands listed yet)"
	if len(cmds) > 0 {
		list = strings.Join(cmds, ", ")
	}
	bare := ""
	if len(unsandboxed) > 0 {
		bare = joinAgentIDs(unsandboxed)
	}
	switch l {
	case domain.AccessSandboxedBuilder:
		return "agents whose CLI runs in a verified sandbox will run: " + list
	case domain.AccessBuildAndTest:
		// A build runs the project's build files and a test runner its tests,
		// and the agents edit both: allowing one runs code they wrote.
		const runs = "; a build or test runs the project's own build files and tests, which the agents can edit"
		if bare != "" {
			return "every agent will run: " + list + runs + "; " + bare + " run them with no sandbox, directly on this machine"
		}
		return "every agent will run: " + list + runs
	case domain.AccessAnyCommand:
		if bare != "" {
			return "agents may run any command but the always-blocked ones; " + bare +
				" have no sandbox, so this means you trust them with this machine"
		}
		return "agents may run any command but the always-blocked ones, inside their sandbox"
	}
	return "agents edit files and run read-only commands"
}

// chooseLevel applies a level: at once when lowering, after a typed yes when
// raising.
func (m Model) chooseLevel(l domain.AccessLevel) (Model, tea.Cmd) {
	if !m.accessLoaded {
		m.setStatus("the access settings have not loaded yet")
		return m, nil
	}
	cur := m.access.Level
	switch {
	case m.access.Locked != "" && l != cur:
		m.setStatus("%s", m.access.Locked)
		return m, nil
	case l == cur:
		m.setStatus("already at access level %s", l)
		return m, nil
	case l > cur:
		m.mode = modePrompt
		m.inputSelected = false
		m.prompt = promptState{action: ActionSetAccess, access: l,
			label: fmt.Sprintf("raise access to level %s? %s. Type yes to confirm:", l, accessRisk(l, m.access.Commands, unsandboxedRunners(m.access)))}
		return m, nil
	}
	m.setStatus("lowering access to level %s...", l)
	return m, setAccessCmd(m.ctx, m.svc, ports.AccessChange{Level: l, Commands: m.access.Commands})
}

// confirmLevel handles the typed answer to a raise.
func (m Model) confirmLevel(p promptState) (Model, tea.Cmd) {
	switch strings.ToLower(strings.TrimSpace(p.input)) {
	case "yes", "y":
		m.setStatus("raising access to level %s...", p.access)
		return m, setAccessCmd(m.ctx, m.svc, ports.AccessChange{Level: p.access, Commands: m.access.Commands})
	}
	m.setStatus("access unchanged: type yes to raise it")
	return m, nil
}

// editCommands adds a command to the list or removes one.
func (m Model) editCommands(cmd string, add bool) (Model, tea.Cmd) {
	cmd = strings.Join(strings.Fields(unquote(cmd)), " ")
	verb := map[bool]string{true: "allow", false: "disallow"}[add]
	if cmd == "" {
		m.setStatus("usage: %s <command>, e.g. %s cmake", verb, verb)
		return m, nil
	}
	if !m.accessLoaded {
		m.setStatus("the access settings have not loaded yet")
		return m, nil
	}
	cmds := slices.Clone(m.access.Commands)
	i := slices.Index(cmds, cmd)
	switch {
	case add && i >= 0:
		m.setStatus("%s is already listed", cmd)
		return m, nil
	case !add && i < 0:
		m.setStatus("%s is not listed", cmd)
		return m, nil
	case add:
		cmds = append(cmds, cmd)
	default:
		cmds = slices.Delete(cmds, i, i+1)
	}
	m.setStatus("saving the command list...")
	return m, setAccessCmd(m.ctx, m.svc, ports.AccessChange{Level: m.access.Level, Commands: cmds})
}

// moveLevelSelection moves the settings tab's level cursor.
func (m Model) moveLevelSelection(delta int) Model {
	m.levelSel = clampInt(m.levelSel+delta, 0, len(domain.AccessLevels)-1)
	return m
}

// accessChip is the header's access chip, nothing until the settings load.
// At the any-command level it names the agents that run commands with no
// sandbox.
func (m Model) accessChip() line {
	if !m.accessLoaded {
		return nil
	}
	if m.access.Level == domain.AccessAnyCommand && len(unsandboxedRunners(m.access)) > 0 {
		return line{m.accessCell(), st(" no sandbox: "+joinAgentIDs(m.access.Unsandboxed)+" ", badgeErrStyle), txt(" ")}
	}
	return line{m.accessCell(), txt(" ")}
}

func joinAgentIDs(ids []domain.AgentID) string {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = string(id)
	}
	return strings.Join(names, ", ")
}

// accessCell shows the access level, coloured by how much it allows.
func (m Model) accessCell() cell {
	l := m.access.Level
	text := fmt.Sprintf(" L%d %s ", int(l), strings.ToLower(l.Name()))
	switch l {
	case domain.AccessFilesOnly:
		return st(text, badgeQuietStyle)
	case domain.AccessAnyCommand:
		return st(text, badgeErrStyle)
	}
	return st(text, badgeWarnStyle)
}

// settingsLines builds the settings tab and, per line, the level it shows
// (-1 for none).
func (m Model) settingsLines(inner int) ([]line, []int) {
	var out []line
	var owners []int
	add := func(l line, owner int) {
		out = append(out, l)
		owners = append(owners, owner)
	}
	para := func(text string, style lipgloss.Style) {
		for _, w := range wrapWords(text, maxInt(10, inner-2)) {
			add(line{txt("  "), st(w, style)}, -1)
		}
	}
	for _, l := range m.reviewLines(inner) {
		add(l, -1)
	}
	a := m.access
	where := ""
	if a.File != "" {
		where = " " + dot() + " saved to " + a.File
	}
	add(line{st("ACCESS", sectionHeaderStyle), st("  what agents may run in this workspace"+where, dimStyle)}, -1)
	if !m.accessLoaded {
		add(line{st("  loading...", dimStyle)}, -1)
		return out, owners
	}
	if a.Locked != "" {
		para(a.Locked, warnStyle)
	}
	if a.HeldBack != "" {
		para("held back: "+a.HeldBack+". Choose the level here (and :allow the commands) to approve it for this folder.", warnStyle)
	}
	sel := clampInt(m.levelSel, 0, len(domain.AccessLevels)-1)
	for i, l := range domain.AccessLevels {
		mark := "    "
		if i == sel {
			mark = "  " + gl().caret + " "
		}
		row := line{txt(mark), st(fmt.Sprintf("%d  ", int(l)), emphStyle), st(fitWidth(l.Name(), 19), bodyStyle),
			st(l.Summary(), dimStyle)}
		if l == a.Level {
			row = row.join(st("  "+gl().done+" current", lipgloss.NewStyle().Foreground(colorGreen)))
		}
		if i == sel && m.paneIsActive(paneConversation) {
			row = line{st(fitEllipsis(row.plain(), inner), reverseStyle)}
		}
		add(row, i)
	}
	add(line{st("  enter applies the selected level (raising it asks you to confirm) "+dot()+" :access <0-3>", dimStyle)}, -1)

	add(blank(), -1)
	add(line{st("COMMANDS", sectionHeaderStyle), st("  run by the sandboxed builders at level 1, by every agent at level 2", dimStyle)}, -1)
	if len(a.Commands) == 0 {
		para("none listed: at levels 1 and 2 agents can run nothing yet. :allow cmake adds one.", warnStyle)
	} else {
		para(strings.Join(a.Commands, "  "+dot()+"  "), bodyStyle)
	}
	if len(a.Blocked) > 0 {
		para("always blocked, never run: "+strings.Join(a.Blocked, ", "), warnStyle)
	}
	if len(a.Missing) > 0 {
		para("not found on PATH, so these will fail until installed: "+strings.Join(a.Missing, ", "), warnStyle)
	}
	add(line{st("  :allow <command> adds one "+dot()+" :disallow <command> removes one", dimStyle)}, -1)

	add(blank(), -1)
	add(line{st("BUILDERS", sectionHeaderStyle), st("  agents whose CLI runs commands in a sandbox", dimStyle)}, -1)
	if len(a.Builders) == 0 {
		para("none on the team: at level 1 nobody can build, and agents ask you instead. Recruit a Codex agent to have one.", dimStyle)
	} else {
		names := make([]string, len(a.Builders))
		for i, id := range a.Builders {
			names[i] = string(id)
		}
		para(strings.Join(names, ", "), bodyStyle)
	}

	add(blank(), -1)
	add(line{st("ALWAYS BLOCKED", sectionHeaderStyle), st("  at every level, whatever the settings say", dimStyle)}, -1)
	para(strings.Join(domain.AlwaysBlocked, "  "+dot()+"  "), bodyStyle)

	add(blank(), -1)
	add(line{st("RISK", sectionHeaderStyle)}, -1)
	para("Codex runs its commands in a sandbox: writes stay inside the workspace, the network is off. "+
		"Claude Code does too on macOS and Linux, once the sandbox check confirms it. Codex has no way to "+
		"edit files without running commands, so even at level 0 a Codex agent that may write runs them, "+
		"in that sandbox.", dimStyle)
	para("A listed build or test command runs the project's build files and tests, which the agents can edit: "+
		"allowing one lets an agent run code it wrote. The always-blocked list is matched on the command, "+
		"so it cannot see inside a script; only a sandbox can.", dimStyle)
	if len(a.Unsandboxed) > 0 && !a.AllowUnsandboxed {
		para(joinAgentIDs(a.Unsandboxed)+" have no sandbox (Claude Code has none on native Windows), so at no "+
			"level do they run commands: they ask an agent that has a sandbox, or you. To let them run commands "+
			"directly on this machine at levels 2 and 3, set access.allowUnsandboxed: true in your global settings "+
			"(a project's settings cannot).", warnStyle)
	}
	if len(a.Unsandboxed) > 0 && a.AllowUnsandboxed {
		para("Level 3 means \"I trust these agents\" for "+joinAgentIDs(a.Unsandboxed)+": they have no sandbox "+
			"(Claude Code has none on Windows), so the blocked list is a deny list, not a sandbox. At level 2 "+
			"they run the listed commands directly on this machine.", warnStyle)
		if a.Level == domain.AccessAnyCommand {
			para("Level 3 is on: "+joinAgentIDs(a.Unsandboxed)+" may run any command, unsandboxed.", errorStyle)
		}
	}
	return out, owners
}

// settingsBox draws the settings tab, keeping the selected level in view.
func (m Model) settingsBox(width, height int) []string {
	all, owners := m.settingsLines(width - 2)
	first, last := -1, -1
	for i, o := range owners {
		if o == m.levelSel && o >= 0 {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	off := followSelection(m.scrollOf(paneConversation), first, last, height-2, len(all))
	right := ""
	if m.accessLoaded {
		right = "level " + itoa(int(m.access.Level))
	}
	return renderBox(boxSpec{title: "settings", right: right, active: m.paneIsActive(paneConversation)},
		topWindow(all, height-2, off), width, height)
}
