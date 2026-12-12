package domain

import (
	"slices"
	"strings"
	"testing"
)

// TestRoleOnReadsAnUnknownRoleAsAnImplementer: a role is read the way the
// settings write it, in any case; one that is unknown or unset is an
// implementer, never more.
func TestRoleOnReadsAnUnknownRoleAsAnImplementer(t *testing.T) {
	task := &Task{ID: "TASK-1", AuthorityAgent: "opus", Participants: []AgentID{"opus", "rev"}}
	for in, want := range map[AgentRole]AgentRole{
		RoleAuthority:   RoleAuthority,
		RoleImplementer: RoleImplementer,
		RoleReviewer:    RoleReviewer,
		RoleObserver:    RoleObserver,
		"reviewer":      RoleReviewer,
		" Observer ":    RoleObserver,
		"":              RoleImplementer,
		"BOSS":          RoleImplementer,
		"ROOT":          RoleImplementer,
	} {
		if got := RoleOn(task, "rev", in); got != want {
			t.Errorf("RoleOn(%q) = %q, want %q", in, got, want)
		}
		if got := RoleOn(nil, "rev", in); got != want {
			t.Errorf("RoleOn(nil task, %q) = %q, want %q", in, got, want)
		}
	}
}

// TestOnlyReviewersAndObserversAreReadOnly: the two roles that change no
// files whatever they were granted.
func TestOnlyReviewersAndObserversAreReadOnly(t *testing.T) {
	for _, r := range []AgentRole{RoleReviewer, RoleObserver} {
		if !r.ReadOnly() {
			t.Errorf("%s must be read-only", r)
		}
	}
	for _, r := range []AgentRole{RoleAuthority, RoleImplementer, ""} {
		if r.ReadOnly() {
			t.Errorf("%q must not be read-only", r)
		}
	}
}

// TestAllowedTypesForEachRole pins what each role is offered: the
// authority's and an implementer's types are what they always were, a
// reviewer's and an observer's are what their part needs, a role that is
// unknown gets an implementer's, and ERROR is offered to nobody.
func TestAllowedTypesForEachRole(t *testing.T) {
	everything := []MessageType{
		MsgTaskAssignment, MsgDelegate, MsgQuestion, MsgAnswer, MsgInformation, MsgProposal, MsgReview,
		MsgChallenge, MsgApprove, MsgReject, MsgRequestChange, MsgImplement, MsgImplementationResult,
		MsgTestResult, MsgFinalDecision, MsgStatusUpdate,
	}
	supporting := []MessageType{
		MsgQuestion, MsgAnswer, MsgInformation, MsgProposal, MsgReview, MsgChallenge,
		MsgImplementationResult, MsgTestResult, MsgStatusUpdate,
	}
	reviewer := []MessageType{
		MsgQuestion, MsgAnswer, MsgInformation, MsgProposal, MsgReview, MsgChallenge, MsgStatusUpdate,
	}
	observer := []MessageType{MsgQuestion, MsgInformation, MsgStatusUpdate}

	for _, tc := range []struct {
		role      AgentRole
		authority bool
		want      []MessageType
	}{
		{RoleAuthority, true, everything},
		{RoleImplementer, true, everything},
		{RoleReviewer, true, everything},
		{RoleObserver, true, everything},
		{"BOSS", true, everything},
		{RoleAuthority, false, supporting},
		{RoleImplementer, false, supporting},
		{"", false, supporting},
		{"BOSS", false, supporting},
		{RoleReviewer, false, reviewer},
		{RoleObserver, false, observer},
	} {
		got := AllowedTypesFor(tc.role, tc.authority)
		if !slices.Equal(got, tc.want) {
			t.Errorf("AllowedTypesFor(%q, %v) = %v, want %v", tc.role, tc.authority, got, tc.want)
		}
		if slices.Contains(got, MsgError) {
			t.Errorf("AllowedTypesFor(%q, %v) offers ERROR", tc.role, tc.authority)
		}
	}
	if !slices.Equal(AllowedTypes(true), everything) || !slices.Equal(AllowedTypes(false), supporting) {
		t.Errorf("AllowedTypes is an implementer's: %v / %v", AllowedTypes(true), AllowedTypes(false))
	}
}

// TestEveryRefusedTypeHasAnAlternativeTheRoleMaySend: a refusal tells the
// agent what to send instead, and what it names is something the agent's
// role lets it send; an observer is never pointed at a REVIEW.
func TestEveryRefusedTypeHasAnAlternativeTheRoleMaySend(t *testing.T) {
	for _, role := range []AgentRole{RoleImplementer, RoleReviewer, RoleObserver} {
		allowed := AllowedTypesFor(role, false)
		for _, typ := range AllMessageTypes() {
			if typ == MsgError || slices.Contains(allowed, typ) {
				continue
			}
			alt := AlternativeFor(role, typ)
			if alt == "" {
				t.Errorf("%s may not send %s and is told nothing to send instead", role, typ)
				continue
			}
			for _, word := range strings.FieldsFunc(alt, func(r rune) bool { return r != '_' && (r < 'A' || r > 'Z') }) {
				if IsKnownMessageType(MessageType(word)) && !slices.Contains(allowed, MessageType(word)) {
					t.Errorf("%s refused %s is told to send %s, which it may not send: %q", role, typ, word, alt)
				}
			}
		}
	}
	if got := AlternativeFor(RoleObserver, MsgApprove); strings.Contains(got, "REVIEW") {
		t.Errorf("an observer must not be pointed at a REVIEW: %q", got)
	}
	if got := AlternativeFor(RoleReviewer, MsgApprove); got != SupportingAlternative(MsgApprove) {
		t.Errorf("a reviewer refused APPROVE gets the supporting alternative: %q", got)
	}
}

// TestARoleWidensOnlyTowardsMore: an observer does least, then a reviewer,
// then an implementer or an authority; a role that is unknown reads as an
// implementer.
func TestARoleWidensOnlyTowardsMore(t *testing.T) {
	order := []AgentRole{RoleObserver, RoleReviewer, RoleImplementer}
	for i, lo := range order {
		for j, hi := range order {
			if got := hi.Widens(lo); got != (j > i) {
				t.Errorf("%s.Widens(%s) = %v", hi, lo, got)
			}
		}
	}
	for _, same := range [][2]AgentRole{{RoleAuthority, RoleImplementer}, {RoleImplementer, RoleAuthority},
		{"", RoleImplementer}, {"BOSS", RoleAuthority}, {"reviewer", RoleReviewer}} {
		if same[0].Widens(same[1]) {
			t.Errorf("%q.Widens(%q) must be false", same[0], same[1])
		}
	}
	if !AgentRole("").Widens(RoleReviewer) || !AgentRole("BOSS").Widens(RoleObserver) {
		t.Error("an unset or unknown role reads as an implementer, wider than a read-only role")
	}
}
