// Package postgres implements the Spaces Store with sqlx and positional parameters only.
// Ids reaching SQL are validated UUIDs, and inserts use ON CONFLICT DO NOTHING so Postgres never
// raises a constraint error whose log line would echo a Space name.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/port"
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
	if pg.IsUnavailable(err) {
		return domain.Unavailable(fmt.Errorf("postgres %s: %w", op, err))
	}
	return fmt.Errorf("postgres %s: %w", op, err)
}

type spaceRow struct {
	ID          string    `db:"id"`
	Name        string    `db:"name"`
	Currency    string    `db:"currency"`
	Timezone    string    `db:"timezone"`
	Role        string    `db:"role"`
	MemberCount int       `db:"member_count"`
	JoinedAt    time.Time `db:"joined_at"`
	CreatedAt   time.Time `db:"created_at"`
}

func (r spaceRow) space() domain.Space {
	return domain.Space{ID: r.ID, Name: r.Name, Currency: r.Currency, Timezone: r.Timezone,
		Role: domain.Role(r.Role), MemberCount: r.MemberCount, JoinedAt: r.JoinedAt.UTC(), CreatedAt: r.CreatedAt.UTC()}
}

const spaceCols = `s.id::text AS id, s.name, s.currency, s.timezone, m.role, m.joined_at, s.created_at,
	(SELECT count(*) FROM memberships c WHERE c.space_id = s.id AND c.status = 'active')::int AS member_count`

type queryer interface {
	SelectContext(ctx context.Context, dest any, query string, args ...any) error
	GetContext(ctx context.Context, dest any, query string, args ...any) error
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func listSpaces(ctx context.Context, q queryer, userID string) ([]domain.Space, error) {
	var rows []spaceRow
	err := q.SelectContext(ctx, &rows, `SELECT `+spaceCols+`
		FROM memberships m JOIN spaces s ON s.id = m.space_id
		WHERE m.user_id = $1::uuid AND m.status = 'active' AND s.status = 'active'
		ORDER BY m.joined_at DESC, s.id`, userID) // newest joinedAt first (spec "Space list order")
	if err != nil {
		return nil, wrap("list spaces", err)
	}
	out := make([]domain.Space, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.space())
	}
	return out, nil
}

func spaceView(ctx context.Context, q queryer, userID, spaceID string) (domain.Space, bool, error) {
	var r spaceRow
	err := q.GetContext(ctx, &r, `SELECT `+spaceCols+`
		FROM memberships m JOIN spaces s ON s.id = m.space_id
		WHERE m.user_id = $1::uuid AND m.space_id = $2::uuid AND m.status = 'active' AND s.status = 'active'`, userID, spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Space{}, false, nil
	}
	if err != nil {
		return domain.Space{}, false, wrap("space view", err)
	}
	return r.space(), true, nil
}

func (s *Store) ListSpaces(ctx context.Context, userID string) ([]domain.Space, error) {
	return listSpaces(ctx, s.db, userID)
}

func (s *Store) Space(ctx context.Context, userID, spaceID string) (domain.Space, bool, error) {
	return spaceView(ctx, s.db, userID, spaceID)
}

func (s *Store) RoleOf(ctx context.Context, userID, spaceID string) (domain.Role, bool, error) {
	var role string
	err := s.db.GetContext(ctx, &role, `SELECT m.role FROM memberships m JOIN spaces s ON s.id = m.space_id
		WHERE m.user_id = $1::uuid AND m.space_id = $2::uuid AND m.status = 'active' AND s.status = 'active'`, userID, spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, wrap("role of", err)
	}
	return domain.Role(role), true, nil
}

func (s *Store) SpaceTimezone(ctx context.Context, spaceID string) (string, bool, error) {
	return TimezoneOn(ctx, s.db, spaceID)
}

// TimezoneOn is SpaceTimezone on any querier, so a caller that holds a transaction reads on it.
func TimezoneOn(ctx context.Context, q sqlx.QueryerContext, spaceID string) (string, bool, error) {
	var tz string
	err := sqlx.GetContext(ctx, q, &tz, `SELECT timezone FROM spaces WHERE id = $1::uuid AND status = 'active'`, spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return tz, err == nil, wrap("space timezone", err)
}

func (s *Store) MemberInfo(ctx context.Context, spaceID, userID string) (port.MemberInfo, bool, error) {
	var r struct {
		ID   string `db:"id"`
		Name string `db:"display_name"`
		Role string `db:"role"`
	}
	err := s.db.GetContext(ctx, &r, `SELECT u.id::text AS id, u.display_name, m.role
		FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.space_id = $1::uuid AND m.user_id = $2::uuid AND m.status = 'active'`, spaceID, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return port.MemberInfo{}, false, nil
	}
	if err != nil {
		return port.MemberInfo{}, false, wrap("member info", err)
	}
	return port.MemberInfo{ID: r.ID, DisplayName: r.Name, Role: domain.Role(r.Role)}, true, nil
}

// ActivityWithin counts the actions BUSINESS_LOGIC 10.2 item 2 calls activity: expense changes, top-ups,
// attendance, resets and votes. Opening, approving or rejecting a delete request does not count.
func (s *Store) ActivityWithin(ctx context.Context, spaceID string, since time.Time) (bool, error) {
	return ActivityOn(ctx, s.db, spaceID, since)
}

// ActivityOn is ActivityWithin on any querier, so a caller that holds a transaction reads on it.
func ActivityOn(ctx context.Context, q sqlx.QueryerContext, spaceID string, since time.Time) (bool, error) {
	var ok bool
	err := sqlx.GetContext(ctx, q, &ok, `SELECT EXISTS (SELECT 1 FROM audit_log
		WHERE space_id = $1::uuid AND at >= $2 AND (
			action LIKE 'expense.%' OR action IN ('topup.create', 'attendance.set', 'balance.reset')
			OR (action IN ('request.approve', 'request.reject') AND COALESCE(meta->>'type', '') <> 'delete_space')))`, spaceID, since)
	return ok, wrap("activity within", err)
}

func (s *Store) InsertInvite(ctx context.Context, in port.NewInvite) (string, error) {
	var id string
	err := s.db.GetContext(ctx, &id, `INSERT INTO invites (space_id, token_hash, expires_at, max_uses, created_by, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5::uuid, $6)
		ON CONFLICT (token_hash) DO NOTHING RETURNING id::text`,
		in.SpaceID, in.TokenHash, in.ExpiresAt, in.MaxUses, in.CreatedBy, in.Now)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("invite token hash collision") // 2^-256 event, surfaces as 500
	}
	return id, wrap("insert invite", err)
}

func (s *Store) RevokeInvite(ctx context.Context, spaceID, inviteID string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE invites SET revoked_at = COALESCE(revoked_at, $3)
		WHERE id = $1::uuid AND space_id = $2::uuid`, inviteID, spaceID, now)
	if err != nil {
		return false, wrap("revoke invite", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("revoke invite", err)
}

type inviteRow struct {
	ID        string    `db:"id"`
	SpaceID   string    `db:"space_id"`
	TokenHash []byte    `db:"token_hash"`
	ExpiresAt time.Time `db:"expires_at"`
	MaxUses   *int      `db:"max_uses"`
	Uses      int       `db:"uses"`
	Revoked   bool      `db:"revoked"`
}

func (r inviteRow) row() port.InviteRow {
	return port.InviteRow{ID: r.ID, SpaceID: r.SpaceID, TokenHash: r.TokenHash, ExpiresAt: r.ExpiresAt.UTC(),
		MaxUses: r.MaxUses, Uses: r.Uses, Revoked: r.Revoked}
}

const inviteCols = `i.id::text AS id, i.space_id::text AS space_id, i.token_hash, i.expires_at, i.max_uses, i.uses,
	(i.revoked_at IS NOT NULL) AS revoked`

func (s *Store) InviteByHash(ctx context.Context, hash []byte, userID string) (port.InviteInfo, bool, error) {
	var r struct {
		inviteRow
		SpaceName     string `db:"space_name"`
		MemberCount   int    `db:"member_count"`
		AlreadyMember bool   `db:"already_member"`
	}
	err := s.db.GetContext(ctx, &r, `SELECT `+inviteCols+`, s.name AS space_name,
		(SELECT count(*) FROM memberships c WHERE c.space_id = i.space_id AND c.status = 'active')::int AS member_count,
		EXISTS (SELECT 1 FROM memberships c WHERE c.space_id = i.space_id AND c.user_id = $2::uuid AND c.status = 'active') AS already_member
		FROM invites i JOIN spaces s ON s.id = i.space_id WHERE i.token_hash = $1 AND s.status = 'active'`, hash, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return port.InviteInfo{}, false, nil
	}
	if err != nil {
		return port.InviteInfo{}, false, wrap("invite by hash", err)
	}
	return port.InviteInfo{InviteRow: r.row(), SpaceName: r.SpaceName, MemberCount: r.MemberCount, AlreadyMember: r.AlreadyMember}, true, nil
}

func (s *Store) InTx(ctx context.Context, fn func(port.Tx) error) error {
	t, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return wrap("begin", err)
	}
	defer func() { _ = t.Rollback() }()
	if err := fn(&tx{t}); err != nil {
		return err
	}
	return wrap("commit", t.Commit())
}

type tx struct{ t *sqlx.Tx }

// Advisory locks live until the transaction ends. The prefixes keep user and Space lock keys apart.
func (x *tx) LockUser(ctx context.Context, userID string) error {
	_, err := x.t.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('user:' || $1::text, 0))`, userID)
	return wrap("lock user", err)
}

func (x *tx) LockSpace(ctx context.Context, spaceID string) error {
	_, err := x.t.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('space:' || $1::text, 0))`, spaceID)
	return wrap("lock space", err)
}

func (x *tx) SpaceByID(ctx context.Context, id string) (port.SpaceRow, bool, error) {
	var r struct {
		ID        string `db:"id"`
		Name      string `db:"name"`
		Currency  string `db:"currency"`
		Timezone  string `db:"timezone"`
		CreatedBy string `db:"created_by"`
	}
	err := x.t.GetContext(ctx, &r, `SELECT id::text AS id, name, currency, timezone, created_by::text AS created_by
		FROM spaces WHERE id = $1::uuid`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return port.SpaceRow{}, false, nil
	}
	if err != nil {
		return port.SpaceRow{}, false, wrap("space by id", err)
	}
	return port.SpaceRow{ID: r.ID, Name: r.Name, Currency: r.Currency, Timezone: r.Timezone, CreatedBy: r.CreatedBy}, true, nil
}

// InsertSpace waits for a concurrent insert of the same id to finish, then does nothing, so
// two identical requests produce one row without any constraint error.
func (x *tx) InsertSpace(ctx context.Context, s port.NewSpace) (string, bool, error) {
	var id any
	if s.ID != "" {
		id = s.ID
	}
	var out string
	err := x.t.GetContext(ctx, &out, `INSERT INTO spaces (id, name, currency, timezone, created_by, created_at)
		VALUES (COALESCE($1::uuid, uuidv7()), $2, $3, $4, $5::uuid, $6)
		ON CONFLICT (id) DO NOTHING RETURNING id::text`, id, s.Name, s.Currency, s.Timezone, s.CreatedBy, s.Now)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, wrap("insert space", err)
	}
	return out, true, nil
}

func (x *tx) count(ctx context.Context, op, query, arg string) (int, error) {
	var n int
	return n, wrap(op, x.t.GetContext(ctx, &n, query, arg))
}

func (x *tx) CountUserSpaces(ctx context.Context, userID string) (int, error) {
	return x.count(ctx, "count user spaces", `SELECT count(*)::int FROM memberships m JOIN spaces s ON s.id = m.space_id
		WHERE m.user_id = $1::uuid AND m.status = 'active' AND s.status = 'active'`, userID)
}

func (x *tx) CountMembers(ctx context.Context, spaceID string) (int, error) {
	return x.count(ctx, "count members", `SELECT count(*)::int FROM memberships WHERE space_id = $1::uuid AND status = 'active'`, spaceID)
}

func (x *tx) IsMember(ctx context.Context, spaceID, userID string) (bool, error) {
	var ok bool
	err := x.t.GetContext(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM memberships
		WHERE space_id = $1::uuid AND user_id = $2::uuid AND status = 'active')`, spaceID, userID)
	return ok, wrap("is member", err)
}

func (x *tx) AddMember(ctx context.Context, spaceID, userID string, role domain.Role, collector bool, now time.Time) (bool, error) {
	res, err := x.t.ExecContext(ctx, `INSERT INTO memberships (space_id, user_id, role, is_collector, status, joined_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, 'active', $5) ON CONFLICT DO NOTHING`, spaceID, userID, string(role), collector, now)
	if err != nil {
		return false, wrap("add member", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("add member", err)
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
		VALUES ($1::uuid, $2::uuid, $3, $4, NULLIF($5, '')::uuid, $6::jsonb, $7)`,
		a.SpaceID, a.ActorID, a.Action, a.Entity, a.EntityID, string(meta), a.At)
	return wrap("audit", err)
}

func (x *tx) Rename(ctx context.Context, spaceID, name string) error {
	_, err := x.t.ExecContext(ctx, `UPDATE spaces SET name = $2 WHERE id = $1::uuid AND status = 'active'`, spaceID, name)
	return wrap("rename", err)
}

func (x *tx) ActiveRole(ctx context.Context, spaceID, userID string) (domain.Role, bool, error) {
	var role string
	err := x.t.GetContext(ctx, &role, `SELECT m.role FROM memberships m JOIN spaces s ON s.id = m.space_id
		WHERE m.user_id = $1::uuid AND m.space_id = $2::uuid AND m.status = 'active' AND s.status = 'active'`, userID, spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, wrap("active role", err)
	}
	return domain.Role(role), true, nil
}

func (x *tx) SetRole(ctx context.Context, spaceID, userID string, role domain.Role, _ time.Time) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE memberships SET role = $3
		WHERE space_id = $1::uuid AND user_id = $2::uuid AND status = 'active'`, spaceID, userID, string(role))
	if err != nil {
		return false, wrap("set role", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("set role", err)
}

func (x *tx) Leave(ctx context.Context, spaceID, userID string, now time.Time) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE memberships SET status = 'removed', left_at = $3
		WHERE space_id = $1::uuid AND user_id = $2::uuid AND status = 'active'`, spaceID, userID, now)
	if err != nil {
		return false, wrap("leave", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("leave", err)
}

// CancelRequestsOf closes the open requests a leaver started or is the target of. Votes stay as history.
func (x *tx) CancelRequestsOf(ctx context.Context, spaceID, userID string, now time.Time) error {
	_, err := x.t.ExecContext(ctx, `UPDATE space_requests
		SET status = 'cancelled', closed_at = $3,
		    reason = CASE WHEN requested_by = $2::uuid THEN 'requester_left' ELSE 'target_left' END
		WHERE space_id = $1::uuid AND status = 'open' AND (requested_by = $2::uuid OR target_id = $2::uuid)`, spaceID, userID, now)
	return wrap("cancel requests", err)
}

func (x *tx) InviteForUpdate(ctx context.Context, hash []byte) (port.InviteRow, bool, error) {
	var r inviteRow
	err := x.t.GetContext(ctx, &r, `SELECT `+inviteCols+` FROM invites i
		WHERE i.token_hash = $1 AND EXISTS (SELECT 1 FROM spaces s WHERE s.id = i.space_id AND s.status = 'active') FOR UPDATE OF i`, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return port.InviteRow{}, false, nil
	}
	if err != nil {
		return port.InviteRow{}, false, wrap("invite for update", err)
	}
	return r.row(), true, nil
}

func (x *tx) ConsumeInviteUse(ctx context.Context, inviteID string, now time.Time) (bool, error) {
	res, err := x.t.ExecContext(ctx, `UPDATE invites SET uses = uses + 1
		WHERE id = $1::uuid AND revoked_at IS NULL AND expires_at > $2 AND (max_uses IS NULL OR uses < max_uses)`, inviteID, now)
	if err != nil {
		return false, wrap("consume invite", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("consume invite", err)
}

func (x *tx) SpaceView(ctx context.Context, userID, spaceID string) (domain.Space, bool, error) {
	return spaceView(ctx, x.t, userID, spaceID)
}
