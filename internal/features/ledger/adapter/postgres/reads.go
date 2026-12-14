package postgres

import (
	"context"
	"database/sql"

	"github.com/jmoiron/sqlx"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
)

var _ port.ReadTx = (*readTx)(nil)

// Read opens one read only REPEATABLE READ transaction, so every query of a request sees the same data, and takes
// no Space lock. The caller is proven an active member of an active Space first. Statements are bounded to 5 s.
func (s *Store) Read(ctx context.Context, spaceID, userID string, fn func(port.Access, port.ReadTx) error) (bool, error) {
	t, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return false, wrap("begin read", err)
	}
	defer func() { _ = t.Rollback() }()
	if _, err := t.ExecContext(ctx, `SET LOCAL statement_timeout = '5s'`); err != nil {
		return false, wrap("set read timeout", err)
	}
	acc, found, err := access(ctx, t, spaceID, userID)
	if err != nil || !found {
		return false, err
	}
	if err := fn(acc, &readTx{tx{t}}); err != nil {
		return true, err
	}
	return true, nil
}

// readTx is the read side of a transaction. It reuses Snapshot from tx (same queries as the write path).
type readTx struct{ tx }

func (r *readTx) Members(ctx context.Context, spaceID string) ([]port.MemberRow, error) {
	var rows []memberDB
	if err := r.t.SelectContext(ctx, &rows, `SELECT `+memberCols+` FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.space_id = $1::uuid ORDER BY m.user_id, m.joined_at`, spaceID); err != nil {
		return nil, wrap("members", err)
	}
	return foldMembers(rows), nil
}

func (r *readTx) DaySnapshot(ctx context.Context, spaceID string, day domain.Day) (port.Snapshot, error) {
	var snap port.Snapshot
	members, err := r.Members(ctx, spaceID)
	if err != nil {
		return snap, err
	}
	snap.Members = members
	snap.Expenses, err = r.ExpensesOn(ctx, spaceID, day, 1<<20)
	if err != nil {
		return snap, err
	}
	var marks []struct {
		UserID  string `db:"user_id"`
		Present bool   `db:"present"`
	}
	if err := r.t.SelectContext(ctx, &marks, `SELECT user_id::text AS user_id, present FROM attendance
		WHERE space_id = $1::uuid AND day = $2::date`, spaceID, day.String()); err != nil {
		return snap, wrap("day marks", err)
	}
	for _, m := range marks {
		snap.Marks = append(snap.Marks, domain.Mark{MemberID: m.UserID, Day: day, Present: m.Present})
	}
	return snap, nil
}

func (r *readTx) ExpensesOn(ctx context.Context, spaceID string, day domain.Day, limit int) ([]port.ExpenseRow, error) {
	var rows []expenseDB
	if err := r.t.SelectContext(ctx, &rows, `SELECT `+expenseCols+` FROM expenses
		WHERE space_id = $1::uuid AND expense_date = $2::date AND deleted_at IS NULL ORDER BY seq LIMIT $3`,
		spaceID, day.String(), limit); err != nil {
		return nil, wrap("expenses on day", err)
	}
	out := make([]port.ExpenseRow, 0, len(rows))
	for _, x := range rows {
		row, err := x.row()
		if err != nil {
			return nil, wrap("expense row", err)
		}
		out = append(out, row)
	}
	return out, nil
}

func (r *readTx) TopUpsSinceReset(ctx context.Context, spaceID string, limit int) ([]port.TopUpRow, error) {
	var rows []topUpDB
	if err := r.t.SelectContext(ctx, &rows, `SELECT `+topUpCols+` FROM topups
		WHERE space_id = $1::uuid AND seq > COALESCE((SELECT max(seq) FROM balance_resets WHERE space_id = $1::uuid), 0)
		ORDER BY seq DESC LIMIT $2`, spaceID, limit); err != nil {
		return nil, wrap("topups since reset", err)
	}
	out := make([]port.TopUpRow, 0, len(rows))
	for _, x := range rows {
		row, err := x.row()
		if err != nil {
			return nil, wrap("topup row", err)
		}
		out = append(out, row)
	}
	return out, nil
}

// DayTotals groups in the database on the (space_id, expense_date) index. The payer filter touches the totals only.
func (r *readTx) DayTotals(ctx context.Context, spaceID string, from, to domain.Day, payerID string) ([]port.DayAgg, error) {
	var rows []struct {
		Day   string `db:"d"`
		Total int64  `db:"total"`
		N     int    `db:"n"`
	}
	if err := r.t.SelectContext(ctx, &rows, `SELECT expense_date::text AS d, sum(amount)::bigint AS total, count(*)::int AS n
		FROM expenses
		WHERE space_id = $1::uuid AND deleted_at IS NULL AND expense_date BETWEEN $2::date AND $3::date
		  AND ($4::text = '' OR payer_id = NULLIF($4::text, '')::uuid)
		GROUP BY expense_date`, spaceID, from.String(), to.String(), payerID); err != nil {
		return nil, wrap("day totals", err)
	}
	out := make([]port.DayAgg, 0, len(rows))
	for _, x := range rows {
		d, err := domain.ParseDay(x.Day)
		if err != nil {
			return nil, wrap("day totals date", err)
		}
		out = append(out, port.DayAgg{Day: d, Total: x.Total, Count: x.N})
	}
	return out, nil
}

func (r *readTx) HistoryTotal(ctx context.Context, spaceID string, from, to domain.Day) (int64, int64, int, error) {
	var t struct {
		Spent  int64 `db:"spent"`
		TopUps int64 `db:"topups"`
		N      int   `db:"n"`
	}
	err := sqlx.GetContext(ctx, r.t, &t, `SELECT
		(SELECT COALESCE(sum(amount), 0)::bigint FROM expenses WHERE space_id = $1::uuid AND deleted_at IS NULL AND expense_date BETWEEN $2::date AND $3::date) AS spent,
		(SELECT count(*)::int FROM expenses WHERE space_id = $1::uuid AND deleted_at IS NULL AND expense_date BETWEEN $2::date AND $3::date) AS n,
		(SELECT COALESCE(sum(amount), 0)::bigint FROM topups WHERE space_id = $1::uuid AND topup_date BETWEEN $2::date AND $3::date) AS topups`,
		spaceID, from.String(), to.String())
	return t.Spent, t.TopUps, t.N, wrap("history total", err)
}

// truncUnit maps a validated Group to the date_trunc unit. Anything else is refused, never passed through.
func truncUnit(g domain.Group) (string, bool) {
	switch g {
	case domain.GroupWeek, domain.GroupMonth, domain.GroupYear:
		return string(g), true // date_trunc('week') starts on Monday
	}
	return "", false
}

// HistoryPage groups expenses and top-ups into buckets in SQL (GROUP BY on the date indexes) and returns one page,
// newest bucket first. A bucket holds only days inside From..To, so clipping the label afterwards keeps rows exact.
func (r *readTx) HistoryPage(ctx context.Context, q port.HistoryQuery) ([]port.HistoryAgg, error) {
	unit, ok := truncUnit(q.Group)
	if !ok {
		return nil, domain.Validation(map[string]string{"group": "invalid"})
	}
	before := domain.Day(0).String()
	if q.HasBefore {
		before = q.Before.String()
	}
	var rows []struct {
		B      string `db:"b"`
		Spent  int64  `db:"spent"`
		TopUps int64  `db:"topups"`
		N      int    `db:"n"`
	}
	err := r.t.SelectContext(ctx, &rows, `WITH e AS (
			SELECT date_trunc($2::text, expense_date::timestamp)::date AS b, sum(amount)::bigint AS spent, count(*)::int AS n
			FROM expenses WHERE space_id = $1::uuid AND deleted_at IS NULL AND expense_date BETWEEN $3::date AND $4::date GROUP BY 1),
		t AS (
			SELECT date_trunc($2::text, topup_date::timestamp)::date AS b, sum(amount)::bigint AS topups
			FROM topups WHERE space_id = $1::uuid AND topup_date BETWEEN $3::date AND $4::date GROUP BY 1)
		SELECT COALESCE(e.b, t.b)::text AS b, COALESCE(e.spent, 0) AS spent, COALESCE(t.topups, 0) AS topups, COALESCE(e.n, 0) AS n
		FROM e FULL JOIN t ON t.b = e.b
		WHERE (NOT $5::boolean OR COALESCE(e.b, t.b) < $6::date)
		ORDER BY 1 DESC LIMIT $7`,
		q.SpaceID, unit, q.From.String(), q.To.String(), q.HasBefore, before, q.Limit)
	if err != nil {
		return nil, wrap("history page", err)
	}
	out := make([]port.HistoryAgg, 0, len(rows))
	for _, x := range rows {
		d, err := domain.ParseDay(x.B)
		if err != nil {
			return nil, wrap("history bucket", err)
		}
		out = append(out, port.HistoryAgg{Start: d, Spent: x.Spent, TopUps: x.TopUps, Expenses: x.N})
	}
	return out, nil
}

func (r *readTx) Resets(ctx context.Context, spaceID string, from, to domain.Day) ([]port.ResetRow, error) {
	var rows []resetDB
	if err := r.t.SelectContext(ctx, &rows, `SELECT seq, reset_date::text AS reset_date, left_amount, over_amount, COALESCE(note, '') AS note, created_at
		FROM balance_resets WHERE space_id = $1::uuid AND reset_date BETWEEN $2::date AND $3::date ORDER BY seq DESC`,
		spaceID, from.String(), to.String()); err != nil {
		return nil, wrap("resets", err)
	}
	out := make([]port.ResetRow, 0, len(rows))
	for _, x := range rows {
		d, err := domain.ParseDay(x.Date)
		if err != nil {
			return nil, wrap("reset date", err)
		}
		out = append(out, port.ResetRow{Seq: x.Seq, Date: d, Left: x.Left, Over: x.Over, Note: x.Note, Taken: x.Taken.UTC()})
	}
	return out, nil
}
