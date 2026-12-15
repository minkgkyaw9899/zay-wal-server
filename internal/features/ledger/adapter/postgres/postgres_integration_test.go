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

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/adapter/ids"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/usecase"
	pg "github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

var ctx = context.Background()

// allowAll is a limiter for tests that are about Postgres, not about limits.
type allowAll struct{}

func (allowAll) Hit(context.Context, string, string, int, time.Duration) (time.Duration, error) {
	return 0, nil
}

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type world struct {
	db                  *sqlx.DB
	svc                 *usecase.Service
	space               string
	owner, editor, view string
	outsider            string
}

// newWorld makes a fake Space: owner, editor, viewer and an outsider, joined 2026-01-01, Yangon timezone.
// The clock is fixed at 2026-12-14 10:00 UTC so dates are stable.
func newWorld(t *testing.T) *world {
	t.Helper()
	db, err := pg.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	w := &world{db: db}
	user := func(name string) string {
		var id string
		if err := db.GetContext(ctx, &id, `INSERT INTO users (email, display_name, language, password_hash, password_changed_at, created_at, updated_at)
			VALUES ($1, $2, 'en', 'x', now(), now(), now()) RETURNING id::text`, "led-"+uuid4()+"@example.com", name); err != nil {
			t.Fatal(err)
		}
		return id
	}
	w.owner, w.editor, w.view, w.outsider = user("Aye"), user("Bo"), user("Dee"), user("Xi")
	w.space = uuid4()
	if _, err := db.ExecContext(ctx, `INSERT INTO spaces (id, name, currency, timezone, created_by, created_at) VALUES ($1, 'Test', 'MMK', 'Asia/Yangon', $2, now())`, w.space, w.owner); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		id, role string
		coll     bool
	}{{w.owner, "owner", true}, {w.editor, "editor", false}, {w.view, "viewer", false}} {
		if _, err := db.ExecContext(ctx, `INSERT INTO memberships (space_id, user_id, role, is_collector, status, joined_at)
			VALUES ($1, $2, $3, $4, 'active', '2026-01-01T00:00:00Z')`, w.space, m.id, m.role, m.coll); err != nil {
			t.Fatal(err)
		}
	}
	big := usecase.Rule{Max: 1 << 30, Window: time.Minute}
	w.svc = usecase.New(usecase.Deps{Store: New(db), Clock: fixedClock{time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)}, IDs: ids.Gen{}, Limiter: allowAll{}},
		usecase.Config{WriteUser: big, WriteSpace: big})
	return w
}

func (w *world) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := w.db.GetContext(ctx, &n, q, args...); err != nil {
		t.Fatal(err)
	}
	return n
}

// L1, L5, L8: add, edit by another member, delete, restore, all against real Postgres with the real summary.
func TestIntegration_ExpenseLifecycle(t *testing.T) {
	w := newWorld(t)
	id := uuid4()
	r, err := w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{ID: id, Amount: 15000, Note: "Rice", Date: "2026-12-12"})
	if err != nil || !r.Created || r.Summary.Status.Spent != 15000 || r.Expense.Payer.DisplayName != "Aye" || r.Expense.Note != "Rice" {
		t.Fatalf("%+v %v", r, err)
	}
	u, err := w.svc.UpdateExpense(ctx, w.editor, w.space, id, usecase.ExpenseInput{Version: 1, Amount: 20000, FundingSource: "FUND", PayerID: w.owner, Date: "2026-12-12"})
	if err != nil || u.Expense.Version != 2 || u.Expense.Note != "" || u.Summary.Status.Spent != 20000 {
		t.Fatalf("%+v %v", u, err)
	}
	_, err = w.svc.UpdateExpense(ctx, w.owner, w.space, id, usecase.ExpenseInput{Version: 1, Amount: 1, FundingSource: "FUND", PayerID: w.owner, Date: "2026-12-12"})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeVersionConflict {
		t.Fatalf("%v", err)
	}
	if cur, ok := de.Current.(usecase.ExpenseView); !ok || cur.Version != 2 || cur.Amount != 20000 {
		t.Fatalf("%+v", de.Current)
	}
	d, err := w.svc.DeleteExpense(ctx, w.owner, w.space, id, 2)
	if err != nil || !d.Expense.Deleted || d.Summary.Status.Spent != 0 || len(d.Summary.Days) != 0 {
		t.Fatalf("%+v %v", d, err)
	}
	b, err := w.svc.RestoreExpense(ctx, w.owner, w.space, id, 3)
	if err != nil || b.Expense.Deleted || b.Expense.Version != 4 || b.Summary.Status.Spent != 20000 {
		t.Fatalf("%+v %v", b, err)
	}
	if n := w.count(t, `SELECT count(*) FROM audit_log WHERE space_id = $1::uuid`, w.space); n != 4 {
		t.Fatalf("audit rows %d", n)
	}
	// 17.23, S9: an outsider and a viewer.
	_, err = w.svc.DeleteExpense(ctx, w.outsider, w.space, id, 4)
	if !errors.As(err, &de) || de.Code != domain.CodeNotFound {
		t.Fatalf("%v", err)
	}
	_, err = w.svc.DeleteExpense(ctx, w.view, w.space, id, 4)
	if !errors.As(err, &de) || de.Code != domain.CodeForbidden {
		t.Fatalf("%v", err)
	}
}

// L9 and O3: the same create sent 20 times at once makes one expense, one audit row and burns one seq.
// Postgres must never raise a constraint error for it, the log line would echo the note.
func TestIntegration_ConcurrentReplaySafe(t *testing.T) {
	w := newWorld(t)
	id := uuid4()
	in := usecase.ExpenseInput{ID: id, Amount: 9000, Note: "Oil", Date: "2026-12-10"}
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, replays := 0, 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := w.svc.CreateExpense(ctx, w.owner, w.space, in)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				t.Errorf("create: %v", err)
			case r.Created:
				created++
			default:
				replays++
			}
		}()
	}
	wg.Wait()
	if created != 1 || replays != 19 {
		t.Fatalf("created %d replays %d", created, replays)
	}
	if n := w.count(t, `SELECT count(*) FROM expenses WHERE id = $1::uuid`, id); n != 1 {
		t.Fatalf("rows %d", n)
	}
	if n := w.count(t, `SELECT next_seq FROM spaces WHERE id = $1::uuid`, w.space); n != 1 {
		t.Fatalf("next_seq %d", n)
	}
	if n := w.count(t, `SELECT count(*) FROM audit_log WHERE space_id = $1::uuid`, w.space); n != 1 {
		t.Fatalf("audit %d", n)
	}
	// The same id with a different body is a conflict, from another user too, and still one row.
	_, err := w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{ID: id, Amount: 9001, Note: "Oil", Date: "2026-12-10"})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeConflict {
		t.Fatalf("%v", err)
	}
}

// 6.2: many parallel writers get distinct, gapless recording numbers and the summary adds up.
func TestIntegration_ConcurrentWritersKeepSeqGapless(t *testing.T) {
	w := newWorld(t)
	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// A 503 under a burst is the lock timeout protecting the pool. A real client retries, so does this test.
			in := usecase.ExpenseInput{ID: uuid4(), Amount: int64(1000 + i), Date: "2026-12-11"}
			for try := 0; ; try++ {
				_, err := w.svc.CreateExpense(ctx, w.owner, w.space, in)
				var de *domain.Error
				if err == nil {
					break
				}
				if !errors.As(err, &de) || de.Code != domain.CodeUnavailable || try >= 10 {
					t.Errorf("create %d: %v", i, err)
					break
				}
			}
		}(i)
	}
	wg.Wait()
	var seqs []int64
	if err := w.db.SelectContext(ctx, &seqs, `SELECT seq FROM expenses WHERE space_id = $1::uuid ORDER BY seq`, w.space); err != nil {
		t.Fatal(err)
	}
	if len(seqs) != 25 {
		t.Fatalf("%d rows", len(seqs))
	}
	for i, s := range seqs {
		if s != int64(i+1) {
			t.Fatalf("seq %v", seqs)
		}
	}
	r, err := w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{Amount: 1, Date: "2026-12-11"})
	if err != nil || r.Summary.Status.Spent != 25*1000+300+1 {
		t.Fatalf("%+v %v", r.Summary.Status, err)
	}
}

// L12 and 17.9: top-up repays the Advance, status turns from red to green; L14 attendance; 17.14 window.
func TestIntegration_TopUpAttendanceAndWindow(t *testing.T) {
	w := newWorld(t)
	if _, err := w.svc.CreateExpense(ctx, w.editor, w.space, usecase.ExpenseInput{Amount: 20000, FundingSource: "PERSONAL", Date: "2026-12-13"}); err != nil {
		t.Fatal(err)
	}
	r, err := w.svc.RecordTopUp(ctx, w.owner, w.space, usecase.TopUpInput{MemberID: w.editor, Amount: 25000})
	if err != nil || r.Summary.Status.Over != 0 || r.Summary.Status.Left != 5000 || r.Summary.Status.Available != 25000 {
		t.Fatalf("%+v %v", r.Summary, err)
	}
	var de *domain.Error
	_, err = w.svc.RecordTopUp(ctx, w.editor, w.space, usecase.TopUpInput{MemberID: w.editor, Amount: 1})
	if !errors.As(err, &de) || de.Code != domain.CodeForbidden {
		t.Fatalf("%v", err)
	}
	a, err := w.svc.SetAttendance(ctx, w.editor, w.space, "2026-12-13", w.view, false)
	if err != nil || a.Day.Total != 20000 || a.Day.PresentCount != 2 || a.Day.PerPerson != 10000 {
		t.Fatalf("%+v %v", a.Day, err)
	}
	if _, err := w.svc.SetAttendance(ctx, w.editor, w.space, "2026-12-13", w.view, true); err != nil {
		t.Fatal(err)
	}
	if n := w.count(t, `SELECT count(*) FROM attendance WHERE space_id = $1::uuid`, w.space); n != 1 {
		t.Fatalf("attendance rows %d (an upsert keeps one)", n)
	}
	_, err = w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{Amount: 1, Date: "2026-10-31"})
	if !errors.As(err, &de) || de.Code != domain.CodePeriodLocked {
		t.Fatalf("%v", err)
	}
	_, err = w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{Amount: 1, Date: "2026-12-15"})
	if !errors.As(err, &de) || de.Code != domain.CodeDateInFuture {
		t.Fatalf("%v", err)
	}
}

// 17.28: a reset row makes the running balance start again, and the day before it is locked.
func TestIntegration_ResetScopesTheBalance(t *testing.T) {
	w := newWorld(t)
	if _, err := w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{Amount: 30000, Date: "2026-12-05"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.ExecContext(ctx, `UPDATE spaces SET next_seq = next_seq + 1 WHERE id = $1::uuid`, w.space); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.ExecContext(ctx, `INSERT INTO balance_resets (space_id, seq, reset_date, left_amount, over_amount, note, created_by, created_at)
		VALUES ($1::uuid, 2, '2026-12-10', 0, 30000, 'Fresh start', $2::uuid, now())`, w.space, w.owner); err != nil {
		t.Fatal(err)
	}
	r, err := w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{Amount: 8000, Date: "2026-12-11"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Summary.Status.Spent != 8000 || r.Summary.Status.Over != 8000 || r.Summary.Month.Spent != 38000 || r.Summary.LastReset == nil ||
		r.Summary.LastReset.Note != "Fresh start" || r.Summary.Period.EditableFrom != "2026-12-10" {
		t.Fatalf("%+v", r.Summary)
	}
	var de *domain.Error
	_, err = w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{Amount: 1, Date: "2026-12-09"})
	if !errors.As(err, &de) || de.Code != domain.CodePeriodLocked {
		t.Fatalf("%v", err)
	}
}

// Activity log against real Postgres: newest first, keyset paging has no gap or repeat when rows share a
// timestamp, a Reader and the owner see the same, an outsider gets not_found, no detail leaves the server.
func TestIntegration_ActivityLog(t *testing.T) {
	w := newWorld(t)
	for i := 0; i < 7; i++ { // same fixed clock, so every row has the same instant and the id breaks the tie
		if _, err := w.svc.CreateExpense(ctx, w.editor, w.space, usecase.ExpenseInput{Amount: int64(100 + i), Note: "Secret note", FundingSource: "PERSONAL", Date: "2026-12-13"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.svc.RecordTopUp(ctx, w.owner, w.space, usecase.TopUpInput{MemberID: w.editor, Amount: 500}); err != nil {
		t.Fatal(err)
	}
	var all []usecase.ActivityItem
	cursor := ""
	for page := 0; page < 10; page++ {
		res, err := w.svc.Activity(ctx, w.view, w.space, 3, cursor) // a Reader reads
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, res.Items...)
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	if len(all) != 8 {
		t.Fatalf("got %d items, want 8", len(all))
	}
	seen := map[string]bool{}
	for i, it := range all {
		if seen[it.ID] {
			t.Fatalf("row %s repeated", it.ID)
		}
		seen[it.ID] = true
		if i > 0 && all[i-1].ID < it.ID {
			t.Fatalf("not newest first at %d", i)
		}
	}
	if all[0].Action != "topup.create" || all[0].Actor.DisplayName != "Aye" || all[7].Action != "expense.create" || all[7].Actor.DisplayName != "Bo" {
		t.Fatalf("%+v ... %+v", all[0], all[7])
	}
	_, err := w.svc.Activity(ctx, w.outsider, w.space, 10, "")
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeNotFound {
		t.Fatalf("%v", err)
	}
	if _, err := w.svc.Activity(ctx, w.owner, w.space, 10, "MTIzfGFiYw"); !errors.As(err, &de) || de.Code != domain.CodeValidation {
		t.Fatalf("forged cursor: %v", err)
	}
	// Rows older than a year stay out of the reply even before the purge job removes them (clock is 2026-12-14).
	if _, err := w.db.ExecContext(ctx, `INSERT INTO audit_log (space_id, actor_id, action, entity, entity_id, meta, at)
		VALUES ($1::uuid, $2::uuid, 'expense.create', 'expense', NULL, '{}'::jsonb, '2025-12-01T00:00:00Z')`, w.space, w.owner); err != nil {
		t.Fatal(err)
	}
	res, err := w.svc.Activity(ctx, w.owner, w.space, 50, "")
	if err != nil || len(res.Items) != 8 {
		t.Fatalf("old row shown: %d %v", len(res.Items), err)
	}
}

// Security review I2: the per transaction timeouts really fire. A slow statement is cut at 5s (57014) and a
// lock wait is cut at 3s (55P03), both surfacing as unavailable, never as a hang.
func TestIntegration_TimeoutsFire(t *testing.T) {
	w := newWorld(t)
	st := New(w.db)

	start := time.Now()
	err := st.InTx(ctx, func(p port.Tx) error {
		_, err := p.(*tx).t.ExecContext(ctx, `SELECT pg_sleep(8)`)
		return err
	})
	if !pg.IsUnavailable(err) || time.Since(start) > 7*time.Second || time.Since(start) < 4*time.Second {
		t.Fatalf("statement_timeout: err=%v after %v", err, time.Since(start))
	}

	holder, err := w.db.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('space:' || $1::text, 0))`, w.space); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	err = st.InTx(ctx, func(p port.Tx) error { return p.LockSpace(ctx, w.space) })
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeUnavailable || time.Since(start) < 2*time.Second || time.Since(start) > 5*time.Second {
		t.Fatalf("lock_timeout: err=%v after %v", err, time.Since(start))
	}
}
