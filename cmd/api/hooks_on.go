//go:build panichook

package main

import "github.com/labstack/echo/v5"

// Dev only: proves that a panic still answers with the envelope.
func registerTestHooks(e *echo.Echo) {
	e.GET("/v1/_test/panic", func(*echo.Context) error { panic("forced panic for envelope proof") })
}
