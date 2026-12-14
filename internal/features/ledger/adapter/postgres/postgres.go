// Package postgres implements the ledger Store with sqlx and positional parameters only.
// Ids reaching SQL are validated UUIDs, and client id inserts use ON CONFLICT DO NOTHING so Postgres
// never raises a constraint error whose log line would echo an expense note or a name.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
	pg "github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

type Store struct{ db *sqlx.DB }

func New(db *sqlx.DB) *Store { return &Store{db: db} }

var (
	_ port.Store = (*Store)(nil)
	_ port.Tx    = (*tx)(nil)
)

// wrap keeps error text free of values. Unavailable errors become domain.Unavailable.
func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	if pg.IsUnavailable(err) || pg.IsCanceled(err) {
		return domain.Unavailable(fmt.Errorf("postgres %s: %w", op, err))
	}
	return fmt.Errorf("postgres %s: %w", op, err)
}

func (s *Store) InTx(ctx context.Context, fn func(port.Tx) error) error {
	t, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return wrap("begin", err)
	}
	defer func() { _ = t.Rollback() }()
	// A member who floods one Space must not hold pool connections for ever: bound the lock wait and each statement.
	if _, err := t.ExecContext(ctx, `SET LOCAL lock_timeout = '3s'; SET LOCAL statement_timeout = '5s'`); err != nil {
		return wrap("set timeouts", err)
	}
	if err := fn(&tx{t}); err != nil {
		return err
	}
	return wrap("commit", t.Commit())
}

type tx struct{ t *sqlx.Tx }

// TxOf wraps a transaction somebody else opened, so a read on it uses that one connection and takes no other
// from the pool. Wiring adapters use it to read the ledger inside a write that already holds the Space lock.
func TxOf(t *sqlx.Tx) port.Tx { return &tx{t} }

// LockSpace uses the same advisory key as the Spaces membership code, so a join, a leave or a role
// change cannot interleave with a ledger write of the same Space.
func (x *tx) LockSpace(ctx context.Context, spaceID string) error {
	_, err := x.t.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('space:' || $1::text, 0))`, spaceID)
	return wrap("lock space", err)
}

func (x *tx) Access(ctx context.Context, spaceID, userID string) (port.Access, bool, error) {
	return access(ctx, x.t, spaceID, userID)
}

// Access is the lock free read the use case does before it opens a transaction.
func (s *Store) Access(ctx context.Context, spaceID, userID string) (port.Access, bool, error) {
	return access(ctx, s.db, spaceID, userID)
}

func access(ctx context.Context, q sqlx.QueryerContext, spaceID, userID string) (port.Access, bool, error) {
	var r struct {
		ID       string `db:"id"`
		Name     string `db:"name"`
		Timezone string `db:"timezone"`
		Currency string `db:"currency"`
		Role     string `db:"role"`
	}
	err := sqlx.GetContext(ctx, q, &r, `SELECT s.id::text AS id, s.name, s.timezone, s.currency, m.role
		FROM spaces s JOIN memberships m ON m.space_id = s.id AND m.user_id = $2::uuid AND m.status = 'active'
		WHERE s.id = $1::uuid AND s.status = 'active'`, spaceID, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return port.Access{}, false, nil
	}
	if err != nil {
		return port.Access{}, false, wrap("access", err)
	}
	return port.Access{SpaceID: r.ID, Name: r.Name, Timezone: r.Timezone, Currency: r.Currency, Role: domain.Role(r.Role)}, true, nil
}

type memberDB struct {
	UserID      string       `db:"user_id"`
	DisplayName string       `db:"display_name"`
	Role        string       `db:"role"`
	Status      string       `db:"status"`
	JoinedAt    time.Time    `db:"joined_at"`
	LeftAt      sql.NullTime `db:"left_at"`
}

const memberCols = `m.user_id::text AS user_id, u.display_name, m.role, m.status, m.joined_at, m.left_at`

// foldMembers merges the membership rows of one person (a rejoin is a new row) into one MemberRow.
func foldMembers(rows []memberDB) []port.MemberRow {
	var out []port.MemberRow
	idx := map[string]int{}
	for _, r := range rows {
		i, ok := idx[r.UserID]
		if !ok {
			i = len(out)
			idx[r.UserID] = i
			out = append(out, port.MemberRow{ID: r.UserID, DisplayName: r.DisplayName})
		}
		st := port.Stay{From: r.JoinedAt.UTC()}
		if r.LeftAt.Valid {
			t := r.LeftAt.Time.UTC()
			st.To = &t
		}
		out[i].Stays = append(out[i].Stays, st)
		if r.Status == "active" {
			out[i].Active, out[i].Role = true, domain.Role(r.Role)
		}
	}
	return out
}

func (x *tx) Member(ctx context.Context, spaceID, userID string) (port.MemberRow, bool, error) {
	var rows []memberDB
	err := x.t.SelectContext(ctx, &rows, `SELECT `+memberCols+` FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.space_id = $1::uuid AND m.user_id = $2::uuid ORDER BY m.joined_at`, spaceID, userID)
	if err != nil {
		return port.MemberRow{}, false, wrap("member", err)
	}
	if len(rows) == 0 {
		return port.MemberRow{}, false, nil
	}
	return foldMembers(rows)[0], true, nil
}

type resetDB struct {
	Seq   int64     `db:"seq"`
	Date  string    `db:"reset_date"`
	Left  int64     `db:"left_amount"`
	Over  int64     `db:"over_amount"`
	Note  string    `db:"note"`
	Taken time.Time `db:"created_at"`
}

func (x *tx) LastReset(ctx context.Context, spaceID string) (*port.ResetRow, error) {
	var r resetDB
	err := x.t.GetContext(ctx, &r, `SELECT seq, reset_date::text AS reset_date, left_amount, over_amount, COALESCE(note, '') AS note, created_at
		FROM balance_resets WHERE space_id = $1::uuid ORDER BY seq DESC LIMIT 1`, spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrap("last reset", err)
	}
	day, perr := domain.ParseDay(r.Date)
	if perr != nil {
		return nil, wrap("last reset date", perr)
	}
	return &port.ResetRow{Seq: r.Seq, Date: day, Left: r.Left, Over: r.Over, Note: r.Note, Taken: r.Taken.UTC()}, nil
}

// InsertReset stores the reset with ON CONFLICT DO NOTHING (the seq is unique per Space), so Postgres never
// raises a constraint error whose log line would echo the note.
func (x *tx) InsertReset(ctx context.Context, spaceID string, r port.ResetRow, by string) (string, bool, error) {
	var id string
	err := x.t.GetContext(ctx, &id, `INSERT INTO balance_resets (space_id, seq, reset_date, left_amount, over_amount, note, created_by, created_at)
		VALUES ($1::uuid, $2, $3::date, $4, $5, NULLIF($6, ''), $7::uuid, $8)
		ON CONFLICT (space_id, seq) DO NOTHING RETURNING id::text`,
		spaceID, r.Seq, r.Date.String(), r.Left, r.Over, r.Note, by, r.Taken)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, wrap("insert reset", err)
	}
	return id, true, nil
}

func (x *tx) NextSeq(ctx context.Context, spaceID string) (int64, error) {
	var n int64
	err := x.t.GetContext(ctx, &n, `UPDATE spaces SET next_seq = next_seq + 1 WHERE id = $1::uuid RETURNING next_seq`, spaceID)
	return n, wrap("next seq", err)
}

// ---- expenses ----

type expenseDB struct {
	ID        string       `db:"id"`
	SpaceID   string       `db:"space_id"`
	Seq       int64        `db:"seq"`
	Amount    int64        `db:"amount"`
	Funding   string       `db:"funding_source"`
	PayerID   string       `db:"payer_id"`
	Date      string       `db:"expense_date"`
	Note      string       `db:"note"`
	Version   int          `db:"version"`
	DeletedAt sql.NullTime `db:"deleted_at"`
	CreatedBy string       `db:"created_by"`
	UpdatedBy string       `db:"updated_by"`
	CreatedAt time.Time    `db:"created_at"`
	UpdatedAt time.Time    `db:"updated_at"`
}

const expenseCols = `id::text AS id, space_id::text AS space_id, seq, amount, funding_source, payer_id::text AS payer_id,
	expense_date::text AS expense_date, COALESCE(note, '') AS note, version, deleted_at,
	created_by::text AS created_by, updated_by::text AS updated_by, created_at, updated_at`

func (r expenseDB) row() (port.ExpenseRow, error) {
	day, err := domain.ParseDay(r.Date)
	if err != nil {
		return port.ExpenseRow{}, err
	}
	return port.ExpenseRow{ID: r.ID, SpaceID: r.SpaceID, Seq: r.Seq, Amount: r.Amount, Funding: domain.Funding(r.Funding),
		PayerID: r.PayerID, Date: day, Note: r.Note, Version: r.Version, Deleted: r.DeletedAt.Valid,
		CreatedBy: r.CreatedBy, UpdatedBy: r.UpdatedBy, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC()}, nil
}

func (x *tx) ExpenseByID(ctx context.Context, spaceID, id string) (port.ExpenseRow, bool, error) {
	var r expenseDB
	err := x.t.GetContext(ctx, &r, `SELECT `+expenseCols+` FROM expenses WHERE space_id = $1::uuid AND id = $2::uuid`, spaceID, id)
	if errors.Is(err, sql.ErrNoRows) {
		return port.ExpenseRow{}, false, nil
	}
	if err != nil {
		return port.ExpenseRow{}, false, wrap("expense by id", err)
	}
	row, perr := r.row()
	return row, true, wrap("expense row", perr)
}

func (x *tx) InsertExpense(ctx context.Context, e port.ExpenseRow) (bool, error) {
	res, err := x.t.ExecContext(ctx, `INSERT INTO expenses
		(id, space_id, seq, amount, funding_source, payer_id, expense_date, note, version, created_by, created_at, updated_by, updated_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6::uuid, $7::date, NULLIF($8, ''), $9, $10::uuid, $11, $10::uuid, $11)
		ON CONFLICT (space_id, id) DO NOTHING`,
		e.ID, e.SpaceID, e.Seq, e.Amount, string(e.Funding), e.PayerID, e.Date.String(), e.Note, e.Version, e.CreatedBy, e.CreatedAt)
	if err != nil {
		return false, wrap("insert expense", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (x *tx) UpdateExpense(ctx context.Context, e port.ExpenseRow) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE expenses SET amount = $3, funding_source = $4, payer_id = $5::uuid, expense_date = $6::date,
		note = NULLIF($7, ''), version = $8::int, updated_by = $9::uuid, updated_at = $10
		WHERE id = $1::uuid AND space_id = $2::uuid AND version = $8::int - 1 AND deleted_at IS NULL`,
		e.ID, e.SpaceID, e.Amount, string(e.Funding), e.PayerID, e.Date.String(), e.Note, e.Version, e.UpdatedBy, e.UpdatedAt)
	if err != nil {
		return false, wrap("update expense", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (x *tx) SetExpenseDeleted(ctx context.Context, id, spaceID string, expectedVersion int, deleted bool, by string, at time.Time) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE expenses SET deleted_at = CASE WHEN $4::boolean THEN $6::timestamptz ELSE NULL END,
		version = version + 1, updated_by = $5::uuid, updated_at = $6::timestamptz
		WHERE id = $1::uuid AND space_id = $2::uuid AND version = $3::int`, id, spaceID, expectedVersion, deleted, by, at)
	if err != nil {
		return false, wrap("set expense deleted", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ---- top-ups and attendance ----

type topUpDB struct {
	ID         string    `db:"id"`
	SpaceID    string    `db:"space_id"`
	Seq        int64     `db:"seq"`
	MemberID   string    `db:"member_id"`
	Amount     int64     `db:"amount"`
	Date       string    `db:"topup_date"`
	RecordedBy string    `db:"recorded_by"`
	CreatedAt  time.Time `db:"created_at"`
}

const topUpCols = `id::text AS id, space_id::text AS space_id, seq, member_id::text AS member_id, amount, topup_date::text AS topup_date,
	recorded_by::text AS recorded_by, created_at`

func (r topUpDB) row() (port.TopUpRow, error) {
	day, err := domain.ParseDay(r.Date)
	if err != nil {
		return port.TopUpRow{}, err
	}
	return port.TopUpRow{ID: r.ID, SpaceID: r.SpaceID, Seq: r.Seq, MemberID: r.MemberID, Amount: r.Amount, Date: day,
		RecordedBy: r.RecordedBy, CreatedAt: r.CreatedAt.UTC()}, nil
}

func (x *tx) TopUpByID(ctx context.Context, spaceID, id string) (port.TopUpRow, bool, error) {
	var r topUpDB
	err := x.t.GetContext(ctx, &r, `SELECT `+topUpCols+` FROM topups WHERE space_id = $1::uuid AND id = $2::uuid`, spaceID, id)
	if errors.Is(err, sql.ErrNoRows) {
		return port.TopUpRow{}, false, nil
	}
	if err != nil {
		return port.TopUpRow{}, false, wrap("topup by id", err)
	}
	row, perr := r.row()
	return row, true, wrap("topup row", perr)
}

func (x *tx) InsertTopUp(ctx context.Context, t port.TopUpRow) (bool, error) {
	res, err := x.t.ExecContext(ctx, `INSERT INTO topups (id, space_id, seq, member_id, amount, topup_date, recorded_by, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, $6::date, $7::uuid, $8) ON CONFLICT (space_id, id) DO NOTHING`,
		t.ID, t.SpaceID, t.Seq, t.MemberID, t.Amount, t.Date.String(), t.RecordedBy, t.CreatedAt)
	if err != nil {
		return false, wrap("insert topup", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (x *tx) UpsertAttendance(ctx context.Context, spaceID, userID string, day domain.Day, present bool, by string, at time.Time) error {
	_, err := x.t.ExecContext(ctx, `INSERT INTO attendance (space_id, user_id, day, present, updated_by, updated_at)
		VALUES ($1::uuid, $2::uuid, $3::date, $4, $5::uuid, $6)
		ON CONFLICT (space_id, day, user_id) DO UPDATE SET present = EXCLUDED.present, updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`,
		spaceID, userID, day.String(), present, by, at)
	return wrap("upsert attendance", err)
}

// ---- snapshot and audit ----

// Snapshot loads what the engine needs: everything recorded after the last reset plus everything dated in
// or after the requested month (a reset does not hide older rows from the month figures). Reads in the
// write transaction, under the Space lock, so the snapshot is consistent with the write just made.
func (x *tx) Snapshot(ctx context.Context, spaceID string, month domain.Month) (port.Snapshot, error) {
	var snap port.Snapshot
	reset, err := x.LastReset(ctx, spaceID)
	if err != nil {
		return snap, err
	}
	snap.Reset = reset
	var cut int64
	if reset != nil {
		cut = reset.Seq
	}
	first := month.First().String()

	var members []memberDB
	if err := x.t.SelectContext(ctx, &members, `SELECT `+memberCols+` FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.space_id = $1::uuid ORDER BY m.user_id, m.joined_at`, spaceID); err != nil {
		return snap, wrap("snapshot members", err)
	}
	snap.Members = foldMembers(members)

	var exps []expenseDB
	if err := x.t.SelectContext(ctx, &exps, `SELECT `+expenseCols+` FROM expenses
		WHERE space_id = $1::uuid AND (seq > $2 OR expense_date >= $3::date) ORDER BY seq`, spaceID, cut, first); err != nil {
		return snap, wrap("snapshot expenses", err)
	}
	minDay := month.First()
	for _, r := range exps {
		row, perr := r.row()
		if perr != nil {
			return snap, wrap("snapshot expense", perr)
		}
		snap.Expenses = append(snap.Expenses, row)
		minDay = min(minDay, row.Date.Month().First())
	}
	var tops []topUpDB
	if err := x.t.SelectContext(ctx, &tops, `SELECT `+topUpCols+` FROM topups
		WHERE space_id = $1::uuid AND (seq > $2 OR topup_date >= $3::date) ORDER BY seq`, spaceID, cut, first); err != nil {
		return snap, wrap("snapshot topups", err)
	}
	for _, r := range tops {
		row, perr := r.row()
		if perr != nil {
			return snap, wrap("snapshot topup", perr)
		}
		snap.TopUps = append(snap.TopUps, row)
	}
	var marks []struct {
		UserID  string `db:"user_id"`
		Day     string `db:"day"`
		Present bool   `db:"present"`
	}
	if err := x.t.SelectContext(ctx, &marks, `SELECT user_id::text AS user_id, day::text AS day, present FROM attendance
		WHERE space_id = $1::uuid AND day >= $2::date`, spaceID, minDay.String()); err != nil {
		return snap, wrap("snapshot marks", err)
	}
	for _, m := range marks {
		day, perr := domain.ParseDay(m.Day)
		if perr != nil {
			return snap, wrap("snapshot mark", perr)
		}
		snap.Marks = append(snap.Marks, domain.Mark{MemberID: m.UserID, Day: day, Present: m.Present})
	}
	return snap, nil
}

func (x *tx) InsertAudit(ctx context.Context, a port.AuditEntry) error {
	meta, err := json.Marshal(a.Meta)
	if err != nil {
		return wrap("audit meta", err)
	}
	if a.Meta == nil {
		meta = []byte("{}")
	}
	_, err = x.t.ExecContext(ctx, `INSERT INTO audit_log (space_id, actor_id, action, entity, entity_id, meta, at)
		VALUES ($1::uuid, $2::uuid, $3, $4, NULLIF($5, '')::uuid, $6::jsonb, $7)`,
		a.SpaceID, a.ActorID, a.Action, a.Entity, a.EntityID, string(meta), a.At)
	return wrap("insert audit", err)
}

// ActivityPage reads the Space activity log. It is a plain read: no transaction, no Space lock.
// Membership is checked first (one extra round trip), so a non-member sees no rows and found is false.
func (s *Store) ActivityPage(ctx context.Context, spaceID, userID string, q port.ActivityQuery) ([]port.ActivityRow, bool, error) {
	var member bool
	if err := s.db.GetContext(ctx, &member, `SELECT EXISTS (
		SELECT 1 FROM spaces sp JOIN memberships m ON m.space_id = sp.id AND m.user_id = $2::uuid AND m.status = 'active'
		WHERE sp.id = $1::uuid AND sp.status = 'active')`, spaceID, userID); err != nil {
		return nil, false, wrap("activity access", err)
	}
	if !member {
		return nil, false, nil
	}
	beforeID := q.BeforeID
	if beforeID != "" {
		if _, ok := domain.ParseUUID(beforeID); !ok {
			return nil, true, domain.Validation(map[string]string{"cursor": "invalid"})
		}
	}
	var rows []struct {
		ID        string    `db:"id"`
		ActorID   string    `db:"actor_id"`
		ActorName string    `db:"display_name"`
		Action    string    `db:"action"`
		At        time.Time `db:"at"`
	}
	// The cursor is a plain keyset: strictly before (at, id). The CASE keeps one statement for both first and later pages.
	err := s.db.SelectContext(ctx, &rows, `SELECT a.id::text AS id, a.actor_id::text AS actor_id, u.display_name, a.action, a.at
		FROM audit_log a JOIN users u ON u.id = a.actor_id
		WHERE a.space_id = $1::uuid AND a.at >= $2
		  AND ($3::text = '' OR (a.at, a.id) < ($4::timestamptz, NULLIF($3::text, '')::uuid))
		ORDER BY a.at DESC, a.id DESC LIMIT $5`, spaceID, q.Since, beforeID, q.BeforeAt, q.Limit)
	if err != nil {
		return nil, true, wrap("activity page", err)
	}
	out := make([]port.ActivityRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, port.ActivityRow{ID: r.ID, ActorID: r.ActorID, ActorName: r.ActorName, Action: r.Action, At: r.At.UTC()})
	}
	return out, true, nil
}
