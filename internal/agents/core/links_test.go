package core

import (
	"slices"
	"strings"
	"testing"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// TestParseReKeysBothDialects: re=, change= and refs= are read from a
// Claude header and from a Codex one in capitals, as written: the
// orchestrator checks them against the task.
func TestParseReKeysBothDialects(t *testing.T) {
	for _, tc := range []struct{ marker, reply string }{
		{"@@ORCH", "@@ORCH type=REVIEW to=opus verdict=approve re=M3 change=CS-7 refs=M1,MSG-abc\nLooks right."},
		{"##CODEX", "##CODEX TYPE=REVIEW TO=opus VERDICT=approve RE=M3 CHANGE=CS-7 REFS=\"M1, MSG-abc\"\nLooks right."},
	} {
		msgs, err := ParseReply(tc.reply, tc.marker, "test")
		if err != nil || len(msgs) != 1 {
			t.Fatalf("%s: %v %+v", tc.marker, err, msgs)
		}
		m := msgs[0]
		if m.InReplyTo != "M3" || m.Metadata[domain.MetaChange] != "CS-7" || m.Metadata[domain.MetaVerdict] != "approve" ||
			!slices.Equal(m.Refs, []domain.MessageID{"M1", "MSG-abc"}) || m.Content != "Looks right." {
			t.Errorf("%s: %+v", tc.marker, m)
		}
	}
	msgs, _ := ParseReply("@@ORCH type=ANSWER to=opus\nNo links.", "@@ORCH", "test")
	if m := msgs[0]; m.InReplyTo != "" || m.Refs != nil || m.Metadata != nil {
		t.Errorf("a header without the keys has no links: %+v", m)
	}
}

// TestInReplyToStillAccepted: in_reply_to=, the key's first name, is read
// as re=, and re= wins when a header has both.
func TestInReplyToStillAccepted(t *testing.T) {
	for reply, want := range map[string]domain.MessageID{
		"@@ORCH type=ANSWER to=opus in_reply_to=MSG-1\nYes.":         "MSG-1",
		"@@ORCH type=ANSWER to=opus in-reply-to=M2\nYes.":            "M2",
		"@@ORCH type=ANSWER to=opus re=M4 in_reply_to=M2\nYes.":      "M4",
		"@@ORCH type=ANSWER to=opus in_reply_to=M2 re=M4\nYes.":      "M4",
		"##CODEX TYPE=ANSWER TO=opus IN_REPLY_TO=MSG-9\nYes.":        "MSG-9",
		"##CODEX TYPE=ANSWER TO=opus prose follows re=M4 here\nYes.": "",
	} {
		marker := reply[:strings.IndexByte(reply, ' ')]
		msgs, err := ParseReply(reply, marker, "test")
		if err != nil || len(msgs) != 1 || msgs[0].InReplyTo != want {
			t.Errorf("%q: %v %+v, want re %q", reply, err, msgs, want)
		}
	}
}

// TestShortIDsInSingleFrames: a delivery marked for short ids ends its
// frame with the message's short id, or its full id when it was recorded
// before short ids, and quotes after it what the sender referred to. The
// reply format says how to cite an id, in the agent's dialect. Unmarked,
// none of it is written.
func TestShortIDsInSingleFrames(t *testing.T) {
	t0 := goldenTask()
	m := domain.Message{ID: "MSG-77", ShortID: "M7", FromAgent: "opus-1", ToAgent: "codex-1", Type: domain.MsgQuestion,
		Content: "Which handler clears it?", Metadata: map[string]string{ports.ShortIDsMetadataKey: "on",
			ports.RefsMetadataKey: "Referenced M2 (ANSWER from sonnet-1, 10:02): In auth/logout.go:41."}}
	got := RenderTurn(t0, m, codexDialect, "", domain.RoleImplementer)
	for _, want := range []string{
		"--- INCOMING QUESTION FROM opus-1 · M7 ---\nWhich handler clears it?\n--- END ---\n" +
			"Referenced M2 (ANSWER from sonnet-1, 10:02): In auth/logout.go:41.\n",
		"Add RE=<id> when you answer a specific message; ids are in each message frame.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}

	old := m
	old.ShortID, old.Metadata = "", map[string]string{ports.ShortIDsMetadataKey: "on"}
	if got := RenderBrief(t0, old, testDialect, "", domain.RoleImplementer); !strings.Contains(got, "--- INCOMING QUESTION FROM opus-1 · MSG-77 ---") ||
		!strings.Contains(got, "Add re=<id> when") {
		t.Errorf("a message with no short id shows its id:\n%s", got)
	}

	notice := domain.Message{ID: "MSG-78", ShortID: "M8", FromAgent: domain.OrchestratorID, ToAgent: "codex-1",
		Type: domain.MsgError, Content: "Your reply could not be read.", Metadata: map[string]string{ports.ShortIDsMetadataKey: "on"}}
	if got := RenderTurn(t0, notice, codexDialect, "", domain.RoleImplementer); !strings.Contains(got, "--- NOTICE FROM orchestrator · M8 ---") {
		t.Errorf("a notice shows its id:\n%s", got)
	}

	off := m
	off.Metadata = nil
	got = RenderTurn(t0, off, codexDialect, "", domain.RoleImplementer)
	if strings.Contains(got, "M7") || strings.Contains(got, "MSG-77") || strings.Contains(got, "RE=<id>") ||
		strings.Contains(got, "Referenced") {
		t.Errorf("unmarked, no ids are shown:\n%s", got)
	}
}
