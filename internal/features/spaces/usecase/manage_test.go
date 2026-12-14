package usecase

import (
	"strings"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/port"
)

// team makes a Space owned by alice with bob (editor) and carol (viewer).
func (h *harness) team(t *testing.T) domain.Space {
	t.Helper()
	sp := h.create(t, alice, "Our House")
	h.store.addMember(sp.ID, bob, domain.RoleEditor)
	h.store.addMember(sp.ID, carol, domain.RoleViewer)
	return sp
}

func (h *harness) auditHas(action, actor string) bool {
	for _, a := range h.store.audit {
		if strings.HasPrefix(a, action+"|"+actor+"|") {
			return true
		}
	}
	return false
}

func TestL20_SpaceCarriesJoinedAtOfTheActiveMembership(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	if !sp.JoinedAt.Equal(h.clock.now) {
		t.Fatalf("owner joinedAt must be the creation time, got %v", sp.JoinedAt)
	}
	week := 604800
	inv := h.invite(t, alice, sp.ID, InviteInput{ExpiresIn: &week})
	h.clock.Advance(time.Hour)
	got, err := h.svc.AcceptInvite(ctx, bob, inv.Token, ip)
	if err != nil || !got.Space.JoinedAt.Equal(h.clock.now) {
		t.Fatalf("%+v %v", got, err)
	}
	// leave and rejoin: a rejoin is a NEW membership with a new joinedAt, history stays
	first := got.Space.JoinedAt
	if err := h.svc.Leave(ctx, bob, sp.ID); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(48 * time.Hour)
	again, err := h.svc.AcceptInvite(ctx, bob, inv.Token, ip)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Space.JoinedAt.After(first) || !again.Space.JoinedAt.Equal(h.clock.now) {
		t.Fatalf("rejoin must carry the new join time: first %v, again %v", first, again.Space.JoinedAt)
	}
	one, err := h.svc.GetSpace(ctx, bob, sp.ID)
	if err != nil || !one.JoinedAt.Equal(again.Space.JoinedAt) {
		t.Fatalf("%+v %v", one, err)
	}
}

func TestL22_RenameOwnerOnly(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	got, err := h.svc.RenameSpace(ctx, alice, sp.ID, "  New Name ")
	if err != nil || got.Name != "New Name" {
		t.Fatalf("%+v %v", got, err)
	}
	if !h.auditHas("space.rename", alice) {
		t.Fatal("rename must write an activity row")
	}
	_, err = h.svc.RenameSpace(ctx, bob, sp.ID, "Hacked")
	wantCode(t, err, domain.CodeForbidden)
	_, err = h.svc.RenameSpace(ctx, carol, sp.ID, "Hacked")
	wantCode(t, err, domain.CodeForbidden)
	_, err = h.svc.RenameSpace(ctx, "00000000-0000-4000-8000-0000000000ff", sp.ID, "Hacked")
	wantCode(t, err, domain.CodeNotFound)
	for _, bad := range []string{"", "   ", "!!!", strings.Repeat("a", 61), "a\nb"} {
		_, err = h.svc.RenameSpace(ctx, alice, sp.ID, bad)
		wantCode(t, err, domain.CodeValidation)
	}
	if now, _ := h.svc.GetSpace(ctx, alice, sp.ID); now.Name != "New Name" {
		t.Fatalf("a refused rename changed the name: %q", now.Name)
	}
}

func TestRRole5_OwnerChangesOthersWithoutApproval(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	h.store.names[bob] = "Bob"
	h.ledger.facts = port.LedgerFacts{Members: map[string]domain.Figures{bob: {Share: 10, PaidIn: 4, Balance: -6, MonthShare: 7}}}
	m, err := h.svc.ChangeRole(ctx, alice, sp.ID, bob, "viewer")
	if err != nil || m.Role != domain.RoleViewer || m.ID != bob || m.IsMe || m.DisplayName != "Bob" || m.Balance != -6 || m.MonthShare != 7 {
		t.Fatalf("%+v %v", m, err)
	}
	if !h.auditHas("member.role_change", alice) {
		t.Fatal("role change must write an activity row")
	}
	if len(h.notes.events) != 1 || h.notes.events[0].Kind != "member.role_changed" || h.notes.events[0].TargetIDs[0] != bob {
		t.Fatalf("notification: %+v", h.notes.events)
	}
	if _, err = h.svc.ChangeRole(ctx, alice, sp.ID, carol, "editor"); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := h.store.RoleOf(ctx, carol, sp.ID); r != domain.RoleEditor {
		t.Fatalf("carol is %s", r)
	}
}

func TestRRole5_OwnerCanNeverLowerOwnRole(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	for _, role := range []string{"editor", "viewer"} {
		_, err := h.svc.ChangeRole(ctx, alice, sp.ID, alice, role)
		wantCode(t, err, domain.CodeOwnerRoleLocked)
	}
	if r, _, _ := h.store.RoleOf(ctx, alice, sp.ID); r != domain.RoleOwner {
		t.Fatalf("owner became %s", r)
	}
}

func TestRRole5_NobodyBecomesOwnerThroughRoleEndpoint(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	_, err := h.svc.ChangeRole(ctx, alice, sp.ID, bob, "owner")
	wantCode(t, err, domain.CodeOwnerRoleLocked)
	_, err = h.svc.ChangeRole(ctx, bob, sp.ID, bob, "owner")
	wantCode(t, err, domain.CodeOwnerRoleLocked)
	_, err = h.svc.ChangeRole(ctx, bob, sp.ID, alice, "viewer") // an Editor cannot touch another row at all (403, nothing looked up)
	wantCode(t, err, domain.CodeForbidden)
	if r, _, _ := h.store.RoleOf(ctx, bob, sp.ID); r != domain.RoleEditor {
		t.Fatalf("bob became %s", r)
	}
}

func TestRRole5_MemberLowersOwnNeverRaises(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	if m, err := h.svc.ChangeRole(ctx, bob, sp.ID, bob, "viewer"); err != nil || m.Role != domain.RoleViewer || !m.IsMe {
		t.Fatalf("%+v %v", m, err)
	}
	_, err := h.svc.ChangeRole(ctx, bob, sp.ID, bob, "editor") // never raise
	wantCode(t, err, domain.CodeForbidden)
	_, err = h.svc.ChangeRole(ctx, carol, sp.ID, carol, "editor")
	wantCode(t, err, domain.CodeForbidden)
	_, err = h.svc.ChangeRole(ctx, carol, sp.ID, bob, "editor") // another member's row
	wantCode(t, err, domain.CodeForbidden)
	if r, _, _ := h.store.RoleOf(ctx, bob, sp.ID); r != domain.RoleViewer {
		t.Fatalf("bob is %s", r)
	}
}

func TestRRole5_NonMemberAndUnknownMember(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	stranger := "00000000-0000-4000-8000-0000000000ee"
	_, err := h.svc.ChangeRole(ctx, stranger, sp.ID, bob, "viewer")
	wantCode(t, err, domain.CodeNotFound)
	_, err = h.svc.ChangeRole(ctx, alice, sp.ID, stranger, "viewer")
	wantCode(t, err, domain.CodeMemberNotFound)
	_, err = h.svc.ChangeRole(ctx, alice, sp.ID, "not-a-uuid", "viewer")
	wantCode(t, err, domain.CodeMemberNotFound)
	// a member who left is not active: member_not_found, not a silent success
	h.store.removeMember(sp.ID, carol)
	_, err = h.svc.ChangeRole(ctx, alice, sp.ID, carol, "editor")
	wantCode(t, err, domain.CodeMemberNotFound)
	// a non-owner probing another member id learns nothing: 403 for known and unknown ids alike
	_, err = h.svc.ChangeRole(ctx, bob, sp.ID, stranger, "viewer")
	wantCode(t, err, domain.CodeForbidden)
	_, err = h.svc.ChangeRole(ctx, bob, sp.ID, carol, "viewer")
	wantCode(t, err, domain.CodeForbidden)
	_, err = h.svc.ChangeRole(ctx, alice, sp.ID, bob, "admin")
	wantCode(t, err, domain.CodeValidation)
}

func TestRoleChangeNoOpWritesNothing(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	before := len(h.store.audit)
	if _, err := h.svc.ChangeRole(ctx, alice, sp.ID, bob, "editor"); err != nil {
		t.Fatal(err)
	}
	if len(h.store.audit) != before || len(h.notes.events) != 0 {
		t.Fatal("same role must not write an activity row or notify")
	}
}

func TestNotifierFailureNeverFailsTheRequest(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	h.notes.fail = true
	if _, err := h.svc.ChangeRole(ctx, alice, sp.ID, bob, "viewer"); err != nil {
		t.Fatalf("a failing sender must not fail the role change: %v", err)
	}
	if r, _, _ := h.store.RoleOf(ctx, bob, sp.ID); r != domain.RoleViewer {
		t.Fatal("role not changed")
	}
}

func TestL21_DeleteCheckShowsReasons(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	got, err := h.svc.DeleteCheck(ctx, alice, sp.ID)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("clean Space: want empty list, got %#v %v", got, err)
	}
	h.ledger.facts = port.LedgerFacts{Fund: 5, Advances: 3, Members: map[string]domain.Figures{bob: {Balance: -3}, carol: {Balance: 3}}}
	h.store.recent = true
	got, err = h.svc.DeleteCheck(ctx, alice, sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"outstanding_advances", "fund_not_zero", "recent_activity", "open_dues"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestL21_DeleteCheckOwnerOnly(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	_, err := h.svc.DeleteCheck(ctx, bob, sp.ID)
	wantCode(t, err, domain.CodeForbidden)
	_, err = h.svc.DeleteCheck(ctx, carol, sp.ID)
	wantCode(t, err, domain.CodeForbidden)
	_, err = h.svc.DeleteCheck(ctx, "00000000-0000-4000-8000-0000000000ee", sp.ID)
	wantCode(t, err, domain.CodeNotFound)
}

func TestL23_LeaveKeepsHistoryAndStopsAccess(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	if err := h.svc.Leave(ctx, bob, sp.ID); err != nil {
		t.Fatal(err)
	}
	if !h.auditHas("member.leave", bob) {
		t.Fatal("leave must write an activity row")
	}
	if len(h.store.cancels) != 1 || h.store.cancels[0] != sp.ID+"|"+bob {
		t.Fatalf("open requests of the leaver must be cancelled: %v", h.store.cancels)
	}
	_, err := h.svc.GetSpace(ctx, bob, sp.ID)
	wantCode(t, err, domain.CodeNotFound)
	wantCode(t, h.svc.Leave(ctx, bob, sp.ID), domain.CodeNotFound) // already left
	if got, _ := h.svc.GetSpace(ctx, alice, sp.ID); got.MemberCount != 2 {
		t.Fatalf("member count %d", got.MemberCount)
	}
	// the membership row is kept with left set (history), not deleted
	left := 0
	for _, m := range h.store.members {
		if m.user == bob && !m.active && !m.left.IsZero() {
			left++
		}
	}
	if left != 1 {
		t.Fatal("former membership row must stay with left_at set")
	}
}

func TestL24_OwnerMustTransferBeforeLeaving(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	de := wantCode(t, h.svc.Leave(ctx, alice, sp.ID), domain.CodeOwnerMustTransfer)
	_ = de
	if r, ok, _ := h.store.RoleOf(ctx, alice, sp.ID); !ok || r != domain.RoleOwner {
		t.Fatal("owner must still be in the Space")
	}
	if len(h.store.cancels) != 0 {
		t.Fatal("a refused leave must change nothing")
	}
}

// ---- rate limits and failure behaviour of management writes ----

func newLimited(t *testing.T, user, space Rule) *harness {
	t.Helper()
	h := newHarness()
	big := Rule{Max: 1000, Window: time.Hour}
	h.svc = New(Deps{Store: h.store, Limiter: h.limiter, Secrets: h.secrets, Clock: h.clock, Ledger: h.ledger, Notifier: h.notes}, Config{
		MaxPerUser: 50, DefaultTimezone: "Asia/Yangon",
		Limits: Limits{SpaceCreate: big, InviteCreate: big, JoinUser: big, JoinIP: big, ManageUser: user, ManageSpace: space},
	})
	return h
}

func TestManageWritesAreRateLimitedPerUser(t *testing.T) {
	h := newLimited(t, Rule{Max: 2, Window: time.Minute}, Rule{Max: 100, Window: time.Minute})
	sp := h.team(t)
	for i := 0; i < 2; i++ {
		if _, err := h.svc.RenameSpace(ctx, alice, sp.ID, "Name"); err != nil {
			t.Fatal(err)
		}
	}
	de := wantCode(t, func() error { _, e := h.svc.RenameSpace(ctx, alice, sp.ID, "Name"); return e }(), domain.CodeRateLimited)
	if de.RetryAfter <= 0 {
		t.Fatal("429 needs a retry delay")
	}
}

func TestManageWritesArePerSpaceBudgetAndRefusedCallsDoNotSpendIt(t *testing.T) {
	h := newLimited(t, Rule{Max: 100, Window: time.Minute}, Rule{Max: 2, Window: time.Minute})
	sp := h.team(t)
	for i := 0; i < 10; i++ { // refused role checks happen before the Space budget
		_, _ = h.svc.RenameSpace(ctx, carol, sp.ID, "x")
	}
	for i := 0; i < 2; i++ {
		if _, err := h.svc.RenameSpace(ctx, alice, sp.ID, "Name"); err != nil {
			t.Fatalf("a Reader's refused calls burned the Space budget: %v", err)
		}
	}
	_, err := h.svc.RenameSpace(ctx, alice, sp.ID, "Name")
	wantCode(t, err, domain.CodeRateLimited)
}

func TestManageWriteFailsClosedWhenValkeyIsDown(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	h.limiter.down = true
	_, err := h.svc.RenameSpace(ctx, alice, sp.ID, "Never")
	wantCode(t, err, domain.CodeUnavailable)
	wantCode(t, h.svc.Leave(ctx, bob, sp.ID), domain.CodeUnavailable)
	h.limiter.down = false
	if got, _ := h.svc.GetSpace(ctx, alice, sp.ID); got.Name != "Our House" {
		t.Fatal("a write went through while Valkey was down")
	}
	if r, ok, _ := h.store.RoleOf(ctx, bob, sp.ID); !ok || r != domain.RoleEditor {
		t.Fatal("leave went through while Valkey was down")
	}
}

func TestNewPanicsWhenManageLimitsOrLedgerUnset(t *testing.T) {
	big := Rule{Max: 1, Window: time.Second}
	base := func() (Deps, Config) {
		h := newHarness()
		return Deps{Store: h.store, Limiter: h.limiter, Secrets: h.secrets, Clock: h.clock, Ledger: h.ledger}, Config{
			MaxPerUser: 1, DefaultTimezone: "Asia/Yangon",
			Limits: Limits{SpaceCreate: big, InviteCreate: big, JoinUser: big, JoinIP: big, ManageUser: big, ManageSpace: big}}
	}
	mustPanic := func(name string, d Deps, c Config) {
		defer func() {
			if recover() == nil {
				t.Errorf("%s: want panic", name)
			}
		}()
		New(d, c)
	}
	d, c := base()
	c.Limits.ManageUser = Rule{}
	mustPanic("manage user", d, c)
	d, c = base()
	c.Limits.ManageSpace = Rule{}
	mustPanic("manage space", d, c)
	d, c = base()
	d.Ledger = nil
	mustPanic("ledger", d, c)
}

// L2: membership is proven before the body is looked at, so an outsider gets 404 whatever they send.
func TestL2_ChangeRoleOutsiderAlwaysGetsNotFound(t *testing.T) {
	h := newHarness()
	sp := h.team(t)
	outsider := "00000000-0000-4000-8000-0000000000f9"
	for _, tc := range []struct{ member, role string }{
		{bob, "owner"}, {bob, "nonsense"}, {bob, ""}, {"not-a-uuid", "viewer"}, {"not-a-uuid", "nonsense"}, {bob, "viewer"},
	} {
		_, err := h.svc.ChangeRole(ctx, outsider, sp.ID, tc.member, tc.role)
		wantCode(t, err, domain.CodeNotFound)
	}
	// a member still gets the body errors
	_, err := h.svc.ChangeRole(ctx, alice, sp.ID, bob, "nonsense")
	wantCode(t, err, domain.CodeValidation)
	_, err = h.svc.ChangeRole(ctx, alice, sp.ID, "not-a-uuid", "viewer")
	wantCode(t, err, domain.CodeMemberNotFound)
}
