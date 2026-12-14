// Package postgres implements UserRepo and SessionRepo with sqlx and positional
// parameters only. Connection failures become domain.Unavailable.
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
	pg "github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

type Users struct{ db *sqlx.DB }

func NewUsers(db *sqlx.DB) *Users { return &Users{db: db} }

type Sessions struct{ db *sqlx.DB }

func NewSessions(db *sqlx.DB) *Sessions { return &Sessions{db: db} }

var (
	_ port.UserRepo    = (*Users)(nil)
	_ port.SessionRepo = (*Sessions)(nil)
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

type userRow struct {
	ID           string    `db:"id"`
	Email        string    `db:"email"`
	DisplayName  string    `db:"display_name"`
	Language     string    `db:"language"`
	PasswordHash string    `db:"password_hash"`
	CreatedAt    time.Time `db:"created_at"`
}

func (r userRow) user() domain.User {
	return domain.User{ID: r.ID, Email: r.Email, DisplayName: r.DisplayName,
		Language: domain.Language(r.Language), PasswordHash: r.PasswordHash, CreatedAt: r.CreatedAt}
}

const userCols = `id::text AS id, email, display_name, language, password_hash, created_at`

func (r *Users) FindByEmail(ctx context.Context, email string) (domain.User, error) {
	var row userRow
	err := r.db.GetContext(ctx, &row, `SELECT `+userCols+` FROM users WHERE email = $1`, email)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, domain.ErrUserNotFound
	}
	if err != nil {
		return domain.User{}, wrap("find user by email", err)
	}
	return row.user(), nil
}

func (r *Users) FindByID(ctx context.Context, id string) (domain.User, error) {
	var row userRow
	err := r.db.GetContext(ctx, &row, `SELECT `+userCols+` FROM users WHERE id = $1::uuid`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, domain.ErrUserNotFound
	}
	if err != nil {
		return domain.User{}, wrap("find user by id", err)
	}
	return row.user(), nil
}

// Create inserts a user. ON CONFLICT DO NOTHING means a duplicate email raises no database
// error, so Postgres never writes the email into its own log (DETAIL lines echo row values).
func (r *Users) Create(ctx context.Context, u port.NewUser, now time.Time) (domain.User, error) {
	var row userRow
	err := r.db.GetContext(ctx, &row,
		`INSERT INTO users (email, display_name, language, password_hash, password_changed_at, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $5, $5)
		 ON CONFLICT (email) DO NOTHING
		 RETURNING `+userCols,
		u.Email, u.DisplayName, string(u.Language), u.PasswordHash, now)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, domain.ErrEmailTaken
	}
	if err != nil {
		return domain.User{}, wrap("create user", err)
	}
	return row.user(), nil
}

// ResetPassword changes the hash and revokes all sessions of the user in one transaction.
func (r *Users) ResetPassword(ctx context.Context, email, hash string, now time.Time) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return wrap("begin", err)
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	err = tx.GetContext(ctx, &id,
		`UPDATE users SET password_hash = $2, password_changed_at = $3, updated_at = $3
		 WHERE email = $1 RETURNING id::text`, email, hash, now)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrUserNotFound
	}
	if err != nil {
		return wrap("update password", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = $2, revoke_reason = 'password_reset'
		 WHERE user_id = $1::uuid AND revoked_at IS NULL`, id, now); err != nil {
		return wrap("revoke sessions", err)
	}
	return wrap("commit", tx.Commit())
}

// ---- sessions ----

// Create starts a session family with its first refresh token in one transaction.
func (r *Sessions) Create(ctx context.Context, userID string, tokenHash []byte, expiresAt, now time.Time) (string, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return "", wrap("begin", err)
	}
	defer func() { _ = tx.Rollback() }()
	var sid string
	if err := tx.GetContext(ctx, &sid,
		`INSERT INTO sessions (user_id, created_at) VALUES ($1::uuid, $2) RETURNING id::text`, userID, now); err != nil {
		return "", wrap("create session", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO refresh_tokens (session_id, token_hash, created_at, expires_at)
		 VALUES ($1::uuid, $2, $3, $4)`, sid, tokenHash, now, expiresAt); err != nil {
		return "", wrap("create refresh token", err)
	}
	return sid, wrap("commit", tx.Commit())
}

// Rotate marks oldHash used and stores newHash atomically. The UPDATE ... WHERE used_at IS NULL
// is the lock: of two concurrent refreshes with one token exactly one wins, the other is
// classified as reuse. On reuse the family is revoked and that revocation is committed.
func (r *Sessions) Rotate(ctx context.Context, oldHash, newHash []byte, newExpires, now time.Time) (port.RotateResult, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return port.RotateResult{}, wrap("begin", err)
	}
	defer func() { _ = tx.Rollback() }()

	var won struct {
		SessionID string `db:"session_id"`
		UserID    string `db:"user_id"`
	}
	err = tx.GetContext(ctx, &won,
		`UPDATE refresh_tokens rt SET used_at = $2
		 FROM sessions s
		 WHERE rt.token_hash = $1 AND rt.used_at IS NULL AND rt.expires_at > $2
		   AND s.id = rt.session_id AND s.revoked_at IS NULL
		 RETURNING rt.session_id::text AS session_id, s.user_id::text AS user_id`, oldHash, now)
	if err == nil {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO refresh_tokens (session_id, token_hash, created_at, expires_at)
			 VALUES ($1::uuid, $2, $3, $4)`, won.SessionID, newHash, now, newExpires); err != nil {
			return port.RotateResult{}, wrap("insert rotated token", err)
		}
		if err := tx.Commit(); err != nil {
			return port.RotateResult{}, wrap("commit", err)
		}
		return port.RotateResult{Outcome: port.Rotated, UserID: won.UserID, SessionID: won.SessionID}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return port.RotateResult{}, wrap("rotate", err)
	}

	// Nobody matched: find out why.
	var row struct {
		SessionID string       `db:"session_id"`
		UsedAt    sql.NullTime `db:"used_at"`
		ExpiresAt time.Time    `db:"expires_at"`
		Revoked   sql.NullTime `db:"revoked_at"`
	}
	err = tx.GetContext(ctx, &row,
		`SELECT rt.session_id::text AS session_id, rt.used_at, rt.expires_at, s.revoked_at
		 FROM refresh_tokens rt JOIN sessions s ON s.id = rt.session_id
		 WHERE rt.token_hash = $1`, oldHash)
	if errors.Is(err, sql.ErrNoRows) {
		return port.RotateResult{Outcome: port.Invalid}, nil
	}
	if err != nil {
		return port.RotateResult{}, wrap("classify token", err)
	}
	switch {
	case row.Revoked.Valid:
		return port.RotateResult{Outcome: port.Invalid}, nil
	case row.UsedAt.Valid:
		if _, err := tx.ExecContext(ctx,
			`UPDATE sessions SET revoked_at = $2, revoke_reason = 'reuse_detected'
			 WHERE id = $1::uuid AND revoked_at IS NULL`, row.SessionID, now); err != nil {
			return port.RotateResult{}, wrap("revoke family", err)
		}
		if err := tx.Commit(); err != nil { // commit the revocation, then report the reuse
			return port.RotateResult{}, wrap("commit", err)
		}
		return port.RotateResult{Outcome: port.Reuse}, nil
	case !row.ExpiresAt.After(now):
		return port.RotateResult{Outcome: port.Expired}, nil
	}
	return port.RotateResult{Outcome: port.Invalid}, nil
}

// RevokeByTokenHash revokes the whole session family of the token. Unknown tokens are ignored.
func (r *Sessions) RevokeByTokenHash(ctx context.Context, hash []byte, now time.Time) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = $2, revoke_reason = 'logout'
		 WHERE revoked_at IS NULL
		   AND id = (SELECT session_id FROM refresh_tokens WHERE token_hash = $1)`, hash, now)
	return wrap("revoke session", err)
}

// IsActive is one primary-key lookup. The user id is part of the match so a token can never
// be paired with another user's session.
func (r *Sessions) IsActive(ctx context.Context, sessionID, userID string) (bool, error) {
	var ok bool
	err := r.db.GetContext(ctx, &ok,
		`SELECT EXISTS (SELECT 1 FROM sessions WHERE id = $1::uuid AND user_id = $2::uuid AND revoked_at IS NULL)`,
		sessionID, userID)
	if err != nil {
		return false, wrap("session active", err)
	}
	return ok, nil
}
