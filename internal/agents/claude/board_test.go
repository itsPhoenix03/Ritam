package claude

import (
	"strings"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// TestBoardFullAfterSessionChange: what changed on the team board is shown
// only in a session that holds the boards before it. A turn that starts a
// new session, or rebuilds one the CLI lost, is shown the full board
// whatever the orchestrator attached, and says so in its prompt's mode.
func TestBoardFullAfterSessionChange(t *testing.T) {
	task := &domain.Task{ID: "TASK-1", AuthorityAgent: "opus", Participants: []domain.AgentID{"opus", "codex"}}
	full := "id     state\nopus   working\ncodex  idle"
	changes := ports.TeamChangesHeading + "\nid    state\nopus  working\n(unchanged: codex idle)"
	m := domain.Message{FromAgent: "opus", ToAgent: "codex", Type: domain.MsgImplement, Content: "Fix it.",
		Metadata: map[string]string{ports.TeamMetadataKey: full, ports.TeamDeltaMetadataKey: changes}}
	for _, tc := range []struct {
		resuming, rebuilt bool
		mode              string
	}{
		{false, false, ports.PromptBrief},
		{false, true, ports.PromptRebuilt},
	} {
		p, st := renderFor(task, m, "", domain.RoleImplementer, tc.resuming, tc.rebuilt)
		if st.Mode != tc.mode || strings.Contains(p, ports.TeamChangesHeading) || !strings.Contains(p, full) {
			t.Errorf("a %s session is not shown the full board (mode %q):\n%s", tc.mode, st.Mode, p)
		}
	}
	p, st := renderFor(task, m, "", domain.RoleImplementer, true, false)
	if st.Mode != ports.PromptTurn || !strings.Contains(p, changes) || strings.Contains(p, full) {
		t.Errorf("a resumed session is not shown the changes alone (mode %q):\n%s", st.Mode, p)
	}
}
