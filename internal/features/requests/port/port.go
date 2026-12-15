// Package port defines the interfaces the requests use cases depend on.
package port

import (
	"context"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
)

// RateLimiter is an atomic fixed-window counter in Valkey. retryAfter > 0 means limited.
type RateLimiter interface {
	Hit(ctx context.Context, scope, subject string, max int, window time.Duration) (retryAfter time.Duration, err error)
}

// Clock is the injected time source.
type Clock interface{ Now() time.Time }

// Access is the caller's view of one Space. Found is false when the Space does not exist, is not active, or the
// caller is not an active member: all three answer 404 so nothing is revealed.
type Access struct {
	SpaceID   string
	SpaceName string
	Role      domain.Role
}

// Item is one stored request with the votes cast on it and the active members of its Space.
type Item struct {
	Request domain.Request
	Votes   map[string]domain.Vote
	Members []domain.Member
	// TargetExpense names the expense of an expense_delete request (also after it was deleted), nil for other types.
	TargetExpense *ExpenseBrief
}

// ExpenseBrief is the read-only summary an approver sees. Members can already read this expense, nothing new is exposed.
type ExpenseBrief struct {
	Date   string // YYYY-MM-DD
	Amount int64
	Note   string // empty means none
}

// Expired is one request the expiry closed.
type Expired struct{ ID, SpaceID string }

// AuditEntry is one append only row (ids and codes only, closed key list in the schema).
type AuditEntry struct {
	SpaceID  string
	ActorID  string
	Action   string
	Entity   string
	EntityID string // empty for none
	Meta     map[string]string
	At       time.Time
}

// ExpenseState is what the expense_delete rules need to know about the target expense.
type ExpenseState struct {
	Version int
	Deleted bool
	Date    string // YYYY-MM-DD, for the activity row
	// Window is "" when the expense date is editable (6.4), or the code period_locked or date_in_future.
	Window string
}

// Store is durable request storage. Implementations wrap dependency failures with domain.Unavailable.
type Store interface {
	// InTx runs fn in one transaction. An error from fn rolls everything back and is returned unchanged.
	InTx(ctx context.Context, fn func(Tx) error) error
	// Access is a lock free read: the caller's role in an active Space.
	Access(ctx context.Context, spaceID, userID string) (Access, bool, error)
	// Expire closes open requests past their time (status expired, reason expired) with FOR UPDATE SKIP LOCKED, so a
	// sweep never waits for a vote and two instances never double process. spaceID or userID narrow it (empty means
	// everything). It never touches a request another transaction holds.
	Expire(ctx context.Context, now time.Time, spaceID, userID string, limit int) ([]Expired, error)
	// List returns the open requests of a Space, or those closed at or after closedSince, newest first.
	List(ctx context.Context, spaceID string, open bool, closedSince time.Time) ([]Item, error)
	// OpenFor returns every open request in the active Spaces of a user.
	OpenFor(ctx context.Context, userID string) ([]Item, error)
	// Names maps user ids to display names (personal data, never logged).
	Names(ctx context.Context, ids []string) (map[string]string, error)
}

// Tx is the transactional part of Store. Every write begins with LockSpace: the same key the ledger and the Spaces
// membership code use, so a vote that changes membership cannot interleave with a ledger write.
type Tx interface {
	LockSpace(ctx context.Context, spaceID string) error
	Access(ctx context.Context, spaceID, userID string) (Access, bool, error)
	// Members lists the active members of an active Space.
	Members(ctx context.Context, spaceID string) ([]domain.Member, error)
	// RequestByID finds a request in any Space (for the idempotency comparison).
	RequestByID(ctx context.Context, id string) (domain.Request, bool, error)
	// RequestForUpdate locks the request row. false when it is not in that Space.
	RequestForUpdate(ctx context.Context, spaceID, id string) (domain.Request, bool, error)
	// InsertRequest uses ON CONFLICT DO NOTHING. false when the id or an open duplicate exists.
	InsertRequest(ctx context.Context, r domain.Request) (bool, error)
	Votes(ctx context.Context, requestID string) (map[string]domain.Vote, error)
	// SetVote inserts a vote or moves approve to reject.
	SetVote(ctx context.Context, requestID, voterID string, v domain.Vote, now time.Time) error
	// CloseRequest ends an open request. false when it was not open.
	CloseRequest(ctx context.Context, id string, status domain.Status, reason string, needed int, now time.Time) (bool, error)

	// RemoveMember makes an active membership removed with left_at set. History stays. false when not active.
	RemoveMember(ctx context.Context, spaceID, userID string, now time.Time) (bool, error)
	SetRole(ctx context.Context, spaceID, userID string, role domain.Role) (bool, error)
	// CloseInvolving closes the other open requests the user started or is the target of (they cannot be decided any more).
	CloseInvolving(ctx context.Context, spaceID, userID, exceptID, reason string, now time.Time) error
	// CloseAllOpen closes every other open request of the Space (the Space was deleted).
	CloseAllOpen(ctx context.Context, spaceID, exceptID, reason string, now time.Time) error
	// MarkSpaceDeleted sets status pending_deletion and deleted_at. The purge job is not built.
	MarkSpaceDeleted(ctx context.Context, spaceID string, now time.Time) (bool, error)

	// ExpenseState reads the expense and applies the edit window of 6.4 in the Space timezone.
	ExpenseState(ctx context.Context, spaceID, expenseID string, now time.Time) (ExpenseState, bool, error)
	// SoftDeleteExpense deletes like the ledger delete: deleted_at set, version + 1, only if the stored version
	// equals expectedVersion. false when it is stale.
	SoftDeleteExpense(ctx context.Context, spaceID, expenseID string, expectedVersion int, by string, now time.Time) (bool, error)

	// DeleteReasons applies the delete rules of BUSINESS_LOGIC 10.2 to the Space, reading on this transaction's own
	// connection (never another one from the pool). A non empty list blocks a delete request. It is a safety rail,
	// not an approval, so it applies to the Owner too.
	DeleteReasons(ctx context.Context, spaceID string) ([]string, error)

	Audit(ctx context.Context, a AuditEntry) error
	// Item loads one request with its votes and the active members.
	Item(ctx context.Context, spaceID, id string) (Item, bool, error)
	Names(ctx context.Context, ids []string) (map[string]string, error)
}
