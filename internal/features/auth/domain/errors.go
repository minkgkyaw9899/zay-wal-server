package domain

import (
	"errors"
	"time"
)

// Code is a stable API error code. Never rename or repurpose one.
type Code string

const (
	CodeValidation         Code = "validation_failed"
	CodeWeakPassword       Code = "weak_password"
	CodeOTPExpired         Code = "otp_expired"
	CodeOTPInvalid         Code = "otp_invalid"
	CodeOTPLocked          Code = "otp_locked"
	CodeRateLimited        Code = "rate_limited"
	CodeInvalidCredentials Code = "invalid_credentials"
	CodeTokenInvalid       Code = "token_invalid"
	CodeTokenExpired       Code = "token_expired"
	CodeConflict           Code = "conflict"
	CodeUnavailable        Code = "unavailable"
)

// Error is a domain error. It never carries personal data.
type Error struct {
	Code         Code
	AttemptsLeft *int
	RetryAfter   time.Duration
	Fields       map[string]string
	// Gone marks an expired one-time artefact (HTTP 410) as opposed to an
	// expired session credential (HTTP 401).
	Gone  bool
	Cause error
}

func (e *Error) Error() string { return string(e.Code) }
func (e *Error) Unwrap() error { return e.Cause }

var (
	ErrWeakPassword       = &Error{Code: CodeWeakPassword}
	ErrOTPExpired         = &Error{Code: CodeOTPExpired}
	ErrOTPLocked          = &Error{Code: CodeOTPLocked}
	ErrInvalidCredentials = &Error{Code: CodeInvalidCredentials}
	ErrTokenInvalid       = &Error{Code: CodeTokenInvalid}
	// ErrVerificationExpired: registration or reset token missing, expired or used (410).
	ErrVerificationExpired = &Error{Code: CodeTokenExpired, Gone: true}
	// ErrRefreshExpired: refresh token past its lifetime (401).
	ErrRefreshExpired = &Error{Code: CodeTokenExpired}
	// ErrAccessExpired: access token past its lifetime (401), the client refreshes once and retries.
	ErrAccessExpired = &Error{Code: CodeTokenExpired}
	ErrConflict      = &Error{Code: CodeConflict}

	// Repository sentinels, not shown to clients.
	ErrUserNotFound = errors.New("user not found")
	ErrEmailTaken   = errors.New("email already registered")
)

func ErrValidation(fields map[string]string) *Error {
	return &Error{Code: CodeValidation, Fields: fields}
}

func ErrOTPInvalid(attemptsLeft int) *Error {
	return &Error{Code: CodeOTPInvalid, AttemptsLeft: &attemptsLeft}
}

func ErrRateLimited(retryAfter time.Duration) *Error {
	return &Error{Code: CodeRateLimited, RetryAfter: retryAfter}
}

// Unavailable wraps a dependency failure (Postgres, Valkey). Checks are never skipped.
func Unavailable(cause error) *Error { return &Error{Code: CodeUnavailable, Cause: cause} }
