// Package domain holds the Spaces entities, validation and stable error codes.
package domain

import "time"

// Code is a stable API error code (features/spaces/spec.md). Never rename or repurpose one.
type Code string

const (
	CodeValidation   Code = "validation_failed"
	CodeForbidden    Code = "forbidden"
	CodeNotFound     Code = "not_found"
	CodeConflict     Code = "conflict"
	CodeInviteBad    Code = "invite_invalid"
	CodeInviteExpiry Code = "invite_expired"
	CodeSpaceFull    Code = "space_full"
	CodeSpaceLimit   Code = "space_limit_reached"
	CodeRateLimited  Code = "rate_limited"
	CodeUnavailable  Code = "unavailable"
)

// Error is a domain error. It never carries names, tokens or ids.
type Error struct {
	Code       Code
	RetryAfter time.Duration
	Fields     map[string]string
	Cause      error
}

func (e *Error) Error() string { return string(e.Code) }
func (e *Error) Unwrap() error { return e.Cause }

var (
	ErrForbidden     = &Error{Code: CodeForbidden}
	ErrNotFound      = &Error{Code: CodeNotFound}
	ErrConflict      = &Error{Code: CodeConflict}
	ErrInviteInvalid = &Error{Code: CodeInviteBad}
	ErrInviteExpired = &Error{Code: CodeInviteExpiry}
	ErrSpaceFull     = &Error{Code: CodeSpaceFull}
	ErrSpaceLimit    = &Error{Code: CodeSpaceLimit}
)

func ErrValidation(fields map[string]string) *Error {
	return &Error{Code: CodeValidation, Fields: fields}
}

func ErrRateLimited(retryAfter time.Duration) *Error {
	return &Error{Code: CodeRateLimited, RetryAfter: retryAfter}
}

// Unavailable wraps a dependency failure (Postgres, Valkey). Checks are never skipped.
func Unavailable(cause error) *Error { return &Error{Code: CodeUnavailable, Cause: cause} }
