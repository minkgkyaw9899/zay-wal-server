package domain

import "time"

// Code is a stable API error code (features/spaces/spec.md Slice 4). Never rename or repurpose one.
type Code string

const (
	CodeValidation      Code = "validation_failed" // 400
	CodeForbidden       Code = "forbidden"         // 403
	CodeNotAVoter       Code = "not_a_voter"       // 403
	CodeNotFound        Code = "not_found"         // 404
	CodeMemberNotFound  Code = "member_not_found"  // 404
	CodeConflict        Code = "conflict"          // 409
	CodeRequestExists   Code = "request_exists"    // 409
	CodeRequestClosed   Code = "request_closed"    // 409
	CodeAlreadyVoted    Code = "already_voted"     // 409
	CodeDeleteBlocked   Code = "delete_blocked"    // 409, details.reasons
	CodeVersionConflict Code = "version_conflict"  // 409
	CodePeriodLocked    Code = "period_locked"     // 422
	CodeDateInFuture    Code = "date_in_future"    // 422
	CodeOwnerRoleLocked Code = "owner_role_locked" // 403
	CodeRateLimited     Code = "rate_limited"      // 429
	CodeUnavailable     Code = "unavailable"       // 503
)

// Error is a domain error. It never carries names, notes, amounts or ids.
type Error struct {
	Code       Code
	RetryAfter time.Duration
	Fields     map[string]string
	Reasons    []string // delete_blocked
	Cause      error
}

func (e *Error) Error() string { return string(e.Code) }
func (e *Error) Unwrap() error { return e.Cause }

var (
	ErrForbidden       = &Error{Code: CodeForbidden}
	ErrNotAVoter       = &Error{Code: CodeNotAVoter}
	ErrNotFound        = &Error{Code: CodeNotFound}
	ErrMemberNotFound  = &Error{Code: CodeMemberNotFound}
	ErrConflict        = &Error{Code: CodeConflict}
	ErrRequestExists   = &Error{Code: CodeRequestExists}
	ErrRequestClosed   = &Error{Code: CodeRequestClosed}
	ErrAlreadyVoted    = &Error{Code: CodeAlreadyVoted}
	ErrVersionConflict = &Error{Code: CodeVersionConflict}
	ErrPeriodLocked    = &Error{Code: CodePeriodLocked}
	ErrDateInFuture    = &Error{Code: CodeDateInFuture}
	ErrOwnerRoleLocked = &Error{Code: CodeOwnerRoleLocked}
)

func ErrValidation(fields map[string]string) *Error {
	return &Error{Code: CodeValidation, Fields: fields}
}
func ErrDeleteBlocked(reasons []string) *Error {
	return &Error{Code: CodeDeleteBlocked, Reasons: reasons}
}
func ErrRateLimited(retryAfter time.Duration) *Error {
	return &Error{Code: CodeRateLimited, RetryAfter: retryAfter}
}

// Unavailable wraps a dependency failure (Postgres, Valkey). Checks are never skipped.
func Unavailable(cause error) *Error { return &Error{Code: CodeUnavailable, Cause: cause} }
