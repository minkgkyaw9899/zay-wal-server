//go:build integration

package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/usecase"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/notify"
	pg "github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

var ctx = context.Background()

type sysClock struct{ shift time.Duration }

func (c sysClock) Now() time.Time { return time.Now().UTC().Add(c.shift) }

type allowAll struct{}

func (allowAll) Hit(context.Context, string, string, int, time.Duration) (time.Duration, error) {
	return 0, nil
}

type guard struct{ reasons []string }

func (g guard) rules(context.Context, *sqlx.Tx, string) ([]string, error) { return g.reasons, nil }

type rec struct {
	mu   sync.Mutex
	kind []notify.Kind
}

func (r *rec) Notify(_ context.Context, e notify.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kind = append(r.kind, e.Kind)
	return nil
}

func (r *rec) count(k notify.Kind) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, x := range r.kind {
		if x == k {
			n++
		}
	}
	return n
}

func openDB(t *testing.T) *sqlx.DB {
	t.Helper()
	db, err := pg.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func setup(t *testing.T, shift time.Duration, g guard) (*usecase.Service, *sqlx.DB, *rec) {
	t.Helper()
	db := openDB(t)
	n := &rec{}
	big := usecase.Rule{Max: 100000, Window: time.Hour}
	svc := usecase.New(usecase.Deps{Store: New(db, g.rules), Clock: sysClock{shift}, Limiter: allowAll{}, Notifier: n}, usecase.Config{User: big, Space: big})
	return svc, db, n
}

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func newUser(t *testing.T, db *sqlx.DB) string {
	t.Helper()
	var id string
	err := db.GetContext(ctx, &id, `INSERT INTO users (email, display_name, language, password_hash, password_changed_at, created_at, updated_at)
		VALUES ($1, 'It', 'en', 'x', now(), now(), now()) RETURNING id::text`, "rq-"+uuid4()+"@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// team is a Space with an Owner and the given roles, joined one day apart (the first listed has the longest tenure).
type team struct {
	space string
	owner string
	ed    []string // editors in tenure order
	view  string
}

func newTeam(t *testing.T, db *sqlx.DB, editors int) team {
	t.Helper()
	tm := team{space: uuid4(), owner: newUser(t, db), view: newUser(t, db)}
	if _, err := db.ExecContext(ctx, `INSERT INTO spaces (id, name, currency, timezone, created_by, created_at) VALUES ($1::uuid, 'Our House', 'MMK', 'Asia/Yangon', $2::uuid, now())`, tm.space, tm.owner); err != nil {
		t.Fatal(err)
	}
	join := func(u, role string, days int) {
		if _, err := db.ExecContext(ctx, `INSERT INTO memberships (space_id, user_id, role, status, joined_at) VALUES ($1::uuid, $2::uuid, $3, 'active', now() - make_interval(days => $4))`, tm.space, u, role, days); err != nil {
			t.Fatal(err)
		}
	}
	join(tm.owner, "owner", 100)
	for i := 0; i < editors; i++ {
		u := newUser(t, db)
		tm.ed = append(tm.ed, u)
		join(u, "editor", 90-i)
	}
	join(tm.view, "viewer", 10)
	return tm
}

func count(t *testing.T, db *sqlx.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.GetContext(ctx, &n, q, args...); err != nil {
		t.Fatal(err)
	}
	return n
}

func code(err error) domain.Code {
	var de *domain.Error
	if errors.As(err, &de) {
		return de.Code
	}
	if err == nil {
		return "ok"
	}
	return domain.Code("other: " + err.Error())
}

func run(n int, f func(i int) error) []error {
	errs := make([]error, n)
	var ready, done sync.WaitGroup
	start := make(chan struct{})
	ready.Add(n)
	done.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer done.Done()
			ready.Done()
			<-start
			errs[i] = f(i)
		}()
	}
	ready.Wait()
	close(start)
	done.Wait()
	return errs
}

func rm(id, target string) usecase.CreateInput {
	return usecase.CreateInput{ID: id, Type: "removal", TargetMemberID: target}
}

func isActive(t *testing.T, db *sqlx.DB, space, user string) bool {
	return count(t, db, `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid AND user_id = $2::uuid AND status = 'active'`, space, user) == 1
}

// Test17_30_RealSchemaRemovalMajority: A starts the removal of D (4 voters: Owner, A, B, viewer), needed 3.
func Test17_30_RealSchemaRemovalMajority(t *testing.T) {
	svc, db, notes := setup(t, 0, guard{})
	tm := newTeam(t, db, 3) // editors A, B, D
	a, b, d := tm.ed[0], tm.ed[1], tm.ed[2]
	r, err := svc.Create(ctx, a, tm.space, rm(uuid4(), d))
	if err != nil || !r.Created || r.View.Approvals != 1 || r.View.Needed != 3 || r.View.Target == nil || r.View.Target.DisplayName != "It" {
		t.Fatalf("%+v %v", r, err)
	}
	v, err := svc.Vote(ctx, b, tm.space, r.View.ID, domain.VoteApprove)
	if err != nil || v.Status != domain.StatusOpen || v.Approvals != 2 {
		t.Fatalf("%+v %v", v, err)
	}
	v, err = svc.Vote(ctx, tm.view, tm.space, r.View.ID, domain.VoteApprove)
	if err != nil || v.Status != domain.StatusApproved || v.Needed != 3 || v.Approvals != 3 {
		t.Fatalf("%+v %v", v, err)
	}
	if isActive(t, db, tm.space, d) {
		t.Fatal("D is still active")
	}
	if n := count(t, db, `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid AND user_id = $2::uuid AND status = 'removed' AND left_at IS NOT NULL`, tm.space, d); n != 1 {
		t.Fatal("the removed row must stay with left_at set")
	}
	if n := count(t, db, `SELECT needed_final FROM space_requests WHERE id = $1::uuid`, r.View.ID); n != 3 {
		t.Fatalf("needed_final = %d", n)
	}
	for action, want := range map[string]int{"request.create": 1, "request.approve": 2, "member.remove": 1} {
		if n := count(t, db, `SELECT count(*)::int FROM audit_log WHERE space_id = $1::uuid AND action = $2`, tm.space, action); n != want {
			t.Fatalf("%s rows = %d, want %d", action, n, want)
		}
	}
	if notes.count(notify.RequestCreated) != 1 || notes.count(notify.MemberRemoved) != 1 || notes.count(notify.RequestDecided) != 1 {
		t.Fatalf("events %v", notes.kind)
	}
	// the finished request stays listed for 30 days
	closed, err := svc.List(ctx, a, tm.space, "closed")
	if err != nil || len(closed) != 1 || closed[0].Status != domain.StatusApproved {
		t.Fatalf("%+v %v", closed, err)
	}
	// the removed member lost access
	if _, err := svc.List(ctx, d, tm.space, "open"); code(err) != domain.CodeNotFound {
		t.Fatalf("former member keeps access: %v", err)
	}
}

// Two last votes at the same moment complete the request exactly once.
func TestConcurrentLastVotesCompleteExactlyOnce(t *testing.T) {
	svc, db, notes := setup(t, 0, guard{})
	for round := 0; round < 10; round++ {
		tm := newTeam(t, db, 3)
		a, b, d := tm.ed[0], tm.ed[1], tm.ed[2]
		r, err := svc.Create(ctx, a, tm.space, rm(uuid4(), d)) // needed 3, A has 1
		if err != nil {
			t.Fatal(err)
		}
		voters := []string{b, tm.view}
		errs := run(2, func(i int) error {
			_, err := svc.Vote(ctx, voters[i], tm.space, r.View.ID, domain.VoteApprove)
			return err
		})
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if n := count(t, db, `SELECT count(*)::int FROM audit_log WHERE space_id = $1::uuid AND action = 'member.remove'`, tm.space); n != 1 {
			t.Fatalf("round %d: completed %d times", round, n)
		}
		if isActive(t, db, tm.space, d) {
			t.Fatal("not removed")
		}
	}
	if notes.count(notify.MemberRemoved) != 10 {
		t.Fatalf("member.removed events = %d, want 10 (one per round)", notes.count(notify.MemberRemoved))
	}
}

// The same request id sent 20 times at once makes one row, one 201 and 19 replays, with no constraint error.
func TestTwentyIdenticalCreatesMakeOneRow(t *testing.T) {
	svc, db, _ := setup(t, 0, guard{})
	tm := newTeam(t, db, 2)
	id := uuid4()
	var mu sync.Mutex
	created, replayed := 0, 0
	errs := run(20, func(int) error {
		r, err := svc.Create(ctx, tm.ed[0], tm.space, rm(id, tm.ed[1]))
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Created {
			created++
		} else {
			replayed++
		}
		return nil
	})
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if created != 1 || replayed != 19 {
		t.Fatalf("created=%d replayed=%d", created, replayed)
	}
	if n := count(t, db, `SELECT count(*)::int FROM space_requests WHERE id = $1::uuid`, id); n != 1 {
		t.Fatalf("rows = %d", n)
	}
	if n := count(t, db, `SELECT count(*)::int FROM audit_log WHERE space_id = $1::uuid AND action = 'request.create'`, tm.space); n != 1 {
		t.Fatalf("create audit rows = %d", n)
	}
	// another body or another caller with that id: one identical conflict
	if _, err := svc.Create(ctx, tm.ed[0], tm.space, rm(id, tm.view)); code(err) != domain.CodeConflict {
		t.Fatalf("other body: %v", err)
	}
	if _, err := svc.Create(ctx, tm.ed[1], tm.space, rm(id, tm.ed[1])); code(err) != domain.CodeConflict && code(err) != domain.CodeValidation {
		t.Fatalf("other caller: %v", err)
	}
}

// Twenty different ids racing for the same target: one open removal, nineteen request_exists.
func TestOneOpenRemovalPerTargetUnderConcurrency(t *testing.T) {
	svc, db, _ := setup(t, 0, guard{})
	tm := newTeam(t, db, 3)
	errs := run(20, func(i int) error {
		_, err := svc.Create(ctx, tm.ed[i%2], tm.space, rm(uuid4(), tm.ed[2]))
		return err
	})
	ok, exists := 0, 0
	for _, err := range errs {
		switch code(err) {
		case "ok":
			ok++
		case domain.CodeRequestExists:
			exists++
		default:
			t.Fatalf("unexpected %v", err)
		}
	}
	if ok != 1 || exists != 19 {
		t.Fatalf("ok=%d exists=%d", ok, exists)
	}
	if n := count(t, db, `SELECT count(*)::int FROM space_requests WHERE space_id = $1::uuid AND status = 'open'`, tm.space); n != 1 {
		t.Fatalf("open rows = %d", n)
	}
}

func TestOwnerRemovesAtOnceOnRealSchema(t *testing.T) {
	svc, db, _ := setup(t, 0, guard{})
	tm := newTeam(t, db, 2)
	r, err := svc.Create(ctx, tm.owner, tm.space, rm(uuid4(), tm.ed[1]))
	if err != nil || r.View.Status != domain.StatusApproved || r.View.Needed != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if isActive(t, db, tm.space, tm.ed[1]) {
		t.Fatal("not removed")
	}
	if n := count(t, db, `SELECT count(*)::int FROM request_votes WHERE request_id = $1::uuid`, r.View.ID); n != 0 {
		t.Fatalf("votes = %d, the Owner acts alone", n)
	}
}

// H2: a removal that targets the Owner is refused on the real schema, nothing changes.
func TestH2_OwnerCannotBeRemovedByRequest(t *testing.T) {
	svc, db, _ := setup(t, 0, guard{})
	tm := newTeam(t, db, 3)
	_, err := svc.Create(ctx, tm.ed[2], tm.space, rm(uuid4(), tm.owner))
	if code(err) != domain.CodeOwnerRoleLocked {
		t.Fatalf("got %v", code(err))
	}
	if !isActive(t, db, tm.space, tm.owner) || count(t, db, `SELECT count(*)::int FROM space_requests WHERE space_id = $1::uuid`, tm.space) != 0 {
		t.Fatal("a refused removal changed state")
	}
}

func TestOwnershipTransferDemotesBeforePromoting(t *testing.T) {
	svc, db, notes := setup(t, 0, guard{})
	tm := newTeam(t, db, 2)
	target := tm.ed[1]
	r, err := svc.Create(ctx, tm.owner, tm.space, usecase.CreateInput{ID: uuid4(), Type: "ownership_transfer", TargetMemberID: target})
	if err != nil || r.View.Status != domain.StatusOpen {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := svc.Vote(ctx, tm.ed[0], tm.space, r.View.ID, domain.VoteApprove); code(err) != domain.CodeNotAVoter {
		t.Fatalf("a bystander voted: %v", err)
	}
	v, err := svc.Vote(ctx, target, tm.space, r.View.ID, domain.VoteApprove)
	if err != nil || v.Status != domain.StatusApproved {
		t.Fatalf("%+v %v", v, err)
	}
	var role string
	_ = db.GetContext(ctx, &role, `SELECT role FROM memberships WHERE space_id = $1::uuid AND user_id = $2::uuid AND status = 'active'`, tm.space, tm.owner)
	if role != "editor" {
		t.Fatalf("old Owner is %q", role)
	}
	if n := count(t, db, `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid AND role = 'owner' AND status = 'active' AND user_id = $2::uuid`, tm.space, target); n != 1 {
		t.Fatal("target is not Owner")
	}
	if notes.count(notify.OwnershipTransferred) != 1 {
		t.Fatalf("events %v", notes.kind)
	}
}

func TestDeleteSpaceAtOnceAndBlocked(t *testing.T) {
	svc, db, _ := setup(t, 0, guard{reasons: []string{"fund_not_zero", "recent_activity"}})
	tm := newTeam(t, db, 1)
	_, err := svc.Create(ctx, tm.owner, tm.space, usecase.CreateInput{ID: uuid4(), Type: "delete_space", ConfirmName: "Our House"})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeDeleteBlocked || len(de.Reasons) != 2 {
		t.Fatalf("%v", err)
	}
	if n := count(t, db, `SELECT count(*)::int FROM spaces WHERE id = $1::uuid AND status = 'active'`, tm.space); n != 1 {
		t.Fatal("blocked delete changed the Space")
	}
	svc2, _, notes := setup(t, 0, guard{})
	// an open transfer is closed when the Space is deleted
	open, err := svc2.Create(ctx, tm.owner, tm.space, usecase.CreateInput{ID: uuid4(), Type: "ownership_transfer", TargetMemberID: tm.ed[0]})
	if err != nil {
		t.Fatal(err)
	}
	r, err := svc2.Create(ctx, tm.owner, tm.space, usecase.CreateInput{ID: uuid4(), Type: "delete_space", ConfirmName: "Our House"})
	if err != nil || r.View.Status != domain.StatusApproved {
		t.Fatalf("%+v %v", r, err)
	}
	var status string
	var deletedAt *time.Time
	if err := db.QueryRowContext(ctx, `SELECT status, deleted_at FROM spaces WHERE id = $1::uuid`, tm.space).Scan(&status, &deletedAt); err != nil || status != "pending_deletion" || deletedAt == nil {
		t.Fatalf("%s %v %v", status, deletedAt, err)
	}
	var st, reason string
	if err := db.QueryRowContext(ctx, `SELECT status, reason FROM space_requests WHERE id = $1::uuid`, open.View.ID).Scan(&st, &reason); err != nil || st != "cancelled" || reason != "space_deleted" {
		t.Fatalf("%s %s %v", st, reason, err)
	}
	if _, err := svc2.List(ctx, tm.owner, tm.space, "open"); code(err) != domain.CodeNotFound {
		t.Fatalf("a deleted Space must be not_found: %v", err)
	}
	if n := count(t, db, `SELECT count(*)::int FROM audit_log WHERE space_id = $1::uuid AND action = 'space.delete'`, tm.space); n != 1 {
		t.Fatal("no space.delete row")
	}
	if notes.count(notify.SpaceDeleted) != 1 {
		t.Fatalf("events %v", notes.kind)
	}
}

// ---- expense_delete ----

func addExpense(t *testing.T, db *sqlx.DB, space, payer, dateExpr string) string {
	t.Helper()
	id := uuid4()
	if _, err := db.ExecContext(ctx, `UPDATE spaces SET next_seq = next_seq + 1 WHERE id = $1::uuid`, space); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO expenses (id, space_id, seq, amount, funding_source, payer_id, expense_date, version, created_by, created_at, updated_by, updated_at)
		VALUES ($1::uuid, $2::uuid, (SELECT next_seq FROM spaces WHERE id = $2::uuid), 9000, 'PERSONAL', $3::uuid, `+dateExpr+`, 1, $3::uuid, now(), $3::uuid, now())`, id, space, payer); err != nil {
		t.Fatal(err)
	}
	return id
}

const today = `(now() AT TIME ZONE 'Asia/Yangon')::date`

func TestExpenseDeleteByEditorNeedsAnotherEditorOrOwner(t *testing.T) {
	svc, db, _ := setup(t, 0, guard{})
	tm := newTeam(t, db, 2)
	a, b := tm.ed[0], tm.ed[1]
	exp := addExpense(t, db, tm.space, a, today)
	r, err := svc.Create(ctx, a, tm.space, usecase.CreateInput{ID: uuid4(), Type: "expense_delete", TargetExpenseID: exp, Version: 1})
	if err != nil || r.View.Status != domain.StatusOpen || r.View.Needed != 1 || r.View.TargetExpenseID != exp {
		t.Fatalf("%+v %v", r, err)
	}
	if te := r.View.TargetExpense; te == nil || te.Amount != 9000 || len(te.Date) != 10 || te.Note != "" {
		t.Fatalf("E1: the request must name its target: %+v", te)
	}
	if _, err := svc.Vote(ctx, a, tm.space, r.View.ID, domain.VoteApprove); code(err) != domain.CodeNotAVoter {
		t.Fatalf("the requester approved their own: %v", err)
	}
	if _, err := svc.Vote(ctx, tm.view, tm.space, r.View.ID, domain.VoteApprove); code(err) != domain.CodeNotAVoter {
		t.Fatalf("a Reader voted: %v", err)
	}
	if n := count(t, db, `SELECT count(*)::int FROM expenses WHERE id = $1::uuid AND deleted_at IS NULL`, exp); n != 1 {
		t.Fatal("deleted before approval")
	}
	if _, err := svc.Create(ctx, b, tm.space, usecase.CreateInput{ID: uuid4(), Type: "expense_delete", TargetExpenseID: exp, Version: 1}); code(err) != domain.CodeRequestExists {
		t.Fatalf("one open delete per expense: %v", err)
	}
	v, err := svc.Vote(ctx, b, tm.space, r.View.ID, domain.VoteApprove)
	if err != nil || v.Status != domain.StatusApproved {
		t.Fatalf("%+v %v", v, err)
	}
	closed, err := svc.List(ctx, a, tm.space, "closed")
	if err != nil || len(closed) == 0 || closed[0].TargetExpense == nil || closed[0].TargetExpense.Amount != 9000 {
		t.Fatalf("E1: a closed request keeps naming a deleted expense: %+v %v", closed, err)
	}
	var ver int
	var del *time.Time
	if err := db.QueryRowContext(ctx, `SELECT version, deleted_at FROM expenses WHERE id = $1::uuid`, exp).Scan(&ver, &del); err != nil || ver != 2 || del == nil {
		t.Fatalf("version %d deleted_at %v %v", ver, del, err)
	}
	if n := count(t, db, `SELECT count(*)::int FROM audit_log WHERE space_id = $1::uuid AND action = 'expense.delete' AND actor_id = $2::uuid`, tm.space, b); n != 1 {
		t.Fatal("expense.delete must name the approver")
	}
	var updatedBy string
	_ = db.GetContext(ctx, &updatedBy, `SELECT updated_by::text FROM expenses WHERE id = $1::uuid`, exp)
	if updatedBy != b {
		t.Fatal("updated_by must be the approver")
	}
}

func TestExpenseDeleteWindowAndVersionOnRealSchema(t *testing.T) {
	svc, db, _ := setup(t, 0, guard{})
	tm := newTeam(t, db, 2)
	a, b := tm.ed[0], tm.ed[1]
	old := addExpense(t, db, tm.space, a, `(now() AT TIME ZONE 'Asia/Yangon')::date - 120`)
	_, err := svc.Create(ctx, a, tm.space, usecase.CreateInput{ID: uuid4(), Type: "expense_delete", TargetExpenseID: old, Version: 1})
	if code(err) != domain.CodePeriodLocked {
		t.Fatalf("window at creation: %v", err)
	}
	exp := addExpense(t, db, tm.space, a, today)
	if _, err := svc.Create(ctx, a, tm.space, usecase.CreateInput{ID: uuid4(), Type: "expense_delete", TargetExpenseID: exp, Version: 5}); code(err) != domain.CodeVersionConflict {
		t.Fatalf("stale version: %v", err)
	}
	r, err := svc.Create(ctx, a, tm.space, usecase.CreateInput{ID: uuid4(), Type: "expense_delete", TargetExpenseID: exp, Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	// someone edits the expense before the approval: the request closes and the edit survives
	if _, err := db.ExecContext(ctx, `UPDATE expenses SET note = 'edited', version = version + 1 WHERE id = $1::uuid AND space_id = $2::uuid`, exp, tm.space); err != nil {
		t.Fatal(err)
	}
	v, err := svc.Vote(ctx, b, tm.space, r.View.ID, domain.VoteApprove)
	if err != nil || v.Status != domain.StatusCancelled || v.Reason != "version_conflict" {
		t.Fatalf("%+v %v", v, err)
	}
	if n := count(t, db, `SELECT count(*)::int FROM expenses WHERE id = $1::uuid AND deleted_at IS NULL AND version = 2`, exp); n != 1 {
		t.Fatal("the stale approval changed the expense")
	}
	// a Reader cannot start one, an unknown expense is 404, the Owner posts it and it completes at once
	if _, err := svc.Create(ctx, tm.view, tm.space, usecase.CreateInput{ID: uuid4(), Type: "expense_delete", TargetExpenseID: exp, Version: 2}); code(err) != domain.CodeForbidden {
		t.Fatalf("reader: %v", err)
	}
	if _, err := svc.Create(ctx, a, tm.space, usecase.CreateInput{ID: uuid4(), Type: "expense_delete", TargetExpenseID: uuid4(), Version: 1}); code(err) != domain.CodeNotFound {
		t.Fatalf("unknown: %v", err)
	}
	r2, err := svc.Create(ctx, tm.owner, tm.space, usecase.CreateInput{ID: uuid4(), Type: "expense_delete", TargetExpenseID: exp, Version: 2})
	if err != nil || r2.View.Status != domain.StatusApproved {
		t.Fatalf("%+v %v", r2, err)
	}
	if n := count(t, db, `SELECT count(*)::int FROM expenses WHERE id = $1::uuid AND deleted_at IS NOT NULL AND version = 3`, exp); n != 1 {
		t.Fatal("owner's delete did not apply")
	}
}

// ---- expiry and the sweep ----

func TestExpirySweepUsesSkipLockedAndCloses(t *testing.T) {
	svc, db, notes := setup(t, 0, guard{})
	tm := newTeam(t, db, 2)
	r, err := svc.Create(ctx, tm.ed[0], tm.space, rm(uuid4(), tm.ed[1]))
	if err != nil {
		t.Fatal(err)
	}
	later, _, _ := setup(t, 49*time.Hour, guard{}) // a service whose clock is 49 hours ahead
	// a vote holds the row lock: the sweep must skip it and not wait
	t1, err := db.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := t1.ExecContext(ctx, `SELECT 1 FROM space_requests WHERE id = $1::uuid FOR UPDATE`, r.View.ID); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := later.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the sweep waited for a locked row")
	}
	var st string
	_ = db.GetContext(ctx, &st, `SELECT status FROM space_requests WHERE id = $1::uuid`, r.View.ID)
	if st != "open" {
		t.Fatalf("a locked request was closed: %s", st)
	}
	_ = t1.Rollback()
	// two sweeps at once close it once
	errs := run(2, func(int) error { _, err := later.Expire(ctx); return err })
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var reason string
	if err := db.QueryRowContext(ctx, `SELECT status, reason FROM space_requests WHERE id = $1::uuid`, r.View.ID).Scan(&st, &reason); err != nil || st != "expired" || reason != "expired" {
		t.Fatalf("%s %s %v", st, reason, err)
	}
	// a lazy read by a member also expires and an expired request cannot be voted on
	r2, _ := svc.Create(ctx, tm.ed[0], tm.space, rm(uuid4(), tm.view))
	if _, err := later.Vote(ctx, tm.owner, tm.space, r2.View.ID, domain.VoteApprove); code(err) != domain.CodeRequestClosed {
		t.Fatalf("vote on expired: %v", err)
	}
	if n := count(t, db, `SELECT count(*)::int FROM request_votes WHERE request_id = $1::uuid AND voter_id = $2::uuid`, r2.View.ID, tm.owner); n != 0 {
		t.Fatal("a vote was stored on an expired request")
	}
	_ = notes
}

func TestOpenCountAcrossSpaces(t *testing.T) {
	svc, db, _ := setup(t, 0, guard{})
	t1, t2 := newTeam(t, db, 2), newTeam(t, db, 1)
	me := t1.ed[1]
	if _, err := db.ExecContext(ctx, `INSERT INTO memberships (space_id, user_id, role, status, joined_at) VALUES ($1::uuid, $2::uuid, 'editor', 'active', now())`, t2.space, me); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, t1.owner, t1.space, usecase.CreateInput{ID: uuid4(), Type: "ownership_transfer", TargetMemberID: me}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, t2.ed[0], t2.space, rm(uuid4(), t2.view)); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.OpenCount(ctx, me); err != nil || n != 2 {
		t.Fatalf("badge %d %v", n, err)
	}
	if n, _ := svc.OpenCount(ctx, newUser(t, db)); n != 0 {
		t.Fatal("a stranger has a badge")
	}
}

// ---- schema rules added by 0007 and kept by 0005 ----

func TestSchemaRulesForRequests(t *testing.T) {
	_, db, _ := setup(t, 0, guard{})
	tm := newTeam(t, db, 1)
	bad := func(name, q string, args ...any) {
		if _, err := db.ExecContext(ctx, q, args...); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	bad("expense_delete without an expense", `INSERT INTO space_requests (id, space_id, type, requested_by, created_at, expires_at) VALUES ($1::uuid, $2::uuid, 'expense_delete', $3::uuid, now(), now() + interval '1 day')`, uuid4(), tm.space, tm.ed[0])
	bad("removal without a target", `INSERT INTO space_requests (id, space_id, type, requested_by, created_at, expires_at) VALUES ($1::uuid, $2::uuid, 'removal', $3::uuid, now(), now() + interval '1 day')`, uuid4(), tm.space, tm.ed[0])
	bad("unknown type", `INSERT INTO space_requests (id, space_id, type, requested_by, target_id, created_at, expires_at) VALUES ($1::uuid, $2::uuid, 'purge', $3::uuid, $3::uuid, now(), now() + interval '1 day')`, uuid4(), tm.space, tm.ed[0])
	bad("expense_delete for an expense of another Space", `INSERT INTO space_requests (id, space_id, type, requested_by, target_expense_id, expense_version, created_at, expires_at) VALUES ($1::uuid, $2::uuid, 'expense_delete', $3::uuid, $4::uuid, 1, now(), now() + interval '1 day')`, uuid4(), tm.space, tm.ed[0], uuid4())
	// a finished request is final
	svc, _, _ := setup(t, 0, guard{})
	r, err := svc.Create(ctx, tm.ed[0], tm.space, rm(uuid4(), tm.view))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Cancel(ctx, tm.ed[0], tm.space, r.View.ID); err != nil {
		t.Fatal(err)
	}
	bad("reopening a closed request", `UPDATE space_requests SET status = 'open', closed_at = NULL WHERE id = $1::uuid`, r.View.ID)
}
