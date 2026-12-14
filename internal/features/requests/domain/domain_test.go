package domain

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func mem(id string, role Role, days int) Member {
	return Member{ID: id, Role: role, JoinedAt: t0.Add(time.Duration(days) * 24 * time.Hour)}
}

// Five members: O (Owner), A, B, C, D, E would be six, so: O owner, A, B, C editors, D editor.
func five() []Member {
	return []Member{mem("O", RoleOwner, 0), mem("A", RoleEditor, 1), mem("B", RoleEditor, 2), mem("C", RoleViewer, 3), mem("D", RoleEditor, 4)}
}

func removalOfD() Request {
	return Request{ID: "r", Type: TypeRemoval, Status: StatusOpen, RequestedBy: "A", TargetID: "D"}
}

// Test17_30_RemovalMajority is scenario 30: 5 members, A requests the removal of D. Voters are O, A, B, C (4).
// A counts as 1. One more is 2 of 4 (not more than half). A third makes 3 and the removal is approved.
func Test17_30_RemovalMajority(t *testing.T) {
	r, m := removalOfD(), five()
	if got := Voters(r, m); len(got) != 4 {
		t.Fatalf("voters %v", got)
	}
	votes := map[string]Vote{"A": VoteApprove}
	if tl := Evaluate(r, m, votes); tl.Approvals != 1 || tl.Needed != 3 || tl.Decision != Pending {
		t.Fatalf("%+v", tl)
	}
	votes["B"] = VoteApprove
	if tl := Evaluate(r, m, votes); tl.Approvals != 2 || tl.Needed != 3 || tl.Decision != Pending {
		t.Fatalf("2 of 4 is not more than half: %+v", tl)
	}
	votes["C"] = VoteApprove
	if tl := Evaluate(r, m, votes); tl.Approvals != 3 || tl.Decision != Approved {
		t.Fatalf("3 of 4 must approve: %+v", tl)
	}
}

func Test17_30_NeededIsStrictMajority(t *testing.T) {
	want := map[int]int{1: 1, 2: 2, 3: 2, 4: 3, 5: 3, 19: 10}
	for n, w := range want {
		if got := Needed(TypeRemoval, n); got != w {
			t.Errorf("voters %d: needed %d, want %d", n, got, w)
		}
	}
	if Needed(TypeDeleteSpace, 3) != 3 || Needed(TypeOwnershipTransfer, 1) != 1 || Needed(TypeExpenseDelete, 4) != 1 {
		t.Fatal("needed per type")
	}
}

func Test17_30_OwnerRejectionCancelsUnlessOwnerIsTarget(t *testing.T) {
	r, m := removalOfD(), five()
	tl := Evaluate(r, m, map[string]Vote{"A": VoteApprove, "O": VoteReject})
	if tl.Decision != Rejected || tl.CloseReason != ReasonOwnerRejected {
		t.Fatalf("%+v", tl)
	}
	// the Owner is the target: not a voter, so there is no veto
	r = Request{Type: TypeRemoval, Status: StatusOpen, RequestedBy: "A", TargetID: "O"}
	if v := Voters(r, m); len(v) != 4 || isVoter(v, "O") {
		t.Fatalf("voters %v", v)
	}
	if tl := Evaluate(r, m, map[string]Vote{"A": VoteApprove, "O": VoteReject}); tl.Decision != Pending {
		t.Fatalf("an Owner who is the target cannot block: %+v", tl)
	}
}

func Test17_30_OneVoterOrTwoVoters(t *testing.T) {
	two := []Member{mem("O", RoleOwner, 0), mem("A", RoleEditor, 1)}
	r := Request{Type: TypeRemoval, Status: StatusOpen, RequestedBy: "A", TargetID: "O"}
	if tl := Evaluate(r, two, map[string]Vote{"A": VoteApprove}); tl.Decision != Approved || tl.Needed != 1 {
		t.Fatalf("1 voter: %+v", tl)
	}
	three := []Member{mem("O", RoleOwner, 0), mem("A", RoleEditor, 1), mem("B", RoleEditor, 2)}
	r = Request{Type: TypeRemoval, Status: StatusOpen, RequestedBy: "A", TargetID: "B"}
	if tl := Evaluate(r, three, map[string]Vote{"A": VoteApprove}); tl.Decision != Pending || tl.Needed != 2 {
		t.Fatalf("2 voters need both: %+v", tl)
	}
}

func Test17_30_MajorityBecomesImpossible(t *testing.T) {
	r, m := removalOfD(), five() // voters O A B C, needed 3
	votes := map[string]Vote{"A": VoteApprove, "B": VoteReject, "C": VoteReject}
	if tl := Evaluate(r, m, votes); tl.Decision != Rejected || tl.CloseReason != ReasonRejected {
		t.Fatalf("%+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"A": VoteApprove, "B": VoteReject}); tl.Decision != Pending {
		t.Fatalf("still possible: %+v", tl)
	}
}

// Test17_31_DeleteNeedsEveryone: 3 other members, two approve and one rejects: rejected. All approve: approved.
func Test17_31_DeleteNeedsEveryone(t *testing.T) {
	m := []Member{mem("O", RoleOwner, 0), mem("A", RoleEditor, 1), mem("B", RoleEditor, 2), mem("C", RoleViewer, 3)}
	r := Request{Type: TypeDeleteSpace, Status: StatusOpen, RequestedBy: "O"}
	if v := Voters(r, m); len(v) != 3 {
		t.Fatalf("voters %v", v)
	}
	if tl := Evaluate(r, m, map[string]Vote{"A": VoteApprove, "B": VoteApprove}); tl.Decision != Pending || tl.Needed != 3 {
		t.Fatalf("%+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"A": VoteApprove, "B": VoteApprove, "C": VoteReject}); tl.Decision != Rejected {
		t.Fatalf("one rejection ends it: %+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"A": VoteApprove, "B": VoteApprove, "C": VoteApprove}); tl.Decision != Approved {
		t.Fatalf("%+v", tl)
	}
	// only member: nobody else can vote, it completes at once (9.2a)
	if tl := Evaluate(r, []Member{mem("O", RoleOwner, 0)}, nil); tl.Decision != Approved || tl.Needed != 0 {
		t.Fatalf("only member: %+v", tl)
	}
}

// Test17_33_TransferOnlyTargetVotes: only the target votes and one approval is enough.
func Test17_33_TransferOnlyTargetVotes(t *testing.T) {
	m := five()
	r := Request{Type: TypeOwnershipTransfer, Status: StatusOpen, RequestedBy: "O", TargetID: "B"}
	if v := Voters(r, m); len(v) != 1 || v[0] != "B" {
		t.Fatalf("voters %v", v)
	}
	if tl := Evaluate(r, m, map[string]Vote{"A": VoteApprove, "C": VoteApprove}); tl.Decision != Pending {
		t.Fatalf("others' votes must not count: %+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"B": VoteApprove}); tl.Decision != Approved {
		t.Fatalf("%+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"B": VoteReject}); tl.Decision != Rejected {
		t.Fatalf("%+v", tl)
	}
}

func TestExpenseDeleteNeedsOneOtherEditorOrOwner(t *testing.T) {
	m := five()
	r := Request{Type: TypeExpenseDelete, Status: StatusOpen, RequestedBy: "A", TargetExpenseID: "e"}
	v := Voters(r, m)
	want := map[string]bool{"O": true, "B": true, "D": true}
	if len(v) != 3 {
		t.Fatalf("voters %v", v)
	}
	for _, id := range v {
		if !want[id] {
			t.Fatalf("%s may not vote (requester and Viewer excluded): %v", id, v)
		}
	}
	if tl := Evaluate(r, m, map[string]Vote{"A": VoteApprove}); tl.Decision != Pending {
		t.Fatalf("the requester cannot approve their own: %+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"B": VoteApprove}); tl.Decision != Approved {
		t.Fatalf("one other Editor is enough: %+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"O": VoteApprove}); tl.Decision != Approved {
		t.Fatalf("the Owner is enough: %+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"B": VoteReject}); tl.Decision != Pending {
		t.Fatalf("another Editor's rejection alone does not end it: %+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"O": VoteReject}); tl.Decision != Rejected || tl.CloseReason != ReasonOwnerRejected {
		t.Fatalf("the Owner's rejection ends it: %+v", tl)
	}
	if tl := Evaluate(r, m, map[string]Vote{"B": VoteReject, "D": VoteReject, "O": VoteReject}); tl.Decision != Rejected {
		t.Fatalf("%+v", tl)
	}
}

func TestOwnerActsAlone(t *testing.T) {
	for _, ty := range []Type{TypeRemoval, TypeDeleteSpace, TypeExpenseDelete} {
		if !OwnerActsAlone(ty, RoleOwner) || OwnerActsAlone(ty, RoleEditor) || OwnerActsAlone(ty, RoleViewer) {
			t.Errorf("%s", ty)
		}
	}
	if OwnerActsAlone(TypeOwnershipTransfer, RoleOwner) {
		t.Fatal("a transfer needs the target to accept")
	}
}

func TestVoteChangeRules(t *testing.T) {
	cases := []struct {
		prev, next Vote
		ok         bool
	}{
		{"", VoteApprove, true}, {"", VoteReject, true},
		{VoteApprove, VoteReject, true}, {VoteApprove, VoteApprove, false},
		{VoteReject, VoteApprove, false}, {VoteReject, VoteReject, false},
	}
	for _, c := range cases {
		if CanCast(c.prev, c.next) != c.ok {
			t.Errorf("%q to %q: want %v", c.prev, c.next, c.ok)
		}
	}
	r, m := removalOfD(), five()
	if !CanVote(r, "B", m, nil) || !CanVote(r, "B", m, map[string]Vote{"B": VoteApprove}) || CanVote(r, "B", m, map[string]Vote{"B": VoteReject}) {
		t.Fatal("canVote")
	}
	if CanVote(r, "D", m, nil) {
		t.Fatal("the target of a removal has no vote")
	}
	closed := r
	closed.Status = StatusApproved
	if CanVote(closed, "B", m, nil) {
		t.Fatal("closed")
	}
}

func Test17_30_VotesOfFormerMembersDoNotCount(t *testing.T) {
	r, m := removalOfD(), five()
	votes := map[string]Vote{"A": VoteApprove, "B": VoteApprove, "X": VoteApprove, "Y": VoteApprove} // X and Y left
	if tl := Evaluate(r, m, votes); tl.Approvals != 2 || tl.Decision != Pending {
		t.Fatalf("%+v", tl)
	}
}

func TestExpiryAndVisibility(t *testing.T) {
	if TTL(TypeRemoval) != 48*time.Hour || TTL(TypeDeleteSpace) != 7*24*time.Hour || TTL(TypeOwnershipTransfer) != 7*24*time.Hour || TTL(TypeExpenseDelete) != 7*24*time.Hour {
		t.Fatal("ttl")
	}
	r := Request{Status: StatusOpen, ExpiresAt: t0}
	if Expired(r, t0.Add(-time.Second)) || !Expired(r, t0) {
		t.Fatal("expiry boundary")
	}
	closed := t0
	c := Request{Status: StatusApproved, ClosedAt: &closed}
	if !VisibleClosed(c, t0.Add(30*24*time.Hour)) || VisibleClosed(c, t0.Add(30*24*time.Hour+time.Second)) {
		t.Fatal("30 day window")
	}
}

func TestParseClientID(t *testing.T) {
	if _, ok := ParseClientID("11111111-1111-4111-8111-111111111111"); !ok {
		t.Fatal("v4")
	}
	if _, ok := ParseClientID("11111111-1111-1111-8111-111111111111"); ok {
		t.Fatal("v1 accepted")
	}
}
