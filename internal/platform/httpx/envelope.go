// Package httpx holds the response envelope from zaywal-docs/api/CONVENTIONS.md,
// error mapping and the shared HTTP middleware.
package httpx

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/labstack/echo/v5"
)

const (
	requestIDKey = "requestId"
	userIDKey    = "userId"
)

// SetUserID stores the authenticated user id for the rest of the request.
func SetUserID(c *echo.Context, id string) { c.Set(userIDKey, id) }

// UserID returns the authenticated user id, or "" on a route without the auth middleware.
func UserID(c *echo.Context) string {
	v, _ := c.Get(userIDKey).(string)
	return v
}

// APIError is an error that already knows its envelope form.
type APIError struct {
	Status     int
	Code       string
	Message    string
	Details    map[string]any
	RetryAfter int // seconds, sets the Retry-After header when > 0
}

func (e *APIError) Error() string { return e.Code }

// Error codes owned by the platform layer.
const (
	CodeValidation  = "validation_failed"
	CodeNotFound    = "not_found"
	CodeMethod      = "method_not_allowed"
	CodeTooLarge    = "payload_too_large"
	CodeMediaType   = "unsupported_media_type"
	CodeUnavailable = "unavailable"
	CodeInternal    = "internal_error"
	CodeForbidden   = "forbidden"
	CodeUnauth      = "token_invalid"
	CodeRateLimited = "rate_limited"
)

func NewError(status int, code, message string) *APIError {
	return &APIError{Status: status, Code: code, Message: message}
}

type meta struct {
	RequestID string `json:"requestId"`
}

type successBody struct {
	Success bool `json:"success"`
	Data    any  `json:"data"`
	Meta    meta `json:"meta"`
}

type errorDetail struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

type errorBody struct {
	Success bool        `json:"success"`
	Error   errorDetail `json:"error"`
	Meta    meta        `json:"meta"`
}

// RequestID returns the id of the current request.
func RequestID(c *echo.Context) string {
	if v, ok := c.Get(requestIDKey).(string); ok {
		return v
	}
	return ""
}

// OK writes a success envelope. data must be an object, use struct{}{} for none.
func OK(c *echo.Context, status int, data any) error {
	if data == nil {
		data = struct{}{}
	}
	return c.JSON(status, successBody{Success: true, Data: data, Meta: meta{RequestID(c)}})
}

func writeError(c *echo.Context, e *APIError) {
	if e.RetryAfter > 0 {
		c.Response().Header().Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	_ = c.JSON(e.Status, errorBody{
		Success: false,
		Error:   errorDetail{Code: e.Code, Message: e.Message, Details: e.Details},
		Meta:    meta{RequestID(c)},
	})
}

// classify turns any error into an APIError. The second result is true when
// the error was unexpected and must be logged.
func classify(err error) (*APIError, bool) {
	var api *APIError
	if errors.As(err, &api) {
		return api, api.Status >= 500
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return NewError(http.StatusRequestEntityTooLarge, CodeTooLarge, "The request body is too large."), false
	}
	var sc interface{ StatusCode() int }
	if errors.As(err, &sc) {
		switch sc.StatusCode() {
		case http.StatusNotFound:
			return NewError(404, CodeNotFound, "Not found."), false
		case http.StatusMethodNotAllowed:
			return NewError(405, CodeMethod, "Method not allowed."), false
		case http.StatusRequestEntityTooLarge:
			return NewError(413, CodeTooLarge, "The request body is too large."), false
		case http.StatusUnsupportedMediaType:
			return NewError(415, CodeMediaType, "Content-Type must be application/json."), false
		case http.StatusBadRequest:
			return NewError(400, CodeValidation, "The request is not valid."), false
		case http.StatusUnauthorized:
			return NewError(401, CodeUnauth, "Not signed in."), false
		case http.StatusForbidden:
			return NewError(403, CodeForbidden, "Not allowed."), false
		}
	}
	return NewError(500, CodeInternal, "Something went wrong."), true
}
