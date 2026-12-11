// Package logger builds the process logger. Callers must never log emails,
// passwords, OTP codes, names or tokens.
package logger

import (
	"io"
	"log/slog"
)

// New returns a JSON slog logger.
func New(w io.Writer, env string) *slog.Logger {
	level := slog.LevelInfo
	if env == "local" {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level}))
}
