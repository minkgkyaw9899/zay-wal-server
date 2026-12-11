package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strings"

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
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return NewError(http.StatusRequestEntityTooLarge, CodeTooLarge, "The request body is too large.")
		}
		return NewError(http.StatusBadRequest, CodeValidation, "The request body is not valid JSON.")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return NewError(http.StatusRequestEntityTooLarge, CodeTooLarge, "The request body is too large.")
		}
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
