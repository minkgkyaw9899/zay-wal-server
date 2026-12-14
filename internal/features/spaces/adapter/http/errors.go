package http

import (
	"errors"
	nethttp "net/http"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
)

var messages = map[domain.Code]string{
	domain.CodeValidation:   "One or more fields are not valid.",
	domain.CodeForbidden:    "You are not allowed to do this.",
	domain.CodeNotFound:     "Not found.",
	domain.CodeConflict:     "The request conflicts with the current state.",
	domain.CodeInviteBad:    "The invite is not valid.",
	domain.CodeInviteExpiry: "The invite has expired.",
	domain.CodeSpaceFull:    "The space is full.",
	domain.CodeSpaceLimit:   "You have reached the space limit.",
	domain.CodeRateLimited:  "Too many requests. Try again later.",
	domain.CodeUnavailable:  "The service is temporarily unavailable.",

	domain.CodeMemberNotFound:    "Member not found.",
	domain.CodeOwnerRoleLocked:   "The Owner role can only move by an ownership transfer.",
	domain.CodeOwnerMustTransfer: "Transfer ownership before leaving.",
}

// mapError is the one place where Spaces domain errors become envelope errors.
// Anything that is not a domain error is returned unchanged and ends as 500 internal_error.
func mapError(err error) error {
	var de *domain.Error
	if !errors.As(err, &de) {
		return err
	}
	e := &httpx.APIError{Code: string(de.Code), Message: messages[de.Code]}
	switch de.Code {
	case domain.CodeValidation:
		e.Status = nethttp.StatusBadRequest
		if de.Fields != nil {
			e.Details = map[string]any{"fields": de.Fields}
		}
	case domain.CodeForbidden, domain.CodeOwnerRoleLocked:
		e.Status = nethttp.StatusForbidden
	case domain.CodeOwnerMustTransfer:
		e.Status = nethttp.StatusUnprocessableEntity
	case domain.CodeNotFound, domain.CodeInviteBad, domain.CodeMemberNotFound:
		e.Status = nethttp.StatusNotFound
	case domain.CodeInviteExpiry:
		e.Status = nethttp.StatusGone
	case domain.CodeConflict, domain.CodeSpaceFull, domain.CodeSpaceLimit:
		e.Status = nethttp.StatusConflict
	case domain.CodeRateLimited:
		e.Status = nethttp.StatusTooManyRequests
		secs := int(de.RetryAfter.Seconds())
		if secs < 1 {
			secs = 1
		}
		e.RetryAfter = secs
		e.Details = map[string]any{"retryAfter": secs}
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
