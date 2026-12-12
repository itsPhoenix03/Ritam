package orchestrator_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// stored finds the first recorded message of task id that has text in it,
// nil when there is none yet. Scripts call it from the agents' goroutines,
// so it reports nothing through t.
func stored(h *harness, id domain.TaskID, text string) *domain.Message {
	msgs, err := h.store.Messages.ListByTask(context.Background(), id)
	if err != nil {
		return nil
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, text) {
			return m
		}
	}
	return nil
}

// shortOf is the short id of the message with text in it, "" when none.
func shortOf(h *harness, id domain.TaskID, text string) string {
	if m := stored(h, id, text); m != nil {
		return m.ShortID
	}
	return ""
}

// TestReBindsLedgerExactly: opus asks codex two questions; codex answers
// the second, naming it with re= by its short id. That answer closes the
// second question only, and the first is still owed. Without re= the same
// answer closes both, as an answer always has.
func TestReBindsLedgerExactly(t *testing.T) {
	for _, pinned := range []bool{true, false} {
		name := "without re"
		if pinned {
			name = "with re"
		}
		t.Run(name, func(t *testing.T) {
			var h *harness
			var task *domain.Task
			opus := fake.New("opus", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
				if in.Type == domain.MsgTaskAssignment {
					return fake.Reply(fake.Header(domain.MsgQuestion, "codex", "Q-ONE: where is the cookie set?") +
						fake.Header(domain.MsgQuestion, "codex", "Q-TWO: where is it cleared?"))
				}
				return fake.Turn{}
			})
			codex := fake.New("codex", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
				if !strings.Contains(in.Content, "Q-TWO") {
					return fake.Turn{}
				}
				header := fake.Marker + " type=ANSWER to=opus"
				if pinned {
					header += " re=" + shortOf(h, task.ID, "Q-TWO")
				}
				return fake.Reply(header + "\nCleared in auth/logout.go:41.\n")
			})
			gw := newGateway()
			gw.add(opus, domain.RoleAuthority)
			gw.add(codex, domain.RoleImplementer)
			h = newHarness(t, defaultLimits(), time.Minute, gw)
			orchestrator.SetCommunicationForTest(h.orch, orchestrator.Communication{ShortIDs: true})
			task = createTask(t, h, "opus", "opus", "codex")
			done := runInBackground(h, task.ID)
			waitFor(t, func() bool { return stored(h, task.ID, "Cleared in") != nil })
			endRun(t, h, task.ID, done)

			history, _ := h.store.Messages.ListByTask(context.Background(), task.ID)
			answer, two := stored(h, task.ID, "Cleared in"), stored(h, task.ID, "Q-TWO")
			var one, second *domain.Request
			for _, r := range domain.BuildLedger(history) {
				switch {
				case strings.Contains(r.Message.Content, "Q-ONE"):
					one = &r
				case strings.Contains(r.Message.Content, "Q-TWO"):
					second = &r
				}
			}
			if one == nil || second == nil {
				t.Fatalf("both questions are requests: %v %v", one, second)
			}
			if second.Open() || second.Answer.ID != answer.ID {
				t.Errorf("the answer answers Q-TWO: %+v", second)
			}
			if pinned {
				if answer.InReplyTo != two.ID || !one.Open() {
					t.Errorf("re= names Q-TWO (%s) only: re %q, Q-ONE open %v", two.ID, answer.InReplyTo, one.Open())
				}
			} else if one.Open() || answer.InReplyTo != "" {
				t.Errorf("an answer naming nothing closes both: Q-ONE open %v, re %q", one.Open(), answer.InReplyTo)
			}
		})
	}
}

// TestReInvalidIsProtocolNoteNotRejection: codex's answer names a message
// that does not exist (re=), one that does not and one it was never sent
// (refs=), and no change set (change=). The answer still reaches opus, with
// those links dropped; codex is told what was wrong, as with any reply only
// partly understood, and nothing is refused.
func TestReInvalidIsProtocolNoteNotRejection(t *testing.T) {
	var h *harness
	var task *domain.Task
	opus := fake.New("opus", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		if in.Type == domain.MsgTaskAssignment {
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Find where the cookie is cleared."))
		}
		return fake.Turn{}
	})
	codex := fake.New("codex", func(n int, _ *domain.Task, in domain.Message) fake.Turn {
		if n > 1 {
			return fake.Turn{}
		}
		assignment := shortOf(h, task.ID, "Task "+string(task.ID))
		return fake.Reply(fake.Marker + " type=ANSWER to=opus re=M99 refs=M98," + assignment + " change=bogus\n" +
			"Here it is: auth/logout.go:41.\n")
	})
	gw := newGateway()
	gw.add(opus, domain.RoleAuthority)
	gw.add(codex, domain.RoleImplementer)
	h = newHarness(t, defaultLimits(), time.Minute, gw)
	task = createTask(t, h, "opus", "opus", "codex")
	done := runInBackground(h, task.ID)
	waitFor(t, func() bool {
		for _, m := range opus.Received() {
			if strings.Contains(m.Content, "Here it is") {
				return true
			}
		}
		return false
	})
	waitFor(t, func() bool { return len(codex.Received()) == 2 })
	endRun(t, h, task.ID, done)

	answer := stored(h, task.ID, "Here it is")
	if answer.InReplyTo != "" || answer.Refs != nil || answer.Metadata[domain.MetaChange] != "" {
		t.Errorf("the links that do not hold are dropped: %+v", answer)
	}
	problems := answer.Metadata[ports.ProtocolProblemsMetadataKey]
	for _, want := range []string{"re=M99 names no message of this task", "refs: M98 names no message of this task",
		"is not a message you sent or were sent", "change=bogus is not a change set id"} {
		if !strings.Contains(problems, want) {
			t.Errorf("the problems name %q: %s", want, problems)
		}
	}
	notice := codex.Received()[1]
	if notice.Type != domain.MsgError || notice.Metadata[domain.MetaReason] != "partial-reply" ||
		!strings.Contains(notice.Content, "re=M99") {
		t.Errorf("codex is told: %+v", notice)
	}
	partial, refused := false, false
	for _, e := range h.snapshot() {
		switch {
		case e.Type == domain.EvtValidationRejected && e.Details["kind"] == "PARTIAL_REPLY":
			partial = true
		case e.Type == domain.EvtAuthorityViolation, e.Type == domain.EvtValidationRejected:
			refused = true
		}
	}
	if !partial || refused {
		t.Errorf("a partial reply, nothing refused: partial %v refused %v", partial, refused)
	}
}

// TestRefsExcerptOnlyIfUnseen: opus delegates to sonnet, referring to
// codex's answer, which sonnet was not sent, and to its own earlier note
// to sonnet. Sonnet's delivery quotes the answer and not the note. With
// short ids switched off, the reference is still recorded but nothing is
// quoted and no id is shown.
func TestRefsExcerptOnlyIfUnseen(t *testing.T) {
	for _, on := range []bool{true, false} {
		name := "short ids off"
		if on {
			name = "short ids on"
		}
		t.Run(name, func(t *testing.T) {
			var h *harness
			var task *domain.Task
			opus := fake.New("opus", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
				switch {
				case in.Type == domain.MsgTaskAssignment:
					return fake.Reply(fake.Header(domain.MsgInformation, "sonnet", "I-SONNET: the bug is in logout.") +
						fake.Header(domain.MsgDelegate, "codex", "D-CODEX: find where the cookie is set."))
				case strings.Contains(in.Content, "A-CODEX"):
					refs := shortOf(h, task.ID, "A-CODEX") + "," + shortOf(h, task.ID, "I-SONNET")
					return fake.Reply(fake.Marker + " type=DELEGATE to=sonnet refs=" + refs + "\n" +
						"D-SONNET: check the admin logout against this.\n")
				}
				return fake.Turn{}
			})
			codex := fake.New("codex", fake.Steps(fake.Reply(fake.Header(domain.MsgAnswer, "opus",
				"A-CODEX: the cookie is set in auth/login.go:18 with Path=/."))))
			sonnet := fake.New("sonnet", func(int, *domain.Task, domain.Message) fake.Turn { return fake.Turn{} })
			gw := newGateway()
			gw.add(opus, domain.RoleAuthority)
			gw.add(codex, domain.RoleImplementer)
			gw.add(sonnet, domain.RoleImplementer)
			h = newHarness(t, defaultLimits(), time.Minute, gw)
			orchestrator.SetCommunicationForTest(h.orch, orchestrator.Communication{ShortIDs: on})
			task = createTask(t, h, "opus", "opus", "codex", "sonnet")
			done := runInBackground(h, task.ID)
			var got *domain.Message
			waitFor(t, func() bool {
				for _, m := range sonnet.Received() {
					if strings.Contains(m.Content, "D-SONNET") {
						got = &m
						return true
					}
				}
				return false
			})
			endRun(t, h, task.ID, done)

			delegate, answer := stored(h, task.ID, "D-SONNET"), stored(h, task.ID, "A-CODEX")
			if len(delegate.Refs) != 2 || delegate.Refs[0] != answer.ID {
				t.Errorf("the references are recorded either way: %v", delegate.Refs)
			}
			quoted := got.Metadata[ports.RefsMetadataKey]
			if !on {
				if quoted != "" || got.Metadata[ports.ShortIDsMetadataKey] != "" {
					t.Errorf("switched off, nothing is quoted or marked: %v", got.Metadata)
				}
				return
			}
			want := "Referenced " + answer.ShortID + " (ANSWER from codex, " + answer.Timestamp.Format("15:04") +
				"): A-CODEX: the cookie is set in auth/login.go:18 with Path=/."
			if quoted != want || got.Metadata[ports.ShortIDsMetadataKey] == "" {
				t.Errorf("sonnet is shown the answer it was not sent, and not the note it was:\n got %q\nwant %q",
					quoted, want)
			}
		})
	}
}
