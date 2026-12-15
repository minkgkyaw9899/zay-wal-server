package domain

import "time"

// Code is a stable API error code (features/ledger/spec.md, features/spaces/spec.md). Never rename or repurpose one.
type Code string

const (
	CodeValidation      Code = "validation_failed"
	CodeForbidden       Code = "forbidden"
	CodeNotFound        Code = "not_found"
	CodeMemberNotFound  Code = "member_not_found"
	CodeVersionConflict Code = "version_conflict"
	CodeConflict        Code = "conflict"
	CodePeriodLocked    Code = "period_locked"
	CodeDateInFuture    Code = "date_in_future"
	CodeRateLimited     Code = "rate_limited"
	CodeUnavailable     Code = "unavailable"
)

// Error is a use case error. It never carries names, notes or amounts, except Current, which is the
// latest Expense for version_conflict (the contract puts it in details.current).
type Error struct {
	Code    Code
	Fields  map[string]string
	Current any
	Cause   error
	// RetryAfter is set for rate_limited.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return string(e.Code) }
func (e *Error) Unwrap() error { return e.Cause }

var (
	ErrForbidden      = &Error{Code: CodeForbidden}
	ErrNotFound       = &Error{Code: CodeNotFound}
	ErrMemberNotFound = &Error{Code: CodeMemberNotFound}
	ErrConflict       = &Error{Code: CodeConflict}
	ErrPeriodLocked   = &Error{Code: CodePeriodLocked}
	ErrDateInFuture   = &Error{Code: CodeDateInFuture}
)

func Validation(fields map[string]string) *Error { return &Error{Code: CodeValidation, Fields: fields} }

func VersionConflict(current any) *Error { return &Error{Code: CodeVersionConflict, Current: current} }

// ErrRateLimited is 429 with a Retry-After.
func ErrRateLimited(retryAfter time.Duration) *Error {
	return &Error{Code: CodeRateLimited, RetryAfter: retryAfter}
}

// Unavailable wraps a dependency failure. Checks are never skipped.
func Unavailable(cause error) *Error { return &Error{Code: CodeUnavailable, Cause: cause} }

// Role is a member's role in the Space (BUSINESS_LOGIC 3.1).
type Role string

const (
	RoleOwner  Role = "owner"
	RoleEditor Role = "editor"
	RoleViewer Role = "viewer"
)

// CanEdit reports who may add, edit and delete expenses and attendance (3.3).
func (r Role) CanEdit() bool { return r == RoleOwner || r == RoleEditor }

// EditableFrom is the first day that accepts changes (6.4): the first of last month, or the last
// reset date if that is later. A day is editable when it is on or after this and not after today.
func EditableFrom(today Day, reset *Reset) Day {
	from := (today.Month() - 1).First()
	if reset != nil && reset.Date > from {
		from = reset.Date
	}
	return from
}

// CheckEditable applies the edit window to one date. It returns nil when the date is editable.
func CheckEditable(date, today, editableFrom Day) *Error {
	if date > today {
		return ErrDateInFuture
	}
	if date < editableFrom {
		return ErrPeriodLocked
	}
	return nil
}

// MaxAmount is the largest amount accepted from a client (the schema CHECK uses the same cap).
const MaxAmount int64 = 1_000_000_000_000

// MaxNoteRunes is the note limit (5.2).
const MaxNoteRunes = 200

// Clock is the injected time source.
type Clock interface{ Now() time.Time }
