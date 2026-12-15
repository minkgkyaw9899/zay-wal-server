// Package ledgerfacts gives Spaces its read-only view of the ledger (the delete rule and the Member reply).
// It reuses the ledger engine and the ledger store at wiring level, so the Spaces domain and use cases import
// nothing from the ledger and the figures can never drift from the ledger's own.
package ledgerfacts

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"

	ledgerpg "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/adapter/postgres"
	ldomain "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	lport "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/port"
)

type Reader struct{ store lport.Store }

func New(store lport.Store) *Reader { return &Reader{store: store} }

var _ port.LedgerReader = (*Reader)(nil)

// Facts reads one snapshot of the Space and derives the figures with the ledger engine. No lock is taken:
// callers that must be exact (a vote that completes a request) already hold the Space lock.
func (r *Reader) Facts(ctx context.Context, spaceID, timezone string, now time.Time) (port.LedgerFacts, error) {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return port.LedgerFacts{}, fmt.Errorf("ledgerfacts: stored timezone is not loadable: %w", err)
	}
	today := ldomain.DayOf(now.In(loc))
	var out port.LedgerFacts
	err = r.store.InTx(ctx, func(tx lport.Tx) error {
		out, err = FactsOf(ctx, tx, spaceID, loc, today)
		return err
	})
	return out, translate(err)
}

// FactsOn derives the same figures on a transaction the caller already holds, so the read uses that one connection.
func FactsOn(ctx context.Context, t *sqlx.Tx, spaceID, timezone string, now time.Time) (port.LedgerFacts, error) {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return port.LedgerFacts{}, fmt.Errorf("ledgerfacts: stored timezone is not loadable: %w", err)
	}
	out, err := FactsOf(ctx, ledgerpg.TxOf(t), spaceID, loc, ldomain.DayOf(now.In(loc)))
	return out, translate(err)
}

// FactsOf reads the snapshot through tx and runs the engine.
func FactsOf(ctx context.Context, tx lport.Tx, spaceID string, loc *time.Location, today ldomain.Day) (port.LedgerFacts, error) {
	snap, err := tx.Snapshot(ctx, spaceID, today.Month())
	if err != nil {
		return port.LedgerFacts{}, err
	}
	res, err := ldomain.Compute(ledgerOf(snap, loc), today, today.Month())
	if err != nil {
		return port.LedgerFacts{}, fmt.Errorf("ledgerfacts: engine refused the stored ledger: %w", err)
	}
	out := port.LedgerFacts{Fund: res.Fund, Advances: res.Advances, Members: make(map[string]domain.Figures, len(res.Members))}
	for _, f := range res.Members {
		out.Members[f.ID] = domain.Figures{Share: f.Share, PaidIn: f.PaidIn, Balance: f.Balance, MonthShare: f.MonthShare}
	}
	return out, nil
}

// translate: the ledger wraps outages in its own domain error, so Postgres down stays 503 and not 500.
func translate(err error) error {
	var le *ldomain.Error
	if errors.As(err, &le) && le.Code == ldomain.CodeUnavailable {
		return domain.Unavailable(le.Cause)
	}
	return err
}

// ledgerOf turns a snapshot into the engine's input, converting instants to days in the Space timezone.
// It mirrors the ledger use case, which keeps this conversion private.
func ledgerOf(snap lport.Snapshot, loc *time.Location) ldomain.Ledger {
	var l ldomain.Ledger
	for _, m := range snap.Members {
		mem := ldomain.Member{ID: m.ID}
		for _, st := range m.Stays {
			w := ldomain.Window{From: ldomain.DayOf(st.From.In(loc)), To: ldomain.NoEnd}
			if st.To != nil {
				w.To = ldomain.DayOf(st.To.In(loc))
			}
			mem.Windows = append(mem.Windows, w)
		}
		l.Members = append(l.Members, mem)
	}
	for _, e := range snap.Expenses {
		l.Expenses = append(l.Expenses, ldomain.Expense{ID: e.ID, Seq: e.Seq, Amount: e.Amount, Funding: e.Funding, PayerID: e.PayerID, Date: e.Date, Deleted: e.Deleted})
	}
	for _, t := range snap.TopUps {
		l.TopUps = append(l.TopUps, ldomain.TopUp{ID: t.ID, Seq: t.Seq, MemberID: t.MemberID, Amount: t.Amount, Date: t.Date})
	}
	l.Marks = snap.Marks
	if snap.Reset != nil {
		l.Reset = &ldomain.Reset{Seq: snap.Reset.Seq, Date: snap.Reset.Date}
	}
	return l
}
