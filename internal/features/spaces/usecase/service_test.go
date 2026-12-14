package usecase

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
)

var ctx = context.Background()

const (
	alice = "00000000-0000-4000-8000-0000000000a1"
	bob   = "00000000-0000-4000-8000-0000000000b2"
	carol = "00000000-0000-4000-8000-0000000000c3"
	cid1  = "11111111-1111-4111-8111-111111111111"
)

type harness struct {
	ledger  *fakeLedger
	notes   *recNotifier
	svc     *Service
	clock   *fakeClock
	store   *memStore
	limiter *fakeLimiter
	secrets *fakeSecrets
}

func newHarness() *harness {
	clock := &fakeClock{now: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}
	h := &harness{clock: clock, store: newMemStore(), secrets: &fakeSecrets{}, ledger: &fakeLedger{}, notes: &recNotifier{},
		limiter: &fakeLimiter{clock: clock, hits: map[string]int{}, start: map[string]time.Time{}}}
	big := Rule{Max: 1000, Window: time.Hour}
	h.svc = New(Deps{Store: h.store, Limiter: h.limiter, Secrets: h.secrets, Clock: clock, Ledger: h.ledger, Notifier: h.notes}, Config{
		MaxPerUser: 50, DefaultTimezone: "Asia/Yangon",
		Limits: Limits{SpaceCreate: big, InviteCreate: big, JoinUser: big, JoinIP: big, ManageUser: big, ManageSpace: big},
	})
	return h
}

func wantCode(t *testing.T, err error, code domain.Code) *domain.Error {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != code {
		t.Fatalf("want error code %s, got %v", code, err)
	}
	return de
}

func (h *harness) create(t *testing.T, user, name string) domain.Space {
	t.Helper()
	sp, created, err := h.svc.CreateSpace(ctx, user, CreateInput{Name: name, Currency: "MMK", Timezone: "Asia/Yangon"}, Meta{IP: "203.0.113.7"})
	if err != nil || !created {
		t.Fatalf("create: %v created=%v", err, created)
	}
	return sp
}

func (h *harness) invite(t *testing.T, user, space string, in InviteInput) domain.Invite {
	t.Helper()
	inv, err := h.svc.CreateInvite(ctx, user, space, in, Meta{})
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

var ip = Meta{IP: "203.0.113.7"}

func TestS1_CreateMakesOwner(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	if sp.Role != domain.RoleOwner || sp.MemberCount != 1 || sp.Name != "Our House" || sp.Currency != "MMK" {
		t.Fatalf("%+v", sp)
	}
	list, err := h.svc.ListSpaces(ctx, alice)
	if err != nil || len(list) != 1 || list[0].ID != sp.ID || list[0].Role != domain.RoleOwner {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestS1_CreateDefaultsAndNormalises(t *testing.T) {
	h := newHarness()
	sp, _, err := h.svc.CreateSpace(ctx, alice, CreateInput{Name: "  Our House  "}, ip)
	if err != nil || sp.Name != "Our House" || sp.Currency != "MMK" || sp.Timezone != "Asia/Yangon" {
		t.Fatalf("%+v %v", sp, err)
	}
	// An unknown timezone falls back to the server default (plan open decision 1).
	sp, _, err = h.svc.CreateSpace(ctx, alice, CreateInput{Name: "B", Timezone: "Mars/Olympus"}, ip)
	if err != nil || sp.Timezone != "Asia/Yangon" {
		t.Fatalf("%+v %v", sp, err)
	}
	sp, _, err = h.svc.CreateSpace(ctx, alice, CreateInput{Name: "C", Currency: "USD", Timezone: "Asia/Ho_Chi_Minh"}, ip)
	if err != nil || sp.Timezone != "Asia/Ho_Chi_Minh" || sp.Currency != "USD" {
		t.Fatalf("%+v %v", sp, err)
	}
}

func TestS1_CreateValidation(t *testing.T) {
	h := newHarness()
	for name, in := range map[string]CreateInput{
		"empty name":    {Name: "   "},
		"bad currency":  {Name: "X", Currency: "EUR"},
		"bad client id": {Name: "X", ID: "not-a-uuid"},
		"v1 uuid":       {Name: "X", ID: "11111111-1111-1111-8111-111111111111"},
	} {
		_, _, err := h.svc.CreateSpace(ctx, alice, in, ip)
		if de := wantCode(t, err, domain.CodeValidation); len(de.Fields) == 0 {
			t.Fatalf("%s: no fields", name)
		}
	}
	if h.store.spaceCount() != 0 {
		t.Fatal("a refused create left a Space behind")
	}
}

func TestS2_ManySpacesCreatedAndJoined(t *testing.T) {
	h := newHarness()
	h.create(t, alice, "One")
	h.create(t, alice, "Two")
	bobs := h.create(t, bob, "Third")
	inv := h.invite(t, bob, bobs.ID, InviteInput{})
	if _, err := h.svc.AcceptInvite(ctx, alice, inv.Token, ip); err != nil {
		t.Fatal(err)
	}
	list, _ := h.svc.ListSpaces(ctx, alice)
	if len(list) != 3 {
		t.Fatalf("want 3 spaces, got %d", len(list))
	}
}

func TestS3_InviteAndJoin(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	inv := h.invite(t, alice, sp.ID, InviteInput{})
	if len(inv.Token) != 43 || inv.Link() != "zaywal://join/"+inv.Token {
		t.Fatalf("%+v", inv)
	}
	if want := h.clock.Now().Add(24 * time.Hour); !inv.ExpiresAt.Equal(want) {
		t.Fatalf("default life: %v want %v", inv.ExpiresAt, want)
	}
	p, err := h.svc.PreviewInvite(ctx, bob, inv.Token, ip)
	if err != nil || p.SpaceName != "Our House" || p.MemberCount != 1 || p.AlreadyMember {
		t.Fatalf("%+v %v", p, err)
	}
	a, err := h.svc.AcceptInvite(ctx, bob, inv.Token, ip)
	if err != nil || a.AlreadyMember || a.Space.Role != domain.RoleEditor || a.Space.MemberCount != 2 {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestS3_EditorCanInviteAndInviteLifeBounds(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	h.store.addMember(sp.ID, bob, domain.RoleEditor)
	h.invite(t, bob, sp.ID, InviteInput{})
	for name, in := range map[string]InviteInput{
		"59 s": {ExpiresIn: ptr(59)}, "8 days": {ExpiresIn: ptr(604801)}, "0 uses": {MaxUses: ptr(0)}, "21 uses": {MaxUses: ptr(21)},
	} {
		_, err := h.svc.CreateInvite(ctx, alice, sp.ID, in, Meta{})
		if de := wantCode(t, err, domain.CodeValidation); len(de.Fields) != 1 {
			t.Fatalf("%s: %v", name, de.Fields)
		}
	}
	inv := h.invite(t, alice, sp.ID, InviteInput{ExpiresIn: ptr(604800), MaxUses: ptr(20)})
	if !inv.ExpiresAt.Equal(h.clock.Now().Add(7*24*time.Hour)) || *inv.MaxUses != 20 {
		t.Fatalf("%+v", inv)
	}
}

func TestS3_NewInviteKeepsOlderOnes(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	first := h.invite(t, alice, sp.ID, InviteInput{})
	h.invite(t, alice, sp.ID, InviteInput{})
	if _, err := h.svc.PreviewInvite(ctx, bob, first.Token, ip); err != nil {
		t.Fatalf("older invite stopped working: %v", err)
	}
}

func TestS5_PreviewHasNoSideEffect(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	inv := h.invite(t, alice, sp.ID, InviteInput{MaxUses: ptr(1)})
	for i := 0; i < 3; i++ {
		if _, err := h.svc.PreviewInvite(ctx, bob, inv.Token, ip); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.store.usesOf(inv.Token); got != 0 {
		t.Fatalf("preview consumed a use: %d", got)
	}
	if v, _, _ := h.store.Space(ctx, alice, sp.ID); v.MemberCount != 1 {
		t.Fatalf("preview changed memberCount: %d", v.MemberCount)
	}
}

func TestS6_AlreadyMemberConsumesNothing(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	inv := h.invite(t, alice, sp.ID, InviteInput{MaxUses: ptr(2)})
	if _, err := h.svc.AcceptInvite(ctx, bob, inv.Token, ip); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{bob, alice} { // alice is the Owner, also already a member
		a, err := h.svc.AcceptInvite(ctx, who, inv.Token, ip)
		if err != nil || !a.AlreadyMember || a.Space.MemberCount != 2 {
			t.Fatalf("%+v %v", a, err)
		}
		p, err := h.svc.PreviewInvite(ctx, who, inv.Token, ip)
		if err != nil || !p.AlreadyMember {
			t.Fatalf("%+v %v", p, err)
		}
	}
	if got := h.store.usesOf(inv.Token); got != 1 {
		t.Fatalf("uses = %d, want 1", got)
	}
}

func TestS7_ExpiredExhaustedRevokedUnknown(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")

	short := h.invite(t, alice, sp.ID, InviteInput{ExpiresIn: ptr(60)})
	h.clock.Advance(60 * time.Second) // expires at exactly its expiry instant
	_, err := h.svc.PreviewInvite(ctx, bob, short.Token, ip)
	wantCode(t, err, domain.CodeInviteExpiry)
	_, err = h.svc.AcceptInvite(ctx, bob, short.Token, ip)
	wantCode(t, err, domain.CodeInviteExpiry)

	one := h.invite(t, alice, sp.ID, InviteInput{MaxUses: ptr(1)})
	if _, err := h.svc.AcceptInvite(ctx, bob, one.Token, ip); err != nil {
		t.Fatal(err)
	}
	_, err = h.svc.AcceptInvite(ctx, carol, one.Token, ip)
	wantCode(t, err, domain.CodeInviteExpiry)

	revoked := h.invite(t, alice, sp.ID, InviteInput{})
	inviteID := revoked.ID
	if err := h.svc.RevokeInvite(ctx, alice, sp.ID, inviteID); err != nil {
		t.Fatal(err)
	}
	_, errRevoked := h.svc.AcceptInvite(ctx, carol, revoked.Token, ip)
	_, errUnknown := h.svc.AcceptInvite(ctx, carol, fmt.Sprintf("%043d", 999999), ip)
	a, b := wantCode(t, errRevoked, domain.CodeInviteBad), wantCode(t, errUnknown, domain.CodeInviteBad)
	if a != b {
		t.Fatal("revoked and unknown must give the same error")
	}
	// Revoking twice is safe to retry.
	if err := h.svc.RevokeInvite(ctx, alice, sp.ID, inviteID); err != nil {
		t.Fatal(err)
	}
}

func TestS7_TokenShape(t *testing.T) {
	h := newHarness()
	for _, tok := range []string{"", "short", fmt.Sprintf("%044d", 1), fmt.Sprintf("%042d+", 1)} {
		_, err := h.svc.PreviewInvite(ctx, bob, tok, ip)
		wantCode(t, err, domain.CodeValidation)
	}
}

func TestS8_SpaceFull(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	for i := 2; i <= 20; i++ {
		h.store.addMember(sp.ID, fmt.Sprintf("00000000-0000-4000-8000-%012d", 1000+i), domain.RoleEditor)
	}
	inv := h.invite(t, alice, sp.ID, InviteInput{MaxUses: ptr(5)})
	_, err := h.svc.AcceptInvite(ctx, bob, inv.Token, ip)
	wantCode(t, err, domain.CodeSpaceFull)
	if got := h.store.usesOf(inv.Token); got != 0 {
		t.Fatalf("a refused join consumed a use: %d", got)
	}
	// Preview still works and shows the count.
	if p, err := h.svc.PreviewInvite(ctx, bob, inv.Token, ip); err != nil || p.MemberCount != 20 {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestS9_ViewerCannotInviteAndNonMemberSeesNotFound(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	h.store.addMember(sp.ID, bob, domain.RoleViewer)
	_, err := h.svc.CreateInvite(ctx, bob, sp.ID, InviteInput{}, Meta{})
	wantCode(t, err, domain.CodeForbidden)

	_, err = h.svc.CreateInvite(ctx, carol, sp.ID, InviteInput{}, Meta{})
	nonMember := wantCode(t, err, domain.CodeNotFound)
	_, err = h.svc.GetSpace(ctx, carol, sp.ID)
	if wantCode(t, err, domain.CodeNotFound) != nonMember {
		t.Fatal("non member and missing must look the same")
	}
	_, err = h.svc.GetSpace(ctx, carol, "00000000-0000-4000-8000-00000000ffff") // missing
	wantCode(t, err, domain.CodeNotFound)
	_, err = h.svc.GetSpace(ctx, carol, "not-a-uuid")
	wantCode(t, err, domain.CodeNotFound)

	// Revoke is Owner only.
	inv := h.invite(t, alice, sp.ID, InviteInput{})
	wantCode(t, h.svc.RevokeInvite(ctx, bob, sp.ID, inv.ID), domain.CodeForbidden)
	wantCode(t, h.svc.RevokeInvite(ctx, carol, sp.ID, inv.ID), domain.CodeNotFound)
	wantCode(t, h.svc.RevokeInvite(ctx, alice, sp.ID, "00000000-0000-4000-8000-00000000ffff"), domain.CodeNotFound)
}

func TestS10_RemovedMemberRejoinsFresh(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	inv := h.invite(t, alice, sp.ID, InviteInput{})
	if _, err := h.svc.AcceptInvite(ctx, bob, inv.Token, ip); err != nil {
		t.Fatal(err)
	}
	h.store.removeMember(sp.ID, bob)
	if _, found, _ := h.store.Space(ctx, bob, sp.ID); found {
		t.Fatal("a removed member must not keep access")
	}
	a, err := h.svc.AcceptInvite(ctx, bob, inv.Token, ip)
	if err != nil || a.AlreadyMember || a.Space.Role != domain.RoleEditor || a.Space.MemberCount != 2 {
		t.Fatalf("%+v %v", a, err)
	}
	if len(h.store.members) != 3 { // alice, old bob (kept as history), new bob
		t.Fatalf("members = %d", len(h.store.members))
	}
}

func TestS11a_IdempotentCreate(t *testing.T) {
	h := newHarness()
	in := CreateInput{ID: cid1, Name: "Our House", Currency: "MMK", Timezone: "Asia/Yangon"}
	first, created, err := h.svc.CreateSpace(ctx, alice, in, ip)
	if err != nil || !created || first.ID != cid1 {
		t.Fatalf("%+v %v %v", first, created, err)
	}
	h.clock.Advance(time.Hour)
	for i := 0; i < 2; i++ {
		// Same body, written differently: untrimmed name, omitted defaults.
		again, created, err := h.svc.CreateSpace(ctx, alice, CreateInput{ID: cid1, Name: " Our House "}, ip)
		if err != nil || created || again != first {
			t.Fatalf("replay %d: %+v created=%v err=%v", i, again, created, err)
		}
	}
	if h.store.spaceCount() != 1 || len(h.store.members) != 1 {
		t.Fatalf("spaces=%d members=%d", h.store.spaceCount(), len(h.store.members))
	}
	_, _, err = h.svc.CreateSpace(ctx, alice, CreateInput{ID: cid1, Name: "Other name"}, ip)
	wantCode(t, err, domain.CodeConflict)
	_, _, err = h.svc.CreateSpace(ctx, alice, CreateInput{ID: cid1, Name: "Our House", Currency: "USD"}, ip)
	wantCode(t, err, domain.CodeConflict)
	if h.store.spaceCount() != 1 {
		t.Fatal("a conflicting create changed the data")
	}
}

func TestS11a_ReplayStillWorksAtTheSpaceLimit(t *testing.T) {
	h := newHarness()
	h.svc.cfg.MaxPerUser = 2
	h.create(t, alice, "One")
	in := CreateInput{ID: cid1, Name: "Two"}
	if _, _, err := h.svc.CreateSpace(ctx, alice, in, ip); err != nil {
		t.Fatal(err)
	}
	_, _, err := h.svc.CreateSpace(ctx, alice, CreateInput{Name: "Three"}, ip)
	wantCode(t, err, domain.CodeSpaceLimit)
	if _, created, err := h.svc.CreateSpace(ctx, alice, in, ip); err != nil || created {
		t.Fatalf("replay at the limit: created=%v err=%v", created, err)
	}
}

func TestO3_RetrySafetyThreeLostResponses(t *testing.T) {
	h := newHarness()
	in := CreateInput{ID: cid1, Name: "Our House", Currency: "MMK", Timezone: "Asia/Yangon"}
	var got [3]domain.Space
	for i := range got {
		sp, _, err := h.svc.CreateSpace(ctx, alice, in, ip)
		if err != nil {
			t.Fatal(err)
		}
		got[i] = sp
	}
	if got[0] != got[1] || got[1] != got[2] || h.store.spaceCount() != 1 {
		t.Fatalf("%+v spaces=%d", got, h.store.spaceCount())
	}
}

func TestO9_IdCollisionGivesOneIdenticalConflict(t *testing.T) {
	h := newHarness()
	in := CreateInput{ID: cid1, Name: "Our House"}
	if _, _, err := h.svc.CreateSpace(ctx, alice, in, ip); err != nil {
		t.Fatal(err)
	}
	_, _, otherUser := h.svc.CreateSpace(ctx, bob, in, ip)                                    // same body, another user's id
	_, _, otherBody := h.svc.CreateSpace(ctx, alice, CreateInput{ID: cid1, Name: "Else"}, ip) // my id, different body
	a, b := wantCode(t, otherUser, domain.CodeConflict), wantCode(t, otherBody, domain.CodeConflict)
	if a != b {
		t.Fatal("the two conflicts must be the same error, so existence is not revealed")
	}
	if list, _ := h.svc.ListSpaces(ctx, bob); len(list) != 0 {
		t.Fatal("the other user got access through a colliding id")
	}
}

func TestS11_RateLimits(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.JoinUser = Rule{Max: 20, Window: 10 * time.Minute}
	sp := h.create(t, alice, "Our House")
	inv := h.invite(t, alice, sp.ID, InviteInput{})
	for i := 0; i < 20; i++ { // preview and accept share the budget
		var err error
		if i%2 == 0 {
			_, err = h.svc.PreviewInvite(ctx, bob, inv.Token, ip)
		} else {
			_, err = h.svc.AcceptInvite(ctx, bob, inv.Token, ip)
		}
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	_, err := h.svc.PreviewInvite(ctx, bob, inv.Token, ip)
	de := wantCode(t, err, domain.CodeRateLimited)
	if de.RetryAfter <= 0 || de.RetryAfter > 10*time.Minute {
		t.Fatalf("retryAfter %v", de.RetryAfter)
	}
	h.clock.Advance(10 * time.Minute)
	if _, err := h.svc.PreviewInvite(ctx, bob, inv.Token, ip); err != nil {
		t.Fatalf("limit did not reset: %v", err)
	}
}

func TestS11_PerIPLimitCoversManyUsers(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.JoinIP = Rule{Max: 3, Window: 10 * time.Minute}
	for i := 0; i < 3; i++ {
		_, err := h.svc.PreviewInvite(ctx, fmt.Sprintf("00000000-0000-4000-8000-%012d", i), fmt.Sprintf("%043d", 1), ip)
		wantCode(t, err, domain.CodeInviteBad)
	}
	_, err := h.svc.PreviewInvite(ctx, carol, fmt.Sprintf("%043d", 1), ip)
	wantCode(t, err, domain.CodeRateLimited)
}

func TestS11_CreateAndInviteLimits(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.SpaceCreate = Rule{Max: 2, Window: time.Hour}
	h.svc.cfg.Limits.InviteCreate = Rule{Max: 1, Window: time.Hour}
	h.create(t, alice, "A")
	sp := h.create(t, alice, "B")
	_, _, err := h.svc.CreateSpace(ctx, alice, CreateInput{Name: "C"}, ip)
	wantCode(t, err, domain.CodeRateLimited)
	h.invite(t, alice, sp.ID, InviteInput{})
	_, err = h.svc.CreateInvite(ctx, alice, sp.ID, InviteInput{}, Meta{})
	wantCode(t, err, domain.CodeRateLimited)
}

func TestS12_DependenciesDownFailClosed(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	inv := h.invite(t, alice, sp.ID, InviteInput{})

	h.limiter.down = true // Valkey down: writes and previews refuse, reads do not need it
	_, _, err := h.svc.CreateSpace(ctx, alice, CreateInput{Name: "X"}, ip)
	wantCode(t, err, domain.CodeUnavailable)
	_, err = h.svc.PreviewInvite(ctx, bob, inv.Token, ip)
	wantCode(t, err, domain.CodeUnavailable)
	_, err = h.svc.AcceptInvite(ctx, bob, inv.Token, ip)
	wantCode(t, err, domain.CodeUnavailable)
	if _, err := h.svc.GetSpace(ctx, alice, sp.ID); err != nil {
		t.Fatalf("reads must not need Valkey: %v", err)
	}
	if h.store.spaceCount() != 1 {
		t.Fatal("a refused create left a Space behind")
	}
	h.limiter.down = false

	h.store.down = true // Postgres down
	_, err = h.svc.GetSpace(ctx, alice, sp.ID)
	wantCode(t, err, domain.CodeUnavailable)
	_, _, err = h.svc.CreateSpace(ctx, alice, CreateInput{Name: "X"}, ip)
	wantCode(t, err, domain.CodeUnavailable)
}

func ptr(n int) *int { return &n }

// S6 and S7 together: a member retrying after a lost response still gets alreadyMember, even when the
// invite has since expired or its last use was theirs. Revoked still means invalid for everyone.
func TestS6_AlreadyMemberWinsOverExpiredAndUsedUp(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	one := h.invite(t, alice, sp.ID, InviteInput{MaxUses: ptr(1)})
	short := h.invite(t, alice, sp.ID, InviteInput{ExpiresIn: ptr(60)})
	if _, err := h.svc.AcceptInvite(ctx, bob, one.Token, ip); err != nil { // takes the last use
		t.Fatal(err)
	}
	if _, err := h.svc.AcceptInvite(ctx, carol, short.Token, ip); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(2 * time.Minute) // `short` is now expired, `one` is used up
	for _, c := range []struct{ who, tok string }{{bob, one.Token}, {carol, short.Token}} {
		a, err := h.svc.AcceptInvite(ctx, c.who, c.tok, ip)
		if err != nil || !a.AlreadyMember || a.Space.MemberCount != 3 {
			t.Fatalf("accept: %+v %v", a, err)
		}
		p, err := h.svc.PreviewInvite(ctx, c.who, c.tok, ip)
		if err != nil || !p.AlreadyMember {
			t.Fatalf("preview: %+v %v", p, err)
		}
	}
	if got := h.store.usesOf(one.Token); got != 1 {
		t.Fatalf("uses = %d, want 1", got)
	}
	// A stranger still gets expired and used up.
	_, err := h.svc.AcceptInvite(ctx, "00000000-0000-4000-8000-0000000000d4", one.Token, ip)
	wantCode(t, err, domain.CodeInviteExpiry)
	// Revoked ends the link for members too.
	rev := h.invite(t, alice, sp.ID, InviteInput{})
	if err := h.svc.RevokeInvite(ctx, alice, sp.ID, rev.ID); err != nil {
		t.Fatal(err)
	}
	_, err = h.svc.AcceptInvite(ctx, bob, rev.Token, ip)
	wantCode(t, err, domain.CodeInviteBad)
	_, err = h.svc.PreviewInvite(ctx, bob, rev.Token, ip)
	wantCode(t, err, domain.CodeInviteBad)
}

// Every action is recorded in the activity log (owner decision 2026-12-14): creating a Space and joining it.
func TestActivityRecordsCreateAndJoin(t *testing.T) {
	h := newHarness()
	sp := h.create(t, alice, "Our House")
	inv := h.invite(t, alice, sp.ID, InviteInput{})
	if _, err := h.svc.PreviewInvite(ctx, bob, inv.Token, ip); err != nil {
		t.Fatal(err)
	}
	if len(h.store.audit) != 1 || h.store.audit[0] != "space.create|"+alice+"|"+sp.ID {
		t.Fatalf("after create: %v", h.store.audit)
	}
	if _, err := h.svc.AcceptInvite(ctx, bob, inv.Token, ip); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AcceptInvite(ctx, bob, inv.Token, ip); err != nil { // already a member: no second row
		t.Fatal(err)
	}
	want := []string{"space.create|" + alice + "|" + sp.ID, "member.join|" + bob + "|" + sp.ID}
	if len(h.store.audit) != 2 || h.store.audit[0] != want[0] || h.store.audit[1] != want[1] {
		t.Fatalf("%v", h.store.audit)
	}
}
