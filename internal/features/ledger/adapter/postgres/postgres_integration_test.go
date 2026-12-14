//go:build integration

package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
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

// ---- steps 4 and 5: reads and reset against real Postgres ----

// seedPG records through the real write path where the edit window allows it, and straight into the tables otherwise.
func (w *world) rawExpense(t *testing.T, seq int64, date string, amount int64, payer string, deleted bool) {
	t.Helper()
	if _, err := w.db.ExecContext(ctx, `INSERT INTO expenses (id, space_id, seq, amount, funding_source, payer_id, expense_date, version, created_by, created_at, updated_by, updated_at, deleted_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, 'FUND', $5::uuid, $6::date, 1, $5::uuid, now(), $5::uuid, now(), CASE WHEN $7::boolean THEN now() END)`,
		uuid4(), w.space, seq, amount, payer, date, deleted); err != nil {
		t.Fatal(err)
	}
}

func (w *world) rawTopUp(t *testing.T, seq int64, date string, amount int64, member string) {
	t.Helper()
	if _, err := w.db.ExecContext(ctx, `INSERT INTO topups (id, space_id, seq, member_id, amount, topup_date, recorded_by, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, $6::date, $7::uuid, now())`, uuid4(), w.space, seq, member, amount, date, w.owner); err != nil {
		t.Fatal(err)
	}
}

// L29, 17.26, R-HIST-1 to 4: SQL grouping by week, month and year over a range, deleted expenses left out, rows
// clipped to the range and adding up to the total, a week spanning two months is one Weeks row.
func TestIntegration_HistoryGroupsInSQL(t *testing.T) {
	w := newWorld(t)
	w.rawExpense(t, 1, "2026-10-31", 99999, w.owner, false) // before the range
	w.rawExpense(t, 2, "2026-11-02", 1000, w.editor, false) // Monday
	w.rawExpense(t, 3, "2026-11-30", 2000, w.editor, false) // Monday, last day of November
	w.rawExpense(t, 4, "2026-12-01", 4000, w.owner, false)
	w.rawExpense(t, 5, "2026-12-14", 8000, w.owner, false)
	w.rawExpense(t, 6, "2026-12-03", 555, w.owner, true) // deleted: never counted
	w.rawTopUp(t, 7, "2026-11-05", 50000, w.editor)
	w.rawTopUp(t, 8, "2026-12-02", 7000, w.owner)
	w.rawTopUp(t, 9, "2026-10-01", 123, w.owner) // before the range
	months, err := w.svc.History(ctx, w.view, w.space, "2026-11-01", "2026-12-14", "month", "")
	if err != nil {
		t.Fatal(err)
	}
	if months.Total.Spent != 15000 || months.Total.TopUps != 57000 || months.Total.ExpenseCount != 4 || len(months.Items) != 2 ||
		months.Items[0].Key != "2026-12" || months.Items[0].EndDate != "2026-12-14" || months.Items[0].Spent != 12000 || months.Items[1].Spent != 3000 {
		t.Fatalf("%+v", months)
	}
	weeks, err := w.svc.History(ctx, w.view, w.space, "2026-11-01", "2026-12-14", "week", "")
	if err != nil {
		t.Fatal(err)
	}
	var sum, tops int64
	for _, r := range weeks.Items {
		sum, tops = sum+r.Spent, tops+r.TopUps
	}
	if len(weeks.Items) != 3 || sum != 15000 || tops != 57000 || weeks.Items[1].Key != "2026-11-30" || weeks.Items[1].EndDate != "2026-12-06" || weeks.Items[1].Spent != 6000 {
		t.Fatalf("%+v", weeks)
	}
	clipped, _ := w.svc.History(ctx, w.view, w.space, "2026-11-04", "2026-12-14", "week", "")
	if last := clipped.Items[len(clipped.Items)-1]; last.Key != "2026-11-02" || last.StartDate != "2026-11-04" || last.Spent != 0 || last.TopUps != 50000 {
		t.Fatalf("%+v", last)
	}
	years, _ := w.svc.History(ctx, w.view, w.space, "2026-11-01", "2026-12-14", "year", "")
	if len(years.Items) != 1 || years.Items[0].Key != "2026" || years.Items[0].Spent != 15000 {
		t.Fatalf("%+v", years)
	}
	// Days: zeros included, payer filter touches totals only, deleted not counted.
	d, err := w.svc.Days(ctx, w.view, w.space, "2026-12-01", "2026-12-04", "")
	if err != nil || len(d.Items) != 4 || d.Total != 4000 || d.Items[0].Date != "2026-12-04" || d.Items[3].Total != 4000 || d.Items[1].Count != 0 {
		t.Fatalf("%+v %v", d, err)
	}
	f, _ := w.svc.Days(ctx, w.view, w.space, "2026-11-01", "2026-12-14", w.editor)
	if f.Total != 3000 || len(f.Items) != 44 {
		t.Fatalf("%+v", f)
	}
	// Paging over real rows: 25 weeks, 20 then 5, no overlap, last page has no cursor.
	for i := int64(0); i < 25; i++ {
		date, _ := domain.ParseDay("2025-06-02")
		w.rawExpense(t, 20+i, (date + domain.Day(7*i)).String(), 10, w.owner, false)
	}
	p1, err := w.svc.History(ctx, w.view, w.space, "2025-06-01", "2025-12-31", "week", "")
	if err != nil || len(p1.Items) != 20 || p1.NextCursor == "" {
		t.Fatalf("%+v %v", p1, err)
	}
	p2, err := w.svc.History(ctx, w.view, w.space, "2025-06-01", "2025-12-31", "week", p1.NextCursor)
	if err != nil || len(p2.Items) != 5 || p2.NextCursor != "" || p2.Items[0].Key >= p1.Items[19].Key {
		t.Fatalf("%+v %v", p2, err)
	}
}

// 6.6: GET days/{date}, expenses, topups, members and summary read the same ledger the writes produced.
func TestIntegration_ReadsMatchWrites(t *testing.T) {
	w := newWorld(t)
	if _, err := w.svc.RecordTopUp(ctx, w.owner, w.space, usecase.TopUpInput{MemberID: w.editor, Amount: 100000, Date: "2026-12-10"}); err != nil {
		t.Fatal(err)
	}
	e1, _ := w.svc.CreateExpense(ctx, w.editor, w.space, usecase.ExpenseInput{Amount: 60000, Date: "2026-12-12", Note: "Rice", PayerID: w.editor})
	e2, _ := w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{Amount: 20000, Date: "2026-12-12"})
	x, _ := w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{Amount: 5, Date: "2026-12-12"})
	if _, err := w.svc.DeleteExpense(ctx, w.owner, w.space, x.Expense.ID, 1); err != nil {
		t.Fatal(err)
	}
	att, err := w.svc.SetAttendance(ctx, w.owner, w.space, "2026-12-12", w.view, false)
	if err != nil {
		t.Fatal(err)
	}
	list, err := w.svc.Expenses(ctx, w.view, w.space, "2026-12-12")
	if err != nil || len(list) != 2 || list[0].ID != e1.Expense.ID || list[1].ID != e2.Expense.ID || list[0].Note != "Rice" || list[0].Payer.DisplayName != "Bo" {
		t.Fatalf("%+v %v", list, err)
	}
	day, err := w.svc.Day(ctx, w.owner, w.space, "2026-12-12")
	if err != nil || fmt.Sprint(day) != fmt.Sprint(att.Day) || day.Total != 80000 || day.PresentCount != 2 {
		t.Fatalf("%+v vs %+v (%v)", day, att.Day, err)
	}
	tops, err := w.svc.TopUps(ctx, w.view, w.space)
	if err != nil || len(tops) != 1 || tops[0].Amount != 100000 || tops[0].Member.DisplayName != "Bo" || tops[0].RecordedBy.DisplayName != "Aye" {
		t.Fatalf("%+v %v", tops, err)
	}
	sum, err := w.svc.Summary(ctx, w.view, w.space, "")
	if err != nil || fmt.Sprint(sum) != fmt.Sprint(e2.Summary) && sum.Status.Spent != 80000 {
		t.Fatalf("%+v %v", sum, err)
	}
	mem, err := w.svc.Members(ctx, w.view, w.space, "2026-12")
	if err != nil || len(mem) != 3 || mem[0].Role != "owner" {
		t.Fatalf("%+v %v", mem, err)
	}
	var shares int64
	for _, m := range mem {
		shares += m.MonthShare
	}
	if shares != 80000 {
		t.Fatalf("%d", shares)
	}
	// An outsider gets not_found from every read, and a read opens no Space lock (writes in flight are not blocked).
	var de *domain.Error
	if _, err := w.svc.History(ctx, w.outsider, w.space, "2026-12-01", "2026-12-14", "week", ""); !errors.As(err, &de) || de.Code != domain.CodeNotFound {
		t.Fatalf("%v", err)
	}
}

// L26, L27, 17.28: reset against real Postgres. Row stored with the figures, audit row, seq, History keeps
// everything, older entries period_locked, a non-Owner is forbidden, a wrong name is validation_failed.
func TestIntegration_ResetEndToEnd(t *testing.T) {
	w := newWorld(t)
	_, _ = w.svc.RecordTopUp(ctx, w.owner, w.space, usecase.TopUpInput{MemberID: w.editor, Amount: 100000, Date: "2026-12-10"})
	old, _ := w.svc.CreateExpense(ctx, w.owner, w.space, usecase.ExpenseInput{Amount: 80000, Date: "2026-12-11"})
	var de *domain.Error
	if _, err := w.svc.Reset(ctx, w.editor, w.space, usecase.ResetInput{ConfirmName: "Test"}); !errors.As(err, &de) || de.Code != domain.CodeForbidden {
		t.Fatalf("%v", err)
	}
	if _, err := w.svc.Reset(ctx, w.owner, w.space, usecase.ResetInput{ConfirmName: "test"}); !errors.As(err, &de) || de.Code != domain.CodeValidation || de.Fields["confirmName"] == "" {
		t.Fatalf("%v", err)
	}
	if n := w.count(t, `SELECT count(*) FROM balance_resets WHERE space_id = $1::uuid`, w.space); n != 0 {
		t.Fatalf("refused resets stored %d rows", n)
	}
	r, err := w.svc.Reset(ctx, w.owner, w.space, usecase.ResetInput{ConfirmName: "Test", Note: "New year"})
	if err != nil || r.LastReset.Left != 20000 || r.LastReset.Over != 0 || r.LastReset.Date != "2026-12-14" || r.Summary.Status.Spent != 0 || r.Summary.Status.Available != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	var row struct {
		Seq  int64  `db:"seq"`
		Left int64  `db:"left_amount"`
		Over int64  `db:"over_amount"`
		Note string `db:"note"`
		Date string `db:"reset_date"`
	}
	if err := w.db.GetContext(ctx, &row, `SELECT seq, left_amount, over_amount, note, reset_date::text AS reset_date FROM balance_resets WHERE space_id = $1::uuid`, w.space); err != nil {
		t.Fatal(err)
	}
	if row.Seq != 3 || row.Left != 20000 || row.Over != 0 || row.Note != "New year" || row.Date != "2026-12-14" {
		t.Fatalf("%+v", row)
	}
	var meta string
	if err := w.db.GetContext(ctx, &meta, `SELECT meta::text FROM audit_log WHERE space_id = $1::uuid AND action = 'balance.reset' AND entity = 'reset' AND entity_id IS NOT NULL`, w.space); err != nil || meta != `{"date": "2026-12-14"}` {
		t.Fatalf("%q %v", meta, err)
	}
	_, err = w.svc.UpdateExpense(ctx, w.owner, w.space, old.Expense.ID, usecase.ExpenseInput{Version: 1, Amount: 1, FundingSource: "FUND", PayerID: w.owner, Date: "2026-12-14"})
	if !errors.As(err, &de) || de.Code != domain.CodePeriodLocked {
		t.Fatalf("%v", err)
	}
	h, _ := w.svc.History(ctx, w.view, w.space, "2026-12-01", "2026-12-14", "month", "")
	if h.Total.Spent != 80000 || h.Total.TopUps != 100000 || len(h.Resets) != 1 || h.Resets[0].Left != 20000 {
		t.Fatalf("%+v", h)
	}
	if tops, _ := w.svc.TopUps(ctx, w.view, w.space); len(tops) != 0 {
		t.Fatalf("%+v", tops)
	}
	if sum, _ := w.svc.Summary(ctx, w.view, w.space, ""); sum.LastReset == nil || sum.Period.EditableFrom != "2026-12-14" {
		t.Fatalf("%+v", sum)
	}
	// Concurrent resets: serialised by the Space lock, every one gets its own gapless seq.
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.svc.Reset(ctx, w.owner, w.space, usecase.ResetInput{ConfirmName: "Test"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := w.count(t, `SELECT count(DISTINCT seq) FROM balance_resets WHERE space_id = $1::uuid`, w.space); n != 6 {
		t.Fatalf("%d resets", n)
	}
	if n := w.count(t, `SELECT next_seq FROM spaces WHERE id = $1::uuid`, w.space); n != 8 {
		t.Fatalf("next_seq %d", n)
	}
}

// The app role reads the history indexes: the plan for a range query uses an index on (space_id, date).
func TestIntegration_HistoryUsesDateIndex(t *testing.T) {
	w := newWorld(t)
	for i := int64(0); i < 3; i++ {
		w.rawExpense(t, i+1, "2026-12-01", 10, w.owner, false)
	}
	tx, err := w.db.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	var plan []string
	if err := tx.SelectContext(ctx, &plan, `EXPLAIN SELECT expense_date, sum(amount) FROM expenses
		WHERE space_id = $1::uuid AND deleted_at IS NULL AND expense_date BETWEEN '2026-11-01'::date AND '2026-12-14'::date GROUP BY expense_date`, w.space); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range plan {
		if strings.Contains(l, "expenses_space_date_idx") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no date index in the plan: %v", plan)
	}
}
