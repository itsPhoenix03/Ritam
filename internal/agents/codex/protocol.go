package codex

import (
	"ritam/internal/agents/core"
	"ritam/internal/domain"
	"ritam/internal/ports"
)

// headerMarker is the reply header the orchestrator asks Codex to emit.
//
// It differs from the Claude adapter's marker deliberately. The two CLIs are
// independent applications, and giving each its own wire convention keeps a
// change to one from silently altering how the other is parsed.
const headerMarker = "##CODEX"

// dialect is how Codex's briefs write the header (keys in capitals, as they
// always have been) and describe its read-only sandbox; the rest of the brief
// is shared with Claude (core.RenderBrief).
var dialect = core.Dialect{
	Marker:    headerMarker,
	UpperKeys: true,
	ReadOnly: "You are READ-ONLY, in the read-only sandbox: you can inspect files, but you cannot edit " +
		"anything or make network calls.",
}

// PromptDialect is the dialect Codex's prompts are written in, for what renders
// them outside the adapter: the replay benchmark measures them.
func PromptDialect() core.Dialect { return dialect }

// renderPrompt is the full brief passed to `codex exec` for a new thread,
// for an agent registered as an implementer: the agent's role and
// authority, the task, the exact ids it may address, any shared knowledge
// the orchestrator retrieved, the rules and the reply format. writeRules is
// the agent's core.WriteRules, "" when it is read-only.
func renderPrompt(t *domain.Task, m domain.Message, writeRules string) string {
	return core.RenderBrief(t, m, dialect, writeRules, domain.RoleImplementer)
}

// renderTurn is the standing brief for a resumed thread, for an agent
// registered as an implementer.
func renderTurn(t *domain.Task, m domain.Message, writeRules string) string {
	return core.RenderTurn(t, m, dialect, writeRules, domain.RoleImplementer)
}

// renderFor is the prompt a turn sends, with what it is made of: the
// standing brief when the thread is resumed, else the full brief, for a new
// thread or one that replaces a thread Codex lost or that was made outside
// the workspace. role is the role the agent was registered with.
func renderFor(t *domain.Task, m domain.Message, writeRules string, role domain.AgentRole, resuming, rebuilt bool) (string, ports.PromptStats) {
	if resuming {
		return core.RenderTurnStats(t, m, dialect, writeRules, role)
	}
	s, st := core.RenderBriefStats(t, m, dialect, writeRules, role)
	if rebuilt {
		st.Mode = ports.PromptRebuilt
	}
	return s, st
}

// parseOutput parses the `##CODEX` reply header format back into protocol
// messages (see core.ParseReply).
func parseOutput(raw string) ([]domain.Message, error) {
	return core.ParseReply(raw, headerMarker, "codex adapter")
}
