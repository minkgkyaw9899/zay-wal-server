package postgres

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Security review L3: a cancelled request is not an outage, and a lock or statement timeout is 503.
func TestIsUnavailableClasses(t *testing.T) {
	if IsUnavailable(fmt.Errorf("x: %w", context.Canceled)) {
		t.Fatal("a client disconnect must not be reported as unavailable")
	}
	if !IsCanceled(fmt.Errorf("x: %w", context.Canceled)) || IsCanceled(context.DeadlineExceeded) {
		t.Fatal("IsCanceled")
	}
	for _, c := range []string{"55P03", "57014", "08006", "53300"} {
		if !IsUnavailable(&pgconn.PgError{Code: c}) {
			t.Fatalf("%s should be unavailable", c)
		}
	}
	if IsUnavailable(&pgconn.PgError{Code: "23505"}) {
		t.Fatal("a unique violation is not an outage")
	}
}
