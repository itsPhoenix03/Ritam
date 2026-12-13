package orchestrator

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// The team board as changes.
//
// Every delivery carries the team board, and every board stays in the
// agent's session for good, re-read on each later turn. Most of it is what
// the agent read the turn before: the same roster, the same requests. With
// Communication.DeltaBoard on, an agent known to hold an earlier board is
// shown only what changed since (ports.TeamDeltaMetadataKey), under
// ports.TeamChangesHeading, or ports.TeamNoChanges when nothing did.
//
// A board of changes is only right for an agent that holds the board it
// was built on, so the rule is to send the full board whenever that is in
// doubt:
//
//   - What an agent holds is remembered only once a turn that carried it is
//     seen to complete. Handing a turn over takes the memory away, and a
//     turn that failed, was killed or is to be retried never gives it back:
//     its prompt may or may not have reached the agent. A turn still
//     waiting for its usage report, which may yet say it failed, gives it
//     back only when the report comes.
//   - The orchestrator does not know whether a turn resumes the agent's CLI
//     session or opens a new one; the adapter does. So every delivery
//     carries the full board too, and a prompt that opens a session, new
//     or rebuilt after the CLI lost one, shows the full board whatever was
//     attached (core.RenderBrief). The usage report says which prompt was
//     sent, and a full one counts as the full board.
//   - Every BoardFullEvery deliveries the full board is sent anyway. Nothing
//     reports yet that a CLI compacted a session, whose summary may have
//     dropped boards the changes build on; this bounds how many deliveries
//     an agent can go on building on a board it lost. forgetBoard is what a
//     reported compaction calls.
//   - Memory lives with the run's inbox, so a new run starts every agent
//     on the full board.
//
// A change is any difference in a roster row's cells or in a participant's
// line of waiting and owing, a row or line that went away included. The
// ages the lines give are not: they grow between any two boards, and the
// agent knows a request it was shown is older now.

// defaultBoardFullEvery is how many deliveries may pass between full boards
// when Communication.BoardFullEvery is not set.
const defaultBoardFullEvery = 10

// boardFullEvery is how many deliveries may pass, the full board's
// included, before the full board is sent again.
func (o *Orchestrator) boardFullEvery() int {
	if o.comm.BoardFullEvery > 0 {
		return o.comm.BoardFullEvery
	}
	return defaultBoardFullEvery
}

// boardMemory is the team board an agent holds: what it was last shown,
// full or as changes on the board before.
type boardMemory struct {
	// rows are the roster rows' cells, by participant.
	rows map[domain.AgentID][]string
	// lines are the lines of waiting and owing, without their ages, by who
	// they are about: a participant, or the human.
	lines map[string]string
	// sinceFull counts the deliveries since the last full board, that one
	// included.
	sinceFull int
}

// boardLine is one line under the roster: "- who: text".
type boardLine struct {
	who string
	// text is the line as shown; plain is the same without the ages, which
	// is what tells one line from another.
	text, plain string
}

// boardParts builds a line from its parts.
type boardParts struct{ shown, plain []string }

// add adds the part part writes, with age as shown and without it.
func (l *boardParts) add(part func(age string) string, age string) {
	l.shown = append(l.shown, part(age))
	l.plain = append(l.plain, part(""))
}

func (l boardParts) line(who, sep string) boardLine {
	return boardLine{who: who, text: strings.Join(l.shown, sep), plain: strings.Join(l.plain, sep)}
}

// boardState is the team board for one recipient at one moment.
type boardState struct {
	ids   []domain.AgentID
	rows  [][]string
	lines []boardLine
}

// boardOf is the team board for self: the roster, then each participant's
// unread messages and who it waits on and owes, then whom the human waits
// on.
func (o *Orchestrator) boardOf(t *domain.Task, ledger []domain.Request, ib *taskInbox, self domain.AgentID) boardState {
	return boardState{ids: slices.Clone(t.Participants), rows: o.rosterRows(t, self),
		lines: boardLines(t, ledger, ib, self)}
}

// text is the full board.
func (s boardState) text() string {
	var b strings.Builder
	b.WriteString(rosterTable(s.rows, s.rows, nil))
	b.WriteString("\n")
	for _, l := range s.lines {
		fmt.Fprintf(&b, "- %s: %s\n", l.who, l.text)
	}
	return strings.TrimSpace(b.String())
}

// memory is what an agent holds once it has read s.
func (s boardState) memory() *boardMemory {
	m := &boardMemory{rows: make(map[domain.AgentID][]string, len(s.ids)), lines: make(map[string]string, len(s.lines))}
	for i, p := range s.ids {
		m.rows[p] = s.rows[i]
	}
	for _, l := range s.lines {
		m.lines[l.who] = l.plain
	}
	return m
}

// stateColumn is where the roster gives an agent's state.
var stateColumn = slices.Index(rosterColumns, "state")

// changes is s as what changed since held, the board the recipient holds:
// the roster rows that changed, in a table of their own whose columns
// include every cell that changed; each line that changed, opened or
// closed; the participants who are no longer on the board; and the state of
// those whose rows did not change. ports.TeamNoChanges when nothing did.
func (s boardState) changes(held *boardMemory) string {
	var rows [][]string
	force := map[int]bool{}
	var same []string
	present := map[domain.AgentID]bool{}
	for i, p := range s.ids {
		present[p] = true
		row := s.rows[i]
		old, known := held.rows[p]
		if known && slices.Equal(old, row) {
			same = append(same, fmt.Sprintf("%s %s", p, row[stateColumn]))
			continue
		}
		rows = append(rows, row)
		for c := range row {
			if known && (c >= len(old) || old[c] != row[c]) {
				force[c] = true
			}
		}
	}
	var gone []string
	for p := range held.rows {
		if !present[p] {
			gone = append(gone, string(p))
		}
	}
	sort.Strings(gone)

	var lines []string
	shown := map[string]bool{}
	for _, l := range s.lines {
		shown[l.who] = true
		if held.lines[l.who] != l.plain {
			lines = append(lines, fmt.Sprintf("- %s: %s", l.who, l.text))
		}
	}
	// A line that went away is said to have, in the board's order: an
	// agent that was told someone waits on it must learn that it no longer
	// does. One about a participant no longer on the board goes with it.
	whos := make([]string, 0, len(s.ids)+1)
	for _, p := range s.ids {
		whos = append(whos, string(p))
	}
	for _, who := range append(whos, string(domain.HumanAgentID)) {
		if _, had := held.lines[who]; !had || shown[who] {
			continue
		}
		if who == string(domain.HumanAgentID) {
			lines = append(lines, "- human: waiting on nobody")
		} else {
			lines = append(lines, fmt.Sprintf("- %s: no unread messages, waiting on nobody, owes nothing", who))
		}
	}

	if len(rows) == 0 && len(gone) == 0 && len(lines) == 0 {
		return ports.TeamNoChanges
	}
	var b strings.Builder
	b.WriteString(ports.TeamChangesHeading + "\n")
	if len(rows) > 0 {
		b.WriteString(rosterTable(s.rows, rows, force))
		b.WriteString("\n")
	}
	for _, p := range gone {
		fmt.Fprintf(&b, "- %s: no longer on the team\n", p)
	}
	for _, l := range lines {
		b.WriteString(l)
		b.WriteString("\n")
	}
	if len(same) > 0 && len(rows) > 0 {
		fmt.Fprintf(&b, "(unchanged: %s)\n", strings.Join(same, ", "))
	}
	return strings.TrimSpace(b.String())
}

// sentBoard is the team board a hand-over carries: the full board, what
// changed since the board the agent holds ("" when that is not known),
// and what the agent holds once it has read either (nil when boards are
// not remembered).
type sentBoard struct {
	full, changes string
	next          *boardMemory
}

// boardFor is the team board to hand agent with its next turn. The changes
// are given only when the agent is known to hold an earlier board and has
// not gone BoardFullEvery deliveries without the full one.
func (o *Orchestrator) boardFor(t *domain.Task, ledger []domain.Request, ib *taskInbox, agent domain.AgentID) sentBoard {
	cur := o.boardOf(t, ledger, ib, agent)
	out := sentBoard{full: cur.text()}
	if !o.comm.DeltaBoard {
		return out
	}
	ib.tmu.Lock()
	held := ib.boards[agent]
	ib.tmu.Unlock()
	out.next = cur.memory()
	out.next.sinceFull = 1
	if held != nil && held.sinceFull < o.boardFullEvery() {
		out.changes = cur.changes(held)
		out.next.sinceFull = held.sinceFull + 1
	}
	return out
}

// handBoard notes that rec, just handed over, carries board, what its
// agent holds once it has read the turn's board (nil: none to remember).
// Until the turn is seen to complete, which board the agent holds is in
// doubt, and its next board is the full one. Called with ib.tmu held.
func (ib *taskInbox) handBoard(rec *turnRec, board *boardMemory) {
	ib.forgetBoard(rec.AgentID)
	if board != nil {
		rec.board = board
		ib.boardTurn[rec.AgentID] = rec
	}
}

// settleBoard remembers the board rec carried once rec is seen to
// complete, and forgets it when rec failed or was killed. A turn whose
// usage report is still to come waits for it: the report may say the turn
// failed, and says whether its prompt opened a session, which shows the
// full board. Only the agent's latest turn decides: an earlier turn's
// board is not what the agent holds. Called with ib.tmu held.
func (ib *taskInbox) settleBoard(rec *turnRec) {
	agent := rec.AgentID
	if rec.board == nil || ib.boardTurn[agent] != rec {
		return
	}
	if rec.Outcome == domain.TurnCompleted && rec.pending {
		return
	}
	if rec.Outcome != domain.TurnCompleted {
		ib.forgetBoard(agent)
		return
	}
	delete(ib.boardTurn, agent)
	held := *rec.board
	if rec.PromptMode == ports.PromptBrief || rec.PromptMode == ports.PromptRebuilt {
		held.sinceFull = 1
	}
	ib.boards[agent] = &held
}

// forgetBoard makes agent's next board the full one: which board it holds
// is no longer known. A turn that may not have reached the agent calls it,
// and so must a report that the agent's CLI compacted its session, whose
// summary may have dropped the boards the changes would build on. Called
// with ib.tmu held.
func (ib *taskInbox) forgetBoard(agent domain.AgentID) {
	delete(ib.boards, agent)
	delete(ib.boardTurn, agent)
}
