//go:build integration

package postgres

import (
	"fmt"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	ledgerpg "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/adapter/postgres"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/adapter/spacesguard"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/usecase"
	spacescrypto "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/crypto"
	spacesfacts "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/ledgerfacts"
	spacespg "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/postgres"
	spacesuc "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/usecase"
)

// realStack wires the requests service the way cmd/api does, with the real delete rule on the real schema.
func realStack(t *testing.T) (*usecase.Service, *spacesuc.Service, *sqlx.DB) {
	t.Helper()
	db := openDB(t)
	big := spacesuc.Rule{Max: 100000, Window: time.Hour}
	spaceSvc := spacesuc.New(spacesuc.Deps{Store: spacespg.New(db), Limiter: allowAll{}, Secrets: spacescrypto.New(), Clock: sysClock{},
		Ledger: spacesfacts.New(ledgerpg.New(db))},
		spacesuc.Config{MaxPerUser: 100, DefaultTimezone: "Asia/Yangon", Limits: spacesuc.Limits{SpaceCreate: big, InviteCreate: big, JoinUser: big, JoinIP: bigRule(big),
			ManageUser: big, ManageSpace: big}})
	bigR := usecase.Rule{Max: 100000, Window: time.Hour}
	svc := usecase.New(usecase.Deps{Store: New(db, spacesguard.New(sysClock{}).ReasonsOn), Clock: sysClock{}, Limiter: allowAll{}},
		usecase.Config{User: bigR, Space: bigR})
	return svc, spaceSvc, db
}

func bigRule(r spacesuc.Rule) spacesuc.Rule { return r }

// H1: a write must hold exactly one pooled connection. 40 parallel delete_space creates on one Space (pool of 20)
// used to starve the lock holder, which needs more connections for the delete rule, and answered 503.
func TestH1_ParallelDeleteSpaceCreatesDoNotStarveThePool(t *testing.T) {
	svc, _, db := realStack(t)
	tm := newTeam(t, db, 1)
	start := time.Now()
	errs := run(40, func(int) error {
		_, err := svc.Create(ctx, tm.owner, tm.space, usecase.CreateInput{ID: uuid4(), Type: "delete_space", ConfirmName: "Our House"})
		return err
	})
	took := time.Since(start)
	ok := 0
	for _, e := range errs {
		switch code(e) {
		case "ok":
			ok++
		case domain.CodeNotFound: // the Space was already deleted by the winner
		default:
			t.Errorf("unexpected outcome %q (503 means pool starvation)", code(e))
		}
	}
	if ok != 1 {
		t.Fatalf("%d creates succeeded, want exactly 1", ok)
	}
	if took > 2*time.Second {
		t.Fatalf("burst took %v, want well under the 3 s lock timeout", took)
	}
}

// Control: parallel renames (one connection per write) were never a problem and must stay fast.
func TestH1_ControlParallelRenamesStillPass(t *testing.T) {
	_, spaceSvc, db := realStack(t)
	tm := newTeam(t, db, 1)
	start := time.Now()
	errs := run(40, func(i int) error {
		_, err := spaceSvc.RenameSpace(ctx, tm.owner, tm.space, fmt.Sprintf("House %d", i))
		return err
	})
	for _, e := range errs {
		if e != nil {
			t.Errorf("rename failed: %v", code(e))
		}
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("renames took %v", took)
	}
}
