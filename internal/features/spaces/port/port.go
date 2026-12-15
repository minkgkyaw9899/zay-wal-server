// Package port defines the interfaces the Spaces use cases depend on.
package port

import (
	"context"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
)

type Clock interface{ Now() time.Time }

// Secrets creates and hashes invite tokens.
type Secrets interface {
	// InviteToken returns 32 random bytes as 43 base64url characters.
	InviteToken() string
	// TokenHash is SHA-256 of the token (high entropy, so a plain hash is enough).
	TokenHash(token string) []byte
}

// RateLimiter is an atomic fixed-window counter. retryAfter > 0 means limited.
type RateLimiter interface {
	Hit(ctx context.Context, scope, subject string, max int, window time.Duration) (retryAfter time.Duration, err error)
}

// SpaceRow is a stored Space with its creator, used for the idempotency comparison.
type SpaceRow struct {
	ID, Name, Currency, Timezone, CreatedBy string
}

type NewSpace struct {
	ID                       string // empty: the database generates one
	Name, Currency, Timezone string
	CreatedBy                string
	Now                      time.Time
}

// InviteRow is an invite locked for update. TokenHash is returned so the caller can compare in constant time.
type InviteRow struct {
	ID, SpaceID string
	TokenHash   []byte
	ExpiresAt   time.Time
	MaxUses     *int
	Uses        int
	Revoked     bool
}

// InviteInfo is the read-only view used by preview.
type InviteInfo struct {
	InviteRow
	SpaceName     string
	MemberCount   int
	AlreadyMember bool
}

type NewInvite struct {
	SpaceID, CreatedBy string
	TokenHash          []byte
	ExpiresAt          time.Time
	MaxUses            *int
	Now                time.Time
}

// Store is durable Spaces storage. Implementations wrap dependency failures with domain.Unavailable.
type Store interface {
	ListSpaces(ctx context.Context, userID string) ([]domain.Space, error)
	// Space returns the Space as seen by userID. false when it does not exist or userID is not an active member.
	Space(ctx context.Context, userID, spaceID string) (domain.Space, bool, error)
	// RoleOf returns the active role of userID in the Space. false when not an active member.
	RoleOf(ctx context.Context, userID, spaceID string) (domain.Role, bool, error)
	InsertInvite(ctx context.Context, in NewInvite) (inviteID string, err error)
	// RevokeInvite sets revoked_at (kept if already set). false when the invite is not in that Space.
	RevokeInvite(ctx context.Context, spaceID, inviteID string, now time.Time) (bool, error)
	InviteByHash(ctx context.Context, hash []byte, userID string) (InviteInfo, bool, error)
	// InTx runs fn in one transaction. An error from fn rolls everything back and is returned unchanged.
	InTx(ctx context.Context, fn func(Tx) error) error
	// SpaceTimezone is the IANA zone of an active Space, without a caller. false when the Space is missing or not active.
	SpaceTimezone(ctx context.Context, spaceID string) (string, bool, error)
	// MemberInfo is one active member of a Space with the display name (personal data: never logged).
	MemberInfo(ctx context.Context, spaceID, userID string) (MemberInfo, bool, error)
	// ActivityWithin reports whether the Space log holds a counted action (BUSINESS_LOGIC 10.2 item 2) at or after since.
	ActivityWithin(ctx context.Context, spaceID string, since time.Time) (bool, error)
}

// MemberInfo is an active member as the role endpoint shows it.
type MemberInfo struct {
	ID, DisplayName string
	Role            domain.Role
}

// LedgerReader gives the read-only ledger figures the delete rule and the Member reply need. It is
// implemented at wiring level on top of the ledger engine, so Spaces imports nothing from the ledger.
type LedgerReader interface {
	// Facts computes the Fund, Advances and every member's figures from the ledger as of now.
	Facts(ctx context.Context, spaceID, timezone string, now time.Time) (LedgerFacts, error)
}

// LedgerFacts is the derived state of one Space. Members holds every person who is or was in it.
type LedgerFacts struct {
	Fund, Advances int64
	Members        map[string]domain.Figures
}

// Tx is the transactional part of Store. Lock order is always user, then invite, then Space.
// AuditEntry is one row of the Space activity log. It holds ids and a closed action code, never names or text.
type AuditEntry struct {
	SpaceID  string
	ActorID  string
	Action   string // for example space.create, member.join
	Entity   string
	EntityID string // empty for none
	// Meta holds ids and codes only (closed key list in the schema), never names, notes or amounts.
	Meta map[string]string
	At   time.Time
}

type Tx interface {
	// LockUser serialises work that counts a user's Spaces (the per-user limit).
	LockUser(ctx context.Context, userID string) error
	// LockSpace serialises membership changes of one Space (the member cap).
	LockSpace(ctx context.Context, spaceID string) error
	SpaceByID(ctx context.Context, id string) (SpaceRow, bool, error)
	// InsertSpace inserts and returns the id. inserted is false when the id exists (ON CONFLICT DO NOTHING).
	InsertSpace(ctx context.Context, s NewSpace) (id string, inserted bool, err error)
	CountUserSpaces(ctx context.Context, userID string) (int, error)
	CountMembers(ctx context.Context, spaceID string) (int, error)
	IsMember(ctx context.Context, spaceID, userID string) (bool, error)
	// AddMember inserts a fresh active membership. false when an active one already exists.
	AddMember(ctx context.Context, spaceID, userID string, role domain.Role, collector bool, now time.Time) (bool, error)
	// InviteForUpdate locks the invite row found by token hash.
	InviteForUpdate(ctx context.Context, hash []byte) (InviteRow, bool, error)
	// ConsumeInviteUse adds one use if the invite is still usable. false when it is not.
	ConsumeInviteUse(ctx context.Context, inviteID string, now time.Time) (bool, error)
	// Audit appends one activity log row in the same transaction.
	Audit(ctx context.Context, a AuditEntry) error
	// Rename sets the Space name.
	Rename(ctx context.Context, spaceID, name string) error
	// ActiveRole returns the active role of a user in the Space. false when not an active member.
	ActiveRole(ctx context.Context, spaceID, userID string) (domain.Role, bool, error)
	// SetRole changes the role of an active member. false when there is no active membership.
	SetRole(ctx context.Context, spaceID, userID string, role domain.Role, now time.Time) (bool, error)
	// Leave ends the active membership (status removed, left_at set). History and shares stay. false when none.
	Leave(ctx context.Context, spaceID, userID string, now time.Time) (bool, error)
	// CancelRequestsOf closes every open request the user started or is the target of (reason requester_left or target_left).
	CancelRequestsOf(ctx context.Context, spaceID, userID string, now time.Time) error
	// SpaceView is the Space as seen by userID inside the transaction.
	SpaceView(ctx context.Context, userID, spaceID string) (domain.Space, bool, error)
}
