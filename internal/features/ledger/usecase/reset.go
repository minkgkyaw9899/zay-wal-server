package usecase

import (
	"context"
	"fmt"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
)

// ResetInput is the body of POST reset. ConfirmName is raw client text, compared byte for byte.
type ResetInput struct {
	ConfirmName string
	Note        string
}

// Reset starts the running balance again from zero (6.3). Owner only. It runs through the same pipeline as every
// write: user budget, lock free role check, Space budget, then the transaction with the Space lock and a re-check.
// Credits and debts before it are forgiven, nothing is deleted, entries dated before it become read only (6.4).
func (s *Service) Reset(ctx context.Context, userID, spaceID string, in ResetInput) (ResetResult, error) {
	note, ok := domain.NormalizeNote(in.Note)
	if !ok {
		return ResetResult{}, domain.Validation(map[string]string{"note": "invalid"})
	}
	var res ResetResult
	err := s.run(ctx, userID, spaceID, isOwner, func(sc scope) error {
		// The name is only compared for the Owner, after the role check, so it is never a hint to anyone else.
		if in.ConfirmName != sc.acc.Name {
			return domain.Validation(map[string]string{"confirmName": "mismatch"})
		}
		before, _, err := s.summary(ctx, sc, sc.today.Month())
		if err != nil {
			return err
		}
		left, over := before.Status.Left, before.Status.Over
		if left > domain.MaxAmount || over > domain.MaxAmount {
			return fmt.Errorf("ledger: reset figures exceed the stored limit")
		}
		seq, err := sc.tx.NextSeq(ctx, sc.acc.SpaceID)
		if err != nil {
			return err
		}
		row := port.ResetRow{Seq: seq, Date: sc.today, Left: left, Over: over, Note: note, Taken: sc.now}
		id, inserted, err := sc.tx.InsertReset(ctx, sc.acc.SpaceID, row, userID)
		if err != nil {
			return err
		}
		if !inserted { // cannot happen under the Space lock
			return domain.ErrConflict
		}
		if err := sc.audit(ctx, "balance.reset", "reset", id, map[string]string{"date": sc.today.String()}); err != nil {
			return err
		}
		after, _, err := s.summary(ctx, sc, sc.today.Month())
		if err != nil {
			return err
		}
		res = ResetResult{LastReset: ResetView{Date: sc.today.String(), Left: left, Over: over, Note: note}, Summary: after}
		return nil
	})
	return res, err
}
