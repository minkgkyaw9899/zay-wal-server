// Package port defines the interfaces the use cases depend on.
package port

import (
	"context"
	"errors"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
)

type Clock interface{ Now() time.Time }

type NewUser struct {
	Email, DisplayName, PasswordHash string
	Language                         domain.Language
}

// UserRepo is durable user storage. Implementations return domain.ErrUserNotFound
// and domain.ErrEmailTaken, and wrap dependency failures with domain.Unavailable.
type UserRepo interface {
	FindByEmail(ctx context.Context, email string) (domain.User, error)
	FindByID(ctx context.Context, id string) (domain.User, error)
	Create(ctx context.Context, u NewUser, now time.Time) (domain.User, error)
	// ResetPassword sets the hash and revokes every session of the user in one transaction.
	ResetPassword(ctx context.Context, email, passwordHash string, now time.Time) error
}

type RotateOutcome int

const (
	Rotated RotateOutcome = iota
	// Reuse: the token was already used. The whole family has been revoked.
	Reuse
	Invalid
	Expired
)

type RotateResult struct {
	Outcome   RotateOutcome
	UserID    string
	SessionID string
}

type SessionRepo interface {
	// Create starts a session family with its first refresh token (hash only).
	Create(ctx context.Context, userID string, tokenHash []byte, expiresAt, now time.Time) (sessionID string, err error)
	// Rotate atomically marks oldHash used and stores newHash. On reuse it revokes the family.
	Rotate(ctx context.Context, oldHash, newHash []byte, newExpires, now time.Time) (RotateResult, error)
	// RevokeByTokenHash revokes the session family of the token. Unknown tokens are not an error.
	RevokeByTokenHash(ctx context.Context, hash []byte, now time.Time) error
	// IsActive reports whether the session exists, belongs to the user and is not revoked.
	IsActive(ctx context.Context, sessionID, userID string) (bool, error)
}

type VerifyStatus int

const (
	VerifyOK VerifyStatus = iota
	VerifyExpired
	VerifyLocked
	VerifyInvalid
)

type VerifyResult struct {
	Status       VerifyStatus
	AttemptsLeft int
}

// OTPStore keeps OTP hashes with TTL. Both methods must be atomic.
type OTPStore interface {
	// Issue stores hash (replacing any previous code, attempts reset to 0).
	// When the resend cooldown is active nothing is stored and retryAfter > 0.
	Issue(ctx context.Context, p domain.Purpose, email, hash string, ttl, resendAfter time.Duration) (retryAfter time.Duration, err error)
	// Verify checks hash, counting wrong attempts. A correct code is consumed.
	Verify(ctx context.Context, p domain.Purpose, email, hash string, maxAttempts int) (VerifyResult, error)
}

// VerificationTokenStore keeps registration and reset tokens (single use, TTL).
type VerificationTokenStore interface {
	Put(ctx context.Context, p domain.Purpose, tokenHash []byte, email string, ttl time.Duration) error
	// Consume returns the bound email and deletes the token. Missing gives domain.ErrVerificationExpired.
	Consume(ctx context.Context, p domain.Purpose, tokenHash []byte) (email string, err error)
}

// RateLimiter is an atomic fixed-window counter. retryAfter > 0 means limited.
type RateLimiter interface {
	Hit(ctx context.Context, scope, subject string, max int, window time.Duration) (retryAfter time.Duration, err error)
	// Peek reports whether the next Hit would be refused, without counting anything.
	Peek(ctx context.Context, scope, subject string, max int, window time.Duration) (retryAfter time.Duration, err error)
}

// AccessClaims are the verified claims of an access token.
type AccessClaims struct{ UserID, SessionID string }

// Verify results. Anything that is not an expired but otherwise valid token is ErrAccessInvalid.
var (
	ErrAccessExpired = errors.New("access token expired")
	ErrAccessInvalid = errors.New("access token invalid")
)

type TokenIssuer interface {
	Issue(userID, sessionID string, now time.Time) (token string, expiresIn time.Duration, err error)
	// Verify returns ErrAccessExpired or ErrAccessInvalid.
	Verify(token string, now time.Time) (AccessClaims, error)
}

// ErrBusy means the hasher has no free slot. Callers fail closed (503), never skip the check.
var ErrBusy = errors.New("password hasher busy")

type PasswordHasher interface {
	Hash(ctx context.Context, password string) (string, error)
	Compare(ctx context.Context, password, hash string) (bool, error)
	// DummyCompare burns the same work as Compare, for unknown emails.
	DummyCompare(ctx context.Context, password string) error
}

// Secrets creates and hashes random values.
type Secrets interface {
	OTPCode() string
	OTPHash(p domain.Purpose, email, code string) string
	// DecoyHash returns a hash that no code will ever match.
	DecoyHash() string
	OpaqueToken() string
	TokenHash(token string) []byte
}

// Mailer is best effort and asynchronous: it never reports delivery to the
// request, so timing does not depend on the mail provider.
type Mailer interface {
	SendOTP(to string, lang domain.Language, p domain.Purpose, code string, ttl time.Duration)
	SendAlreadyRegistered(to string, lang domain.Language)
}
