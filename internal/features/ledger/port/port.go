// Package port defines the interfaces the ledger use cases depend on.
package port

import (
	"context"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
)

// Access is the caller's view of one Space. Found is false when the Space does not exist, is not
// active, or the caller is not an active member: all three answer 404 so nothing is revealed.
type Access struct {
	SpaceID  string
	Name     string // the stored Space name, compared with confirmName on reset. Never logged.
	Timezone string
	Currency string
	Role     domain.Role
}

// Stay is one membership row: joined at, and left at when removed. Instants, converted to days by the use case.
type Stay struct {
	From time.Time
	To   *time.Time
}

// MemberRow is one person who is or was in the Space. IDs are user ids.
type MemberRow struct {
	ID          string
	DisplayName string
	Role        domain.Role // role of the active membership, empty when not active
	Active      bool
	Stays       []Stay
}

type ExpenseRow struct {
	ID        string
	SpaceID   string
	Seq       int64
	Amount    int64
	Funding   domain.Funding
	PayerID   string
	Date      domain.Day
	Note      string
	Version   int
	Deleted   bool
	CreatedBy string
	UpdatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
}

type TopUpRow struct {
	ID         string
	SpaceID    string
	Seq        int64
	MemberID   string
	Amount     int64
	Date       domain.Day
	RecordedBy string
	CreatedAt  time.Time
}

type ResetRow struct {
	Seq   int64
	Date  domain.Day
	Left  int64
	Over  int64
	Note  string
	Taken time.Time
}

// Snapshot is everything the engine needs, read inside the write transaction (so consistent).
// Entries are limited to those recorded after the last reset or dated in or after the requested month.
type Snapshot struct {
	Members  []MemberRow
	Expenses []ExpenseRow
	TopUps   []TopUpRow
	Marks    []domain.Mark
	Reset    *ResetRow
}

// AuditEntry is one append-only audit row (BUSINESS_LOGIC 11). Meta holds ids and codes only, never
// names, notes or amounts, and only keys the schema allows.
type AuditEntry struct {
	SpaceID  string
	ActorID  string
	Action   string
	Entity   string
	EntityID string // empty for none
	Meta     map[string]string
	At       time.Time
}

// RateLimiter is an atomic fixed-window counter in Valkey. retryAfter > 0 means limited.
type RateLimiter interface {
	Hit(ctx context.Context, scope, subject string, max int, window time.Duration) (retryAfter time.Duration, err error)
}

// IDs creates server side ids for creates that carry none (UUID v4), injected so tests are deterministic.
type IDs interface{ NewID() string }

// Store is durable ledger storage. Implementations wrap dependency failures with domain.Unavailable.
type Store interface {
	// InTx runs fn in one transaction. An error from fn rolls everything back and is returned unchanged.
	InTx(ctx context.Context, fn func(Tx) error) error
	// Access is a lock free read: who the caller is in this Space. Used to refuse and rate limit before a transaction opens.
	Access(ctx context.Context, spaceID, userID string) (Access, bool, error)
	// ActivityPage is a plain read, with no Space lock. found is false when the caller is not an active member
	// of an active Space. Rows are newest first, ordered by (at, id) descending.
	ActivityPage(ctx context.Context, spaceID, userID string, q ActivityQuery) (rows []ActivityRow, found bool, err error)
	// Read runs fn on one consistent, read only snapshot with no Space lock. found is false (fn not called) when the
	// caller is not an active member of an active Space.
	Read(ctx context.Context, spaceID, userID string, fn func(acc Access, rx ReadTx) error) (found bool, err error)
}

// DayAgg is the live expense total and count of one day.
type DayAgg struct {
	Day   domain.Day
	Total int64
	Count int
}

// HistoryAgg is one History bucket as stored: Start is the bucket's first day (Monday, month or year start), unclipped.
type HistoryAgg struct {
	Start    domain.Day
	Spent    int64
	TopUps   int64
	Expenses int
}

// HistoryQuery asks for buckets that hold at least one live expense or top-up dated From to To, newest first.
// Before (when HasBefore) keeps only buckets starting strictly before it. Limit is the row cap.
type HistoryQuery struct {
	SpaceID   string
	From, To  domain.Day
	Group     domain.Group
	Before    domain.Day
	HasBefore bool
	Limit     int
}

// ReadTx is the read side. Every figure that can be summed in the database is summed there (GROUP BY on the
// (space_id, date) indexes), so a three year range never loads its rows.
type ReadTx interface {
	// Snapshot is the engine input, as in a write transaction.
	Snapshot(ctx context.Context, spaceID string, month domain.Month) (Snapshot, error)
	// Members is every person who is or was in the Space (names, roles, stays).
	Members(ctx context.Context, spaceID string) ([]MemberRow, error)
	// DaySnapshot is the engine input for the split of one day: members, that day's expenses and that day's marks only.
	DaySnapshot(ctx context.Context, spaceID string, day domain.Day) (Snapshot, error)
	// ExpensesOn lists one day's live expenses, oldest first (recording order), at most limit.
	ExpensesOn(ctx context.Context, spaceID string, day domain.Day, limit int) ([]ExpenseRow, error)
	// TopUpsSinceReset lists top-ups recorded after the last reset, newest first, at most limit.
	TopUpsSinceReset(ctx context.Context, spaceID string, limit int) ([]TopUpRow, error)
	// DayTotals sums live expenses per day from..to. payerID empty means everyone. Only days with an expense are returned.
	DayTotals(ctx context.Context, spaceID string, from, to domain.Day, payerID string) ([]DayAgg, error)
	// HistoryTotal sums live expenses and top-ups dated from..to.
	HistoryTotal(ctx context.Context, spaceID string, from, to domain.Day) (spent, topUps int64, expenses int, err error)
	HistoryPage(ctx context.Context, q HistoryQuery) ([]HistoryAgg, error)
	// Resets lists the resets dated from..to, newest first.
	Resets(ctx context.Context, spaceID string, from, to domain.Day) ([]ResetRow, error)
}

// ActivityQuery asks for at most Limit rows not older than Since, and strictly before the (BeforeAt, BeforeID)
// position when BeforeID is not empty.
type ActivityQuery struct {
	Since    time.Time
	BeforeAt time.Time
	BeforeID string
	Limit    int
}

// ActivityRow is one logged action. It carries no detail on purpose: no amounts, notes or titles.
type ActivityRow struct {
	ID        string
	ActorID   string
	ActorName string
	Action    string
	At        time.Time
}

// Tx is the transactional part of Store. Every write begins with LockSpace, so writes to one Space
// are serialised and recording order (seq) is exact.
type Tx interface {
	// LockSpace takes the same per Space lock the membership code uses.
	LockSpace(ctx context.Context, spaceID string) error
	Access(ctx context.Context, spaceID, userID string) (Access, bool, error)
	// Member returns one person of the Space, active or not. false when the user was never a member.
	Member(ctx context.Context, spaceID, userID string) (MemberRow, bool, error)
	LastReset(ctx context.Context, spaceID string) (*ResetRow, error)
	// InsertReset stores a reset with ON CONFLICT DO NOTHING and returns its id. inserted is false when the seq is taken.
	InsertReset(ctx context.Context, spaceID string, r ResetRow, by string) (id string, inserted bool, err error)
	// NextSeq increments and returns the Space's recording counter.
	NextSeq(ctx context.Context, spaceID string) (int64, error)

	// ExpenseByID looks an expense up by id inside one Space. Client ids are unique per Space, never global.
	ExpenseByID(ctx context.Context, spaceID, id string) (ExpenseRow, bool, error)
	// InsertExpense inserts with ON CONFLICT DO NOTHING. false when the id exists.
	InsertExpense(ctx context.Context, e ExpenseRow) (bool, error)
	// UpdateExpense writes the editable fields and bumps the version, only if the stored version equals e.Version-1.
	// false when the version is stale.
	UpdateExpense(ctx context.Context, e ExpenseRow) (bool, error)
	// SetExpenseDeleted soft deletes or restores, only if the stored version equals expectedVersion.
	SetExpenseDeleted(ctx context.Context, id, spaceID string, expectedVersion int, deleted bool, by string, at time.Time) (bool, error)

	TopUpByID(ctx context.Context, spaceID, id string) (TopUpRow, bool, error)
	InsertTopUp(ctx context.Context, t TopUpRow) (bool, error)

	UpsertAttendance(ctx context.Context, spaceID, userID string, day domain.Day, present bool, by string, at time.Time) error

	Snapshot(ctx context.Context, spaceID string, month domain.Month) (Snapshot, error)
	InsertAudit(ctx context.Context, a AuditEntry) error
}
