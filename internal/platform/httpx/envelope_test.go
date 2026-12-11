package httpx

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
)

type body struct {
	Email string `json:"email" validate:"required,max=20"`
}

func newApp(limit int64) *echo.Echo {
	e := echo.NewWithConfig(echo.Config{Router: NewRouter()})
	e.Pre(Envelope(slog.New(slog.NewJSONHandler(io.Discard, nil)), limit, false))
	e.POST("/ok", func(c *echo.Context) error {
		var b body
		if err := Bind(c, &b); err != nil {
			return err
		}
		return OK(c, 200, struct{}{})
	})
	e.GET("/panic", func(c *echo.Context) error { panic("boom with demo@example.com") })
	e.GET("/boom", func(c *echo.Context) error { return io.ErrUnexpectedEOF })
	return e
}

func call(e *echo.Echo, method, path, ctype, payload string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(payload))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestEnvelopeEveryResponse(t *testing.T) {
	e := newApp(64)
	cases := []struct {
		name, method, path, ctype, payload string
		status                             int
		code                               string
	}{
		{"success", "POST", "/ok", "application/json", `{"email":"a@b.co"}`, 200, ""},
		{"validation missing", "POST", "/ok", "application/json", `{}`, 400, "validation_failed"},
		{"validation unknown field", "POST", "/ok", "application/json", `{"email":"a","x":1}`, 400, "validation_failed"},
		{"validation trailing data", "POST", "/ok", "application/json", `{"email":"a"}{"email":"b"}`, 400, "validation_failed"},
		{"wrong content type", "POST", "/ok", "text/plain", `{}`, 415, "unsupported_media_type"},
		{"not found", "GET", "/nope", "", "", 404, "not_found"},
		{"method not allowed", "GET", "/ok", "", "", 405, "method_not_allowed"},
		{"body too large", "POST", "/ok", "application/json", `{"email":"` + strings.Repeat("a", 200) + `"}`, 413, "payload_too_large"},
		{"panic", "GET", "/panic", "", "", 500, "internal_error"},
		{"unexpected error", "GET", "/boom", "", "", 500, "internal_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := call(e, tc.method, tc.path, tc.ctype, tc.payload)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d, body %s", rec.Code, tc.status, rec.Body)
			}
			var got struct {
				Success bool           `json:"success"`
				Data    map[string]any `json:"data"`
				Error   *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
				Meta struct {
					RequestID string `json:"requestId"`
				} `json:"meta"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("body is not JSON: %v: %s", err, rec.Body)
			}
			if got.Meta.RequestID == "" || rec.Header().Get("X-Request-ID") != got.Meta.RequestID {
				t.Fatalf("missing or mismatched request id: %s", rec.Body)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("missing Cache-Control: no-store")
			}
			if tc.code == "" {
				if !got.Success || got.Data == nil {
					t.Fatalf("bad success envelope: %s", rec.Body)
				}
				return
			}
			if got.Success || got.Error == nil || got.Error.Code != tc.code {
				t.Fatalf("want error code %s, got %s", tc.code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "demo@example.com") {
				t.Fatal("panic value leaked into the response")
			}
		})
	}
}

func TestClientRequestIDRules(t *testing.T) {
	e := newApp(64)
	req := httptest.NewRequest("GET", "/nope", nil)
	req.Header.Set("X-Request-ID", "bad id\r\nX-Evil: 1")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if strings.ContainsAny(rec.Header().Get("X-Request-ID"), " \r\n") || rec.Header().Get("X-Evil") != "" {
		t.Fatal("unsafe request id was echoed")
	}
	req = httptest.NewRequest("GET", "/nope", nil)
	req.Header.Set("X-Request-ID", "client-id-12345")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Header().Get("X-Request-ID") != "client-id-12345" {
		t.Fatal("safe client request id should be kept")
	}
	var _ = http.StatusOK
}

// Bug: an oversize body with no Content-Length (chunked, HTTP/2) must still be 413.
func TestBodyTooLargeWithoutContentLength(t *testing.T) {
	e := newApp(64)
	req := httptest.NewRequest("POST", "/ok", strings.NewReader(`{"email":"`+strings.Repeat("a", 500)+`"}`))
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != 413 || !strings.Contains(rec.Body.String(), "payload_too_large") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

func TestDuplicateJSONKeysRejected(t *testing.T) {
	e := newApp(1 << 10)
	for _, payload := range []string{
		`{"email":"a@b.co","email":"c@d.co"}`,
		`{"email":"a@b.co","email":"a@b.co"}`,
	} {
		rec := call(e, "POST", "/ok", "application/json", payload)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "validation_failed") {
			t.Fatalf("%s: got %d %s", payload, rec.Code, rec.Body)
		}
	}
	if rec := call(e, "POST", "/ok", "application/json", `{"email":"a@b.co"}`); rec.Code != 200 {
		t.Fatalf("single key must still work: %d %s", rec.Code, rec.Body)
	}
}

func TestMethodNotAllowedSendsAllowHeader(t *testing.T) {
	e := newApp(64)
	rec := call(e, "GET", "/ok", "", "")
	if rec.Code != 405 || !strings.Contains(rec.Header().Get("Allow"), "POST") {
		t.Fatalf("405 needs Allow: POST, got %d %q", rec.Code, rec.Header().Get("Allow"))
	}
}

// L-3: the duplicate-key check must fold keys the way encoding/json matches them (simple case folding).
func TestDuplicateKeysFoldLikeTheDecoder(t *testing.T) {
	e := newApp(1 << 10)
	for _, payload := range []string{
		"{\"email\":\"a@b.co\",\"\u212Amail\":\"c@d.co\"}", // Kelvin sign folds to k
		"{\"email\":\"a@b.co\",\"EMAIL\":\"c@d.co\"}",
		"{\"e\\u006dail\":\"a@b.co\",\"email\":\"c@d.co\"}", // escaped key
	} {
		rec := call(e, "POST", "/ok", "application/json", payload)
		if rec.Code != 400 {
			t.Fatalf("%s: got %d %s", payload, rec.Code, rec.Body)
		}
	}
	for _, folded := range []string{"pa\u017Fsword", "\u017Fecret"} { // long s folds to s
		if !hasDuplicateKeys([]byte("{\"" + folded + "\":1,\"" + strings.NewReplacer("\u017F", "s").Replace(folded) + "\":2}")) {
			t.Fatalf("%q was not seen as the same key as its ASCII form", folded)
		}
	}
}

// L-5: no bare 204. OPTIONS gets the envelope like everything else.
func TestOptionsAnswersWithTheEnvelope(t *testing.T) {
	e := newApp(64)
	rec := call(e, "OPTIONS", "/ok", "", "")
	if rec.Code != 405 || !strings.Contains(rec.Body.String(), `"method_not_allowed"`) || rec.Header().Get("Allow") == "" {
		t.Fatalf("got %d allow=%q %s", rec.Code, rec.Header().Get("Allow"), rec.Body)
	}
}
