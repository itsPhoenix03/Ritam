package orchestrator_test

import (
	"context"
	"fmt"
	"regexp"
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

// gateOpts shape a gated run.
type gateOpts struct {
	// policy is the task's review policy; nil names sonnet as its one
	// reviewer and asks for one approval.
	policy *domain.ReviewPolicy
	// opus answers what opus is handed after the task's assignment, which
	// it answers by delegating to codex; nil decides on codex's first
	// answer and again whenever every gate passed.
	opus func(r *gateRun, in domain.Message) fake.Turn
	// again says whether codex changes the files again on what it was
	// handed, besides each delegation.
	again func(in domain.Message) bool
	// files are the files codex's n-th change (from 1) changes; nil, the
	// cookie and its test each time.
	files func(n int) []domain.FileChange
	// verdict is sonnet's verdict on its n-th review (from 1) of the change
	// set named, "" to say nothing; nil approves each. hold, when set, runs
	// before sonnet answers.
	verdict func(cs string, n int) string
	hold    func(cs string, n int)
	// sonnetRole, when set, is sonnet's role on the task.
	sonnetRole domain.AgentRole
	checker    ports.ChangeChecker
	deps       func(d *orchestrator.Deps)
}

// gateRun is a task run with the change sets' gates on: opus is its
// authority, codex changes files each time it is delegated to, and sonnet,
// a reviewer, answers each review request it is sent.
type gateRun struct {
	*checkRun
	sonnet *fake.Agent

	mu      sync.Mutex
	seen    map[string]int
	decided int
	// made counts the change sets codex reported, captured those the
	// orchestrator has taken in.
	made, captured int
}

// cookieFiles are the files codex's n-th change changes: the cookie and its
// test, with n lines added to the first, so that each change has a hash of
// its own.
func cookieFiles(n int) []domain.FileChange {
	return []domain.FileChange{
		{Path: "auth/cookie.go", Op: domain.FileModified, Added: n, Removed: 1},
		{Path: "auth/cookie_test.go", Op: domain.FileModified, Added: 1},
	}
}

// storeFiles records a change set of agent's that changed files.
func storeFiles(t *testing.T, h *harness, task domain.TaskID, agent domain.AgentID, files []domain.FileChange) domain.ChangeSetID {
	t.Helper()
	cs := addChangeSet(t, h, task, func(cs *domain.ChangeSet) {
		cs.AgentID, cs.TurnID, cs.Files = agent, "", files
	})
	return cs.ID
}

// got reports whether in is, or carries, a message of type typ from from.
func got(in domain.Message, typ domain.MessageType, from domain.AgentID) bool {
	return in.Type == typ && in.FromAgent == from || strings.Contains(in.Content, string(typ)+" from "+string(from))
}

var decide = fake.Reply(fake.Header(domain.MsgFinalDecision, "*", "Clear the cookie with Path=/."))

// askedReview finds the review requests in what sonnet was handed: whom to
// reply to, and the change set.
var askedReview = regexp.MustCompile(`Reply with a REVIEW to (\S+) with change=(CS-\d+)`)

// newGateRun builds the run; start starts it.
func newGateRun(t *testing.T, o gateOpts) *gateRun {
	t.Helper()
	r := &gateRun{checkRun: &checkRun{done: make(chan error, 1)}, seen: map[string]int{}}
	if o.files == nil {
		o.files = cookieFiles
	}
	if o.verdict == nil {
		o.verdict = func(string, int) string { return "approve" }
	}
	if o.checker == nil {
		o.checker = answering(nil, nil)
	}
	r.opus = fake.New("opus", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		var turn fake.Turn
		switch {
		case in.Type == domain.MsgTaskAssignment:
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Fix the cookie handling."))
		case strings.Contains(in.Content, "because work is still outstanding"):
			// Sent again once the work is done, as the note asks.
			turn = decide
		case o.opus != nil:
			turn = o.opus(r, in)
		default:
			r.mu.Lock()
			if got(in, domain.MsgAnswer, "codex") && r.decided == 0 || strings.Contains(in.Content, "Send your FINAL_DECISION again") {
				r.decided++
				turn = decide
			}
			r.mu.Unlock()
		}
		if strings.Contains(turn.Reply, string(domain.MsgFinalDecision)) {
			r.settled()
		}
		return turn
	})
	r.codex = fake.New("codex", func(_ int, task *domain.Task, in domain.Message) fake.Turn {
		if !got(in, domain.MsgDelegate, "opus") && (o.again == nil || !o.again(in)) {
			return fake.Turn{}
		}
		r.mu.Lock()
		r.made++
		n := r.made
		r.mu.Unlock()
		cs := storeFiles(t, r.h, task.ID, "codex", o.files(n))
		return fake.Turn{Reply: codexAnswer.Reply, Usage: &ports.Usage{InputTokens: 10, CostUSD: 0.01, ChangeSet: cs}}
	})
	r.sonnet = fake.New("sonnet", func(_ int, _ *domain.Task, in domain.Message) fake.Turn {
		var reply strings.Builder
		done := map[string]bool{}
		for _, m := range askedReview.FindAllStringSubmatch(in.Content, -1) {
			to, cs := m[1], m[2]
			if done[cs] {
				continue
			}
			done[cs] = true
			r.mu.Lock()
			r.seen[cs]++
			n := r.seen[cs]
			r.mu.Unlock()
			if o.hold != nil {
				o.hold(cs, n)
			}
			if v := o.verdict(cs, n); v != "" {
				fmt.Fprintf(&reply, "%s type=%s to=%s change=%s verdict=%s\nRead %s.\n", fake.Marker, domain.MsgReview,
					to, cs, v, cs)
			}
		}
		if reply.Len() == 0 {
			return fake.Turn{}
		}
		return fake.Reply(reply.String())
	})
	gw := newGateway()
	gw.add(r.opus, domain.RoleAuthority)
	gw.add(r.codex, domain.RoleImplementer)
	gw.add(r.sonnet, domain.RoleReviewer)
	r.h = newHarnessOnWith(t, gw, gw, nil, []time.Duration{20 * time.Millisecond}, func(d *orchestrator.Deps) {
		d.Checker = o.checker
		d.IdleTimeout = 10 * time.Second
		gatesOn(d)
		if o.deps != nil {
			o.deps(d)
		}
	})
	r.h.orch.Events.Subscribe(func(e domain.Event) {
		if e.Type == domain.EvtChangeCaptured {
			r.mu.Lock()
			r.captured++
			r.mu.Unlock()
		}
	})
	policy := o.policy
	if policy == nil {
		p := domain.DefaultReviewPolicy()
		p.Reviewers = []domain.AgentID{"sonnet"}
		policy = &p
	}
	in := ports.CreateTaskInput{
		Title:        "Fix the authentication cookie bug",
		Description:  "Logged-out users keep an authenticated session cookie.",
		Authority:    "opus",
		Participants: []domain.AgentID{"opus", "codex", "sonnet"},
		Review:       policy,
	}
	if o.sonnetRole != "" {
		in.Roles = map[domain.AgentID]domain.AgentRole{"sonnet": o.sonnetRole}
	}
	task, err := r.h.orch.CreateTask(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	r.task = task
	return r
}

// settled waits until neither codex nor sonnet is in the middle of a turn,
// and every change codex reported is taken in: an authority decides once
// the work it waits for is in, and a decision sent while an agent works is
// not taken up. A change a turn made is reported after the turn's
// messages, so a decision handled before it is known is not held for it.
func (r *gateRun) settled() {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		in := r.captured >= r.made
		r.mu.Unlock()
		if in && r.codex.Status() != domain.AgentStateWorking && r.sonnet.Status() != domain.AgentStateWorking {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// finish waits for the run to end, and returns the task as it ended.
func (r *gateRun) finish(t *testing.T) *domain.Task {
	t.Helper()
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	return r.state(t)
}

// once waits, in the background, for the first event of type tp of the
// run's task that holds true for ok, and closes the channel it returns
// then.
func (r *gateRun) once(tp domain.EventType, ok func(e domain.Event) bool) <-chan struct{} {
	ch := make(chan struct{})
	var close1 sync.Once
	r.h.orch.Events.Subscribe(func(e domain.Event) {
		if e.Type == tp && (ok == nil || ok(e)) {
			close1.Do(func() { close(ch) })
		}
	})
	return ch
}

// wait10 waits for ch, for 10 seconds at most.
func wait10(ch <-chan struct{}) {
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
	}
}

// requestsFor are the review requests sent to agent for change set cs (as
// CS-1 names it).
func requestsFor(t *testing.T, h *harness, task domain.TaskID, agent domain.AgentID, cs string) int {
	t.Helper()
	n := 0
	for _, m := range reviewRequests(t, h, task) {
		if m.ToAgent == agent && m.Metadata[domain.MetaChange] == cs {
			n++
		}
	}
	return n
}

// acceptedOnce checks that the task completed on one accepted decision.
func acceptedOnce(t *testing.T, r *gateRun, final *domain.Task) {
	t.Helper()
	if final.State != domain.TaskCompleted {
		for _, e := range r.h.snapshot() {
			t.Logf("event %s %s %s %v", e.Type, e.AgentID, e.Summary, e.Details)
		}
		msgs, _ := r.h.store.Messages.ListByTask(context.Background(), r.task.ID)
		for _, m := range msgs {
			t.Logf("message %s %s->%s %s %v %q", m.ID, m.FromAgent, m.ToAgent, m.Type, m.Metadata, m.Content)
		}
		t.Fatalf("the task is %s (%s)", final.State, final.PauseReason)
	}
	ds, err := r.h.store.Decisions.ListByTask(context.Background(), r.task.ID)
	if err != nil || len(ds) != 1 || ds[0].Status != domain.DecisionAccepted {
		t.Fatalf("decisions %v %+v, want one accepted", err, ds)
	}
	if n := len(r.h.eventsFor(domain.EvtTaskCompleted, r.task.ID)); n > 1 {
		t.Errorf("completed %d times", n)
	}
}

// TestFinalDecisionDeferredUntilReviewed: a FINAL_DECISION on a change set
// nobody has reviewed is not taken up: it is deferred, once, with the
// reason, the reviewer the policy names is asked, and its approval tells
// the authority every gate passed; the decision sent again completes the
// task.
func TestFinalDecisionDeferredUntilReviewed(t *testing.T) {
	r := newGateRun(t, gateOpts{})
	r.start()
	final := r.finish(t)
	acceptedOnce(t, r, final)
	deferred := r.h.eventsFor(domain.EvtDecisionDeferred, r.task.ID)
	blocked := r.h.eventsFor(domain.EvtReviewGateBlocked, r.task.ID)
	if len(deferred) != 1 || len(blocked) != 1 {
		t.Fatalf("deferred %+v, blocked %+v: want one of each", deferred, blocked)
	}
	b := blocked[0]
	if !strings.Contains(b.Summary, "CS-001 waits for 1 review (asked sonnet)") || b.Details["changeSets"] != "CS-001" ||
		!strings.Contains(b.Details["gate"], "review") || b.Details["status"] != "pending" {
		t.Errorf("blocked %+v", b)
	}
	if n := requestsFor(t, r.h, r.task.ID, "sonnet", "CS-1"); n != 1 {
		t.Errorf("sonnet was asked %d times", n)
	}
	if n := r.notes(t, "decision-deferred"); len(n) != 1 || !strings.Contains(n[0].Content, "It waits for: ") ||
		!strings.Contains(n[0].Content, "You will be told when every gate has passed") {
		t.Errorf("deferred notes %+v", n)
	}
	if n := r.notes(t, "gates-passed"); len(n) != 1 || n[0].ToAgent != "opus" ||
		!strings.Contains(n[0].Content, "every gate passed: CS-001 was approved by sonnet") {
		t.Errorf("gates passed %+v", n)
	}
	rs := reviewsOf(t, r.h, "CS-001")
	if len(rs) != 1 || rs[0].Reviewer != "sonnet" || rs[0].Request == "" {
		t.Errorf("reviews %+v", rs)
	}
}

// TestAPolicyThatAsksForNoReviewHasNoReviewGate: with no approvals asked
// for and nothing found, the decision waits for no review, and nobody is
// asked.
func TestAPolicyThatAsksForNoReviewHasNoReviewGate(t *testing.T) {
	p := domain.DefaultReviewPolicy()
	p.Required, p.Reviewers = 0, []domain.AgentID{"sonnet"}
	r := newGateRun(t, gateOpts{policy: &p})
	r.start()
	final := r.finish(t)
	acceptedOnce(t, r, final)
	if n := len(reviewRequests(t, r.h, r.task.ID)); n != 0 {
		t.Errorf("%d review requests", n)
	}
	for _, e := range r.h.eventsFor(domain.EvtReviewGateBlocked, r.task.ID) {
		if strings.Contains(e.Details["gate"], "review") {
			t.Errorf("a review gate held the decision: %+v", e)
		}
	}
}

// TestGatesPassedNotifiesAuthority: a decision held by a change set's
// review and its verification together is deferred, and reported, once;
// the authority is told once, when the last of them passes, whichever it
// is; and the decision sent again is taken up once.
func TestGatesPassedNotifiesAuthority(t *testing.T) {
	for _, reviewLast := range []bool{true, false} {
		name := "verification last"
		if reviewLast {
			name = "review last"
		}
		t.Run(name, func(t *testing.T) {
			verifyGo, reviewGo := make(chan struct{}), make(chan struct{})
			fv := &fakeVerifier{answer: func(_ context.Context, req ports.VerifyRequest) (*domain.VerificationRun, error) {
				wait10(verifyGo)
				return ended(req, domain.VerificationPassed), nil
			}}
			r := newGateRun(t, gateOpts{
				deps: verifying(fv, plan{command("unit", ports.VerifyAfterChange)}),
				hold: func(string, int) { wait10(reviewGo) },
			})
			deferredOut := r.once(domain.EvtDecisionDeferred, nil)
			verified := r.once(domain.EvtVerificationPassed, nil)
			reviewed := r.once(domain.EvtChangeReviewed, nil)
			r.start()
			wait10(deferredOut)
			if reviewLast {
				close(verifyGo)
				wait10(verified)
				if n := r.notes(t, "gates-passed"); len(n) != 0 {
					t.Errorf("told before the review: %+v", n)
				}
				close(reviewGo)
			} else {
				close(reviewGo)
				wait10(reviewed)
				if n := r.notes(t, "gates-passed"); len(n) != 0 {
					t.Errorf("told before the verification: %+v", n)
				}
				close(verifyGo)
			}
			final := r.finish(t)
			acceptedOnce(t, r, final)
			blocked := r.h.eventsFor(domain.EvtReviewGateBlocked, r.task.ID)
			if len(blocked) != 1 || len(r.h.eventsFor(domain.EvtDecisionDeferred, r.task.ID)) != 1 {
				t.Fatalf("blocked %+v; want one deferral", blocked)
			}
			if g := blocked[0].Details["gate"]; !strings.Contains(g, "review") || !strings.Contains(g, "verification") {
				t.Errorf("blocked on %q, want the review and the verification", g)
			}
			n := r.notes(t, "gates-passed")
			if len(n) != 1 || !strings.Contains(n[0].Content, "CS-001 was approved by sonnet") ||
				!strings.Contains(n[0].Content, "CS-001 passed verification: unit") {
				t.Errorf("gates passed %+v", n)
			}
			if n := r.notes(t, "verification-failed"); len(n) != 0 {
				t.Errorf("failures %+v", n)
			}
		})
	}
}

// TestSupersedeMarksStaleAndRerequests: a newer change by the same author
// to the files an approved change set changed makes its approval stale,
// supersedes it, and asks its reviewer, with no decision waiting, to
// review the newer one; that review passes the gate, and the decision is
// taken up at once.
func TestSupersedeMarksStaleAndRerequests(t *testing.T) {
	var reviewed2 <-chan struct{}
	opus := func(r *gateRun, in domain.Message) fake.Turn {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch {
		case strings.Contains(in.Content, "Send your FINAL_DECISION again") && r.decided == 1:
			// Approved; one more change first.
			r.decided++
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Clear it on expiry too."))
		case got(in, domain.MsgAnswer, "codex") && r.decided == 2:
			// Decided once the newer change is reviewed: nothing else
			// asks for that review. sonnet needs the lock to review it.
			r.decided++
			r.mu.Unlock()
			wait10(reviewed2)
			r.mu.Lock()
			return decide
		case got(in, domain.MsgAnswer, "codex") && r.decided == 0,
			strings.Contains(in.Content, "Send your FINAL_DECISION again") && r.decided == 3:
			r.decided++
			return decide
		}
		return fake.Turn{}
	}
	r := newGateRun(t, gateOpts{opus: opus})
	reviewed2 = r.once(domain.EvtChangeReviewed, func(e domain.Event) bool { return e.Details["changeSet"] == "CS-002" })
	r.start()
	final := r.finish(t)
	acceptedOnce(t, r, final)

	stale := r.h.eventsFor(domain.EvtReviewStale, r.task.ID)
	if len(stale) != 1 || stale[0].Details["changeSet"] != "CS-001" || stale[0].Details["by"] != "CS-002" ||
		stale[0].Details["reviewers"] != "sonnet" || stale[0].Details["superseded"] != "true" ||
		stale[0].Summary != "the reviews of CS-001 by sonnet count no more: CS-002, a newer change by codex, "+
			"changed auth/cookie.go, auth/cookie_test.go; CS-001 is superseded by it" {
		t.Fatalf("stale %+v", stale)
	}
	if rs := reviewsOf(t, r.h, "CS-001"); len(rs) != 1 || !rs[0].Stale {
		t.Errorf("CS-001's reviews %+v", rs)
	}
	if old := r.changeSet(t, "CS-001"); old.State != domain.ChangeSuperseded {
		t.Errorf("CS-001 is %s", old.State)
	}
	cur := r.changeSet(t, "CS-002")
	if cur.Supersedes != "CS-001" {
		t.Errorf("CS-002 supersedes %q", cur.Supersedes)
	}
	var asked []*domain.Message
	for _, m := range reviewRequests(t, r.h, r.task.ID) {
		if m.Metadata[domain.MetaChange] == "CS-2" {
			asked = append(asked, m)
		}
	}
	if len(asked) != 1 || asked[0].ToAgent != "sonnet" || asked[0].Metadata[domain.MetaChangeHash] != cur.Hash {
		t.Errorf("asked for CS-2: %+v", asked)
	}
	if n := len(r.h.eventsFor(domain.EvtDecisionDeferred, r.task.ID)); n != 1 {
		t.Errorf("deferred %d times; the second decision came after every gate passed", n)
	}
	if rs := reviewsOf(t, r.h, "CS-002"); len(rs) != 1 || !rs[0].Counts(cur) {
		t.Errorf("CS-002's reviews %+v", rs)
	}
}

// TestScenario3 is the stale approval: sonnet approves CS-1; codex edits
// the same files again, making CS-2, which supersedes CS-1; the review
// goes stale, sonnet is asked to review CS-2, and a FINAL_DECISION sent
// in between is deferred until it has.
func TestScenario3(t *testing.T) {
	var held <-chan struct{}
	checker := &fakeChecker{check: func(_ context.Context, id domain.ChangeSetID) ([]domain.ChangeFinding, error) {
		if id == "CS-002" {
			// CS-2 is checked, and CS-1 superseded, once the decision
			// sent in between has been held for it.
			wait10(held)
		}
		return nil, nil
	}}
	opus := func(r *gateRun, in domain.Message) fake.Turn {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch {
		case strings.Contains(in.Content, "Send your FINAL_DECISION again") && r.decided == 1:
			r.decided++
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Clear it on expiry too."))
		case got(in, domain.MsgAnswer, "codex") && (r.decided == 0 || r.decided == 2),
			strings.Contains(in.Content, "Send your FINAL_DECISION again") && r.decided == 3:
			r.decided++
			return decide
		}
		return fake.Turn{}
	}
	r := newGateRun(t, gateOpts{opus: opus, checker: checker})
	held = r.once(domain.EvtReviewGateBlocked, func(e domain.Event) bool {
		return strings.Contains(e.Details["changeSets"], "CS-002")
	})
	r.start()
	final := r.finish(t)
	acceptedOnce(t, r, final)
	blocked := r.h.eventsFor(domain.EvtReviewGateBlocked, r.task.ID)
	if len(blocked) != 2 || !strings.Contains(blocked[1].Summary, "CS-002 waits for 1 review") ||
		strings.Contains(blocked[1].Summary, "CS-001") {
		t.Errorf("the decision in between was held for %+v", blocked)
	}
	stale := r.h.eventsFor(domain.EvtReviewStale, r.task.ID)
	if len(stale) != 1 || stale[0].Details["changeSet"] != "CS-001" || stale[0].Details["superseded"] != "true" {
		t.Errorf("stale %+v", stale)
	}
	if n := requestsFor(t, r.h, r.task.ID, "sonnet", "CS-2"); n != 1 {
		t.Errorf("sonnet was asked to review CS-2 %d times", n)
	}
	if n := r.notes(t, "gates-passed"); len(n) != 2 || !strings.Contains(n[1].Content, "CS-002 was approved by sonnet") {
		t.Errorf("gates passed %+v", n)
	}
}

// TestAChangeToSomeOfTheFilesLeavesTheOlderOpen: a newer change to one of
// the two files an approved change set changed makes its approval stale
// but does not supersede it: the other file's change is still its alone.
// Its reviewer is asked to review both, and both approvals pass the gate.
func TestAChangeToSomeOfTheFilesLeavesTheOlderOpen(t *testing.T) {
	opus := func(r *gateRun, in domain.Message) fake.Turn {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch {
		case strings.Contains(in.Content, "Send your FINAL_DECISION again") && r.decided == 1:
			r.decided++
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Clear it on expiry too."))
		case got(in, domain.MsgAnswer, "codex") && (r.decided == 0 || r.decided == 2),
			strings.Contains(in.Content, "Send your FINAL_DECISION again") && r.decided == 3:
			r.decided++
			return decide
		}
		return fake.Turn{}
	}
	r := newGateRun(t, gateOpts{opus: opus, files: func(n int) []domain.FileChange {
		if n == 1 {
			return cookieFiles(1)
		}
		return []domain.FileChange{{Path: "auth/cookie.go", Op: domain.FileModified, Added: 5, Removed: 1}}
	}})
	r.start()
	final := r.finish(t)
	acceptedOnce(t, r, final)
	stale := r.h.eventsFor(domain.EvtReviewStale, r.task.ID)
	if len(stale) != 1 || stale[0].Details["superseded"] != "false" ||
		!strings.Contains(stale[0].Summary, "changed auth/cookie.go") || strings.Contains(stale[0].Summary, "superseded") {
		t.Fatalf("stale %+v", stale)
	}
	if old := r.changeSet(t, "CS-001"); old.State == domain.ChangeSuperseded {
		t.Error("CS-001 was superseded")
	}
	if n := requestsFor(t, r.h, r.task.ID, "sonnet", "CS-1"); n != 2 {
		t.Errorf("sonnet was asked to review CS-1 %d times, want again after its review went stale", n)
	}
	rs := reviewsOf(t, r.h, "CS-001")
	if len(rs) != 2 || !rs[0].Stale || rs[1].Stale {
		t.Errorf("CS-001's reviews %+v", rs)
	}
}

// TestAChangesVerdictHoldsTheDecisionUntilANewerChange: changes requested
// fails the review gate; the authority is told once, and the decision
// stays held; a newer change set by the author that the reviewer approves
// supersedes the one it judged, and the authority is told every gate
// passed.
func TestAChangesVerdictHoldsTheDecisionUntilANewerChange(t *testing.T) {
	opus := func(r *gateRun, in domain.Message) fake.Turn {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch {
		case got(in, domain.MsgAnswer, "codex") && r.decided == 0,
			strings.Contains(in.Content, "Send your FINAL_DECISION again"):
			r.decided++
			return decide
		case strings.Contains(in.Content, "did not pass: CS-001: changes requested by sonnet"):
			return fake.Reply(fake.Header(domain.MsgDelegate, "codex", "Do as sonnet asks."))
		}
		return fake.Turn{}
	}
	r := newGateRun(t, gateOpts{opus: opus, verdict: func(cs string, _ int) string {
		if cs == "CS-1" {
			return "changes"
		}
		return "approve"
	}})
	r.start()
	final := r.finish(t)
	acceptedOnce(t, r, final)
	failed := r.notes(t, "verification-failed")
	if len(failed) != 1 || failed[0].ToAgent != "opus" ||
		!strings.Contains(failed[0].Content, "a gate your FINAL_DECISION waits on did not pass: CS-001: changes requested by sonnet") {
		t.Errorf("told %+v", failed)
	}
	if old := r.changeSet(t, "CS-001"); old.State != domain.ChangeSuperseded {
		t.Errorf("CS-001 is %s", old.State)
	}
	if len(r.h.eventsFor(domain.EvtDecisionDeferred, r.task.ID)) != 1 {
		t.Error("the decision was deferred more than once")
	}
}

// TestAFailedGateHoldsTheDecisionForTheHuman: a rejection fails the review
// gate and rejects the change set; the decision sent again is held for the
// human with a caveat saying why, and the run ends; the human's approval
// of the decision completes the task, as before.
func TestAFailedGateHoldsTheDecisionForTheHuman(t *testing.T) {
	opus := func(r *gateRun, in domain.Message) fake.Turn {
		r.mu.Lock()
		defer r.mu.Unlock()
		if got(in, domain.MsgAnswer, "codex") && r.decided == 0 ||
			strings.Contains(in.Content, "did not pass") && r.decided == 1 {
			r.decided++
			return decide
		}
		return fake.Turn{}
	}
	r := newGateRun(t, gateOpts{opus: opus, verdict: func(string, int) string { return "reject" }})
	r.start()
	final := r.finish(t)
	if final.State != domain.TaskAwaitingDecision {
		t.Fatalf("the task is %s, want it awaiting the human", final.State)
	}
	if cs := r.changeSet(t, "CS-001"); cs.State != domain.ChangeRejected {
		t.Errorf("CS-001 is %s", cs.State)
	}
	var caveat *domain.Event
	for _, e := range r.h.eventsFor(domain.EvtDecisionCaveat, r.task.ID) {
		if e.Details["kind"] == "GATES_FAILED" {
			caveat = &e
		}
	}
	if caveat == nil || !strings.Contains(caveat.Summary, "CS-001 was rejected by sonnet") ||
		!strings.Contains(caveat.Summary, "approve it anyway, or reject it") {
		t.Fatalf("caveat %+v", caveat)
	}
	d, err := r.h.orch.Decisions.Latest(context.Background(), r.task.ID)
	if err != nil || d.Status != domain.DecisionProposed ||
		!slices.Contains(d.Evidence, "CAVEAT: gates did not pass: CS-001 was rejected by sonnet") {
		t.Fatalf("decision %v %+v", err, d)
	}
	if err := r.h.orch.Approve(context.Background(), r.task.ID, "rejected for style only"); err != nil {
		t.Fatal(err)
	}
	if st := r.state(t).State; st != domain.TaskCompleted {
		t.Fatalf("approved, the task is %s", st)
	}
}

// TestTheHumanApprovesAChangeWhileADecisionIsHeld: with no reviewer
// named, the decision is held for a review the orchestrator asks of the
// task's reviewer, which does not give it; the human's :approve-change
// lets it through all the same.
func TestTheHumanApprovesAChangeWhileADecisionIsHeld(t *testing.T) {
	p := domain.DefaultReviewPolicy()
	r := newGateRun(t, gateOpts{policy: &p, verdict: func(string, int) string { return "" }})
	blockedOut := r.once(domain.EvtReviewGateBlocked, nil)
	r.start()
	wait10(blockedOut)
	b := r.h.eventsFor(domain.EvtReviewGateBlocked, r.task.ID)
	if len(b) != 1 || !strings.Contains(b[0].Summary, "CS-001 waits for 1 review (asked sonnet)") {
		t.Fatalf("blocked %+v", b)
	}
	if err := r.h.orch.ApproveChange(context.Background(), "CS-001", "fine"); err != nil {
		t.Fatal(err)
	}
	final := r.finish(t)
	acceptedOnce(t, r, final)
	if n := r.notes(t, "gates-passed"); len(n) != 1 || !strings.Contains(n[0].Content, "CS-001 was approved by the human") {
		t.Errorf("gates passed %+v", n)
	}
	if n := len(reviewRequests(t, r.h, r.task.ID)); n != 1 || requestsFor(t, r.h, r.task.ID, "sonnet", "CS-1") != 1 {
		t.Errorf("%d review requests, want sonnet's alone", n)
	}
}

// TestTheHumanWaivesAFindingWhileADecisionIsHeld: a harmful finding the
// checks report while a decision waits for them fails the checks gate,
// and the authority is told; the human's :waive lets it pass; the review
// the finding asks for is asked for then, and its approval lets the
// decision through.
func TestTheHumanWaivesAFindingWhileADecisionIsHeld(t *testing.T) {
	deferredOut := make(chan struct{})
	checker := &fakeChecker{check: func(context.Context, domain.ChangeSetID) ([]domain.ChangeFinding, error) {
		wait10(deferredOut)
		return findings(domain.SeverityHarmful), nil
	}}
	p := domain.DefaultReviewPolicy()
	p.Required, p.Reviewers = 0, []domain.AgentID{"sonnet"}
	r := newGateRun(t, gateOpts{policy: &p, checker: checker})
	var once sync.Once
	r.h.orch.Events.Subscribe(func(e domain.Event) {
		if e.Type == domain.EvtDecisionDeferred {
			once.Do(func() { close(deferredOut) })
		}
	})
	r.start()
	waitFor(t, func() bool { return len(r.notes(t, "verification-failed")) == 1 })
	told := r.notes(t, "verification-failed")[0]
	if !strings.Contains(told.Content, "CS-001 has 1 finding not waived: F1") ||
		!strings.Contains(told.Content, ":waive CS-1 <finding> <reason>") {
		t.Errorf("told %q", told.Content)
	}
	if err := r.h.orch.WaiveFinding(context.Background(), "CS-001", "F1", "the test moved"); err != nil {
		t.Fatal(err)
	}
	final := r.finish(t)
	acceptedOnce(t, r, final)
	if n := requestsFor(t, r.h, r.task.ID, "sonnet", "CS-1"); n != 1 {
		t.Errorf("sonnet was asked %d times", n)
	}
	if n := r.notes(t, "gates-passed"); len(n) != 1 || !strings.Contains(n[0].Content, "with 1 finding waived") {
		t.Errorf("gates passed %+v", n)
	}
}

// TestTheGateCanBeTurnedOff: with the change sets' gates off, a decision
// waits for no review, and a REVIEW that names a change set is advice, as
// before: nothing is stored, and nothing is refused.
func TestTheGateCanBeTurnedOff(t *testing.T) {
	r := newGateRun(t, gateOpts{deps: func(d *orchestrator.Deps) { d.GateChanges = false }})
	r.start()
	final := r.finish(t)
	acceptedOnce(t, r, final)
	if n := len(r.h.eventsFor(domain.EvtDecisionDeferred, r.task.ID)); n != 0 {
		t.Errorf("deferred %d times", n)
	}

	off := newReviewRig(t, true)
	off.checkedSet(t)
	for _, verdict := range []string{"approve", ""} {
		if _, err := off.review("rev", "CS-1", verdict); err != nil {
			t.Errorf("verdict %q: %v", verdict, err)
		}
	}
	if _, err := off.review("rev", "CS-9", "approve"); err != nil {
		t.Errorf("an unknown change set: %v", err)
	}
	if rs, _ := off.h.store.ChangeReviews.ListByTask(context.Background(), off.task.ID); len(rs) != 0 {
		t.Errorf("stored %+v", rs)
	}
	if e := off.h.eventsFor(domain.EvtChangeReviewed, off.task.ID); len(e) != 0 {
		t.Errorf("announced %+v", e)
	}
}
