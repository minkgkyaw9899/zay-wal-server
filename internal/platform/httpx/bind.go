package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strings"
	"unicode"

	"github.com/go-playground/validator/v10"
	"github.com/labstack/echo/v5"
)

var validate = func() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	v.RegisterTagNameFunc(func(f reflect.StructField) string {
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name == "-" {
			return ""
		}
		return name
	})
	return v
}()

// Bind decodes one strict JSON object into dst: JSON content type, unknown
// fields rejected, no trailing data, size already limited by Envelope.
// It then validates struct tags and returns 400 validation_failed with
// details.fields on failure.
func Bind(c *echo.Context, dst any) error {
	r := c.Request()
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return NewError(http.StatusUnsupportedMediaType, CodeMediaType, "Content-Type must be application/json.")
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return NewError(http.StatusRequestEntityTooLarge, CodeTooLarge, "The request body is too large.")
		}
		return NewError(http.StatusBadRequest, CodeValidation, "The request body could not be read.")
	}
	// Go keeps the last duplicate key while a proxy or WAF may read the first: refuse the ambiguity.
	if hasDuplicateKeys(raw) {
		return NewError(http.StatusBadRequest, CodeValidation, "The request body has a duplicate key.")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return NewError(http.StatusBadRequest, CodeValidation, "The request body is not valid JSON.")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return NewError(http.StatusBadRequest, CodeValidation, "The request body must be a single JSON object.")
	}
	if err := validate.Struct(dst); err != nil {
		var ve validator.ValidationErrors
		if errors.As(err, &ve) {
			fields := make(map[string]string, len(ve))
			for _, fe := range ve {
				code := "invalid"
				if fe.Tag() == "required" {
					code = "required"
				}
				fields[fe.Field()] = code
			}
			return ValidationError(fields)
		}
		return NewError(http.StatusBadRequest, CodeValidation, "The request is not valid.")
	}
	return nil
}

// ValidationError builds the 400 validation_failed error with details.fields.
func ValidationError(fields map[string]string) *APIError {
	e := NewError(http.StatusBadRequest, CodeValidation, "One or more fields are not valid.")
	e.Details = map[string]any{"fields": fields}
	return e
}

// hasDuplicateKeys reports a repeated object key (case-insensitive, like Go's field matching) at any depth.
// Syntax errors return false here: the normal decoder reports them.
func hasDuplicateKeys(raw []byte) bool {
	type frame struct {
		obj       bool
		keys      map[string]bool
		expectKey bool
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var stack []frame
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{':
				stack = append(stack, frame{obj: true, keys: map[string]bool{}, expectKey: true})
			case '[':
				stack = append(stack, frame{})
			case '}', ']':
				stack = stack[:len(stack)-1]
				if n := len(stack); n > 0 && stack[n-1].obj {
					stack[n-1].expectKey = true // the child value is complete
				}
			}
			continue
		}
		n := len(stack)
		if n == 0 || !stack[n-1].obj {
			continue
		}
		top := &stack[n-1]
		if top.expectKey {
			key := foldKey(tok.(string))
			if top.keys[key] {
				return true
			}
			top.keys[key] = true
			top.expectKey = false
		} else {
			top.expectKey = true // scalar value consumed
		}
	}
}

// foldKey maps a key to one canonical form per simple-case-folding class (the matching rule of
// encoding/json), so "pa\u017Fsword" and "password", or the Kelvin sign and "k", collide.
func foldKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		min := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < min {
				min = f
			}
		}
		b.WriteRune(min)
	}
	return b.String()
}
