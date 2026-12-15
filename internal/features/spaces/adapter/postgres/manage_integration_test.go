//go:build integration

package postgres

import (
	"strings"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/usecase"
)

// joinTeam creates a Space for owner and adds bob (editor) and carol (viewer) through real invites.
func joinTeam(t *testing.T, svc *usecase.Service, owner string, others ...string) domain.Space {
	t.Helper()
	sp, _, err := svc.CreateSpace(ctx, owner, usecase.CreateInput{Name: "Our House"}, usecase.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	week := 604800
	inv, err := svc.CreateInvite(ctx, owner, sp.ID, usecase.InviteInput{ExpiresIn: &week}, usecase.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range others {
		if _, err := svc.AcceptInvite(ctx, u, inv.Token, usecase.Meta{}); err != nil {
			t.Fatal(err)
		}
	}
	return sp
}

func TestL20_ListNewestJoinedFirstAndJoinedAtOnRealSchema(t *testing.T) {
	svc, db := setup(t, 50)
	u, other := newUser(t, db), newUser(t, db)
	first, _, _ := svc.CreateSpace(ctx, u, usecase.CreateInput{Name: "First"}, usecase.Meta{})
	time.Sleep(1100 * time.Millisecond) // joinedAt has second precision
	second, _, _ := svc.CreateSpace(ctx, u, usecase.CreateInput{Name: "Second"}, usecase.Meta{})
	list, err := svc.ListSpaces(ctx, u)
	if err != nil || len(list) != 2 || list[0].ID != second.ID || list[1].ID != first.ID {
		t.Fatalf("want newest joinedAt first: %+v %v", list, err)
	}
	if list[0].JoinedAt.IsZero() || !list[0].JoinedAt.After(list[1].JoinedAt) {
		t.Fatalf("joinedAt not set or not ordered: %v %v", list[0].JoinedAt, list[1].JoinedAt)
	}
	// u joins a third Space later: it moves to the top even though that Space was created first.
	time.Sleep(1100 * time.Millisecond)
	old, _, _ := svc.CreateSpace(ctx, other, usecase.CreateInput{Name: "Old"}, usecase.Meta{})
	inv, _ := svc.CreateInvite(ctx, other, old.ID, usecase.InviteInput{}, usecase.Meta{})
	if _, err := svc.AcceptInvite(ctx, u, inv.Token, usecase.Meta{}); err != nil {
		t.Fatal(err)
	}
	list, _ = svc.ListSpaces(ctx, u)
	if len(list) != 3 || list[0].ID != old.ID {
		t.Fatalf("a later join must come first: %+v", list)
	}
	// leave and rejoin: the new membership has a new joinedAt
	oldJoined := list[0].JoinedAt
	if err := svc.Leave(ctx, u, old.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := svc.AcceptInvite(ctx, u, inv.Token, usecase.Meta{}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetSpace(ctx, u, old.ID)
	if err != nil || !got.JoinedAt.After(oldJoined) {
		t.Fatalf("rejoin joinedAt %v must be after %v: %v", got.JoinedAt, oldJoined, err)
	}
}

func TestL22_RenameOnRealSchemaWritesActivity(t *testing.T) {
	svc, db := setup(t, 50)
	owner, bob := newUser(t, db), newUser(t, db)
	sp := joinTeam(t, svc, owner, bob)
	got, err := svc.RenameSpace(ctx, owner, sp.ID, " Renamed ")
	if err != nil || got.Name != "Renamed" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := svc.RenameSpace(ctx, bob, sp.ID, "Nope"); code(err) != domain.CodeForbidden {
		t.Fatalf("editor rename: %v", err)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM audit_log WHERE space_id = $1::uuid AND action = 'space.rename' AND actor_id = $2::uuid`, sp.ID, owner); n != 1 {
		t.Fatalf("rename audit rows = %d", n)
	}
}

func TestRRole5_RealSchema(t *testing.T) {
	svc, db := setup(t, 50)
	owner, bob, carol := newUser(t, db), newUser(t, db), newUser(t, db)
	sp := joinTeam(t, svc, owner, bob, carol)
	m, err := svc.ChangeRole(ctx, owner, sp.ID, bob, "viewer")
	if err != nil || m.Role != domain.RoleViewer || m.DisplayName != "It" || m.IsMe {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := svc.ChangeRole(ctx, bob, sp.ID, bob, "editor"); code(err) != domain.CodeForbidden {
		t.Fatalf("raise own: %v", err)
	}
	if _, err := svc.ChangeRole(ctx, owner, sp.ID, owner, "viewer"); code(err) != domain.CodeOwnerRoleLocked {
		t.Fatalf("owner self: %v", err)
	}
	if _, err := svc.ChangeRole(ctx, carol, sp.ID, carol, "editor"); err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid AND role = 'owner' AND status = 'active'`, sp.ID); n != 1 {
		t.Fatalf("owners = %d", n)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM audit_log WHERE space_id = $1::uuid AND action = 'member.role_change'`, sp.ID); n != 1 {
		t.Fatalf("role audit rows = %d (the no-op must not write one)", n)
	}
	var meta string
	if err := db.GetContext(ctx, &meta, `SELECT meta::text FROM audit_log WHERE space_id = $1::uuid AND action = 'member.role_change'`, sp.ID); err != nil ||
		!strings.Contains(meta, `"from": "editor"`) || !strings.Contains(meta, `"to": "viewer"`) || strings.Contains(meta, "It") {
		t.Fatalf("meta %s %v", meta, err)
	}
}

func TestL23_LeaveKeepsRowsAndSharesOnRealSchema(t *testing.T) {
	svc, db := setup(t, 50)
	owner, bob := newUser(t, db), newUser(t, db)
	sp := joinTeam(t, svc, owner, bob)
	if err := svc.Leave(ctx, bob, sp.ID); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid AND user_id = $2::uuid AND status = 'removed' AND left_at IS NOT NULL`, sp.ID, bob); n != 1 {
		t.Fatalf("former membership rows = %d", n)
	}
	if _, err := svc.GetSpace(ctx, bob, sp.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("leaver keeps access: %v", err)
	}
	if err := svc.Leave(ctx, owner, sp.ID); code(err) != domain.CodeOwnerMustTransfer {
		t.Fatalf("owner leave: %v", err)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM audit_log WHERE space_id = $1::uuid AND action = 'member.leave'`, sp.ID); n != 1 {
		t.Fatalf("leave audit rows = %d", n)
	}
	// the leaver's open requests are cancelled in the same transaction
	rid := uuid4()
	if _, err := db.ExecContext(ctx, `INSERT INTO space_requests (id, space_id, type, requested_by, target_id, created_at, expires_at)
		VALUES ($1::uuid, $2::uuid, 'removal', $3::uuid, $4::uuid, now(), now() + interval '2 days')`, rid, sp.ID, owner, owner); err != nil {
		t.Fatal(err)
	}
	carol := newUser(t, db)
	inv, _ := svc.CreateInvite(ctx, owner, sp.ID, usecase.InviteInput{}, usecase.Meta{})
	if _, err := svc.AcceptInvite(ctx, carol, inv.Token, usecase.Meta{}); err != nil {
		t.Fatal(err)
	}
	rid2 := uuid4()
	if _, err := db.ExecContext(ctx, `INSERT INTO space_requests (id, space_id, type, requested_by, target_id, created_at, expires_at)
		VALUES ($1::uuid, $2::uuid, 'removal', $3::uuid, $4::uuid, now(), now() + interval '2 days')`, rid2, sp.ID, owner, carol); err != nil {
		t.Fatal(err)
	}
	if err := svc.Leave(ctx, carol, sp.ID); err != nil {
		t.Fatal(err)
	}
	var status, reason string
	if err := db.QueryRowContext(ctx, `SELECT status, reason FROM space_requests WHERE id = $1::uuid`, rid2).Scan(&status, &reason); err != nil || status != "cancelled" || reason != "target_left" {
		t.Fatalf("request of a leaver: %s %s %v", status, reason, err)
	}
}

func TestL21_DeleteCheckOnRealLedger(t *testing.T) {
	svc, db := setup(t, 50)
	owner, bob := newUser(t, db), newUser(t, db)
	sp := joinTeam(t, svc, owner, bob)
	reasons, err := svc.DeleteCheck(ctx, owner, sp.ID)
	if err != nil || len(reasons) != 0 {
		t.Fatalf("fresh Space: %v %v", reasons, err)
	}
	// bob pays 9000 from his pocket (PERSONAL) on a day this month: an outstanding Advance and a debt
	if _, err := db.ExecContext(ctx, `UPDATE spaces SET next_seq = next_seq + 1 WHERE id = $1::uuid`, sp.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO expenses (id, space_id, seq, amount, funding_source, payer_id, expense_date, version, created_by, created_at, updated_by, updated_at)
		VALUES ($1::uuid, $2::uuid, 1, 9000, 'PERSONAL', $3::uuid, (now() AT TIME ZONE 'Asia/Yangon')::date, 1, $3::uuid, now(), $3::uuid, now())`, uuid4(), sp.ID, bob); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_log (space_id, actor_id, action, entity, at) VALUES ($1::uuid, $2::uuid, 'expense.create', 'expense', now())`, sp.ID, bob); err != nil {
		t.Fatal(err)
	}
	reasons, err = svc.DeleteCheck(ctx, owner, sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, r := range reasons {
		has[r] = true
	}
	if !has["outstanding_advances"] || !has["recent_activity"] || !has["open_dues"] {
		t.Fatalf("reasons %v", reasons)
	}
	if _, err := svc.DeleteCheck(ctx, bob, sp.ID); code(err) != domain.CodeForbidden {
		t.Fatalf("editor delete-check: %v", err)
	}
	// older activity does not count: move the audit row 20 days back is impossible (append only), so check the window via the query
	old, err := New(db).ActivityWithin(ctx, sp.ID, time.Now().Add(time.Hour))
	if err != nil || old {
		t.Fatalf("activity after a future cut off must be false: %v %v", old, err)
	}
}

func TestConcurrentLeaveOfTheSamePersonLeavesOnce(t *testing.T) {
	svc, db := setup(t, 50)
	owner, bob := newUser(t, db), newUser(t, db)
	sp := joinTeam(t, svc, owner, bob)
	errs := run(8, func(int) error { return svc.Leave(ctx, bob, sp.ID) })
	ok, notFound := 0, 0
	for _, err := range errs {
		switch code(err) {
		case "ok":
			ok++
		case domain.CodeNotFound:
			notFound++
		default:
			t.Fatalf("unexpected %v", err)
		}
	}
	if ok != 1 || notFound != 7 {
		t.Fatalf("ok=%d notFound=%d", ok, notFound)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM audit_log WHERE space_id = $1::uuid AND action = 'member.leave'`, sp.ID); n != 1 {
		t.Fatalf("leave audit rows = %d", n)
	}
}
