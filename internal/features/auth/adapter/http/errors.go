package http

import (
	"errors"
	nethttp "net/http"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
)

var messages = map[domain.Code]string{
	domain.CodeValidation:         "One or more fields are not valid.",
	domain.CodeWeakPassword:       "The password is too weak.",
	domain.CodeOTPExpired:         "The code has expired.",
	domain.CodeOTPInvalid:         "The code is not correct.",
	domain.CodeOTPLocked:          "Too many wrong codes. Request a new code.",
	domain.CodeRateLimited:        "Too many requests. Try again later.",
	domain.CodeInvalidCredentials: "Email or password is not correct.",
	domain.CodeTokenInvalid:       "The token is not valid.",
	domain.CodeTokenExpired:       "The token has expired.",
	domain.CodeConflict:           "The request conflicts with the current state.",
	domain.CodeUnavailable:        "The service is temporarily unavailable.",
}

// mapError is the one place where domain errors become envelope errors.
// Anything that is not a domain error is returned unchanged and ends as 500 internal_error.
func mapError(err error) error {
	var de *domain.Error
	if !errors.As(err, &de) {
		return err
	}
	e := &httpx.APIError{Code: string(de.Code), Message: messages[de.Code]}
	switch de.Code {
	case domain.CodeValidation, domain.CodeWeakPassword:
		e.Status = nethttp.StatusBadRequest
		if de.Fields != nil {
			e.Details = map[string]any{"fields": de.Fields}
		}
	case domain.CodeOTPExpired:
		e.Status = nethttp.StatusGone
	case domain.CodeOTPInvalid:
		e.Status = nethttp.StatusUnprocessableEntity
		if de.AttemptsLeft != nil {
			e.Details = map[string]any{"attemptsLeft": *de.AttemptsLeft}
		}
	case domain.CodeOTPLocked:
		e.Status = nethttp.StatusUnprocessableEntity
	case domain.CodeRateLimited:
		e.Status = nethttp.StatusTooManyRequests
		secs := int(de.RetryAfter.Seconds())
		if secs < 1 {
			secs = 1
		}
		e.RetryAfter = secs
		e.Details = map[string]any{"retryAfter": secs}
	case domain.CodeInvalidCredentials, domain.CodeTokenInvalid:
		e.Status = nethttp.StatusUnauthorized
	case domain.CodeTokenExpired:
		e.Status = nethttp.StatusUnauthorized
		if de.Gone {
			e.Status = nethttp.StatusGone
		}
	case domain.CodeConflict:
		e.Status = nethttp.StatusConflict
	case domain.CodeUnavailable:
		e.Status = nethttp.StatusServiceUnavailable
	default:
		return err
	}
	// Keep the cause for the server log. APIError.Error() prints only the code.
	if de.Cause != nil {
		return &loggedError{api: e, cause: de.Cause}
	}
	return e
}

// loggedError is an APIError whose cause is logged for 5xx, never sent to the client.
type loggedError struct {
	api   *httpx.APIError
	cause error
}

func (l *loggedError) Error() string { return l.api.Code + ": " + l.cause.Error() }
func (l *loggedError) Unwrap() error { return l.api }
