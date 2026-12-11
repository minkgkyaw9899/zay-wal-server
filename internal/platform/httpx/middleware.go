package httpx

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/idgen"
)

// Envelope is the outermost (Pre) middleware. It assigns the request id, adds
// security headers, recovers panics, writes every error as an envelope (so
// 404, 405, 413 and panics are covered) and logs one line per request.
// The log line holds request id, method, route template, status and duration only.
func Envelope(log *slog.Logger, bodyLimit int64, hsts bool) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) (err error) {
			start := time.Now()
			r := c.Request()
			id := r.Header.Get("X-Request-ID")
			if !idgen.SafeClientID(id) {
				id = idgen.RequestID()
			}
			c.Set(requestIDKey, id)

			h := c.Response().Header()
			h.Set("X-Request-ID", id)
			h.Set("Cache-Control", "no-store")
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			if hsts {
				h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
			}

			var panicked bool
			func() {
				defer func() {
					if rec := recover(); rec != nil {
						panicked = true
						// The panic value is not logged: it could carry personal data.
						log.Error("panic", "requestId", id, "type", fmt.Sprintf("%T", rec), "stack", string(debug.Stack()))
						err = NewError(500, CodeInternal, "Something went wrong.")
					}
				}()
				if r.ContentLength > bodyLimit {
					err = NewError(413, CodeTooLarge, "The request body is too large.")
					return
				}
				r.Body = http.MaxBytesReader(c.Response(), r.Body, bodyLimit)
				err = next(c)
			}()

			if err != nil {
				api, unexpected := classify(err)
				if unexpected && !panicked {
					log.Error("request failed", "requestId", id, "errorType", fmt.Sprintf("%T", errors.Unwrap(err)), "error", sanitize(err))
				}
				if api.Status == http.StatusMethodNotAllowed {
					if allow, ok := c.Get(echo.ContextKeyHeaderAllow).(string); ok && allow != "" {
						c.Response().Header().Set("Allow", allow)
					}
				}
				writeError(c, api)
			}

			status := 0
			if resp, uerr := echo.UnwrapResponse(c.Response()); uerr == nil {
				status = resp.Status
			}
			log.Info("request", "requestId", id, "method", r.Method, "route", c.Path(),
				"status", status, "durationMs", time.Since(start).Milliseconds())
			return nil
		}
	}
}

// sanitize keeps only the error text of infrastructure errors. Domain code
// must never put personal data in an error string.
func sanitize(err error) string { return err.Error() }

// NewRouter returns the router for the API. OPTIONS is not supported (native apps send no CORS preflight),
// so it answers like any other wrong method: 405 method_not_allowed in the envelope with an Allow header.
func NewRouter() echo.Router {
	return echo.NewRouter(echo.RouterConfig{
		OptionsMethodHandler: func(c *echo.Context) error {
			if allow, ok := c.Get(echo.ContextKeyHeaderAllow).(string); ok && allow != "" {
				c.Response().Header().Set("Allow", allow)
			}
			return NewError(http.StatusMethodNotAllowed, CodeMethod, "Method not allowed.")
		},
	})
}
