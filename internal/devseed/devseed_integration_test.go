//go:build integration

package devseed

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/adapter/crypto"
	pg "github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

// Uses the real argon2id hasher: a fake hash would poison the seeded accounts on a fresh dev DB (ON CONFLICT keeps the first hash).
// D4: a second run adds nothing, and a run after the first leaves exactly the planned rows.
func TestD4_SeedTwiceIsIdempotent(t *testing.T) {
	ctx := context.Background()
	db, err := pg.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := Run(ctx, db, crypto.NewArgon2id(1), "local", "Demo-Pass-1234", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	res, err := Run(ctx, db, crypto.NewArgon2id(1), "local", "Demo-Pass-1234", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if res != (Result{}) {
		t.Fatalf("second run added rows: %+v", res)
	}
	var owners int
	if err := db.GetContext(ctx, &owners, `SELECT count(*) FROM memberships WHERE role='owner' AND status='active' AND space_id = ANY($1)`,
		[]string{Plan().Spaces[0].ID, Plan().Spaces[1].ID, Plan().Spaces[2].ID}); err != nil {
		t.Fatal(err)
	}
	if owners != 3 {
		t.Fatalf("want 3 owners, got %d", owners)
	}
}
