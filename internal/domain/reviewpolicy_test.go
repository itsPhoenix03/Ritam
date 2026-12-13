package domain

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestRoleOnATaskOnlyNarrows: a role the task gives an agent applies where
// it narrows the registered one and nowhere else. It never widens a role,
// never makes an agent the authority, and a value that cannot be read is an
// observer's, the narrowest. An agent the task gives no role plays its
// registered one.
func TestRoleOnATaskOnlyNarrows(t *testing.T) {
	for _, tc := range []struct {
		name             string
		registered, task AgentRole
		agent            AgentID
		want             AgentRole
	}{
		{"implementer made a reviewer", RoleImplementer, RoleReviewer, "codex", RoleReviewer},
		{"implementer made an observer", RoleImplementer, RoleObserver, "codex", RoleObserver},
		{"unknown registered made a reviewer", "BOSS", RoleReviewer, "codex", RoleReviewer},
		{"reviewer made an observer", RoleReviewer, RoleObserver, "codex", RoleObserver},
		{"in any case", RoleImplementer, " reviewer ", "codex", RoleReviewer},
		{"reviewer not widened", RoleReviewer, RoleImplementer, "codex", RoleReviewer},
		{"observer not widened", RoleObserver, RoleReviewer, "codex", RoleObserver},
		{"implementer stays", RoleImplementer, RoleImplementer, "codex", RoleImplementer},
		{"a registered authority keeps its role", RoleAuthority, RoleImplementer, "codex", RoleAuthority},
		{"a registered authority narrowed", RoleAuthority, RoleReviewer, "codex", RoleReviewer},
		{"authority from the task", RoleImplementer, RoleAuthority, "codex", RoleObserver},
		{"authority from the task, lower case", RoleImplementer, "authority", "codex", RoleObserver},
		{"authority from the task for the authority", RoleAuthority, RoleAuthority, "opus", RoleObserver},
		{"unknown on the task", RoleImplementer, "BOSS", "codex", RoleObserver},
		{"empty on the task", RoleImplementer, "", "codex", RoleObserver},
		{"the authority made a reviewer", RoleAuthority, RoleReviewer, "opus", RoleReviewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &Task{ID: "TASK-1", AuthorityAgent: "opus", Participants: []AgentID{"opus", "codex"},
				Roles: map[AgentID]AgentRole{tc.agent: tc.task}}
			got := RoleOn(task, tc.agent, tc.registered)
			if got != tc.want {
				t.Errorf("RoleOn = %s, want %s", got, tc.want)
			}
			if got == RoleAuthority && tc.registered != RoleAuthority {
				t.Errorf("a task's role made %s the authority", tc.agent)
			}
		})
	}
	task := &Task{AuthorityAgent: "opus", Roles: map[AgentID]AgentRole{"codex": RoleObserver}}
	if got := RoleOn(task, "rev", RoleReviewer); got != RoleReviewer {
		t.Errorf("an agent the task sets nothing for plays its registered role: %s", got)
	}
	if got := RoleOn(nil, "codex", RoleImplementer); got != RoleImplementer {
		t.Errorf("no task, no task's role: %s", got)
	}
}

// TestATaskRoleIsImplementerReviewerOrObserver: authority is handed over,
// never set as a role, and an unknown role is refused, not stored.
func TestATaskRoleIsImplementerReviewerOrObserver(t *testing.T) {
	for in, want := range map[string]AgentRole{"implementer": RoleImplementer, "REVIEWER": RoleReviewer,
		" Observer ": RoleObserver} {
		if got, err := TaskRole(in); err != nil || got != want {
			t.Errorf("TaskRole(%q) = %s, %v", in, got, err)
		}
	}
	for in, says := range map[string]string{"authority": "authority is not a role a task gives",
		"AUTHORITY": "authority is not a role", "boss": "implementer, reviewer or observer", "": "got \"\""} {
		if _, err := TaskRole(in); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("TaskRole(%q): %v", in, err)
		}
	}
}

// TestAReviewPolicyIsCheckedForItsTask: a negative count, an unknown
// scope, and a reviewer named twice, reserved or not on the task are
// refused; an empty scope is the default's.
func TestAReviewPolicyIsCheckedForItsTask(t *testing.T) {
	task := &Task{ID: "TASK-1", AuthorityAgent: "opus", Participants: []AgentID{"opus", "codex"}}
	if err := DefaultReviewPolicy().CheckFor(task); err != nil {
		t.Errorf("the default: %v", err)
	}
	ok := ReviewPolicy{Required: 0, Reviewers: []AgentID{"codex", "opus"}, Human: true, Scope: ReviewScopeBoth}
	if err := ok.CheckFor(task); err != nil {
		t.Errorf("a valid policy: %v", err)
	}
	if err := (ReviewPolicy{Scope: ""}).CheckFor(task); err != nil {
		t.Errorf("an empty scope is the default: %v", err)
	}
	for _, tc := range []struct {
		p    ReviewPolicy
		says string
	}{
		{ReviewPolicy{Required: -1}, "required must be 0 or more, got -1"},
		{ReviewPolicy{Scope: "everything"}, `scope must be changes, decision or both, got "everything"`},
		{ReviewPolicy{Reviewers: []AgentID{"codex", "codex"}}, "codex is named twice"},
		{ReviewPolicy{Reviewers: []AgentID{"human"}}, `"human" is not an agent`},
		{ReviewPolicy{Reviewers: []AgentID{"ghost"}}, "ghost does not take part in the task"},
	} {
		if err := tc.p.CheckFor(task); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%+v: %v", tc.p, err)
		}
	}
}

// TestAScopeThatCannotBeReadReviewsBoth: what is reviewed fails closed.
func TestAScopeThatCannotBeReadReviewsBoth(t *testing.T) {
	for scope, want := range map[string][2]bool{
		ReviewScopeChanges: {true, false}, ReviewScopeDecision: {false, true}, ReviewScopeBoth: {true, true},
		"": {true, true}, "nonsense": {true, true},
	} {
		p := ReviewPolicy{Scope: scope}
		if got := [2]bool{p.ReviewsChanges(), p.ReviewsDecision()}; got != want {
			t.Errorf("scope %q reviews (changes, decision) %v, want %v", scope, got, want)
		}
	}
	if d := DefaultReviewPolicy(); d.Required != 1 || d.Scope != ReviewScopeChanges || d.Human || d.AllowSelf ||
		len(d.Reviewers) != 0 {
		t.Errorf("the default policy: %+v", d)
	}
}

// TestATaskWithoutAReviewPolicyReadsAsTheDefault: a task stored before
// review policies existed has neither a review nor roles; it reads back
// with the default policy and the agents' registered roles. A policy that
// was stored, even one needing no approval, reads back as it was.
func TestATaskWithoutAReviewPolicyReadsAsTheDefault(t *testing.T) {
	var old Task
	if err := json.Unmarshal([]byte(`{"ID":"TASK-001","Title":"old","AuthorityAgent":"opus",`+
		`"Participants":["opus","codex"],"State":"COMPLETED"}`), &old); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(old.Review, DefaultReviewPolicy()) || old.Roles != nil || old.Title != "old" {
		t.Errorf("an old task reads as %+v, roles %v", old.Review, old.Roles)
	}
	if got := RoleOn(&old, "codex", RoleReviewer); got != RoleReviewer {
		t.Errorf("an old task's agents play their registered roles: %s", got)
	}

	stored := Task{ID: "TASK-002", Review: ReviewPolicy{Required: 0, Scope: ReviewScopeDecision},
		Roles: map[AgentID]AgentRole{"codex": RoleObserver}}
	data, err := json.Marshal(&stored)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"review":{"required":0,"scope":"decision"}`) ||
		!strings.Contains(string(data), `"roles":{"codex":"OBSERVER"}`) {
		t.Errorf("stored as %s", data)
	}
	var back Task
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Review, stored.Review) || !reflect.DeepEqual(back.Roles, stored.Roles) {
		t.Errorf("read back as %+v, roles %v", back.Review, back.Roles)
	}
	if err := json.Unmarshal([]byte(`{"review":`), &back); err == nil {
		t.Error("a broken document is an error")
	}
}

// TestACloneSharesNoPolicyOrRoles: a copy's reviewers and roles are its own.
func TestACloneSharesNoPolicyOrRoles(t *testing.T) {
	task := &Task{Review: ReviewPolicy{Reviewers: []AgentID{"codex"}}, Roles: map[AgentID]AgentRole{"codex": RoleReviewer}}
	cp := task.Clone()
	cp.Review.Reviewers[0] = "opus"
	cp.Roles["codex"] = RoleObserver
	if task.Review.Reviewers[0] != "codex" || task.Roles["codex"] != RoleReviewer {
		t.Errorf("the clone shares the original's: %+v %v", task.Review, task.Roles)
	}
	if (&Task{}).Clone().Roles != nil {
		t.Error("no roles stay none")
	}
}

// TestAReviewPolicyIsDescribedInTheSettingsWords: what the events and the
// screen say about a policy.
func TestAReviewPolicyIsDescribedInTheSettingsWords(t *testing.T) {
	for _, tc := range []struct {
		p    ReviewPolicy
		want string
	}{
		{ReviewPolicy{Required: 1, Scope: ReviewScopeChanges}, "required 1, reviewers auto, human no, scope changes"},
		{ReviewPolicy{Required: 2, Reviewers: []AgentID{"codex", "opus"}, Human: true, AllowSelf: true},
			"required 2, reviewers codex,opus, human yes, scope changes, allowSelf yes"},
	} {
		if got := tc.p.Summary(); got != tc.want {
			t.Errorf("Summary() = %q, want %q", got, tc.want)
		}
	}
	if !slices.Equal(DefaultReviewPolicy().Clone().Reviewers, nil) {
		t.Error("the default names no reviewer")
	}
}
