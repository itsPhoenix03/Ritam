package orchestrator_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ritam/internal/agents/fake"
	"ritam/internal/domain"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
)

// The orchestrator choosing who reviews each change set, and asking them
// with nobody asking it to.

// kinded is a fake agent that says it runs a CLI of another kind than the
// fake's own: the choice of reviewers reads it.
type kinded struct {
	*fake.Agent
	kind domain.AgentKind
}

func (k kinded) Kind() domain.AgentKind { return k.kind }

// saysNothing says nothing, whatever it is handed.
func saysNothing(int, *domain.Task, domain.Message) fake.Turn { return fake.Turn{} }

// answeringReviews is a script that answers each review request it is handed
// with verdict's verdict on the change set (as CS-1 names it): "" says
// nothing, and "fail" fails the turn for want of a login, which drops a
// supporting agent from the task.
func answeringReviews(verdict func(cs string) string) fake.Script {
	return func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		var reply strings.Builder
		done := map[string]bool{}
		for _, m := range askedReview.FindAllStringSubmatch(in.Content, -1) {
			to, cs := m[1], m[2]
			if done[cs] {
				continue
			}
			done[cs] = true
			switch v := verdict(cs); v {
			case "":
			case "fail":
				return fake.Failing(domain.FailureAuth)
			default:
				fmt.Fprintf(&reply, "%s type=%s to=%s change=%s verdict=%s\nRead %s.\n", fake.Marker, domain.MsgReview,
					to, cs, v, cs)
			}
		}
		if reply.Len() == 0 {
			return fake.Turn{}
		}
		return fake.Reply(reply.String())
	}
}

// always gives the same verdict on every change set.
func always(v string) func(string) string { return func(string) string { return v } }

// pickAgent is one agent of a pick run besides opus and codex.
type pickAgent struct {
	id      domain.AgentID
	kind    domain.AgentKind
	role    domain.AgentRole
	verdict func(cs string) string
}

// pickOpts shape a pick run.
type pickOpts struct {
	others []pickAgent
	// policy edits the task's review policy, the default to start with:
	// one approval, its reviewers left to the orchestrator.
	policy func(p *domain.ReviewPolicy)
	// settle is Deps.ReviewSettle; 0 asks at once.
	settle time.Duration
	// changes are the files of each change set codex makes, one each time
	// it is delegated to; opus delegates again on each of its answers
	// until it has made them all, unless again is set. nil: one change.
	changes [][]domain.FileChange
	// again, when set, has codex make its next change on what it is handed
	// besides a delegation, such as a review.
	again func(in domain.Message) bool
	// hold, when set, runs before codex makes its n-th change (from 1).
	hold    func(n int)
	checker ports.ChangeChecker
}

// pickRun is a run in which the orchestrator chooses who reviews codex's
// changes: opus, a claude-code agent, is the authority; codex, a codex
// agent, changes files each time it is delegated to; and the others answer
// the review requests they are handed.
type pickRun struct {
	*checkRun
	mu   sync.Mutex
	made int
}

func newPickRun(t *testing.T, o pickOpts) *pickRun {
	t.Helper()
	r := &pickRun{checkRun: &checkRun{done: make(chan error, 1)}}
	if o.changes == nil {
		o.changes = [][]domain.FileChange{cookieFiles(1)}
	}
	if o.checker == nil {
		o.checker = answering(nil, nil)
	}
	made := func() int {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.made
	}
	r.opus = fake.New("opus", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Fix the cookie handling."))
		case o.again == nil && got(in, domain.MsgAnswer, "codex") && made() < len(o.changes):
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Clear it on expiry too."))
		}
		return fake.Turn{}
	})
	r.codex = fake.New("codex", func(_ int, task *domain.Task, in domain.Message) fake.Turn {
		if !got(in, domain.MsgDelegate, "opus") && (o.again == nil || !o.again(in)) {
			return fake.Turn{}
		}
		r.mu.Lock()
		if r.made == len(o.changes) {
			r.mu.Unlock()
			return fake.Turn{}
		}
		files := o.changes[r.made]
		r.made++
		n := r.made
		r.mu.Unlock()
		if o.hold != nil {
			o.hold(n)
		}
		cs := storeFiles(t, r.h, task.ID, "codex", files)
		return fake.Turn{Reply: codexAnswer.Reply, Usage: &ports.Usage{InputTokens: 10, CostUSD: 0.01, ChangeSet: cs}}
	})
	gw := newGateway()
	gw.add(kinded{r.opus, domain.AgentKindClaudeCode}, domain.RoleAuthority)
	gw.add(kinded{r.codex, domain.AgentKindCodex}, domain.RoleImplementer)
	ids := []domain.AgentID{"opus", "codex"}
	for _, a := range o.others {
		gw.add(kinded{fake.New(a.id, answeringReviews(a.verdict)), a.kind}, a.role)
		ids = append(ids, a.id)
	}
	r.h = newHarnessOnWith(t, gw, gw, nil, []time.Duration{20 * time.Millisecond}, func(d *orchestrator.Deps) {
		d.Checker = o.checker
		d.IdleTimeout = 10 * time.Second
		d.ReviewSettle = cmp.Or(o.settle, orchestrator.NoReviewSettle)
		gatesOn(d)
	})
	p := domain.DefaultReviewPolicy()
	if o.policy != nil {
		o.policy(&p)
	}
	task, err := r.h.orch.CreateTask(context.Background(), ports.CreateTaskInput{
		Title:        "Fix the authentication cookie bug",
		Description:  "Logged-out users keep an authenticated session cookie.",
		Authority:    "opus",
		Participants: ids,
		Review:       &p,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.task = task
	return r
}

// eventOnce closes the channel it returns once h has seen an event of
// type tp that ok holds true for (any, with ok nil).
func eventOnce(h *harness, tp domain.EventType, ok func(e domain.Event) bool) <-chan struct{} {
	ch := make(chan struct{})
	var once sync.Once
	h.orch.Events.Subscribe(func(e domain.Event) {
		if e.Type == tp && (ok == nil || ok(e)) {
			once.Do(func() { close(ch) })
		}
	})
	return ch
}

// requested are task's review requests in the order they were sent, each
// as "agent CS-1".
func requested(t *testing.T, h *harness, task domain.TaskID) []string {
	t.Helper()
	var out []string
	for _, m := range reviewRequests(t, h, task) {
		out = append(out, string(m.ToAgent)+" "+m.Metadata[domain.MetaChange])
	}
	return out
}

// shortChase has an unanswered request reminded, and closed, within a
// fraction of a second.
func shortChase(t *testing.T) {
	orchestrator.SetHumanAnswerGrace(100 * time.Millisecond)
	orchestrator.SetFollowUpSettleInterval(50 * time.Millisecond)
	t.Cleanup(func() {
		orchestrator.SetHumanAnswerGrace(45 * time.Second)
		orchestrator.SetFollowUpSettleInterval(2 * time.Second)
	})
}

// indexOf is the place in h's events of the first that ok holds true for,
// -1 for none.
func indexOf(h *harness, ok func(e domain.Event) bool) int {
	return slices.IndexFunc(h.snapshot(), ok)
}

// TestReviewerOrder: the reviewers the policy names come first, in its
// order; then the agents whose role is REVIEWER, registered or on the
// task; then the other agents that are not the authority, those of
// another kind than the author's first; then the authority. In a run, the
// first of them are asked, as many as approvals are needed, as soon as
// the change set is checked.
func TestReviewerOrder(t *testing.T) {
	ctx := context.Background()
	gw := newGateway()
	for _, a := range []pickAgent{
		{id: "opus", kind: domain.AgentKindClaudeCode, role: domain.RoleAuthority},
		{id: "cx", kind: domain.AgentKindCodex, role: domain.RoleImplementer},
		{id: "cc", kind: domain.AgentKindClaudeCode, role: domain.RoleImplementer},
		{id: "codex", kind: domain.AgentKindCodex, role: domain.RoleImplementer},
		{id: "named", kind: domain.AgentKindCodex, role: domain.RoleImplementer},
		{id: "rev", kind: domain.AgentKindCodex, role: domain.RoleReviewer},
	} {
		gw.add(kinded{fake.New(a.id, saysNothing), a.kind}, a.role)
	}
	h := newHarnessOnWith(t, gw, gw, nil, nil, gatesOn)
	for _, tc := range []struct {
		name   string
		named  []domain.AgentID
		roles  map[domain.AgentID]domain.AgentRole
		author domain.AgentID
		want   []domain.AgentID
	}{
		{name: "named first", named: []domain.AgentID{"named"}, author: "codex",
			want: []domain.AgentID{"named", "rev", "cc", "cx", "opus"}},
		{name: "none named", author: "codex",
			want: []domain.AgentID{"rev", "cc", "cx", "named", "opus"}},
		{name: "a reviewer on the task", author: "codex", roles: map[domain.AgentID]domain.AgentRole{"cx": domain.RoleReviewer},
			want: []domain.AgentID{"cx", "rev", "cc", "named", "opus"}},
		{name: "an author of the other kind", named: []domain.AgentID{"named"}, author: "cc",
			want: []domain.AgentID{"named", "rev", "cx", "codex", "opus"}},
		{name: "the authority named", named: []domain.AgentID{"opus", "cx"}, author: "codex",
			want: []domain.AgentID{"opus", "cx", "rev", "cc", "named"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := domain.DefaultReviewPolicy()
			p.Reviewers = tc.named
			task, err := h.orch.CreateTask(ctx, ports.CreateTaskInput{Title: "Order", Description: "Who reviews first.",
				Authority: "opus", Participants: []domain.AgentID{"opus", "cx", "cc", "codex", "named", "rev"},
				Review: &p, Roles: tc.roles})
			if err != nil {
				t.Fatal(err)
			}
			cs := addChangeSet(t, h, task.ID, func(cs *domain.ChangeSet) { cs.AgentID = tc.author })
			if got := h.orch.ReviewersToAskForTest(ctx, cs.ID); !slices.Equal(got, tc.want) {
				t.Errorf("order %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("the first two asked", func(t *testing.T) {
		r := newPickRun(t, pickOpts{
			others: []pickAgent{
				{id: "cx", kind: domain.AgentKindCodex, role: domain.RoleImplementer, verdict: always("approve")},
				{id: "cc", kind: domain.AgentKindClaudeCode, role: domain.RoleImplementer, verdict: always("approve")},
				{id: "named", kind: domain.AgentKindCodex, role: domain.RoleImplementer, verdict: always("approve")},
				{id: "rev", kind: domain.AgentKindCodex, role: domain.RoleReviewer, verdict: always("approve")},
			},
			policy: func(p *domain.ReviewPolicy) { p.Required, p.Reviewers = 2, []domain.AgentID{"named"} },
		})
		r.start()
		waitFor(t, func() bool { return len(r.h.eventsFor(domain.EvtChangeReviewed, r.task.ID)) == 2 })
		time.Sleep(100 * time.Millisecond)
		r.pause(t)
		if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"named CS-1", "rev CS-1"}) {
			t.Errorf("asked %v", got)
		}
		if i, j := indexOf(r.h, func(e domain.Event) bool { return e.Type == domain.EvtChangeChecked }),
			indexOf(r.h, func(e domain.Event) bool { return e.Type == domain.EvtChangeReviewRequested }); i < 0 || j < i {
			t.Errorf("asked (event %d) before the change set was checked (event %d)", j, i)
		}
	})
}

// TestAbandonedReviewReassigned: a reviewer that leaves its request
// unanswered after a reminder, or is dropped with it open, is replaced by
// the next agent in order, which is asked at once; the first is not asked
// again for the same change.
func TestAbandonedReviewReassigned(t *testing.T) {
	shortChase(t)
	for _, tc := range []struct{ name, first string }{{"unanswered", ""}, {"dropped", "fail"}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPickRun(t, pickOpts{others: []pickAgent{
				{id: "sonnet", kind: domain.AgentKindClaudeCode, role: domain.RoleReviewer, verdict: always(tc.first)},
				{id: "haiku", kind: domain.AgentKindClaudeCode, role: domain.RoleImplementer, verdict: always("approve")},
			}})
			reviewed := eventOnce(r.h, domain.EvtChangeReviewed, nil)
			r.start()
			wait10(reviewed)
			time.Sleep(100 * time.Millisecond)
			r.pause(t)
			if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"sonnet CS-1", "haiku CS-1"}) {
				t.Fatalf("asked %v", got)
			}
			closed := indexOf(r.h, func(e domain.Event) bool {
				return e.Type == domain.EvtRequestAbandoned && e.AgentID == "sonnet"
			})
			next := indexOf(r.h, func(e domain.Event) bool {
				return e.Type == domain.EvtChangeReviewRequested && e.Details["reviewer"] == "haiku"
			})
			if closed < 0 || next < closed {
				t.Errorf("haiku asked (event %d) before sonnet's request was closed (event %d)", next, closed)
			}
			if tc.first == "fail" && !r.state(t).IsDropped("sonnet") {
				t.Error("sonnet was not dropped")
			}
			reports, err := r.h.orch.GateReports(context.Background(), r.task.ID)
			if err != nil || len(reports) != 1 || !reports[0].Passed() {
				t.Errorf("gates %v %+v", err, reports)
			}
		})
	}
}

// soloOpts shape a solo run.
type soloOpts struct {
	policy func(p *domain.ReviewPolicy)
	// others are the task's agents besides codex, by their role on it,
	// each answering review requests as verdict says; codex answers those
	// it is handed the same way.
	others  map[domain.AgentID]domain.AgentRole
	verdict func(cs string) string
	// stored are the change sets stored before the run starts, each as
	// its edit leaves it; with none, codex changes files at its
	// assignment.
	stored  []func(cs *domain.ChangeSet)
	checker ports.ChangeChecker
	// settle is Deps.ReviewSettle; 0 asks at once.
	settle time.Duration
}

// soloRun is a run of codex, the authority, which changes files itself
// and decides when the human tells it to, with others.
func soloRun(t *testing.T, o soloOpts) *checkRun {
	t.Helper()
	r := &checkRun{done: make(chan error, 1)}
	if o.verdict == nil {
		o.verdict = always("")
	}
	r.codex = fake.New("codex", func(_ int, task *domain.Task, in domain.Message) fake.Turn {
		switch {
		case in.Type == domain.MsgTaskAssignment && len(o.stored) == 0:
			cs := storeFiles(t, r.h, task.ID, "codex", cookieFiles(1))
			return fake.Turn{Reply: fake.Header(domain.MsgInformation, "obs", "Logout clears the cookie now."),
				Usage: &ports.Usage{InputTokens: 10, ChangeSet: cs}}
		case strings.Contains(in.Content, "Decide now."), strings.Contains(in.Content, "Send your FINAL_DECISION again"):
			return decide
		case strings.Contains(in.Content, "because work is still outstanding"):
			return fake.Turn{Latency: 20 * time.Millisecond, Reply: decide.Reply}
		}
		return answeringReviews(o.verdict)(0, task, in)
	})
	gw := newGateway()
	gw.add(kinded{r.codex, domain.AgentKindCodex}, domain.RoleAuthority)
	ids := []domain.AgentID{"codex"}
	roles := map[domain.AgentID]domain.AgentRole{}
	for _, id := range slices.Sorted(maps.Keys(o.others)) {
		gw.add(kinded{fake.New(id, answeringReviews(o.verdict)), domain.AgentKindClaudeCode}, domain.RoleImplementer)
		ids = append(ids, id)
		roles[id] = o.others[id]
	}
	r.h = newHarnessOnWith(t, gw, gw, nil, []time.Duration{20 * time.Millisecond}, func(d *orchestrator.Deps) {
		d.IdleTimeout = 10 * time.Second
		d.ReviewSettle = cmp.Or(o.settle, orchestrator.NoReviewSettle)
		d.Checker = o.checker
		gatesOn(d)
	})
	p := domain.DefaultReviewPolicy()
	if o.policy != nil {
		o.policy(&p)
	}
	task, err := r.h.orch.CreateTask(context.Background(), ports.CreateTaskInput{
		Title: "Fix the authentication cookie bug", Description: "Logged-out users keep an authenticated session cookie.",
		Authority: "codex", Participants: ids, Review: &p, Roles: roles})
	if err != nil {
		t.Fatal(err)
	}
	r.task = task
	for _, edit := range o.stored {
		addChangeSet(t, r.h, task.ID, edit)
	}
	return r
}

// asksOfHuman counts the times the human was asked to review a change.
func asksOfHuman(h *harness) int {
	n := 0
	for _, e := range h.snapshot() {
		if e.Type == domain.EvtReviewGateBlocked && e.Details["ask"] == "human" {
			n++
		}
	}
	return n
}

// isAskOfHuman is the event that asks the human to review a change.
func isAskOfHuman(e domain.Event) bool {
	return e.Type == domain.EvtReviewGateBlocked && e.Details["ask"] == "human"
}

// TestNoEligibleFallsToHuman: the author is the authority and the task's
// only other agent an observer, so no agent can review the change: the
// human is asked, once, as soon as it is checked, with no decision sent,
// and not again as the gates move; nobody is sent a request; and the
// human's :approve-change lets the decision through at once.
func TestNoEligibleFallsToHuman(t *testing.T) {
	r := soloRun(t, soloOpts{others: map[domain.AgentID]domain.AgentRole{"obs": domain.RoleObserver},
		verdict: always("approve")})
	asked := eventOnce(r.h, domain.EvtReviewGateBlocked, isAskOfHuman)
	r.start()
	wait10(asked)
	want := fmt.Sprintf("CS-001 needs a review and no agent can give it: :approve-change CS-1, or add a reviewer "+
		"(:reviewers %s add <agent>)", r.task.ID)
	b := r.h.eventsFor(domain.EvtReviewGateBlocked, r.task.ID)
	if len(b) != 1 || b[0].Summary != want || b[0].Details["changeSets"] != "CS-001" ||
		b[0].Details["gate"] != "review" || b[0].Details["status"] != "pending" {
		t.Fatalf("asked %+v", b)
	}
	// Naming the observer moves the gates, and changes nothing.
	p := r.state(t).Review
	p.Reviewers = []domain.AgentID{"obs"}
	if err := r.h.orch.SetReviewPolicy(context.Background(), r.task.ID, p); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := r.h.orch.ApproveChange(context.Background(), "CS-1", "looks fine"); err != nil {
		t.Fatal(err)
	}
	if err := r.h.orch.SendInstruction(context.Background(), r.task.ID, "codex", "Decide now."); err != nil {
		t.Fatal(err)
	}
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t).State; st != domain.TaskCompleted {
		t.Fatalf("the task is %s", st)
	}
	if n := len(r.h.eventsFor(domain.EvtDecisionDeferred, r.task.ID)); n != 0 {
		t.Errorf("deferred %d times", n)
	}
	if n := asksOfHuman(r.h); n != 1 {
		t.Errorf("the human was asked %d times", n)
	}
	if got := requested(t, r.h, r.task.ID); len(got) != 0 {
		t.Errorf("asked %v", got)
	}
}

// TestTheHumanIsAskedWhenNoAgentIsLeft: the one agent that could review
// lets its request go unanswered; with nobody left to ask, the human is,
// and the gate says so; the agent is not asked again. The human makes the
// observer a reviewer, which is asked, lets its request go too, and the
// human is asked again.
func TestTheHumanIsAskedWhenNoAgentIsLeft(t *testing.T) {
	shortChase(t)
	r := soloRun(t, soloOpts{others: map[domain.AgentID]domain.AgentRole{"obs": domain.RoleObserver,
		"sonnet": domain.RoleReviewer}})
	asked := eventOnce(r.h, domain.EvtReviewGateBlocked, isAskOfHuman)
	r.start()
	wait10(asked)
	time.Sleep(150 * time.Millisecond)
	reports, err := r.h.orch.GateReports(context.Background(), r.task.ID)
	if err != nil || len(reports) != 1 || !strings.Contains(fmt.Sprint(reports[0].Results),
		fmt.Sprintf("no agent is left to ask: the human may approve it with :approve-change CS-1, or add a reviewer "+
			"with :reviewers %s add <agent>", r.task.ID)) {
		t.Errorf("gates %v %+v", err, reports)
	}
	if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"sonnet CS-1"}) {
		t.Errorf("asked %v", got)
	}
	if closed := indexOf(r.h, func(e domain.Event) bool { return e.Type == domain.EvtRequestAbandoned }); closed < 0 ||
		indexOf(r.h, isAskOfHuman) < closed {
		t.Error("the human was asked before sonnet's request was closed")
	}
	if err := r.h.orch.SetRole(context.Background(), r.task.ID, "obs", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return asksOfHuman(r.h) == 2 })
	r.pause(t)
	if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"sonnet CS-1", "obs CS-1"}) {
		t.Errorf("asked %v", got)
	}
}

// TestAllowSelfAsksTheAuthor: with no other agent that can review, a policy
// that lets an author review its own change has the author asked.
func TestAllowSelfAsksTheAuthor(t *testing.T) {
	r := soloRun(t, soloOpts{policy: func(p *domain.ReviewPolicy) { p.AllowSelf = true },
		others: map[domain.AgentID]domain.AgentRole{"obs": domain.RoleObserver}, verdict: always("approve")})
	reviewed := eventOnce(r.h, domain.EvtChangeReviewed, nil)
	r.start()
	wait10(reviewed)
	r.pause(t)
	if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"codex CS-1"}) {
		t.Errorf("asked %v", got)
	}
}

// storedAs edits a stored change set: codex's, of one file of its own,
// checked and clean unless edit says otherwise.
func storedAs(file string, edit func(cs *domain.ChangeSet)) func(cs *domain.ChangeSet) {
	return func(cs *domain.ChangeSet) {
		cs.Files = []domain.FileChange{{Path: file, Op: domain.FileModified, Added: 2, Removed: 1}}
		cs.State, cs.Checked = domain.ChangeChecked, true
		if edit != nil {
			edit(cs)
		}
	}
}

// TestABusyReviewerIsWaitedFor: the one agent that can review two change
// sets is asked for the first; the second waits for it, and its gate says
// so, rather than the human being asked.
func TestABusyReviewerIsWaitedFor(t *testing.T) {
	r := soloRun(t, soloOpts{
		others: map[domain.AgentID]domain.AgentRole{"obs": domain.RoleObserver, "sonnet": domain.RoleReviewer},
		stored: []func(cs *domain.ChangeSet){storedAs("auth/cookie.go", nil), storedAs("auth/session.go", nil)},
	})
	r.start()
	waitFor(t, func() bool { return len(requested(t, r.h, r.task.ID)) == 1 })
	time.Sleep(200 * time.Millisecond)
	reports, err := r.h.orch.GateReports(context.Background(), r.task.ID)
	r.pause(t)
	if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"sonnet CS-1"}) {
		t.Errorf("asked %v", got)
	}
	if n := asksOfHuman(r.h); n != 0 {
		t.Errorf("the human was asked %d times", n)
	}
	if err != nil || len(reports) != 2 || !strings.Contains(fmt.Sprint(reports[1].Results),
		"CS-002 waits for 1 review (sonnet is to be asked once it has reviewed the change set it was asked to review)") {
		t.Errorf("gates %v %+v", err, reports)
	}
}

// TestOnlyWhatCanBeReviewedIsAskedFor: a change set whose checks failed, one
// ritam's verification wrote, one superseded and one not checked yet have
// nobody asked for them; one checked before the run started is asked for
// at once, settle or not; and one asked for before its checks ran is
// moved to in-review once they have, with nobody asked again.
func TestOnlyWhatCanBeReviewedIsAskedFor(t *testing.T) {
	release := make(chan struct{})
	r := soloRun(t, soloOpts{
		others:  map[domain.AgentID]domain.AgentRole{"sonnet": domain.RoleReviewer},
		verdict: func(cs string) string { return map[string]string{"CS-5": "approve"}[cs] },
		settle:  time.Second,
		stored: []func(cs *domain.ChangeSet){
			storedAs("a.go", func(cs *domain.ChangeSet) { cs.Findings = findings(domain.SeverityHarmful) }),
			storedAs("b.go", func(cs *domain.ChangeSet) { cs.AgentID = domain.OrchestratorID }),
			storedAs("c.go", func(cs *domain.ChangeSet) { cs.State = domain.ChangeSuperseded }),
			storedAs("d.go", func(cs *domain.ChangeSet) { cs.State, cs.Checked = domain.ChangeCaptured, false }),
			storedAs("e.go", nil),
		},
		checker: &fakeChecker{check: func(context.Context, domain.ChangeSetID) ([]domain.ChangeFinding, error) {
			wait10(release)
			return nil, nil
		}},
	})
	started := time.Now()
	r.start()
	waitFor(t, func() bool { return len(requested(t, r.h, r.task.ID)) == 1 })
	if took := time.Since(started); took > 700*time.Millisecond {
		t.Errorf("CS-5 was asked for after %v, not at once", took)
	}
	if _, err := r.h.orch.RequestReview(context.Background(), "CS-004", "sonnet"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if st := r.changeSet(t, "CS-004").State; st != domain.ChangeCaptured {
		t.Errorf("CS-4, asked for before its checks, is %s", st)
	}
	close(release)
	waitFor(t, func() bool { return r.changeSet(t, "CS-004").State == domain.ChangeInReview })
	r.pause(t)
	if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"sonnet CS-5", "sonnet CS-4"}) {
		t.Errorf("asked %v", got)
	}
	if n := asksOfHuman(r.h); n != 0 {
		t.Errorf("the human was asked %d times", n)
	}
}

// TestWhoMayNotReviewIsNeverAsked: the author, an observer, a dropped agent
// and one whose last turn failed are never among those asked, named by
// the policy or not; the author is, last, when the policy lets it review
// its own change, and first when the policy names it too.
func TestWhoMayNotReviewIsNeverAsked(t *testing.T) {
	ctx := context.Background()
	gw := newGateway()
	for id, role := range map[domain.AgentID]domain.AgentRole{"opus": domain.RoleAuthority, "codex": domain.RoleImplementer,
		"obs": domain.RoleImplementer, "gone": domain.RoleImplementer, "sick": domain.RoleImplementer,
		"rev": domain.RoleReviewer, "plain": domain.RoleImplementer} {
		gw.add(fake.New(id, saysNothing), role)
	}
	h := newHarnessOnWith(t, gw, gw, nil, nil, gatesOn)
	for _, tc := range []struct {
		name      string
		named     []domain.AgentID
		allowSelf bool
		want      []domain.AgentID
	}{
		{name: "by default", want: []domain.AgentID{"rev", "plain", "opus"}},
		{name: "named", named: []domain.AgentID{"codex", "obs", "gone", "sick"}, want: []domain.AgentID{"rev", "plain", "opus"}},
		{name: "allowSelf", allowSelf: true, want: []domain.AgentID{"rev", "plain", "opus", "codex"}},
		{name: "allowSelf and named", named: []domain.AgentID{"codex"}, allowSelf: true,
			want: []domain.AgentID{"codex", "rev", "plain", "opus"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := domain.DefaultReviewPolicy()
			p.Reviewers, p.AllowSelf = tc.named, tc.allowSelf
			task, err := h.orch.CreateTask(ctx, ports.CreateTaskInput{Title: "Barred", Description: "Who may not review.",
				Authority: "opus", Participants: []domain.AgentID{"opus", "codex", "obs", "gone", "sick", "rev", "plain"},
				Review: &p, Roles: map[domain.AgentID]domain.AgentRole{"obs": domain.RoleObserver}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.orch.Tasks.DropAgent(ctx, task.ID, "gone", "its login expired"); err != nil {
				t.Fatal(err)
			}
			h.orch.NoteFailureForTest(task.ID, "sick", domain.FailureOverloaded)
			cs := addChangeSet(t, h, task.ID, nil)
			if got := h.orch.ReviewersToAskForTest(ctx, cs.ID); !slices.Equal(got, tc.want) {
				t.Errorf("order %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSettleRequestsLatestOnly: an author's newer change set, made within
// the settle of the one before, is reviewed in its place: one that changed
// all the older one's files supersedes it, and only the newer is asked
// for, even when its checks outlast the older one's settle; one that
// changed some leaves it open, and both are asked for, once each, after
// the newer one's settle. The human is asked for nothing.
func TestSettleRequestsLatestOnly(t *testing.T) {
	const settle = time.Second
	slow := &fakeChecker{check: func(_ context.Context, id domain.ChangeSetID) ([]domain.ChangeFinding, error) {
		if id == "CS-002" {
			time.Sleep(3 * settle / 2)
		}
		return nil, nil
	}}
	for _, tc := range []struct {
		name    string
		second  []domain.FileChange
		checker ports.ChangeChecker
		want    []string
	}{
		{"every file again", cookieFiles(2), nil, []string{"sonnet CS-2"}},
		{"every file again, checked slowly", cookieFiles(2), slow, []string{"sonnet CS-2"}},
		// sonnet, asked for CS-1, is busy when CS-2 is looked at.
		{"one file again", []domain.FileChange{{Path: "auth/cookie.go", Op: domain.FileModified, Added: 5, Removed: 1}},
			nil, []string{"sonnet CS-1", "opus CS-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPickRun(t, pickOpts{
				others:  []pickAgent{{id: "sonnet", kind: domain.AgentKindClaudeCode, role: domain.RoleReviewer, verdict: always("approve")}},
				settle:  settle,
				changes: [][]domain.FileChange{cookieFiles(1), tc.second},
				checker: tc.checker,
			})
			r.start()
			waitFor(t, func() bool { return len(requested(t, r.h, r.task.ID)) == len(tc.want) })
			time.Sleep(300 * time.Millisecond)
			r.pause(t)
			if got := requested(t, r.h, r.task.ID); !slices.Equal(got, tc.want) {
				t.Fatalf("asked %v, want %v", got, tc.want)
			}
			var checked, asked time.Time
			for _, e := range r.h.snapshot() {
				switch {
				case e.Type == domain.EvtChangeChecked && e.Details["changeSet"] == "CS-002":
					checked = e.Timestamp
				case e.Type == domain.EvtChangeReviewRequested && asked.IsZero():
					asked = e.Timestamp
				}
			}
			if checked.IsZero() || asked.Sub(checked) < settle-20*time.Millisecond {
				t.Errorf("asked %v after CS-002 was checked, want the settle (%v) at least", asked.Sub(checked), settle)
			}
			if n := asksOfHuman(r.h); n != 0 {
				t.Errorf("the human was asked %d times", n)
			}
		})
	}
}

// TestARequestForASupersededChangeHoldsNobody: a reviewer asked for a change
// set that a newer one superseded before it answered owes nothing that
// counts, and is asked for the newer one.
func TestARequestForASupersededChangeHoldsNobody(t *testing.T) {
	var asked <-chan struct{}
	r := newPickRun(t, pickOpts{
		others:  []pickAgent{{id: "sonnet", kind: domain.AgentKindClaudeCode, role: domain.RoleReviewer, verdict: always("")}},
		changes: [][]domain.FileChange{cookieFiles(1), cookieFiles(2)},
		hold: func(n int) {
			if n == 2 {
				wait10(asked)
			}
		},
	})
	asked = eventOnce(r.h, domain.EvtChangeReviewRequested, nil)
	r.start()
	waitFor(t, func() bool { return len(requested(t, r.h, r.task.ID)) == 2 })
	time.Sleep(200 * time.Millisecond)
	r.pause(t)
	if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"sonnet CS-1", "sonnet CS-2"}) {
		t.Errorf("asked %v", got)
	}
	if st := r.changeSet(t, "CS-001").State; st != domain.ChangeSuperseded {
		t.Errorf("CS-001 is %s", st)
	}
}

// TestAStaleReviewIsAskedForOnce: a review made stale by a newer change is
// asked for again at once, and the newer change's settle, running out,
// sends no second request for it.
func TestAStaleReviewIsAskedForOnce(t *testing.T) {
	const settle = 300 * time.Millisecond
	r := newPickRun(t, pickOpts{
		others: []pickAgent{{id: "sonnet", kind: domain.AgentKindClaudeCode, role: domain.RoleReviewer,
			verdict: func(cs string) string {
				if cs == "CS-1" {
					return "approve"
				}
				return ""
			}}},
		settle:  settle,
		changes: [][]domain.FileChange{cookieFiles(1), cookieFiles(2)},
		// codex changes the files again once sonnet has approved them.
		again: func(in domain.Message) bool { return got(in, domain.MsgReview, "sonnet") },
	})
	r.start()
	waitFor(t, func() bool { return len(requested(t, r.h, r.task.ID)) == 2 })
	time.Sleep(3 * settle)
	r.pause(t)
	if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"sonnet CS-1", "sonnet CS-2"}) {
		t.Errorf("asked %v", got)
	}
	if stale := r.h.eventsFor(domain.EvtReviewStale, r.task.ID); len(stale) != 1 || stale[0].Details["changeSet"] != "CS-001" {
		t.Errorf("stale %+v", stale)
	}
}

// TestABusyReviewerIsSkipped: an agent with a review of another of the
// task's change sets still to give is passed over for the next one.
func TestABusyReviewerIsSkipped(t *testing.T) {
	r := newPickRun(t, pickOpts{
		others: []pickAgent{
			{id: "sonnet", kind: domain.AgentKindClaudeCode, role: domain.RoleReviewer, verdict: always("")},
			{id: "haiku", kind: domain.AgentKindClaudeCode, role: domain.RoleImplementer, verdict: always("")},
		},
		changes: [][]domain.FileChange{cookieFiles(1),
			{{Path: "auth/session.go", Op: domain.FileModified, Added: 3, Removed: 1}}},
	})
	r.start()
	waitFor(t, func() bool { return len(requested(t, r.h, r.task.ID)) == 2 })
	time.Sleep(200 * time.Millisecond)
	r.pause(t)
	if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"sonnet CS-1", "haiku CS-2"}) {
		t.Errorf("asked %v", got)
	}
}

// TestRequiredZeroAsksOnlyForSuspicious: a policy that asks for no
// approval has nobody asked for a clean change, and a reviewer asked for
// one the checks found suspicious; for one they found harmful, nobody
// until the human has waived what they found.
func TestRequiredZeroAsksOnlyForSuspicious(t *testing.T) {
	for _, tc := range []struct {
		name  string
		found []domain.ChangeFinding
		want  []string
	}{
		{"clean", nil, nil},
		{"suspicious", findings(domain.SeveritySuspicious), []string{"sonnet CS-1"}},
		// The human's waiver comes first.
		{"harmful", findings(domain.SeverityHarmful), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPickRun(t, pickOpts{
				others:  []pickAgent{{id: "sonnet", kind: domain.AgentKindClaudeCode, role: domain.RoleReviewer, verdict: always("")}},
				policy:  func(p *domain.ReviewPolicy) { p.Required = 0 },
				checker: answering(tc.found, nil),
			})
			checked := eventOnce(r.h, domain.EvtChangeChecked, nil)
			r.start()
			wait10(checked)
			time.Sleep(300 * time.Millisecond)
			r.pause(t)
			if got := requested(t, r.h, r.task.ID); !slices.Equal(got, tc.want) {
				t.Errorf("asked %v, want %v", got, tc.want)
			}
		})
	}
}

// TestADecisionWaitsForTheReviewerChosen: with no reviewer named, the
// task's reviewer is asked as soon as the change is checked, before any
// decision; its approval lets the decision through as it comes, and its
// request for changes holds it for the human.
func TestADecisionWaitsForTheReviewerChosen(t *testing.T) {
	for _, verdict := range []string{"approve", "changes"} {
		t.Run(verdict, func(t *testing.T) {
			var reviewed <-chan struct{}
			p := domain.DefaultReviewPolicy()
			r := newGateRun(t, gateOpts{
				policy:  &p,
				verdict: func(string, int) string { return verdict },
				deps:    func(d *orchestrator.Deps) { d.ReviewSettle = orchestrator.NoReviewSettle },
				opus: func(r *gateRun, in domain.Message) fake.Turn {
					r.mu.Lock()
					defer r.mu.Unlock()
					if got(in, domain.MsgAnswer, "codex") && r.decided == 0 {
						// Decided once the review is in: nothing but the
						// orchestrator asks for it.
						r.decided++
						r.mu.Unlock()
						wait10(reviewed)
						r.mu.Lock()
						return decide
					}
					return fake.Turn{}
				},
			})
			reviewed = r.once(domain.EvtChangeReviewed, nil)
			r.start()
			final := r.finish(t)
			if verdict == "approve" {
				acceptedOnce(t, r, final)
			} else if final.State != domain.TaskAwaitingDecision {
				t.Fatalf("the task is %s, want it held for the human", final.State)
			}
			if n := len(r.h.eventsFor(domain.EvtDecisionDeferred, r.task.ID)); n != 0 && verdict == "approve" {
				t.Errorf("deferred %d times", n)
			}
			if got := requested(t, r.h, r.task.ID); !slices.Equal(got, []string{"sonnet CS-1"}) {
				t.Errorf("asked %v", got)
			}
			cs := r.changeSet(t, "CS-001")
			if cs.State != domain.ChangeInReview {
				t.Errorf("CS-001 is %s", cs.State)
			}
			req := reviewRequests(t, r.h, r.task.ID)
			e := r.h.eventsFor(domain.EvtChangeReviewRequested, r.task.ID)
			if len(e) != 1 || len(req) != 1 || e[0].AgentID != "sonnet" || e[0].Details["changeSet"] != "CS-001" ||
				e[0].Details["hash"] != cs.Hash || e[0].Details["reviewer"] != "sonnet" ||
				e[0].Details["request"] != string(req[0].ID) || e[0].Summary != "sonnet was asked to review CS-001" {
				t.Errorf("requested %+v", e)
			}
			if verdict == "changes" {
				d, err := r.h.orch.Decisions.Latest(context.Background(), r.task.ID)
				if err != nil || d.Status != domain.DecisionProposed ||
					!slices.Contains(d.Evidence, "CAVEAT: gates did not pass: CS-001: changes requested by sonnet") {
					t.Errorf("decision %v %+v", err, d)
				}
			}
		})
	}
}
