package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/notify"
)

var ctx = context.Background()

const (
	sp1 = "00000000-0000-4000-8000-0000000000f1"
	sp2 = "00000000-0000-4000-8000-0000000000f2"
	o   = "00000000-0000-4000-8000-0000000000a0" // Owner
	a   = "00000000-0000-4000-8000-0000000000a1" // Editor, longest tenured
	b   = "00000000-0000-4000-8000-0000000000a2" // Editor
	c   = "00000000-0000-4000-8000-0000000000a3" // Viewer
	d   = "00000000-0000-4000-8000-0000000000a4" // Editor
	out = "00000000-0000-4000-8000-0000000000ee" // not a member
	e1  = "00000000-0000-4000-8000-0000000000e1" // an expense
)

type harness struct {
	svc     *Service
	clock   *fakeClock
	store   *memStore
	limiter *fakeLimiter
	guard   *fakeGuard
	notes   *recNotifier
	n       int
}

var t0 = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

func newHarness() *harness {
	clock := &fakeClock{now: t0}
	h := &harness{clock: clock, store: newMemStore(), guard: &fakeGuard{}, notes: &recNotifier{},
		limiter: &fakeLimiter{clock: clock, hits: map[string]int{}, start: map[string]time.Time{}}}
	h.store.guard = h.guard
	h.svc = h.service(Rule{Max: 1000, Window: time.Hour}, Rule{Max: 1000, Window: time.Hour})
	st := h.store.st
	st.spaces[sp1], st.spaces[sp2] = "Our House", "Other"
	for i, m := range []struct {
		u    string
		role domain.Role
	}{{o, domain.RoleOwner}, {a, domain.RoleEditor}, {b, domain.RoleEditor}, {c, domain.RoleViewer}, {d, domain.RoleEditor}} {
		st.members = append(st.members, mMember{space: sp1, user: m.u, role: m.role, joined: t0.Add(-time.Duration(100-i) * 24 * time.Hour), active: true})
		st.names[m.u] = "Name" + m.u[len(m.u)-2:]
	}
	st.members = append(st.members, mMember{space: sp2, user: o, role: domain.RoleOwner, joined: t0, active: true})
	st.expenses[sp1+"|"+e1] = mExpense{version: 1, date: "2026-12-10"}
	return h
}

func (h *harness) service(user, space Rule) *Service {
	return New(Deps{Store: h.store, Clock: h.clock, Limiter: h.limiter, Notifier: h.notes}, Config{User: user, Space: space})
}

func (h *harness) rid() string {
	h.n++
	return fmt.Sprintf("11111111-1111-4111-8111-%012d", h.n)
}

func wantCode(t *testing.T, err error, code domain.Code) *domain.Error {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != code {
		t.Fatalf("want error code %s, got %v", code, err)
	}
	return de
}

func (h *harness) removal(t *testing.T, by, target string) View {
	t.Helper()
	r, err := h.svc.Create(ctx, by, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: target})
	if err != nil {
		t.Fatalf("create removal: %v", err)
	}
	return r.View
}

func (h *harness) vote(t *testing.T, by, req string, v domain.Vote) View {
	t.Helper()
	view, err := h.svc.Vote(ctx, by, sp1, req, v)
	if err != nil {
		t.Fatalf("vote: %v", err)
	}
	return view
}

func (h *harness) active(space, user string) bool {
	for _, m := range h.store.st.members {
		if m.space == space && m.user == user && m.active {
			return true
		}
	}
	return false
}

func (h *harness) roleOf(user string) domain.Role {
	for _, m := range h.store.st.members {
		if m.space == sp1 && m.user == user && m.active {
			return m.role
		}
	}
	return ""
}

func (h *harness) audited(action, actor string) int {
	n := 0
	for _, x := range h.store.st.audit {
		if strings.HasPrefix(x, action+"|"+actor+"|") {
			n++
		}
	}
	return n
}

func (h *harness) auditedAny(action string) int {
	n := 0
	for _, x := range h.store.st.audit {
		if strings.HasPrefix(x, action+"|") {
			n++
		}
	}
	return n
}

// ---- removal ----

// Test17_30_RemovalMajority: A (Editor) starts the removal of D. Voters are O, A, B, C. A counts as 1, B makes 2 (not
// more than half of 4), C makes 3 and D is removed. The numbers come from the server on every reply.
func Test17_30_RemovalMajority(t *testing.T) {
	h := newHarness()
	v := h.removal(t, a, d)
	if v.Status != domain.StatusOpen || v.Approvals != 1 || v.Needed != 3 || v.MyVote != "approve" || v.CanVote != true || !v.CanCancel || v.Target.ID != d {
		t.Fatalf("%+v", v)
	}
	if !v.ExpiresAt.Equal(t0.Add(48 * time.Hour)) {
		t.Fatalf("a removal lives 48 hours, got %v", v.ExpiresAt)
	}
	if v = h.vote(t, b, v.ID, domain.VoteApprove); v.Approvals != 2 || v.Status != domain.StatusOpen || !h.active(sp1, d) {
		t.Fatalf("2 of 4 is not more than half: %+v", v)
	}
	v = h.vote(t, c, v.ID, domain.VoteApprove)
	if v.Status != domain.StatusApproved || v.Approvals != 3 || v.Needed != 3 || v.CanVote || v.CanCancel {
		t.Fatalf("%+v", v)
	}
	if h.active(sp1, d) {
		t.Fatal("D is still a member")
	}
	if !h.store.st.members[4].left.Equal(t0) || h.store.st.members[4].user != d {
		t.Fatal("left_at must be the approval time and the row must stay")
	}
	if h.audited("member.remove", c) != 1 || h.auditedAny("request.create") != 1 || h.auditedAny("request.approve") != 2 {
		t.Fatalf("audit %v", h.store.st.audit)
	}
}

func Test17_30_OwnerRejectionCancels(t *testing.T) {
	h := newHarness()
	v := h.removal(t, a, d)
	v = h.vote(t, o, v.ID, domain.VoteReject)
	if v.Status != domain.StatusRejected || v.Reason != "owner_rejected" || !h.active(sp1, d) {
		t.Fatalf("%+v", v)
	}
	if h.audited("request.reject", o) != 1 {
		t.Fatal("reject must be in the activity log")
	}
}

func Test17_30_MajorityBecomesImpossible(t *testing.T) {
	h := newHarness()
	v := h.removal(t, a, d)
	h.vote(t, b, v.ID, domain.VoteReject)
	v = h.vote(t, c, v.ID, domain.VoteReject) // A approved, B and C rejected: 1 + O undecided < 3
	if v.Status != domain.StatusRejected || v.Reason != "rejected" || !h.active(sp1, d) {
		t.Fatalf("%+v", v)
	}
}

// Test17_30_OwnerRemovesAtOnce: the Owner needs nobody's approval (0.11). It still goes through POST requests and
// the reply is the completed request.
func Test17_30_OwnerRemovesAtOnce(t *testing.T) {
	h := newHarness()
	r, err := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: b})
	if err != nil || !r.Created {
		t.Fatalf("%+v %v", r, err)
	}
	v := r.View
	if v.Status != domain.StatusApproved || v.Needed != 0 || v.Approvals != 0 || v.CanVote || v.CanCancel || h.active(sp1, b) {
		t.Fatalf("%+v", v)
	}
	if len(h.store.st.votes[v.ID]) != 0 {
		t.Fatal("no votes are cast when the Owner acts alone")
	}
	if h.audited("request.create", o) != 1 || h.audited("member.remove", o) != 1 {
		t.Fatalf("audit %v", h.store.st.audit)
	}
	// the Owner's own remove does not bypass the shape rules
	_, err = h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: o})
	wantCode(t, err, domain.CodeValidation)
	_, err = h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: out})
	wantCode(t, err, domain.CodeMemberNotFound)
}

// H2 (owner decision): the Owner leaves only through ownership_transfer and then leave. A removal that targets the
// Owner is refused at create, whoever asks and however few voters there are.
func TestH2_RemovalOfTheOwnerIsRefusedAtCreate(t *testing.T) {
	h := newHarness()
	for _, who := range []string{a, b, d} {
		_, err := h.svc.Create(ctx, who, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: o})
		wantCode(t, err, domain.CodeOwnerRoleLocked)
	}
	if len(h.store.st.requests) != 0 || !h.active(sp1, o) || h.roleOf(o) != domain.RoleOwner || len(h.notes.kinds()) != 0 {
		t.Fatal("a refused removal left state or sent a notification")
	}
	// the same with a single voter (it used to complete at once and hand the Space over)
	h.store.st.members = []mMember{
		{space: sp1, user: o, role: domain.RoleOwner, joined: t0.Add(-48 * time.Hour), active: true},
		{space: sp1, user: a, role: domain.RoleEditor, joined: t0.Add(-24 * time.Hour), active: true},
	}
	_, err := h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: o})
	wantCode(t, err, domain.CodeOwnerRoleLocked)
}

// An open removal whose target became Owner meanwhile (an ownership transfer) must not remove the new Owner.
func TestH2_RemovalOfSomeoneWhoBecameOwnerIsCancelledAtCompletion(t *testing.T) {
	h := newHarness()
	v := h.removal(t, a, d) // D is an Editor now: voters O, B, C, D minus D, needed 3 with A counting
	for i := range h.store.st.members {
		if h.store.st.members[i].user == d && h.store.st.members[i].space == sp1 {
			h.store.st.members[i].role = domain.RoleOwner // D became Owner, the old Owner is an Editor
		}
		if h.store.st.members[i].user == o && h.store.st.members[i].space == sp1 {
			h.store.st.members[i].role = domain.RoleEditor
		}
	}
	h.vote(t, b, v.ID, domain.VoteApprove)
	got := h.vote(t, c, v.ID, domain.VoteApprove)
	if got.Status != domain.StatusCancelled || got.Reason != "owner_role_locked" || !h.active(sp1, d) || h.roleOf(d) != domain.RoleOwner {
		t.Fatalf("%+v", got)
	}
}

func TestRemovalNeedsAnEligibleStarterAndTarget(t *testing.T) {
	h := newHarness()
	_, err := h.svc.Create(ctx, c, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: d})
	wantCode(t, err, domain.CodeForbidden) // a Viewer cannot start one
	_, err = h.svc.Create(ctx, out, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: d})
	wantCode(t, err, domain.CodeNotFound)
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: a})
	wantCode(t, err, domain.CodeValidation)
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: out})
	wantCode(t, err, domain.CodeMemberNotFound)
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "removal"})
	wantCode(t, err, domain.CodeValidation)
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: "not-a-uuid", Type: "removal", TargetMemberID: d})
	wantCode(t, err, domain.CodeValidation)
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "bogus", TargetMemberID: d})
	wantCode(t, err, domain.CodeValidation)
	if len(h.store.st.requests) != 0 {
		t.Fatal("a refused create left a row")
	}
}

func TestOnlyOneOpenRemovalPerTarget(t *testing.T) {
	h := newHarness()
	h.removal(t, a, d)
	_, err := h.svc.Create(ctx, b, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: d})
	wantCode(t, err, domain.CodeRequestExists)
	if _, err = h.svc.Create(ctx, b, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: c}); err != nil {
		t.Fatalf("another target is fine: %v", err)
	}
}

// ---- idempotent create ----

func TestIdempotentCreateReplayAndConflicts(t *testing.T) {
	h := newHarness()
	id := h.rid()
	first, err := h.svc.Create(ctx, a, sp1, CreateInput{ID: id, Type: "removal", TargetMemberID: d})
	if err != nil || !first.Created {
		t.Fatalf("%+v %v", first, err)
	}
	h.vote(t, b, first.View.ID, domain.VoteApprove) // the replay shows the request as it is now
	again, err := h.svc.Create(ctx, a, sp1, CreateInput{ID: id, Type: "removal", TargetMemberID: d})
	if err != nil || again.Created || again.View.ID != id || again.View.Approvals != 2 {
		t.Fatalf("replay: %+v %v", again, err)
	}
	if len(h.store.st.requests) != 1 || h.auditedAny("request.create") != 1 {
		t.Fatal("a replay must not write a second row or audit entry")
	}
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: id, Type: "removal", TargetMemberID: c}) // another body
	wantCode(t, err, domain.CodeConflict)
	_, err = h.svc.Create(ctx, b, sp1, CreateInput{ID: id, Type: "removal", TargetMemberID: d}) // another caller
	wantCode(t, err, domain.CodeConflict)
	_, err = h.svc.Create(ctx, o, sp2, CreateInput{ID: id, Type: "ownership_transfer", TargetMemberID: o}) // another Space
	wantCode(t, err, domain.CodeConflict)
}

func TestConcurrentIdenticalCreatesMakeOneRequest(t *testing.T) {
	h := newHarness()
	id := h.rid()
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, replayed := 0, 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := h.svc.Create(ctx, a, sp1, CreateInput{ID: id, Type: "removal", TargetMemberID: d})
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if r.Created {
				created++
			} else {
				replayed++
			}
		}()
	}
	wg.Wait()
	if created != 1 || replayed != 19 || len(h.store.st.requests) != 1 {
		t.Fatalf("created=%d replayed=%d rows=%d", created, replayed, len(h.store.st.requests))
	}
}

// ---- votes ----

func TestVoteRules(t *testing.T) {
	h := newHarness()
	v := h.removal(t, a, d)
	_, err := h.svc.Vote(ctx, d, sp1, v.ID, domain.VoteApprove) // the target has no vote
	wantCode(t, err, domain.CodeNotAVoter)
	_, err = h.svc.Vote(ctx, a, sp1, v.ID, domain.VoteApprove) // A approved by starting it
	wantCode(t, err, domain.CodeAlreadyVoted)
	if got := h.vote(t, b, v.ID, domain.VoteApprove); got.MyVote != "approve" || got.Approvals != 2 {
		t.Fatalf("%+v", got)
	}
	_, err = h.svc.Vote(ctx, b, sp1, v.ID, domain.VoteApprove) // the same vote twice
	wantCode(t, err, domain.CodeAlreadyVoted)
	got := h.vote(t, b, v.ID, domain.VoteReject) // approve may change to reject
	if got.MyVote != "reject" || got.Approvals != 1 || got.CanVote {
		t.Fatalf("%+v", got)
	}
	_, err = h.svc.Vote(ctx, b, sp1, v.ID, domain.VoteApprove) // never the reverse
	wantCode(t, err, domain.CodeAlreadyVoted)
	_, err = h.svc.Vote(ctx, out, sp1, v.ID, domain.VoteApprove)
	wantCode(t, err, domain.CodeNotFound)
	_, err = h.svc.Vote(ctx, c, sp2, v.ID, domain.VoteApprove) // not in that Space
	wantCode(t, err, domain.CodeNotFound)
	_, err = h.svc.Vote(ctx, o, sp2, v.ID, domain.VoteApprove) // member of Space 2, request belongs to Space 1
	wantCode(t, err, domain.CodeNotFound)
	_, err = h.svc.Vote(ctx, c, sp1, "nope", domain.VoteApprove)
	wantCode(t, err, domain.CodeNotFound)
}

func TestFinishedRequestsRefuseVotesAndCancels(t *testing.T) {
	h := newHarness()
	v := h.removal(t, a, d)
	h.vote(t, o, v.ID, domain.VoteReject)
	_, err := h.svc.Vote(ctx, b, sp1, v.ID, domain.VoteApprove)
	wantCode(t, err, domain.CodeRequestClosed)
	_, err = h.svc.Cancel(ctx, a, sp1, v.ID)
	wantCode(t, err, domain.CodeRequestClosed)
}

func TestCancelOnlyByRequester(t *testing.T) {
	h := newHarness()
	v := h.removal(t, a, d)
	_, err := h.svc.Cancel(ctx, b, sp1, v.ID)
	wantCode(t, err, domain.CodeForbidden)
	got, err := h.svc.Cancel(ctx, a, sp1, v.ID)
	if err != nil || got.Status != domain.StatusCancelled || got.Reason != "requester_cancelled" || got.CanVote || got.CanCancel {
		t.Fatalf("%+v %v", got, err)
	}
	if h.audited("request.cancel", a) != 1 {
		t.Fatal("cancel must be in the activity log")
	}
	if _, err := h.svc.Create(ctx, b, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: d}); err != nil {
		t.Fatalf("a cancelled request frees the target: %v", err)
	}
}

// Last two votes at once complete the request exactly once.
func TestConcurrentLastVotesCompleteOnce(t *testing.T) {
	for i := 0; i < 25; i++ {
		h := newHarness()
		v := h.removal(t, a, d) // needed 3, A has 1
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for k, u := range []string{b, c} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[k] = h.svc.Vote(ctx, u, sp1, v.ID, domain.VoteApprove)
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if h.auditedAny("member.remove") != 1 || h.active(sp1, d) {
			t.Fatalf("completed %d times: %v", h.auditedAny("member.remove"), h.store.st.audit)
		}
		decided := 0
		for _, k := range h.notes.kinds() {
			if k == notify.MemberRemoved {
				decided++
			}
		}
		if decided != 1 {
			t.Fatalf("member.removed sent %d times", decided)
		}
	}
}

// ---- delete_space ----

func TestL20_DeleteSpaceBlockedByTheRailsEvenForTheOwner(t *testing.T) {
	h := newHarness()
	h.guard.reasons = []string{"outstanding_advances", "recent_activity"}
	_, err := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "delete_space", ConfirmName: "Our House"})
	de := wantCode(t, err, domain.CodeDeleteBlocked)
	if strings.Join(de.Reasons, ",") != "outstanding_advances,recent_activity" {
		t.Fatalf("%v", de.Reasons)
	}
	if len(h.store.st.requests) != 0 || h.store.st.deleted[sp1] || len(h.notes.kinds()) != 0 {
		t.Fatal("a blocked delete left state or sent a notification")
	}
}

func TestDeleteSpaceOwnerCompletesAtOnceAndNeedsTheName(t *testing.T) {
	h := newHarness()
	_, err := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "delete_space", ConfirmName: "our house"})
	wantCode(t, err, domain.CodeValidation) // exact stored name
	_, err = h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "delete_space"})
	wantCode(t, err, domain.CodeValidation)
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "delete_space", ConfirmName: "Our House"})
	wantCode(t, err, domain.CodeForbidden) // only the Owner starts a delete
	r, err := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "delete_space", ConfirmName: "Our House"})
	if err != nil || r.View.Status != domain.StatusApproved || !r.Created {
		t.Fatalf("%+v %v", r, err)
	}
	if !h.store.st.deleted[sp1] || h.guard.calls != 1 {
		t.Fatalf("deleted=%v guard calls=%d", h.store.st.deleted[sp1], h.guard.calls)
	}
	if h.audited("space.delete", o) != 1 || h.audited("request.create", o) != 1 {
		t.Fatalf("audit %v", h.store.st.audit)
	}
	if _, err := h.svc.List(ctx, a, sp1, "open"); err == nil {
		t.Fatal("a deleted Space must answer not_found to every member")
	} else {
		wantCode(t, err, domain.CodeNotFound)
	}
}

// A delete request that is already open (older data) re-runs the rails when the last approval arrives.
func Test17_31_DeleteRailsRunAgainAtTheLastApproval(t *testing.T) {
	h := newHarness()
	st := h.store.st
	st.requests["33333333-3333-4333-8333-333333333333"] = domain.Request{ID: "33333333-3333-4333-8333-333333333333", SpaceID: sp1, Type: domain.TypeDeleteSpace,
		Status: domain.StatusOpen, RequestedBy: o, CreatedAt: t0, ExpiresAt: t0.Add(7 * 24 * time.Hour)}
	id := "33333333-3333-4333-8333-333333333333"
	for _, u := range []string{a, b, c} {
		v := h.vote(t, u, id, domain.VoteApprove)
		if v.Status != domain.StatusOpen || v.Needed != 4 {
			t.Fatalf("%+v", v)
		}
	}
	h.guard.reasons = []string{"fund_not_zero"} // something changed since the request was made
	v := h.vote(t, d, id, domain.VoteApprove)
	if v.Status != domain.StatusCancelled || v.Reason != "delete_blocked" || st.deleted[sp1] {
		t.Fatalf("%+v", v)
	}
}

func Test17_31_OneRejectionKeepsTheSpace(t *testing.T) {
	h := newHarness()
	id := "33333333-3333-4333-8333-333333333333"
	h.store.st.requests[id] = domain.Request{ID: id, SpaceID: sp1, Type: domain.TypeDeleteSpace, Status: domain.StatusOpen, RequestedBy: o, CreatedAt: t0, ExpiresAt: t0.Add(7 * 24 * time.Hour)}
	h.vote(t, a, id, domain.VoteApprove)
	h.vote(t, b, id, domain.VoteApprove)
	v := h.vote(t, c, id, domain.VoteReject)
	if v.Status != domain.StatusRejected || h.store.st.deleted[sp1] {
		t.Fatalf("%+v", v)
	}
}

func TestDeleteSpaceWithOnlyTheOwnerCompletesAtOnce(t *testing.T) {
	h := newHarness()
	h.store.st.members = []mMember{{space: sp1, user: o, role: domain.RoleOwner, joined: t0.Add(-time.Hour), active: true}}
	r, err := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "delete_space", ConfirmName: "Our House"})
	if err != nil || r.View.Status != domain.StatusApproved || !h.store.st.deleted[sp1] {
		t.Fatalf("%+v %v", r, err)
	}
}

// ---- ownership transfer ----

func Test17_33_TransferTargetAccepts(t *testing.T) {
	h := newHarness()
	r, err := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "ownership_transfer", TargetMemberID: b})
	if err != nil || r.View.Status != domain.StatusOpen || r.View.Needed != 1 || r.View.Approvals != 0 || r.View.CanVote {
		t.Fatalf("%+v %v", r, err)
	}
	if !r.View.ExpiresAt.Equal(t0.Add(7 * 24 * time.Hour)) {
		t.Fatal("7 days")
	}
	_, err = h.svc.Vote(ctx, a, sp1, r.View.ID, domain.VoteApprove) // nobody else votes
	wantCode(t, err, domain.CodeNotAVoter)
	_, err = h.svc.Vote(ctx, o, sp1, r.View.ID, domain.VoteApprove)
	wantCode(t, err, domain.CodeNotAVoter)
	v := h.vote(t, b, r.View.ID, domain.VoteApprove)
	if v.Status != domain.StatusApproved || h.roleOf(b) != domain.RoleOwner || h.roleOf(o) != domain.RoleEditor {
		t.Fatalf("%+v owner=%q old=%q", v, h.roleOf(b), h.roleOf(o))
	}
	if h.audited("space.transfer_ownership", b) != 1 {
		t.Fatalf("audit %v", h.store.st.audit)
	}
	// the old Owner can now lower their own role and may leave: nothing in the request blocks that
}

func Test17_33_TransferRules(t *testing.T) {
	h := newHarness()
	_, err := h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "ownership_transfer", TargetMemberID: b})
	wantCode(t, err, domain.CodeForbidden)
	_, err = h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "ownership_transfer", TargetMemberID: out})
	wantCode(t, err, domain.CodeMemberNotFound)
	_, err = h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "ownership_transfer", TargetMemberID: o})
	wantCode(t, err, domain.CodeValidation)
	r, _ := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "ownership_transfer", TargetMemberID: b})
	_, err = h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "ownership_transfer", TargetMemberID: c})
	wantCode(t, err, domain.CodeRequestExists) // one open transfer per Space
	v := h.vote(t, b, r.View.ID, domain.VoteReject)
	if v.Status != domain.StatusRejected || h.roleOf(o) != domain.RoleOwner {
		t.Fatalf("%+v", v)
	}
}

func TestTransferTargetWhoLeftCancelsTheRequest(t *testing.T) {
	h := newHarness()
	r, _ := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "ownership_transfer", TargetMemberID: b})
	// the target is removed by vote: the cascade closes the transfer
	v := h.removal(t, a, b)
	h.vote(t, o, v.ID, domain.VoteApprove)
	got := h.vote(t, c, v.ID, domain.VoteApprove)
	if got.Status != domain.StatusApproved {
		t.Fatalf("%+v", got)
	}
	items, err := h.svc.List(ctx, o, sp1, "closed")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range items {
		if it.ID == r.View.ID && it.Status == domain.StatusCancelled && it.Reason == "target_left" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the transfer to a removed member must be closed: %+v", items)
	}
}

// ---- expense_delete (owner decision 2026-12-14) ----

func edReq(h *harness, ver int) CreateInput {
	return CreateInput{ID: h.rid(), Type: "expense_delete", TargetExpenseID: e1, Version: ver}
}

func TestExpenseDelete_EditorNeedsAnotherEditorOrTheOwner(t *testing.T) {
	h := newHarness()
	r, err := h.svc.Create(ctx, a, sp1, edReq(h, 1))
	if err != nil || r.View.Status != domain.StatusOpen || r.View.Needed != 1 || r.View.Approvals != 0 || r.View.CanVote || !r.View.CanCancel || r.View.TargetExpenseID != e1 {
		t.Fatalf("%+v %v", r, err)
	}
	_, err = h.svc.Vote(ctx, a, sp1, r.View.ID, domain.VoteApprove) // the requester cannot approve their own
	wantCode(t, err, domain.CodeNotAVoter)
	_, err = h.svc.Vote(ctx, c, sp1, r.View.ID, domain.VoteApprove) // a Viewer is not a voter
	wantCode(t, err, domain.CodeNotAVoter)
	if h.store.st.expenses[sp1+"|"+e1].deleted {
		t.Fatal("deleted before any approval")
	}
	v := h.vote(t, b, r.View.ID, domain.VoteApprove)
	ex := h.store.st.expenses[sp1+"|"+e1]
	if v.Status != domain.StatusApproved || !ex.deleted || ex.version != 2 {
		t.Fatalf("%+v %+v", v, ex)
	}
	if h.audited("expense.delete", b) != 1 {
		t.Fatalf("expense.delete must name the approver as actor: %v", h.store.st.audit)
	}
}

func TestExpenseDelete_OwnerApprovesOrPostsItHimself(t *testing.T) {
	h := newHarness()
	r, _ := h.svc.Create(ctx, a, sp1, edReq(h, 1))
	h.vote(t, o, r.View.ID, domain.VoteApprove)
	if !h.store.st.expenses[sp1+"|"+e1].deleted || h.audited("expense.delete", o) != 1 {
		t.Fatal("the Owner's approval completes it")
	}
	h2 := newHarness()
	r2, err := h2.svc.Create(ctx, o, sp1, edReq(h2, 1)) // an Owner who posts it gets it completed at once
	if err != nil || r2.View.Status != domain.StatusApproved || !h2.store.st.expenses[sp1+"|"+e1].deleted {
		t.Fatalf("%+v %v", r2, err)
	}
	if h2.audited("expense.delete", o) != 1 || h2.audited("request.create", o) != 1 {
		t.Fatalf("%v", h2.store.st.audit)
	}
}

func TestExpenseDelete_RulesAtCreation(t *testing.T) {
	h := newHarness()
	_, err := h.svc.Create(ctx, c, sp1, edReq(h, 1))
	wantCode(t, err, domain.CodeForbidden) // a Reader never writes
	_, err = h.svc.Create(ctx, a, sp1, edReq(h, 2))
	wantCode(t, err, domain.CodeVersionConflict)
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "expense_delete", TargetExpenseID: "00000000-0000-4000-8000-0000000000e9", Version: 1})
	wantCode(t, err, domain.CodeNotFound)
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "expense_delete", TargetExpenseID: e1})
	wantCode(t, err, domain.CodeValidation)
	h.store.st.expenses[sp1+"|"+e1] = mExpense{version: 1, date: "2026-10-01", window: "period_locked"}
	_, err = h.svc.Create(ctx, a, sp1, edReq(h, 1))
	wantCode(t, err, domain.CodePeriodLocked)
	h.store.st.expenses[sp1+"|"+e1] = mExpense{version: 3, deleted: true}
	_, err = h.svc.Create(ctx, a, sp1, edReq(h, 3))
	wantCode(t, err, domain.CodeConflict)
}

func TestExpenseDelete_OneOpenRequestPerExpense(t *testing.T) {
	h := newHarness()
	h.svc.Create(ctx, a, sp1, edReq(h, 1))
	_, err := h.svc.Create(ctx, b, sp1, edReq(h, 1))
	wantCode(t, err, domain.CodeRequestExists)
}

func TestExpenseDelete_StaleVersionAtApprovalClosesTheRequestAndKeepsTheEdit(t *testing.T) {
	h := newHarness()
	r, _ := h.svc.Create(ctx, a, sp1, edReq(h, 1))
	ex := h.store.st.expenses[sp1+"|"+e1]
	ex.version = 2 // someone edited it meanwhile
	h.store.st.expenses[sp1+"|"+e1] = ex
	v := h.vote(t, b, r.View.ID, domain.VoteApprove)
	if v.Status != domain.StatusCancelled || v.Reason != "version_conflict" || h.store.st.expenses[sp1+"|"+e1].deleted {
		t.Fatalf("%+v", v)
	}
	if h.auditedAny("expense.delete") != 0 {
		t.Fatal("nothing was deleted, nothing may be logged as deleted")
	}
}

func TestExpenseDelete_WindowChecksAtApprovalTime(t *testing.T) {
	h := newHarness()
	r, _ := h.svc.Create(ctx, a, sp1, edReq(h, 1))
	ex := h.store.st.expenses[sp1+"|"+e1]
	ex.window = "period_locked" // the month rolled over before the approval
	h.store.st.expenses[sp1+"|"+e1] = ex
	v := h.vote(t, b, r.View.ID, domain.VoteApprove)
	if v.Status != domain.StatusCancelled || v.Reason != "period_locked" || h.store.st.expenses[sp1+"|"+e1].deleted {
		t.Fatalf("%+v", v)
	}
}

func TestExpenseDelete_OwnerRejectionEndsIt(t *testing.T) {
	h := newHarness()
	r, _ := h.svc.Create(ctx, a, sp1, edReq(h, 1))
	v := h.vote(t, o, r.View.ID, domain.VoteReject)
	if v.Status != domain.StatusRejected || v.Reason != "owner_rejected" || h.store.st.expenses[sp1+"|"+e1].deleted {
		t.Fatalf("%+v", v)
	}
}

// ---- expiry and lists ----

func TestExpiryIsLazyOnReadAndVote(t *testing.T) {
	h := newHarness()
	v := h.removal(t, a, d)
	h.clock.Advance(48*time.Hour + time.Second)
	_, err := h.svc.Vote(ctx, b, sp1, v.ID, domain.VoteApprove)
	wantCode(t, err, domain.CodeRequestClosed)
	if !h.active(sp1, d) {
		t.Fatal("an expired request must not remove anyone")
	}
	open, err := h.svc.List(ctx, b, sp1, "open")
	if err != nil || len(open) != 0 {
		t.Fatalf("%+v %v", open, err)
	}
	closed, err := h.svc.List(ctx, b, sp1, "closed")
	if err != nil || len(closed) != 1 || closed[0].Status != domain.StatusExpired || closed[0].Reason != "expired" || closed[0].CanVote {
		t.Fatalf("%+v %v", closed, err)
	}
	if got := h.notes.kinds(); got[len(got)-1] != notify.RequestDecided {
		t.Fatalf("expiry must notify, got %v", got)
	}
	h.clock.Advance(31 * 24 * time.Hour)
	if closed, _ = h.svc.List(ctx, b, sp1, "closed"); len(closed) != 0 {
		t.Fatal("finished requests stay listed for 30 days only")
	}
}

func TestSweepClosesDueRequestsWithoutAnyCaller(t *testing.T) {
	h := newHarness()
	h.removal(t, a, d)
	r, _ := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "ownership_transfer", TargetMemberID: b})
	h.clock.Advance(49 * time.Hour)
	n, err := h.svc.Expire(ctx)
	if err != nil || n != 1 {
		t.Fatalf("n=%d %v", n, err)
	}
	if h.store.st.requests[r.View.ID].Status != domain.StatusOpen {
		t.Fatal("a 7 day request must still be open after 49 hours")
	}
	if n, _ = h.svc.Expire(ctx); n != 0 {
		t.Fatal("a second sweep must find nothing")
	}
	h.clock.Advance(7 * 24 * time.Hour)
	if n, _ = h.svc.Expire(ctx); n != 1 {
		t.Fatalf("n=%d", n)
	}
}

func Test17_32_RequestsListAndBadge(t *testing.T) {
	h := newHarness()
	v := h.removal(t, a, d)
	for _, tc := range []struct {
		who   string
		count int
		vote  bool
	}{{o, 1, true}, {b, 1, true}, {c, 1, true}, {a, 0, true}, {d, 0, false}} { // A started it (already approved), D is the target
		n, err := h.svc.OpenCount(ctx, tc.who)
		if err != nil || n != tc.count {
			t.Fatalf("badge for %s: %d %v", tc.who, n, err)
		}
		list, err := h.svc.List(ctx, tc.who, sp1, "open")
		if err != nil || len(list) != 1 {
			t.Fatalf("%s sees %d requests: %v", tc.who, len(list), err)
		}
		if list[0].CanVote != (tc.vote && tc.count == 1) && tc.who != a {
			t.Fatalf("%s canVote=%v", tc.who, list[0].CanVote)
		}
	}
	if n, _ := h.svc.OpenCount(ctx, out); n != 0 {
		t.Fatal("a stranger has no badge")
	}
	h.vote(t, b, v.ID, domain.VoteApprove)
	if n, _ := h.svc.OpenCount(ctx, b); n != 0 {
		t.Fatal("approving must clear my badge")
	}
	if n, _ := h.svc.OpenCount(ctx, o); n != 1 {
		t.Fatal("others keep theirs")
	}
	list, _ := h.svc.List(ctx, d, sp1, "open")
	if list[0].CanVote || list[0].MyVote != "none" || list[0].Target.ID != d || list[0].RequestedBy.ID != a {
		t.Fatalf("the target sees the request but cannot vote: %+v", list[0])
	}
	if _, err := h.svc.List(ctx, out, sp1, "open"); err == nil {
		t.Fatal("a stranger reads the list")
	}
	_, err := h.svc.List(ctx, a, sp1, "later")
	wantCode(t, err, domain.CodeValidation)
}

func TestOpenCountSpansAllMySpaces(t *testing.T) {
	h := newHarness()
	h.store.st.members = append(h.store.st.members, mMember{space: sp2, user: b, role: domain.RoleEditor, joined: t0, active: true})
	h.removal(t, a, d)
	if _, err := h.svc.Create(ctx, o, sp2, CreateInput{ID: h.rid(), Type: "ownership_transfer", TargetMemberID: b}); err != nil {
		t.Fatal(err)
	}
	if n, _ := h.svc.OpenCount(ctx, b); n != 2 {
		t.Fatalf("badge across Spaces: %d", n)
	}
}

// ---- limits, failures and notifications ----

func TestWritesAreRateLimitedAndFailClosed(t *testing.T) {
	h := newHarness()
	h.svc = h.service(Rule{Max: 2, Window: time.Minute}, Rule{Max: 100, Window: time.Minute})
	h.removal(t, a, d)
	h.removal(t, a, c)
	_, err := h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: b})
	if de := wantCode(t, err, domain.CodeRateLimited); de.RetryAfter <= 0 {
		t.Fatal("429 needs Retry-After")
	}
	h = newHarness()
	h.limiter.down = true
	_, err = h.svc.Create(ctx, a, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: d})
	wantCode(t, err, domain.CodeUnavailable)
	if len(h.store.st.requests) != 0 {
		t.Fatal("a write went through while Valkey was down")
	}
}

func TestRefusedCallsDoNotSpendTheSpaceBudget(t *testing.T) {
	h := newHarness()
	h.svc = h.service(Rule{Max: 1000, Window: time.Minute}, Rule{Max: 2, Window: time.Minute})
	for i := 0; i < 10; i++ { // a Viewer is refused before the Space budget
		h.svc.Create(ctx, c, sp1, CreateInput{ID: h.rid(), Type: "removal", TargetMemberID: d})
	}
	h.removal(t, a, d)
	h.removal(t, a, c)
}

func TestNotificationsAfterCommitOnly(t *testing.T) {
	h := newHarness()
	h.guard.reasons = []string{"fund_not_zero"}
	h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: "delete_space", ConfirmName: "Our House"})
	if len(h.notes.kinds()) != 0 {
		t.Fatalf("a rolled back write notified: %v", h.notes.kinds())
	}
	h.guard.reasons = nil
	h.notes.fail = true // a failing sender never fails the request
	v := h.removal(t, a, d)
	if v.Status != domain.StatusOpen {
		t.Fatal("create failed")
	}
	if k := h.notes.kinds(); len(k) != 1 || k[0] != notify.RequestCreated {
		t.Fatalf("%v", k)
	}
	if e := h.notes.events[0]; e.SpaceID != sp1 || e.ActorID != a || len(e.TargetIDs) != 1 || e.TargetIDs[0] != d || e.RequestID != v.ID {
		t.Fatalf("%+v", e)
	}
}

func TestNewPanicsWhenAnythingIsUnset(t *testing.T) {
	h := newHarness()
	big := Rule{Max: 1, Window: time.Second}
	mustPanic := func(name string, d Deps, c Config) {
		defer func() {
			if recover() == nil {
				t.Errorf("%s: want panic", name)
			}
		}()
		New(d, c)
	}
	ok := Deps{Store: h.store, Clock: h.clock, Limiter: h.limiter}
	mustPanic("user rule", ok, Config{Space: big})
	mustPanic("space rule", ok, Config{User: big})
	mustPanic("limiter", Deps{Store: h.store, Clock: h.clock}, Config{User: big, Space: big})
}

// D2/L3: fields that do not belong to the type are 400 validation_failed, named "invalid". Nothing is written.
func TestD2_ForeignFieldsAreRefusedPerType(t *testing.T) {
	h := newHarness()
	cases := []struct {
		name  string
		in    CreateInput
		field string
	}{
		{"delete_space with targetMemberId", CreateInput{Type: "delete_space", ConfirmName: "Our House", TargetMemberID: d}, "targetMemberId"},
		{"delete_space with targetExpenseId", CreateInput{Type: "delete_space", ConfirmName: "Our House", TargetExpenseID: e1}, "targetExpenseId"},
		{"delete_space with version", CreateInput{Type: "delete_space", ConfirmName: "Our House", Version: 1}, "version"},
		{"expense_delete with targetMemberId", CreateInput{Type: "expense_delete", TargetExpenseID: e1, Version: 1, TargetMemberID: d}, "targetMemberId"},
		{"expense_delete with confirmName", CreateInput{Type: "expense_delete", TargetExpenseID: e1, Version: 1, ConfirmName: "x"}, "confirmName"},
		{"removal with targetExpenseId", CreateInput{Type: "removal", TargetMemberID: d, TargetExpenseID: e1}, "targetExpenseId"},
		{"removal with version", CreateInput{Type: "removal", TargetMemberID: d, Version: 2}, "version"},
		{"removal with confirmName", CreateInput{Type: "removal", TargetMemberID: d, ConfirmName: "x"}, "confirmName"},
		{"transfer with targetExpenseId", CreateInput{Type: "ownership_transfer", TargetMemberID: a, TargetExpenseID: e1}, "targetExpenseId"},
		{"transfer with version", CreateInput{Type: "ownership_transfer", TargetMemberID: a, Version: 1}, "version"},
		{"transfer with confirmName", CreateInput{Type: "ownership_transfer", TargetMemberID: a, ConfirmName: "x"}, "confirmName"},
	}
	for _, tc := range cases {
		tc.in.ID = h.rid()
		_, err := h.svc.Create(ctx, o, sp1, tc.in)
		de := wantCode(t, err, domain.CodeValidation)
		if de.Fields[tc.field] != "invalid" {
			t.Errorf("%s: fields %v, want %s invalid", tc.name, de.Fields, tc.field)
		}
	}
	if len(h.store.st.requests) != 0 || h.store.st.deleted[sp1] || len(h.notes.kinds()) != 0 {
		t.Fatal("a refused request left state or sent a notification")
	}
}

// D4: a removal without targetMemberId says "required", a malformed one says "invalid".
func TestD4_MissingTargetMemberIsRequired(t *testing.T) {
	h := newHarness()
	for _, typ := range []string{"removal", "ownership_transfer"} {
		_, err := h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: typ})
		if de := wantCode(t, err, domain.CodeValidation); de.Fields["targetMemberId"] != "required" {
			t.Errorf("%s missing: %v", typ, de.Fields)
		}
		_, err = h.svc.Create(ctx, o, sp1, CreateInput{ID: h.rid(), Type: typ, TargetMemberID: "nope"})
		if de := wantCode(t, err, domain.CodeValidation); de.Fields["targetMemberId"] != "invalid" {
			t.Errorf("%s malformed: %v", typ, de.Fields)
		}
	}
}
