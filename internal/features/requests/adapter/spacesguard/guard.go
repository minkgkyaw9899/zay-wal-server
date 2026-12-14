// Package spacesguard connects the requests feature to the Spaces delete rule (BUSINESS_LOGIC 10.2) at wiring level.
// Requests asks for the rule on the connection of the transaction that holds the Space lock, Spaces owns the rule
// (spacesuc.ReasonsOf), so the delete-check endpoint and the delete request can never disagree and neither feature
// imports the other's domain. Everything here reads on the one transaction it is given: a write must never take a
// second pooled connection while it holds the Space lock, or a burst of writers starves the lock holder.
package spacesguard

import (
	"context"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	spacesfacts "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/ledgerfacts"
	spacespg "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/postgres"
	spacesdomain "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	spacesuc "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/usecase"
)

// Clock is the injected time source.
type Clock interface{ Now() time.Time }

type Guard struct{ clock Clock }

func New(clock Clock) *Guard { return &Guard{clock: clock} }

// ReasonsOn returns the blocking reasons for a Space, empty when it may be deleted. It reads only on t.
func (g *Guard) ReasonsOn(ctx context.Context, t *sqlx.Tx, spaceID string) ([]string, error) {
	reasons, err := g.reasons(ctx, t, spaceID)
	if err == nil {
		return reasons, nil
	}
	// Translate Spaces domain errors into the requests ones, so a dependency outage stays 503 and not 500.
	var se *spacesdomain.Error
	if errors.As(err, &se) {
		switch se.Code {
		case spacesdomain.CodeUnavailable:
			return nil, domain.Unavailable(se.Cause)
		case spacesdomain.CodeNotFound:
			return nil, domain.ErrNotFound
		}
	}
	return nil, err
}

func (g *Guard) reasons(ctx context.Context, t *sqlx.Tx, spaceID string) ([]string, error) {
	tz, found, err := spacespg.TimezoneOn(ctx, t, spaceID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, spacesdomain.ErrNotFound
	}
	now := g.clock.Now().UTC()
	facts, err := spacesfacts.FactsOn(ctx, t, spaceID, tz, now)
	if err != nil {
		return nil, err
	}
	recent, err := spacespg.ActivityOn(ctx, t, spaceID, now.Add(-spacesdomain.RecentActivityDays*24*time.Hour))
	if err != nil {
		return nil, err
	}
	return spacesuc.ReasonsOf(facts, recent), nil
}
