// Package postgres implements the requests Store with sqlx and positional parameters only.
// Ids reaching SQL are validated UUIDs, and inserts use ON CONFLICT DO NOTHING so Postgres never raises a
// constraint error whose log line would echo a row. SQL text built here is constant: user data is always a parameter.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"

	ldomain "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/port"
	pg "github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

// DeleteRules applies the delete rules of BUSINESS_LOGIC 10.2 on the given transaction only.
type DeleteRules func(ctx context.Context, t *sqlx.Tx, spaceID string) ([]string, error)

type Store struct {
	db    *sqlx.DB
	rules DeleteRules
}

// New wires the store. rules may be nil only in tests that never create a delete_space request: then a delete
// request fails closed (an error, never "no reasons").
func New(db *sqlx.DB, rules DeleteRules) *Store { return &Store{db: db, rules: rules} }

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

type queryer interface {
	SelectContext(ctx context.Context, dest any, query string, args ...any) error
	GetContext(ctx context.Context, dest any, query string, args ...any) error
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Store) InTx(ctx context.Context, fn func(port.Tx) error) error {
	t, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return wrap("begin", err)
	}
	defer func() { _ = t.Rollback() }()
	// A member who floods one Space must not hold pool connections for ever: bound the lock wait and each statement.
	if _, err := t.ExecContext(ctx, `SET LOCAL lock_timeout = '3s'; SET LOCAL statement_timeout = '8s'`); err != nil {
		return wrap("set timeouts", err)
	}
	if err := fn(&tx{t: t, rules: s.rules}); err != nil {
		return err
	}
	return wrap("commit", t.Commit())
}

type tx struct {
	t     *sqlx.Tx
	rules DeleteRules
}

func (x *tx) DeleteReasons(ctx context.Context, spaceID string) ([]string, error) {
	if x.rules == nil {
		return nil, errors.New("requests: delete rules are not wired") // fail closed
	}
	return x.rules(ctx, x.t, spaceID)
}

// LockSpace uses the same advisory key as the ledger and the Spaces code, so a vote that completes a request cannot
// interleave with a ledger write or a join of the same Space.
func (x *tx) LockSpace(ctx context.Context, spaceID string) error {
	_, err := x.t.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('space:' || $1::text, 0))`, spaceID)
	return wrap("lock space", err)
}

func access(ctx context.Context, q queryer, spaceID, userID string) (port.Access, bool, error) {
	var r struct {
		ID   string `db:"id"`
		Name string `db:"name"`
		Role string `db:"role"`
	}
	err := q.GetContext(ctx, &r, `SELECT s.id::text AS id, s.name, m.role
		FROM spaces s JOIN memberships m ON m.space_id = s.id AND m.user_id = $2::uuid AND m.status = 'active'
		WHERE s.id = $1::uuid AND s.status = 'active'`, spaceID, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return port.Access{}, false, nil
	}
	if err != nil {
		return port.Access{}, false, wrap("access", err)
	}
	return port.Access{SpaceID: r.ID, SpaceName: r.Name, Role: domain.Role(r.Role)}, true, nil
}

func (s *Store) Access(ctx context.Context, spaceID, userID string) (port.Access, bool, error) {
	return access(ctx, s.db, spaceID, userID)
}

func (x *tx) Access(ctx context.Context, spaceID, userID string) (port.Access, bool, error) {
	return access(ctx, x.t, spaceID, userID)
}

// ---- rows ----

const reqCols = `r.id::text AS id, r.space_id::text AS space_id, r.type, r.status, r.requested_by::text AS requested_by,
	COALESCE(r.target_id::text, '') AS target_id, COALESCE(r.target_expense_id::text, '') AS target_expense_id,
	COALESCE(r.expense_version, 0) AS expense_version, r.created_at, r.expires_at, r.closed_at,
	COALESCE(r.reason, '') AS reason, r.needed_final`

type reqDB struct {
	ID              string        `db:"id"`
	SpaceID         string        `db:"space_id"`
	Type            string        `db:"type"`
	Status          string        `db:"status"`
	RequestedBy     string        `db:"requested_by"`
	TargetID        string        `db:"target_id"`
	TargetExpenseID string        `db:"target_expense_id"`
	ExpenseVersion  int           `db:"expense_version"`
	CreatedAt       time.Time     `db:"created_at"`
	ExpiresAt       time.Time     `db:"expires_at"`
	ClosedAt        sql.NullTime  `db:"closed_at"`
	Reason          string        `db:"reason"`
	NeededFinal     sql.NullInt32 `db:"needed_final"`
}

func (r reqDB) request() domain.Request {
	out := domain.Request{ID: r.ID, SpaceID: r.SpaceID, Type: domain.Type(r.Type), Status: domain.Status(r.Status), RequestedBy: r.RequestedBy,
		TargetID: r.TargetID, TargetExpenseID: r.TargetExpenseID, ExpenseVersion: r.ExpenseVersion,
		CreatedAt: r.CreatedAt.UTC(), ExpiresAt: r.ExpiresAt.UTC(), Reason: r.Reason}
	if r.ClosedAt.Valid {
		t := r.ClosedAt.Time.UTC()
		out.ClosedAt = &t
	}
	if r.NeededFinal.Valid {
		n := int(r.NeededFinal.Int32)
		out.NeededFinal = &n
	}
	return out
}

// MaxListed is the hard cap of one list read. Newest first, so the cap drops the oldest.
const MaxListed = 200

// loadItems reads up to MaxListed requests matching where (a constant fragment over alias r, parameters in args),
// newest first, then only the votes and the active members of exactly those requests, in three queries.
func loadItems(ctx context.Context, q queryer, where string, args ...any) ([]port.Item, error) {
	var rows []reqDB
	if err := q.SelectContext(ctx, &rows, `SELECT `+reqCols+` FROM space_requests r WHERE `+where+
		` ORDER BY r.created_at DESC, r.id DESC LIMIT `+fmt.Sprint(MaxListed), args...); err != nil {
		return nil, wrap("load requests", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(rows))
	spaceSet := map[string]bool{}
	spaces := []string{}
	for _, r := range rows {
		ids = append(ids, r.ID)
		if !spaceSet[r.SpaceID] {
			spaceSet[r.SpaceID] = true
			spaces = append(spaces, r.SpaceID)
		}
	}
	var votes []struct {
		RequestID string `db:"request_id"`
		VoterID   string `db:"voter_id"`
		Vote      string `db:"vote"`
	}
	vq, vargs, err := sqlx.In(`SELECT v.request_id::text AS request_id, v.voter_id::text AS voter_id, v.vote
		FROM request_votes v WHERE v.request_id IN (?)`, ids)
	if err != nil {
		return nil, wrap("load votes", err)
	}
	if err := q.SelectContext(ctx, &votes, sqlx.Rebind(sqlx.DOLLAR, vq), vargs...); err != nil {
		return nil, wrap("load votes", err)
	}
	var mems []struct {
		SpaceID  string    `db:"space_id"`
		UserID   string    `db:"user_id"`
		Role     string    `db:"role"`
		JoinedAt time.Time `db:"joined_at"`
	}
	mq, margs, err := sqlx.In(`SELECT m.space_id::text AS space_id, m.user_id::text AS user_id, m.role, m.joined_at
		FROM memberships m WHERE m.status = 'active' AND m.space_id IN (?) ORDER BY m.joined_at, m.user_id`, spaces)
	if err != nil {
		return nil, wrap("load members", err)
	}
	if err := q.SelectContext(ctx, &mems, sqlx.Rebind(sqlx.DOLLAR, mq), margs...); err != nil {
		return nil, wrap("load members", err)
	}
	bySpace := map[string][]domain.Member{}
	for _, m := range mems {
		bySpace[m.SpaceID] = append(bySpace[m.SpaceID], domain.Member{ID: m.UserID, Role: domain.Role(m.Role), JoinedAt: m.JoinedAt.UTC()})
	}
	byReq := map[string]map[string]domain.Vote{}
	for _, v := range votes {
		if byReq[v.RequestID] == nil {
			byReq[v.RequestID] = map[string]domain.Vote{}
		}
		byReq[v.RequestID][v.VoterID] = domain.Vote(v.Vote)
	}
	briefs, err := loadBriefs(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	out := make([]port.Item, 0, len(rows))
	for _, r := range rows {
		vs := byReq[r.ID]
		if vs == nil {
			vs = map[string]domain.Vote{}
		}
		out = append(out, port.Item{Request: r.request(), Votes: vs, Members: bySpace[r.SpaceID], TargetExpense: briefs[r.ID]})
	}
	return out, nil
}

// loadBriefs reads date, amount and note of the expense behind each expense_delete request in one query, keyed by request id.
// A soft deleted expense is still named, so a closed request keeps saying what it deleted. Parameterized, scoped to the request's Space.
func loadBriefs(ctx context.Context, q queryer, rows []reqDB) (map[string]*port.ExpenseBrief, error) {
	ids := []string{}
	for _, r := range rows {
		if r.TargetExpenseID != "" {
			ids = append(ids, r.ID)
		}
	}
	out := map[string]*port.ExpenseBrief{}
	if len(ids) == 0 {
		return out, nil
	}
	var got []struct {
		RequestID string  `db:"request_id"`
		Date      string  `db:"expense_date"`
		Amount    int64   `db:"amount"`
		Note      *string `db:"note"`
	}
	bq, bargs, err := sqlx.In(`SELECT r.id::text AS request_id, e.expense_date::text AS expense_date, e.amount, e.note
		FROM space_requests r JOIN expenses e ON e.space_id = r.space_id AND e.id = r.target_expense_id
		WHERE r.id IN (?)`, ids)
	if err != nil {
		return nil, wrap("load expense briefs", err)
	}
	if err := q.SelectContext(ctx, &got, sqlx.Rebind(sqlx.DOLLAR, bq), bargs...); err != nil {
		return nil, wrap("load expense briefs", err)
	}
	for _, g := range got {
		b := &port.ExpenseBrief{Date: g.Date, Amount: g.Amount}
		if g.Note != nil {
			b.Note = *g.Note
		}
		out[g.RequestID] = b
	}
	return out, nil
}

// readItems runs loadItems in a short read only transaction with a 5 s statement timeout (the ledger read pattern).
func (s *Store) readItems(ctx context.Context, where string, args ...any) ([]port.Item, error) {
	t, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, wrap("begin read", err)
	}
	defer func() { _ = t.Rollback() }()
	if _, err := t.ExecContext(ctx, `SET LOCAL statement_timeout = '5s'`); err != nil {
		return nil, wrap("set read timeout", err)
	}
	return loadItems(ctx, t, where, args...)
}

// ---- Store (plain reads) ----

func (s *Store) List(ctx context.Context, spaceID string, open bool, closedSince time.Time) ([]port.Item, error) {
	if open {
		return s.readItems(ctx, `r.space_id = $1::uuid AND r.status = 'open'`, spaceID)
	}
	return s.readItems(ctx, `r.space_id = $1::uuid AND r.status <> 'open' AND r.closed_at >= $2`, spaceID, closedSince)
}

func (s *Store) OpenFor(ctx context.Context, userID string) ([]port.Item, error) {
	return s.readItems(ctx, `r.status = 'open'
		AND r.space_id IN (SELECT m.space_id FROM memberships m JOIN spaces s ON s.id = m.space_id
			WHERE m.user_id = $1::uuid AND m.status = 'active' AND s.status = 'active')`, userID)
}

func names(ctx context.Context, q queryer, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	query, args, err := sqlx.In(`SELECT id::text AS id, display_name FROM users WHERE id IN (?)`, ids)
	if err != nil {
		return nil, wrap("names", err)
	}
	var rows []struct {
		ID   string `db:"id"`
		Name string `db:"display_name"`
	}
	if err := q.SelectContext(ctx, &rows, sqlx.Rebind(sqlx.DOLLAR, query), args...); err != nil {
		return nil, wrap("names", err)
	}
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}

func (s *Store) Names(ctx context.Context, ids []string) (map[string]string, error) {
	return names(ctx, s.db, ids)
}

func (x *tx) Names(ctx context.Context, ids []string) (map[string]string, error) {
	return names(ctx, x.t, ids)
}

// Expire closes due requests. The inner SELECT locks rows with SKIP LOCKED, so it never waits for a vote that holds a
// row and two API instances never process the same request. It needs neither the Space lock nor Valkey.
func (s *Store) Expire(ctx context.Context, now time.Time, spaceID, userID string, limit int) ([]port.Expired, error) {
	var rows []struct {
		ID      string `db:"id"`
		SpaceID string `db:"space_id"`
	}
	t, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, wrap("begin expire", err)
	}
	defer func() { _ = t.Rollback() }()
	// Bounded: SKIP LOCKED never waits for a row, and the statement timeout stops a slow pass from holding a connection.
	if _, err := t.ExecContext(ctx, `SET LOCAL lock_timeout = '1s'; SET LOCAL statement_timeout = '5s'`); err != nil {
		return nil, wrap("set expire timeouts", err)
	}
	err = t.SelectContext(ctx, &rows, `WITH due AS (
			SELECT id FROM space_requests
			WHERE status = 'open' AND expires_at <= $1
			  AND (NULLIF($2::text, '') IS NULL OR space_id = NULLIF($2::text, '')::uuid)
			  AND (NULLIF($3::text, '') IS NULL OR space_id IN (SELECT space_id FROM memberships WHERE user_id = NULLIF($3::text, '')::uuid AND status = 'active'))
			ORDER BY expires_at LIMIT $4 FOR UPDATE SKIP LOCKED)
		UPDATE space_requests r SET status = 'expired', closed_at = $1, reason = 'expired'
		FROM due WHERE r.id = due.id RETURNING r.id::text AS id, r.space_id::text AS space_id`, now, spaceID, userID, limit)
	if err != nil {
		return nil, wrap("expire", err)
	}
	if err := t.Commit(); err != nil {
		return nil, wrap("expire commit", err)
	}
	out := make([]port.Expired, 0, len(rows))
	for _, r := range rows {
		out = append(out, port.Expired{ID: r.ID, SpaceID: r.SpaceID})
	}
	return out, nil
}

// ---- Tx ----

func (x *tx) Members(ctx context.Context, spaceID string) ([]domain.Member, error) {
	var rows []struct {
		UserID   string    `db:"user_id"`
		Role     string    `db:"role"`
		JoinedAt time.Time `db:"joined_at"`
	}
	if err := x.t.SelectContext(ctx, &rows, `SELECT m.user_id::text AS user_id, m.role, m.joined_at FROM memberships m
		WHERE m.space_id = $1::uuid AND m.status = 'active' ORDER BY m.joined_at, m.user_id`, spaceID); err != nil {
		return nil, wrap("members", err)
	}
	out := make([]domain.Member, 0, len(rows))
	for _, r := range rows {
		out = append(out, domain.Member{ID: r.UserID, Role: domain.Role(r.Role), JoinedAt: r.JoinedAt.UTC()})
	}
	return out, nil
}

func (x *tx) RequestByID(ctx context.Context, id string) (domain.Request, bool, error) {
	var r reqDB
	err := x.t.GetContext(ctx, &r, `SELECT `+reqCols+` FROM space_requests r WHERE r.id = $1::uuid`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Request{}, false, nil
	}
	if err != nil {
		return domain.Request{}, false, wrap("request by id", err)
	}
	return r.request(), true, nil
}

func (x *tx) RequestForUpdate(ctx context.Context, spaceID, id string) (domain.Request, bool, error) {
	var r reqDB
	err := x.t.GetContext(ctx, &r, `SELECT `+reqCols+` FROM space_requests r WHERE r.id = $1::uuid AND r.space_id = $2::uuid FOR UPDATE`, id, spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Request{}, false, nil
	}
	if err != nil {
		return domain.Request{}, false, wrap("request for update", err)
	}
	return r.request(), true, nil
}

// InsertRequest is ON CONFLICT DO NOTHING without a target: the primary key and the open-request unique indexes all
// answer false, so a duplicate never raises a constraint error whose log line would echo ids.
func (x *tx) InsertRequest(ctx context.Context, r domain.Request) (bool, error) {
	res, err := x.t.ExecContext(ctx, `INSERT INTO space_requests
		(id, space_id, type, status, requested_by, target_id, target_expense_id, expense_version, created_at, expires_at)
		VALUES ($1::uuid, $2::uuid, $3, 'open', $4::uuid, NULLIF($5::text, '')::uuid, NULLIF($6::text, '')::uuid, NULLIF($7::int, 0), $8, $9)
		ON CONFLICT DO NOTHING`, r.ID, r.SpaceID, string(r.Type), r.RequestedBy, r.TargetID, r.TargetExpenseID, r.ExpenseVersion, r.CreatedAt, r.ExpiresAt)
	if err != nil {
		return false, wrap("insert request", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("insert request", err)
}

func (x *tx) Votes(ctx context.Context, requestID string) (map[string]domain.Vote, error) {
	var rows []struct {
		VoterID string `db:"voter_id"`
		Vote    string `db:"vote"`
	}
	if err := x.t.SelectContext(ctx, &rows, `SELECT voter_id::text AS voter_id, vote FROM request_votes WHERE request_id = $1::uuid`, requestID); err != nil {
		return nil, wrap("votes", err)
	}
	out := make(map[string]domain.Vote, len(rows))
	for _, r := range rows {
		out[r.VoterID] = domain.Vote(r.Vote)
	}
	return out, nil
}

// SetVote inserts a vote or moves approve to reject. The schema trigger refuses every other change and any vote on a
// closed request.
func (x *tx) SetVote(ctx context.Context, requestID, voterID string, v domain.Vote, now time.Time) error {
	_, err := x.t.ExecContext(ctx, `INSERT INTO request_votes (request_id, voter_id, vote, created_at, updated_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $4)
		ON CONFLICT (request_id, voter_id) DO UPDATE SET vote = EXCLUDED.vote, updated_at = EXCLUDED.updated_at`, requestID, voterID, string(v), now)
	return wrap("set vote", err)
}

func (x *tx) CloseRequest(ctx context.Context, id string, st domain.Status, reason string, needed int, now time.Time) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE space_requests SET status = $2, closed_at = $5, reason = NULLIF($3::text, ''), needed_final = $4
		WHERE id = $1::uuid AND status = 'open'`, id, string(st), reason, needed, now)
	if err != nil {
		return false, wrap("close request", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("close request", err)
}

func (x *tx) RemoveMember(ctx context.Context, spaceID, userID string, now time.Time) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE memberships SET status = 'removed', left_at = $3
		WHERE space_id = $1::uuid AND user_id = $2::uuid AND status = 'active'`, spaceID, userID, now)
	if err != nil {
		return false, wrap("remove member", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("remove member", err)
}

func (x *tx) SetRole(ctx context.Context, spaceID, userID string, role domain.Role) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE memberships SET role = $3
		WHERE space_id = $1::uuid AND user_id = $2::uuid AND status = 'active'`, spaceID, userID, string(role))
	if err != nil {
		return false, wrap("set role", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("set role", err)
}

func (x *tx) CloseInvolving(ctx context.Context, spaceID, userID, exceptID, reason string, now time.Time) error {
	_, err := x.t.ExecContext(ctx, `UPDATE space_requests SET status = 'cancelled', closed_at = $5, reason = $4
		WHERE space_id = $1::uuid AND status = 'open' AND id <> $3::uuid AND (requested_by = $2::uuid OR target_id = $2::uuid)`,
		spaceID, userID, exceptID, reason, now)
	return wrap("close involving", err)
}

func (x *tx) CloseAllOpen(ctx context.Context, spaceID, exceptID, reason string, now time.Time) error {
	_, err := x.t.ExecContext(ctx, `UPDATE space_requests SET status = 'cancelled', closed_at = $4, reason = $3
		WHERE space_id = $1::uuid AND status = 'open' AND id <> $2::uuid`, spaceID, exceptID, reason, now)
	return wrap("close all open", err)
}

func (x *tx) MarkSpaceDeleted(ctx context.Context, spaceID string, now time.Time) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE spaces SET status = 'pending_deletion', deleted_at = $2 WHERE id = $1::uuid AND status = 'active'`, spaceID, now)
	if err != nil {
		return false, wrap("mark space deleted", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("mark space deleted", err)
}

// ExpenseState reads the expense and applies the edit window of 6.4 with the ledger's own rule, in the Space timezone.
func (x *tx) ExpenseState(ctx context.Context, spaceID, expenseID string, now time.Time) (port.ExpenseState, bool, error) {
	var r struct {
		Version  int    `db:"version"`
		Deleted  bool   `db:"deleted"`
		Date     string `db:"date"`
		Timezone string `db:"timezone"`
	}
	err := x.t.GetContext(ctx, &r, `SELECT e.version, (e.deleted_at IS NOT NULL) AS deleted, e.expense_date::text AS date, s.timezone
		FROM expenses e JOIN spaces s ON s.id = e.space_id WHERE e.space_id = $1::uuid AND e.id = $2::uuid`, spaceID, expenseID)
	if errors.Is(err, sql.ErrNoRows) {
		return port.ExpenseState{}, false, nil
	}
	if err != nil {
		return port.ExpenseState{}, false, wrap("expense state", err)
	}
	loc, err := time.LoadLocation(r.Timezone)
	if err != nil {
		return port.ExpenseState{}, false, fmt.Errorf("requests: stored timezone is not loadable: %w", err)
	}
	day, err := ldomain.ParseDay(r.Date)
	if err != nil {
		return port.ExpenseState{}, false, wrap("expense date", err)
	}
	var reset *ldomain.Reset
	var rr struct {
		Seq  int64  `db:"seq"`
		Date string `db:"reset_date"`
	}
	switch err := x.t.GetContext(ctx, &rr, `SELECT seq, reset_date::text AS reset_date FROM balance_resets WHERE space_id = $1::uuid ORDER BY seq DESC LIMIT 1`, spaceID); {
	case err == nil:
		rd, perr := ldomain.ParseDay(rr.Date)
		if perr != nil {
			return port.ExpenseState{}, false, wrap("reset date", perr)
		}
		reset = &ldomain.Reset{Seq: rr.Seq, Date: rd}
	case !errors.Is(err, sql.ErrNoRows):
		return port.ExpenseState{}, false, wrap("last reset", err)
	}
	today := ldomain.DayOf(now.In(loc))
	st := port.ExpenseState{Version: r.Version, Deleted: r.Deleted, Date: r.Date}
	if werr := ldomain.CheckEditable(day, today, ldomain.EditableFrom(today, reset)); werr != nil {
		st.Window = string(werr.Code)
	}
	return st, true, nil
}

// SoftDeleteExpense does what the ledger delete does: deleted_at set, version + 1, only for the version the requester saw.
func (x *tx) SoftDeleteExpense(ctx context.Context, spaceID, expenseID string, expectedVersion int, by string, now time.Time) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE expenses SET deleted_at = $5::timestamptz, version = version + 1, updated_by = $4::uuid, updated_at = $5::timestamptz
		WHERE id = $1::uuid AND space_id = $2::uuid AND version = $3::int AND deleted_at IS NULL`, expenseID, spaceID, expectedVersion, by, now)
	if err != nil {
		return false, wrap("soft delete expense", err)
	}
	n, err := res.RowsAffected()
	return n == 1, wrap("soft delete expense", err)
}

func (x *tx) Audit(ctx context.Context, a port.AuditEntry) error {
	meta := []byte("{}")
	if len(a.Meta) > 0 {
		var err error
		if meta, err = json.Marshal(a.Meta); err != nil {
			return wrap("audit meta", err)
		}
	}
	_, err := x.t.ExecContext(ctx, `INSERT INTO audit_log (space_id, actor_id, action, entity, entity_id, meta, at)
		VALUES ($1::uuid, $2::uuid, $3, $4, NULLIF($5::text, '')::uuid, $6::jsonb, $7)`,
		a.SpaceID, a.ActorID, a.Action, a.Entity, a.EntityID, string(meta), a.At)
	return wrap("audit", err)
}

func (x *tx) Item(ctx context.Context, spaceID, id string) (port.Item, bool, error) {
	items, err := loadItems(ctx, x.t, `r.id = $1::uuid AND r.space_id = $2::uuid`, id, spaceID)
	if err != nil || len(items) == 0 {
		return port.Item{}, false, err
	}
	return items[0], true, nil
}
