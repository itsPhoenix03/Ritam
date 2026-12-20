package core

import (
	"fmt"
	"strings"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// Prompt pieces shared by the CLI adapters.
//
// An agent with a persistent session already holds the task, its role and the
// conversation so far, so a resumed turn does not resend the full opening
// brief. It does resend a standing brief, every time, because the CLIs
// compact long sessions: a summary can drop the agent's id, its role, the
// authority's rules or -- worst of all -- the reply header format, after
// which its replies stop parsing. Those lines on every turn are the price of
// never depending on what survived compaction.
//
// Both briefs are laid out in the same order: who the agent is, the task,
// what just arrived, the rules, and last the reply format with an example
// built from this task. The reply format comes last because it is what the
// model must act on when it writes, and the write rules once followed it.

// Dialect is how one CLI adapter writes the reply header, and how its
// read-only mode is described. Everything else in the briefs is shared, so a
// fix to the wording is made once for both CLIs.
type Dialect struct {
	// Marker opens a header line: "@@ORCH", "##CODEX".
	Marker string
	// UpperKeys writes the header's keys in capitals (TYPE= TO=). The parser
	// reads either; the prompt shows each CLI the form it has always seen.
	UpperKeys bool
	// ReadOnly tells a read-only agent what its CLI lets it do.
	ReadOnly string
}

// Header is a header line in this dialect.
func (d Dialect) Header(typ, to string) string {
	return fmt.Sprintf("%s %s=%s %s=%s", d.Marker, d.key("type"), typ, d.key("to"), to)
}

func (d Dialect) key(k string) string {
	if d.UpperKeys {
		return strings.ToUpper(k)
	}
	return k
}

// The sections a prompt is made of, as ports.PromptStats counts its bytes.
// They are what the prompt optimisations are judged by: which parts each
// turn repeats, and which it needs.
const (
	SectionOpening     = "opening"      // the line the prompt opens with
	SectionIdentity    = "identity"     // the agent's id and role
	SectionTask        = "task"         // the task statement
	SectionAddress     = "address"      // the ids the agent may address
	SectionFraming     = "framing"      // how the lines framing a message are read
	SectionKnowledge   = "knowledge"    // project knowledge the orchestrator found
	SectionRecap       = "recap"        // the task so far, for a new session
	SectionIncoming    = "incoming"     // what arrived this turn, and its notes
	SectionBoard       = "board"        // the team status and its rule
	SectionRules       = "rules"        // how the agent works with the others
	SectionWriteRules  = "write_rules"  // what a write-enabled agent may do
	SectionReplyFormat = "reply_format" // how to write the reply
	SectionTypeGuide   = "type_guide"   // the types the agent may send
	SectionExample     = "example"      // a reply the agent could send as it is
	SectionFYI         = "fyi"          // the messages that need no reply

	// Sections the later prompt changes add; nothing renders them yet.
	SectionBriefUpdate  = "brief_update"
	SectionStateRefresh = "state_refresh"
)

// promptBuilder writes a prompt and records where each section starts, so
// the prompt's bytes can be counted by section.
type promptBuilder struct {
	b     strings.Builder
	marks []promptMark
}

type promptMark struct {
	name string
	at   int
}

// section records that the section name starts at what is written next. A
// name may come back later in the prompt; its parts are counted together.
func (p *promptBuilder) section(name string) {
	p.marks = append(p.marks, promptMark{name: name, at: p.b.Len()})
}

// promptPiece is the text of one section, as it is sent.
type promptPiece struct{ name, text string }

// pieces are the prompt's text, split where its sections start, each piece
// sanitized on its own (SanitizePrompt). Text written before the first mark
// is the opening's; an empty section has no piece.
func (p *promptBuilder) pieces() []promptPiece {
	s := p.b.String()
	var out []promptPiece
	add := func(name string, from, to int) {
		if to > from {
			out = append(out, promptPiece{name: name, text: SanitizePrompt(s[from:to])})
		}
	}
	from, name := 0, SectionOpening
	for _, m := range p.marks {
		add(name, from, m.at)
		from, name = m.at, m.name
	}
	add(name, from, len(s))
	return out
}

// finish returns the prompt and what it is made of. The prompt is its
// sections, each sanitized, put together, so the sections add up to what is
// sent whatever the sanitizing removed.
func (p *promptBuilder) finish(mode string) (string, ports.PromptStats) {
	var out strings.Builder
	stats := ports.PromptStats{Mode: mode, Sections: map[string]int{}}
	for _, pc := range p.pieces() {
		out.WriteString(pc.text)
		stats.Sections[pc.name] += len(pc.text)
	}
	s := out.String()
	stats.Total = len(s)
	return s, stats
}

// RecapKey is the message metadata key carrying a transcript of the task so
// far. The orchestrator attaches it to every delivery; adapters use it only
// when an agent is starting (or restarting) a session and has no memory of
// what came before.
const RecapKey = ports.RecapMetadataKey

// WriteRecap appends the orchestrator's recap of the task to a full opening
// prompt, if it supplied one: the structured recap as it is, the transcript
// under its heading.
func WriteRecap(b *strings.Builder, m domain.Message) {
	r := strings.TrimSpace(m.Metadata[RecapKey])
	if r == "" {
		return
	}
	// The structured recap comes with its heading, and is shown as the
	// orchestrator wrote it within its budget.
	if strings.HasPrefix(r, ports.RecapHeading) {
		b.WriteString("\n")
		b.WriteString(r)
		b.WriteString("\n")
		return
	}
	b.WriteString("\nCONVERSATION SO FAR in this task (you have no earlier memory of it):\n")
	b.WriteString(r)
	b.WriteString("\n")
}

// WriteThreadNote tells the agent that the request in front of it is part of
// a question the human asked, and that answering the human directly is
// preferred. It is written into both the full brief and the per-turn brief:
// whether an agent can see the human behind a request should not depend on
// whether its session is new.
func WriteThreadNote(b *strings.Builder, m domain.Message) {
	note := strings.TrimSpace(m.Metadata[ports.ThreadMetadataKey])
	if note == "" {
		return
	}
	fmt.Fprintf(b, "\nTHIS REQUEST IS PART OF A QUESTION FROM THE HUMAN (%s).\n", note)
	fmt.Fprintf(b, "If you can answer it, answer the human directly (to=human), then tell %s in one line\n", m.FromAgent)
	b.WriteString("that you have. If someone has already answered the human, do not repeat it.\n")
}

// WriteFollowUpNote tells the authority, on the message reopening a completed
// task, how the follow-up ends. Without it a follow-up that set the other
// agents new work had no stated end, and the authority had no reason to send
// a FINAL_DECISION when the work was done.
func WriteFollowUpNote(b *strings.Builder, t *domain.Task, m domain.Message) {
	if m.Metadata[ports.FollowUpMetadataKey] == "" || t == nil || m.ToAgent != t.AuthorityAgent {
		return
	}
	b.WriteString("\nTHIS IS A FOLLOW-UP: the task was completed and the human has reopened it with the message below.\n")
	b.WriteString("If it only asks something, answer the human (to=human); the task then completes again by itself.\n")
	b.WriteString("If you give the other agents new work, the task stays open until that work is done and you send\n")
	b.WriteString("a FINAL_DECISION with the outcome.\n")
}

// RenderBrief builds the full opening prompt: for an agent starting a
// session, or rebuilding one it lost. rules is the agent's WriteRules,
// "" for a read-only agent. role is the role the agent was registered
// with; the prompt describes the role it plays on t (domain.RoleOn) and
// offers only the types that role may send.
func RenderBrief(t *domain.Task, m domain.Message, d Dialect, rules string, role domain.AgentRole) string {
	s, _ := RenderBriefStats(t, m, d, rules, role)
	return s
}

// RenderBriefStats is RenderBrief, with what the prompt is made of.
func RenderBriefStats(t *domain.Task, m domain.Message, d Dialect, rules string, role domain.AgentRole) (string, ports.PromptStats) {
	return briefBuilder(t, m, d, rules, role).finish(ports.PromptBrief)
}

// briefBuilder writes the full brief, its sections marked.
func briefBuilder(t *domain.Task, m domain.Message, d Dialect, rules string, registered domain.AgentRole) *promptBuilder {
	p := &promptBuilder{}
	b := &p.b
	self := m.ToAgent
	authority := isAuthority(t, self)
	role := domain.RoleOn(t, self, registered)

	p.section(SectionOpening)
	b.WriteString("You are a coding agent in a multi-agent deliberation. An orchestrator routes every\n")
	b.WriteString("message; you never talk to another agent directly.\n\n")
	p.section(SectionIdentity)
	fmt.Fprintf(b, "YOUR AGENT ID: %s\n", self)
	switch {
	case authority:
		b.WriteString("YOUR ROLE: AUTHORITY. You hold final decision-making responsibility for this task.\n")
		b.WriteString("Decide what investigation is needed, delegate it, weigh the answers, challenge\n")
		b.WriteString("conclusions you do not believe, and issue the final decision when the evidence\n")
		b.WriteString("supports one. Authority is responsibility, not correctness: change your position\n")
		b.WriteString("when the evidence warrants it.\n")
	case role == domain.RoleReviewer:
		fmt.Fprintf(b, "YOUR ROLE: REVIEWER. The authority for this task is %s.\n", authorityOf(t))
		b.WriteString("You may investigate, question, propose, review and CHALLENGE the authority. You change\n")
		b.WriteString("no files and run no commands: a reviewer that edits what it reviews is not independent.\n")
		b.WriteString("Disagreement is recorded, not suppressed, but back it with evidence.\n")
		b.WriteString("You may NOT issue FINAL_DECISION; the orchestrator rejects it.\n")
	case role == domain.RoleObserver:
		fmt.Fprintf(b, "YOUR ROLE: OBSERVER. The authority for this task is %s.\n", authorityOf(t))
		b.WriteString("You follow the work and inform: tell the others what they should know, and put any\n")
		b.WriteString("question to the human. You change no files, and you do not review or take on work.\n")
		b.WriteString("You may NOT issue FINAL_DECISION; the orchestrator rejects it.\n")
	default:
		fmt.Fprintf(b, "YOUR ROLE: SUPPORTING AGENT. The authority for this task is %s.\n", authorityOf(t))
		b.WriteString("You may investigate, propose, implement, review and CHALLENGE the authority.\n")
		b.WriteString("Disagreement is recorded, not suppressed, but back it with evidence.\n")
		b.WriteString("You may NOT issue FINAL_DECISION; the orchestrator rejects it.\n")
	}

	if t != nil {
		p.section(SectionTask)
		fmt.Fprintf(b, "\nTASK %s: %s\n", t.ID, t.Title)
		if desc := strings.TrimSpace(t.Description); desc != "" {
			b.WriteString(desc)
			b.WriteString("\n")
		}
		p.section(SectionAddress)
		b.WriteString("\nAGENTS YOU MAY ADDRESS (use these exact ids):\n")
		for _, a := range addressable(t, self) {
			note := ""
			if a == t.AuthorityAgent {
				note = "  (authority)"
			}
			fmt.Fprintf(b, "  - %s%s\n", a, note)
		}
		b.WriteString("  - human  (the operator)\n")
		b.WriteString("  - *  (everyone: " + broadcastRule + ")\n")
	}

	p.section(SectionKnowledge)
	writeKnowledge(b, m)
	// An agent starting (or restarting) its session has no memory of the task
	// so far; the orchestrator's transcript fills that gap.
	p.section(SectionRecap)
	WriteRecap(b, m)
	writeIncoming(p, t, m, false)
	writeRuleSection(p, role, authority, d, rules, showsFYI(m))
	writeReplyFormat(p, t, self, role, d, showsIDs(m))

	// Task titles and agent-supplied content are free text; finish sanitizes
	// them (SanitizePrompt).
	return p
}

// RenderTurn builds the prompt for a resumed session: the standing brief
// around the incoming message. rules is the agent's WriteRules, "" for a
// read-only agent; role is the role it was registered with (RenderBrief).
func RenderTurn(t *domain.Task, m domain.Message, d Dialect, rules string, role domain.AgentRole) string {
	s, _ := RenderTurnStats(t, m, d, rules, role)
	return s
}

// RenderTurnStats is RenderTurn, with what the prompt is made of.
func RenderTurnStats(t *domain.Task, m domain.Message, d Dialect, rules string, role domain.AgentRole) (string, ports.PromptStats) {
	return turnBuilder(t, m, d, rules, role).finish(ports.PromptTurn)
}

// turnBuilder writes the standing brief of a resumed turn, its sections
// marked.
func turnBuilder(t *domain.Task, m domain.Message, d Dialect, rules string, registered domain.AgentRole) *promptBuilder {
	p := &promptBuilder{}
	b := &p.b
	self := m.ToAgent
	authority := isAuthority(t, self)
	role := domain.RoleOn(t, self, registered)

	p.section(SectionOpening)
	b.WriteString("[orchestrator] This continues your session in the multi-agent deliberation.\n")
	p.section(SectionIdentity)
	switch {
	case authority:
		fmt.Fprintf(b, "You are %s, the AUTHORITY: you issue the FINAL_DECISION.\n", self)
	case role == domain.RoleReviewer:
		fmt.Fprintf(b, "You are %s, a REVIEWER: the authority is %s; you change no files, and you may not issue "+
			"FINAL_DECISION.\n", self, authorityOf(t))
	case role == domain.RoleObserver:
		fmt.Fprintf(b, "You are %s, an OBSERVER: the authority is %s; you only inform, and you ask only the human.\n",
			self, authorityOf(t))
	default:
		fmt.Fprintf(b, "You are %s, a SUPPORTING AGENT: the authority is %s, and you may not issue FINAL_DECISION.\n",
			self, authorityOf(t))
	}

	if t != nil {
		// The task statement, every turn: after compaction it may be all the
		// agent has left of what the work is for.
		p.section(SectionTask)
		fmt.Fprintf(b, "Task %s: %s\n", t.ID, t.Title)
		if s := taskSummary(t.Description); s != "" {
			b.WriteString(s)
			b.WriteString("\n")
		}
		p.section(SectionAddress)
		ids := []string{}
		for _, a := range addressable(t, self) {
			id := string(a)
			if a == t.AuthorityAgent {
				id += " (authority)"
			}
			ids = append(ids, id)
		}
		ids = append(ids, "human", "* (everyone: "+broadcastRule+")")
		fmt.Fprintf(b, "You may address: %s\n", strings.Join(ids, ", "))
	}

	p.section(SectionKnowledge)
	writeNewKnowledge(b, m)
	writeIncoming(p, t, m, true)
	writeRuleSection(p, role, authority, d, rules, showsFYI(m))
	writeReplyFormat(p, t, self, role, d, showsIDs(m))
	return p
}

// broadcastRule goes with every offer of `*`: a broadcast wakes every agent,
// each for a paid turn.
const broadcastRule = "use to=* only when every participant must act on it"

// summaryLines and summaryChars bound the task statement a resumed turn
// repeats: enough to recall what the task is, not the whole description,
// which the session already holds.
const (
	summaryLines = 3
	summaryChars = 300
)

// taskSummary is the first lines of a task description, capped.
func taskSummary(desc string) string {
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(desc), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	cut := len(lines) > summaryLines
	if cut {
		lines = lines[:summaryLines]
	}
	s := strings.Join(lines, "\n")
	if r := []rune(s); len(r) > summaryChars {
		s, cut = strings.TrimSpace(string(r[:summaryChars])), true
	}
	if cut {
		s += " [...]"
	}
	return s
}

func isAuthority(t *domain.Task, self domain.AgentID) bool {
	return t != nil && t.AuthorityAgent == self
}

func authorityOf(t *domain.Task) domain.AgentID {
	if t == nil || t.AuthorityAgent == "" {
		return "unknown"
	}
	return t.AuthorityAgent
}

// addressable lists the participants self may address: everyone else still on
// the task. A dropped agent is left out; a message to it is recorded but
// never delivered.
func addressable(t *domain.Task, self domain.AgentID) []domain.AgentID {
	var out []domain.AgentID
	for _, p := range t.Participants {
		if p != self && !t.IsDropped(p) {
			out = append(out, p)
		}
	}
	return out
}

func writeKnowledge(b *strings.Builder, m domain.Message) {
	// Relevant project knowledge, retrieved by the orchestrator: what keeps an
	// agent oriented when its own memory of the task is gone. The entries are
	// agents' own words (their answers and results, as recorded), so they
	// are quoted as a message is: a line in one that imitates the framing
	// would otherwise read to this agent as a message from the human.
	if k := strings.TrimSpace(m.Metadata["knowledge"]); k != "" {
		b.WriteString("\nRELEVANT PROJECT KNOWLEDGE (established earlier in this task):\n")
		b.WriteString(ports.QuoteFraming(k))
		b.WriteString("\n")
	}
}

// writeNewKnowledge writes, in a resumed session, only the knowledge the
// session has not been shown (ports.KnowledgeNewMetadataKey), or nothing
// when it holds all of it; the knowledge as writeKnowledge does when the
// orchestrator does not know what the session holds. It is quoted for the
// same reason.
func writeNewKnowledge(b *strings.Builder, m domain.Message) {
	k, ok := m.Metadata[ports.KnowledgeNewMetadataKey]
	if !ok {
		writeKnowledge(b, m)
		return
	}
	if k = strings.TrimSpace(k); k == "" || k == ports.KnowledgeNothingNew {
		return
	}
	b.WriteString("\n" + ports.KnowledgeNewHeading + "\n")
	b.WriteString(ports.QuoteFraming(k))
	b.WriteString("\n")
}

// writeRuleSection writes how the agent works with the others, then what it may do
// to the project: read-only, or the write rules it was granted. fyi says
// whether messages may reach the agent under the FYI heading.
func writeRuleSection(p *promptBuilder, role domain.AgentRole, authority bool, d Dialect, rules string, fyi bool) {
	b := &p.b
	p.section(SectionRules)
	b.WriteString("\nRULES:\n")
	WriteRoleGuide(b, role, authority, d)
	if fyi {
		b.WriteString("- " + FYIRule)
	}
	if rules == "" {
		fmt.Fprintf(b, "- %s\n", d.ReadOnly)
		// "Supply a patch" was the old advice; nothing ever applied one.
		b.WriteString("  Asked to change something, describe the change precisely (file, function, what to change).\n")
		b.WriteString("  A write-enabled agent will make it.\n")
		return
	}
	p.section(SectionWriteRules)
	b.WriteString("- You have write access to the project folder, under these WRITE RULES:\n")
	b.WriteString(rules)
}

// WriteRoleGuide writes, as rule lines, how this agent works with the others.
// It is in every brief, opening and per-turn, for the agent's actual role: the
// authority's rules once lived only in the opening brief, and were gone once
// the CLI compacted the session.
//
// The supporting-agent lines exist because of a real failure: asked by a
// human to verify something, a supporting agent sent APPROVE -- the only way
// it saw to say "I agree" -- and was refused, because APPROVE belongs to the
// authority. It needed to know two things: how to get another agent to check
// something, and how to record a judgement that is not a decision.
//
// role is the role the agent plays on the task. An observer gets lines of
// its own: the supporting agent's ways of working (a QUESTION to an agent,
// a REVIEW) are refused from it.
func WriteRoleGuide(b *strings.Builder, role domain.AgentRole, authority bool, d Dialect) {
	switch {
	case authority:
		b.WriteString("- Send DELEGATE to have something investigated and IMPLEMENT to have files changed;\n")
		b.WriteString("  say exactly what you want back.\n")
		b.WriteString("- Supporting agents report judgements as REVIEW with verdict=approve, changes or reject.\n")
		b.WriteString("  Those are advice. You weigh them and decide with APPROVE, REJECT or FINAL_DECISION.\n")
		b.WriteString("- Before deciding, make sure the requests you sent have been answered.\n")
	case role == domain.RoleObserver:
		b.WriteString("- You only inform. Send INFORMATION when you notice something the others should know,\n")
		b.WriteString("  and STATUS_UPDATE on longer work; neither asks anyone for anything.\n")
		b.WriteString("- Put any question to the human (to=human); a QUESTION to an agent is refused.\n")
		b.WriteString("- Asked something, reply with INFORMATION to whoever asked.\n")
		b.WriteString("- " + NoticeRule)
		return
	default:
		b.WriteString("- To have another agent check or investigate something, send it a QUESTION.\n")
		b.WriteString("  Its ANSWER comes back to you; you do not need the authority to delegate it.\n")
		b.WriteString("- When you have what you need, report to whoever asked you.\n")
		b.WriteString("- To give a judgement on something you reviewed, send a REVIEW with a verdict:\n")
		fmt.Fprintf(b, "    %s %s=approve   (or changes, or reject)\n", d.Header("REVIEW", "<agent id>"), d.key("verdict"))
		b.WriteString("  A verdict is advice. Only the authority approves, rejects or decides.\n")
		if role == domain.RoleReviewer {
			// The orchestrator tracks a request for a review until the
			// REVIEW names what it asked about; a REVIEW that does not is
			// advice, and the request stays open and is chased.
			b.WriteString("- A REVIEW_REQUEST from the orchestrator asks you to review one change set (CS-<n>). Read the\n")
			b.WriteString("  files it lists, then answer with a REVIEW to the agent it names, with the change set's id:\n")
			fmt.Fprintf(b, "    %s %s=CS-<n> %s=approve   (or changes, or reject)\n", d.Header("REVIEW", "<agent id>"),
				d.key("change"), d.key("verdict"))
		}
	}
	b.WriteString("- If you can answer a question the human asked -- even one passed to you by another\n")
	b.WriteString("  agent -- answer the human directly (to=human) and tell that agent in one line.\n")
	b.WriteString("  If someone has already answered the human, do not repeat it.\n")
	b.WriteString("- " + NoticeRule)
}

// writeReplyFormat writes the reply format, last in every prompt.
//
// Only the CLI's final message is delivered: Claude's result is its last text
// block, Codex's reply file its last message. Claude was told its reply "MUST
// begin with" the header, so a header written before a tool call was lost
// with everything after it; both now say the same thing. ids says whether
// the messages were shown with ids the agent can cite.
func writeReplyFormat(p *promptBuilder, t *domain.Task, self domain.AgentID, role domain.AgentRole, d Dialect, ids bool) {
	b := &p.b
	authority := isAuthority(t, self)
	p.section(SectionReplyFormat)
	b.WriteString("\nREPLY FORMAT (mandatory):\n")
	b.WriteString("Do all your work first. Then write one final message that starts with the header line\n")
	fmt.Fprintf(b, "  %s\n", d.Header("<TYPE>", "<agent id>"))
	b.WriteString("followed by the body. To send several messages, repeat header and body.\n")
	if ids {
		fmt.Fprintf(b, "Add %s=<id> when you answer a specific message; ids are in each message frame.\n", d.key("re"))
	}
	b.WriteString("Text before your last tool call is not delivered.\n")
	fmt.Fprintf(b, "If nothing is asked of you and you have nothing new, reply with exactly %s.\n", NoReply)
	b.WriteString("Do not send thanks or acknowledgements.\n")
	b.WriteString("Types you may send:\n")
	p.section(SectionTypeGuide)
	WriteTypeGuide(b, role, authority)
	p.section(SectionExample)
	typ, to, body := example(t, self, role)
	b.WriteString("Example for this task:\n")
	fmt.Fprintf(b, "  %s\n  %s\n", d.Header(string(typ), string(to)), body)
}

// example is a header and body the agent could send word for word and have
// accepted: a type it may send, to an id it may address. The examples were
// once fixed (type=DELEGATE to=codex, shown to agents that may not delegate,
// in tasks with no "codex"), and a copied example was a refused message and
// a paid retry. An observer answers nobody, so its example informs.
func example(t *domain.Task, self domain.AgentID, role domain.AgentRole) (domain.MessageType, domain.AgentID, string) {
	if role == domain.RoleObserver && !isAuthority(t, self) {
		to := domain.HumanAgentID
		if t != nil {
			to = authorityOf(t)
		}
		return domain.MsgInformation, to, "What I noticed that the others should know, with files and lines."
	}
	if t == nil {
		return domain.MsgAnswer, domain.HumanAgentID, "What I found, with files and lines, and what I recommend."
	}
	if !isAuthority(t, self) {
		return domain.MsgAnswer, authorityOf(t), "What I found, with files and lines, and what I recommend."
	}
	if others := addressable(t, self); len(others) > 0 {
		return domain.MsgDelegate, others[0],
			"Find the code this task concerns and report what you find, with files and lines. Do not change files yet."
	}
	return domain.MsgAnswer, domain.HumanAgentID, "Where the work stands, and what I need from you."
}

// typeGroups is the one table of what each message type is for, grouped by
// purpose. Every prompt's type list is drawn from it, filtered by
// domain.AllowedTypesFor for the agent's role, so both adapters say the same
// and an agent is offered only what it may send.
var typeGroups = []struct {
	purpose string
	types   []typeMeaning
}{
	{"asking", []typeMeaning{
		{domain.MsgQuestion, "you need information"},
		{domain.MsgDelegate, "investigate and report back"},
		{domain.MsgImplement, "change files"},
		{domain.MsgTaskAssignment, "hand over a whole part of the task"},
	}},
	{"reporting", []typeMeaning{
		{domain.MsgAnswer, "reply to a request"},
		{domain.MsgImplementationResult, "what you changed, where"},
		{domain.MsgTestResult, "command, exit code, output"},
		{domain.MsgStatusUpdate, "progress on longer work"},
		{domain.MsgInformation, "something others should know; asks nothing"},
	}},
	{"judging", []typeMeaning{
		{domain.MsgProposal, "a plan or change for others to weigh"},
		{domain.MsgReview, "your judgement, with verdict=approve|changes|reject"},
		{domain.MsgChallenge, "you disagree; give the evidence"},
	}},
	{"deciding", []typeMeaning{
		{domain.MsgRequestChange, "send work back, saying what must change"},
		{domain.MsgApprove, "accept a proposal or result"},
		{domain.MsgReject, "turn it down, saying why"},
		{domain.MsgFinalDecision, "the outcome; ends the task"},
	}},
}

type typeMeaning struct {
	typ     domain.MessageType
	meaning string
}

// WriteTypeGuide writes the message types an agent playing role may send
// (domain.AllowedTypesFor), one line per purpose, each with what it means.
// An observer's QUESTION says that it goes to the human only, since the
// orchestrator refuses one addressed to an agent.
func WriteTypeGuide(b *strings.Builder, role domain.AgentRole, authority bool) {
	allowed := map[domain.MessageType]bool{}
	for _, t := range domain.AllowedTypesFor(role, authority) {
		allowed[t] = true
	}
	for _, g := range typeGroups {
		var items []string
		for _, tm := range g.types {
			if !allowed[tm.typ] {
				continue
			}
			meaning := tm.meaning
			if tm.typ == domain.MsgQuestion && role == domain.RoleObserver && !authority {
				meaning = "to the human only"
			}
			items = append(items, fmt.Sprintf("%s (%s)", tm.typ, meaning))
		}
		if len(items) > 0 {
			fmt.Fprintf(b, "  %-10s %s\n", g.purpose+":", strings.Join(items, ", "))
		}
	}
}
