//go:build integration

package devseed

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/adapter/crypto"
	ledgerids "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/adapter/ids"
	ledgerpg "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/adapter/postgres"
	ledgeruc "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/usecase"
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

type allowAll struct{}

func (allowAll) Hit(context.Context, string, string, int, time.Duration) (time.Duration, error) {
	return 0, nil
}

type nowClock struct{}

func (nowClock) Now() time.Time { return time.Now().UTC() }

// D8: the seeded ledger is valid for the real engine (a write recomputes the summary from every seeded row), a second
// run adds nothing, the history is long enough for the History tab, and the status colours differ between Spaces.
func TestD8_LedgerSeedIsIdempotentAndEngineValid(t *testing.T) {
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
	if err != nil || res.Entries != 0 || res.Users != 0 {
		t.Fatalf("second run must add nothing: %+v %v", res, err)
	}
	var expenses, topups, resets, absences, audits int
	for q, dst := range map[string]*int{
		`SELECT count(*) FROM expenses WHERE space_id = '5eed0004-0000-4000-8000-000000000004'`:       &expenses,
		`SELECT count(*) FROM topups WHERE space_id = '5eed0004-0000-4000-8000-000000000004'`:         &topups,
		`SELECT count(*) FROM balance_resets WHERE space_id = '5eed0004-0000-4000-8000-000000000004'`: &resets,
		`SELECT count(*) FROM attendance WHERE space_id = '5eed0004-0000-4000-8000-000000000004'`:     &absences,
		`SELECT count(*) FROM audit_log WHERE space_id = '5eed0004-0000-4000-8000-000000000004'`:      &audits,
	} {
		if err := db.GetContext(ctx, dst, q); err != nil {
			t.Fatal(err)
		}
	}
	if expenses < 45 || topups != 7 || resets != 1 || absences != 4 || audits < expenses+topups+resets+absences {
		t.Fatalf("expenses %d topups %d resets %d absences %d audit %d", expenses, topups, resets, absences, audits)
	}
	big := ledgeruc.Rule{Max: 1 << 30, Window: time.Minute}
	svc := ledgeruc.New(ledgeruc.Deps{Store: ledgerpg.New(db), Clock: nowClock{}, IDs: ledgerids.Gen{}, Limiter: allowAll{}}, ledgeruc.Config{WriteUser: big, WriteSpace: big})
	var demo string
	if err := db.GetContext(ctx, &demo, `SELECT id::text FROM users WHERE email = 'demo@example.com'`); err != nil {
		t.Fatal(err)
	}
	// Read only: Summary replays every seeded row through the real engine and writes nothing into the seeded Spaces.
	r, err := svc.Summary(ctx, demo, "5eed0004-0000-4000-8000-000000000004", "")
	if err != nil {
		t.Fatalf("engine refused the seeded ledger: %v", err)
	}
	if r.Status.Over != 0 || r.Status.Left <= 0 || r.LastReset == nil || len(r.Days) == 0 {
		t.Fatalf("Ledger Demo must be green with a reset marker: %+v", r)
	}
	r2, err := svc.Summary(ctx, demo, "5eed0001-0000-4000-8000-000000000001", "")
	if err != nil || r2.Status.Over <= 0 {
		t.Fatalf("Our House must be red (no top-up): %+v %v", r2.Status, err)
	}
}

// D9: the seed dates are relative to now, so a rerun on a later day must still add nothing (no second reset, no new absences).
func TestD9_SeedOnALaterDayAddsNothing(t *testing.T) {
	ctx := context.Background()
	db, err := pg.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := Run(ctx, db, crypto.NewArgon2id(1), "local", "Demo-Pass-1234", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	res, err := Run(ctx, db, crypto.NewArgon2id(1), "local", "Demo-Pass-1234", time.Now().UTC().AddDate(0, 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	if res != (Result{}) {
		t.Fatalf("a rerun three days later added rows: %+v", res)
	}
}
