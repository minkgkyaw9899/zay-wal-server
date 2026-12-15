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

	ledgerpg "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/adapter/postgres"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/crypto"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/ledgerfacts"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/usecase"
	pg "github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

var ctx = context.Background()

type sysClock struct{}

func (sysClock) Now() time.Time { return time.Now().UTC() }

type allowAll struct{}

func (allowAll) Hit(context.Context, string, string, int, time.Duration) (time.Duration, error) {
	return 0, nil
}

func setup(t *testing.T, maxPerUser int) (*usecase.Service, *sqlx.DB) {
	t.Helper()
	db, err := pg.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	big := usecase.Rule{Max: 100000, Window: time.Hour}
	svc := usecase.New(usecase.Deps{Store: New(db), Limiter: allowAll{}, Secrets: crypto.New(), Clock: sysClock{},
		Ledger: ledgerfacts.New(ledgerpg.New(db))},
		usecase.Config{MaxPerUser: maxPerUser, DefaultTimezone: "Asia/Yangon",
			Limits: usecase.Limits{SpaceCreate: big, InviteCreate: big, JoinUser: big, JoinIP: big, ManageUser: big, ManageSpace: big}})
	return svc, db
}

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// newUser inserts a user with a fake address (spaces.created_by references users).
func newUser(t *testing.T, db *sqlx.DB) string {
	t.Helper()
	var id string
	err := db.GetContext(ctx, &id, `INSERT INTO users (email, display_name, language, password_hash, password_changed_at, created_at, updated_at)
		VALUES ($1, 'It', 'en', 'x', now(), now(), now()) RETURNING id::text`, "sp-"+uuid4()+"@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func countOf(t *testing.T, db *sqlx.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.GetContext(ctx, &n, query, args...); err != nil {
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

// run starts n goroutines at once and returns their errors.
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

// S11a, O3: twenty identical requests at once make one Space, one 201 and nineteen 200 replays.
func TestS11a_ConcurrentIdenticalCreates(t *testing.T) {
	svc, db := setup(t, 50)
	u, id := newUser(t, db), uuid4()
	var mu sync.Mutex
	created, replayed := 0, 0
	ids := map[string]bool{}
	errs := run(20, func(int) error {
		sp, c, err := svc.CreateSpace(ctx, u, usecase.CreateInput{ID: id, Name: "Our House", Currency: "MMK", Timezone: "Asia/Yangon"}, usecase.Meta{})
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		ids[sp.ID] = true
		if c {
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
	if created != 1 || replayed != 19 || len(ids) != 1 || !ids[id] {
		t.Fatalf("created=%d replayed=%d ids=%v", created, replayed, ids)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM spaces WHERE id = $1::uuid`, id); n != 1 {
		t.Fatalf("spaces = %d", n)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid`, id); n != 1 {
		t.Fatalf("memberships = %d", n)
	}
}

// O9 under concurrency: two users race for one id. One wins, the other gets conflict, one row exists.
func TestO9_ConcurrentSameIdTwoUsers(t *testing.T) {
	svc, db := setup(t, 50)
	a, b, id := newUser(t, db), newUser(t, db), uuid4()
	users := []string{a, b}
	errs := run(2, func(i int) error {
		_, _, err := svc.CreateSpace(ctx, users[i], usecase.CreateInput{ID: id, Name: "Our House"}, usecase.Meta{})
		return err
	})
	ok, conflict := 0, 0
	for _, err := range errs {
		switch code(err) {
		case "ok":
			ok++
		case domain.CodeConflict:
			conflict++
		default:
			t.Fatalf("unexpected: %v", err)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("ok=%d conflict=%d", ok, conflict)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM spaces WHERE id = $1::uuid`, id); n != 1 {
		t.Fatalf("spaces = %d", n)
	}
}

// The per-user limit holds under concurrency (advisory lock per user).
func TestSpaceLimitUnderConcurrency(t *testing.T) {
	svc, db := setup(t, 3)
	u := newUser(t, db)
	errs := run(10, func(i int) error {
		_, _, err := svc.CreateSpace(ctx, u, usecase.CreateInput{Name: fmt.Sprintf("Space %d", i)}, usecase.Meta{})
		return err
	})
	ok, limited := 0, 0
	for _, err := range errs {
		switch code(err) {
		case "ok":
			ok++
		case domain.CodeSpaceLimit:
			limited++
		default:
			t.Fatalf("unexpected: %v", err)
		}
	}
	if ok != 3 || limited != 7 {
		t.Fatalf("ok=%d limited=%d", ok, limited)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM memberships WHERE user_id = $1::uuid AND status = 'active'`, u); n != 3 {
		t.Fatalf("memberships = %d", n)
	}
}

// An invite with maxUses 1 admits exactly one of ten users who accept at the same moment.
func TestS7_ConcurrentAcceptOfSingleUseInvite(t *testing.T) {
	svc, db := setup(t, 50)
	owner := newUser(t, db)
	sp, _, err := svc.CreateSpace(ctx, owner, usecase.CreateInput{Name: "Our House"}, usecase.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	one := 1
	inv, err := svc.CreateInvite(ctx, owner, sp.ID, usecase.InviteInput{MaxUses: &one}, usecase.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	users := make([]string, 10)
	for i := range users {
		users[i] = newUser(t, db)
	}
	errs := run(10, func(i int) error {
		_, err := svc.AcceptInvite(ctx, users[i], inv.Token, usecase.Meta{})
		return err
	})
	ok, expired := 0, 0
	for _, err := range errs {
		switch code(err) {
		case "ok":
			ok++
		case domain.CodeInviteExpiry:
			expired++
		default:
			t.Fatalf("unexpected: %v", err)
		}
	}
	if ok != 1 || expired != 9 {
		t.Fatalf("ok=%d expired=%d", ok, expired)
	}
	if n := countOf(t, db, `SELECT uses FROM invites WHERE id = $1::uuid`, inv.ID); n != 1 {
		t.Fatalf("uses = %d", n)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid AND status = 'active'`, sp.ID); n != 2 {
		t.Fatalf("members = %d", n)
	}
}

// S8 under concurrency: 19 members, five more try at once, exactly one gets in.
func TestS8_ConcurrentAcceptIntoAlmostFullSpace(t *testing.T) {
	svc, db := setup(t, 50)
	owner := newUser(t, db)
	sp, _, err := svc.CreateSpace(ctx, owner, usecase.CreateInput{Name: "Our House"}, usecase.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 18; i++ {
		if _, err := db.ExecContext(ctx, `INSERT INTO memberships (space_id, user_id, role, status, joined_at) VALUES ($1::uuid, $2::uuid, 'editor', 'active', now())`, sp.ID, newUser(t, db)); err != nil {
			t.Fatal(err)
		}
	}
	inv, err := svc.CreateInvite(ctx, owner, sp.ID, usecase.InviteInput{}, usecase.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	users := make([]string, 5)
	for i := range users {
		users[i] = newUser(t, db)
	}
	errs := run(5, func(i int) error {
		_, err := svc.AcceptInvite(ctx, users[i], inv.Token, usecase.Meta{})
		return err
	})
	ok, full := 0, 0
	for _, err := range errs {
		switch code(err) {
		case "ok":
			ok++
		case domain.CodeSpaceFull:
			full++
		default:
			t.Fatalf("unexpected: %v", err)
		}
	}
	if ok != 1 || full != 4 {
		t.Fatalf("ok=%d full=%d", ok, full)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid AND status = 'active'`, sp.ID); n != 20 {
		t.Fatalf("members = %d", n)
	}
	// The refused joins did not consume a use.
	if n := countOf(t, db, `SELECT uses FROM invites WHERE id = $1::uuid`, inv.ID); n != 1 {
		t.Fatalf("uses = %d", n)
	}
}

// S10: a removed member rejoins and gets a fresh row, the old row stays as history.
func TestS10_RemovedMemberRejoins(t *testing.T) {
	svc, db := setup(t, 50)
	owner, bob := newUser(t, db), newUser(t, db)
	sp, _, _ := svc.CreateSpace(ctx, owner, usecase.CreateInput{Name: "Our House"}, usecase.Meta{})
	inv, err := svc.CreateInvite(ctx, owner, sp.ID, usecase.InviteInput{}, usecase.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AcceptInvite(ctx, bob, inv.Token, usecase.Meta{}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE memberships SET status = 'removed', left_at = now() WHERE space_id = $1::uuid AND user_id = $2::uuid`, sp.ID, bob); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetSpace(ctx, bob, sp.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("removed member keeps access: %v", err)
	}
	a, err := svc.AcceptInvite(ctx, bob, inv.Token, usecase.Meta{})
	if err != nil || a.AlreadyMember || a.Space.MemberCount != 2 || a.Space.Role != domain.RoleEditor {
		t.Fatalf("%+v %v", a, err)
	}
	if n := countOf(t, db, `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid AND user_id = $2::uuid`, sp.ID, bob); n != 2 {
		t.Fatalf("rows = %d, want 2 (history kept)", n)
	}
}

// S1 to S3 and S9 end to end on the real schema: roles, counts, hiding, revoke.
func TestS3_RealSchemaFlow(t *testing.T) {
	svc, db := setup(t, 50)
	owner, bob, eve := newUser(t, db), newUser(t, db), newUser(t, db)
	sp, created, err := svc.CreateSpace(ctx, owner, usecase.CreateInput{Name: "  Our House ", Timezone: "Asia/Ho_Chi_Minh", Currency: "USD"}, usecase.Meta{})
	if err != nil || !created || sp.Name != "Our House" || sp.Role != domain.RoleOwner || sp.MemberCount != 1 || sp.Timezone != "Asia/Ho_Chi_Minh" || sp.Currency != "USD" {
		t.Fatalf("%+v %v", sp, err)
	}
	inv, err := svc.CreateInvite(ctx, owner, sp.ID, usecase.InviteInput{}, usecase.Meta{})
	if err != nil || len(inv.Token) != 43 {
		t.Fatalf("%+v %v", inv, err)
	}
	var stored []byte
	if err := db.GetContext(ctx, &stored, `SELECT token_hash FROM invites WHERE id = $1::uuid`, inv.ID); err != nil || len(stored) != 32 || string(stored) == inv.Token {
		t.Fatalf("invite must be stored hashed only: %v len=%d", err, len(stored))
	}
	p, err := svc.PreviewInvite(ctx, bob, inv.Token, usecase.Meta{})
	if err != nil || p.SpaceName != "Our House" || p.MemberCount != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := svc.AcceptInvite(ctx, bob, inv.Token, usecase.Meta{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetSpace(ctx, eve, sp.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("non member: %v", err)
	}
	if _, err := svc.CreateInvite(ctx, eve, sp.ID, usecase.InviteInput{}, usecase.Meta{}); code(err) != domain.CodeNotFound {
		t.Fatalf("non member invite: %v", err)
	}
	if err := svc.RevokeInvite(ctx, bob, sp.ID, inv.ID); code(err) != domain.CodeForbidden {
		t.Fatalf("editor revoke: %v", err)
	}
	if err := svc.RevokeInvite(ctx, owner, sp.ID, inv.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PreviewInvite(ctx, eve, inv.Token, usecase.Meta{}); code(err) != domain.CodeInviteBad {
		t.Fatalf("revoked: %v", err)
	}
	list, err := svc.ListSpaces(ctx, bob)
	if err != nil || len(list) != 1 || list[0].Role != domain.RoleEditor || list[0].MemberCount != 2 {
		t.Fatalf("%+v %v", list, err)
	}
}

// The schema itself enforces one active owner and one active membership per user and Space.
func TestSchemaConstraints(t *testing.T) {
	svc, db := setup(t, 50)
	owner, bob := newUser(t, db), newUser(t, db)
	sp, _, _ := svc.CreateSpace(ctx, owner, usecase.CreateInput{Name: "Our House"}, usecase.Meta{})
	_, err := db.ExecContext(ctx, `INSERT INTO memberships (space_id, user_id, role, status, joined_at) VALUES ($1::uuid, $2::uuid, 'owner', 'active', now())`, sp.ID, bob)
	if err == nil {
		t.Fatal("a second active owner was accepted")
	}
	_, err = db.ExecContext(ctx, `INSERT INTO memberships (space_id, user_id, role, status, joined_at) VALUES ($1::uuid, $2::uuid, 'editor', 'active', now())`, sp.ID, owner)
	if err == nil {
		t.Fatal("a second active membership was accepted")
	}
}
