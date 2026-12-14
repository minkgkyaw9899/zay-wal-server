package usecase

import (
	"context"
	"errors"
	"fmt"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/notify"
)

// complete runs the side effects of an approved request inside the caller's transaction, under the Space lock.
// Exactly once: the request row is locked and closed here, and a closed request is final (schema trigger).
// When the action can no longer happen (the target left, the Fund changed, the expense moved on) the request is
// closed as cancelled with the exact reason instead, so nothing is half done.
func (s *Service) complete(ctx context.Context, sc *scope, r domain.Request, members []domain.Member, needed int, atCreate bool) error {
	switch r.Type {
	case domain.TypeRemoval:
		return s.completeRemoval(ctx, sc, r, members, needed)
	case domain.TypeDeleteSpace:
		return s.completeDelete(ctx, sc, r, needed, atCreate)
	case domain.TypeOwnershipTransfer:
		return s.completeTransfer(ctx, sc, r, members, needed)
	case domain.TypeExpenseDelete:
		return s.completeExpenseDelete(ctx, sc, r, needed)
	}
	return fmt.Errorf("requests: unknown type %q", r.Type)
}

// completeRemoval removes the target with left_at set (9.2). The Owner can never be removed by a request: one who
// became Owner after the request was opened (an ownership transfer) closes it as cancelled. The removed member's
// other open requests are closed.
func (s *Service) completeRemoval(ctx context.Context, sc *scope, r domain.Request, members []domain.Member, needed int) error {
	target, ok := isActive(members, r.TargetID)
	if !ok {
		return s.closeWith(ctx, sc, r, domain.StatusCancelled, domain.ReasonTargetLeft, needed)
	}
	if target.Role == domain.RoleOwner {
		return s.closeWith(ctx, sc, r, domain.StatusCancelled, domain.ReasonOwnerRoleLocked, needed)
	}
	removed, err := sc.tx.RemoveMember(ctx, sc.acc.SpaceID, target.ID, sc.now)
	if err != nil {
		return err
	}
	if !removed {
		return s.closeWith(ctx, sc, r, domain.StatusCancelled, domain.ReasonTargetLeft, needed)
	}
	if err := sc.tx.CloseInvolving(ctx, sc.acc.SpaceID, target.ID, r.ID, domain.ReasonTargetLeft, sc.now); err != nil {
		return err
	}
	if err := sc.audit(ctx, "member.remove", "member", target.ID, map[string]string{"requestId": r.ID, "memberId": target.ID}); err != nil {
		return err
	}
	sc.emit(notify.MemberRemoved, r.ID, target.ID)
	return s.closeWith(ctx, sc, r, domain.StatusApproved, "", needed)
}

// completeDelete moves the Space to pending_deletion (10.2). The purge job is not built. The delete rules are checked
// again when the last approval arrives (a safety rail). At creation they were just checked, so they are not repeated.
func (s *Service) completeDelete(ctx context.Context, sc *scope, r domain.Request, needed int, atCreate bool) error {
	if !atCreate {
		reasons, err := sc.tx.DeleteReasons(ctx, sc.acc.SpaceID)
		if err != nil {
			return err
		}
		if len(reasons) > 0 {
			return s.closeWith(ctx, sc, r, domain.StatusCancelled, domain.ReasonDeleteBlocked, needed)
		}
	}
	if ok, err := sc.tx.MarkSpaceDeleted(ctx, sc.acc.SpaceID, sc.now); err != nil {
		return err
	} else if !ok {
		return errors.New("requests: space was not active under its lock")
	}
	if err := sc.tx.CloseAllOpen(ctx, sc.acc.SpaceID, r.ID, "space_deleted", sc.now); err != nil {
		return err
	}
	if err := sc.audit(ctx, "space.delete", "space", sc.acc.SpaceID, map[string]string{"requestId": r.ID}); err != nil {
		return err
	}
	sc.emit(notify.SpaceDeleted, r.ID)
	return s.closeWith(ctx, sc, r, domain.StatusApproved, "", needed)
}

// completeTransfer swaps the roles (10.3). The old Owner is demoted BEFORE the target is promoted, because the unique
// Owner index is not deferrable.
func (s *Service) completeTransfer(ctx context.Context, sc *scope, r domain.Request, members []domain.Member, needed int) error {
	if _, ok := isActive(members, r.TargetID); !ok {
		return s.closeWith(ctx, sc, r, domain.StatusCancelled, domain.ReasonTargetLeft, needed)
	}
	old := ""
	for _, m := range members {
		if m.Role == domain.RoleOwner {
			old = m.ID
		}
	}
	if old == "" || old == r.TargetID {
		return errors.New("requests: no current owner to transfer from")
	}
	if ok, err := sc.tx.SetRole(ctx, sc.acc.SpaceID, old, domain.RoleEditor); err != nil {
		return err
	} else if !ok {
		return errors.New("requests: owner vanished under the Space lock")
	}
	if ok, err := sc.tx.SetRole(ctx, sc.acc.SpaceID, r.TargetID, domain.RoleOwner); err != nil {
		return err
	} else if !ok {
		return errors.New("requests: target vanished under the Space lock")
	}
	if err := sc.audit(ctx, "space.transfer_ownership", "space", sc.acc.SpaceID, map[string]string{"requestId": r.ID, "from": old, "to": r.TargetID}); err != nil {
		return err
	}
	sc.emit(notify.OwnershipTransferred, r.ID, r.TargetID)
	return s.closeWith(ctx, sc, r, domain.StatusApproved, "", needed)
}

// completeExpenseDelete soft deletes the expense exactly like the ledger delete: deleted_at set, version + 1, audit
// expense.delete with the approver as actor. The window of 6.4 applies at approval time, and a stale version closes
// the request with a clear reason instead of overwriting someone's edit.
func (s *Service) completeExpenseDelete(ctx context.Context, sc *scope, r domain.Request, needed int) error {
	st, found, err := sc.tx.ExpenseState(ctx, sc.acc.SpaceID, r.TargetExpenseID, sc.now)
	if err != nil {
		return err
	}
	switch {
	case !found || st.Deleted:
		return s.closeWith(ctx, sc, r, domain.StatusCancelled, domain.ReasonExpenseNotActive, needed)
	case st.Version != r.ExpenseVersion:
		return s.closeWith(ctx, sc, r, domain.StatusCancelled, domain.ReasonVersionConflict, needed)
	case st.Window != "":
		return s.closeWith(ctx, sc, r, domain.StatusCancelled, st.Window, needed)
	}
	ok, err := sc.tx.SoftDeleteExpense(ctx, sc.acc.SpaceID, r.TargetExpenseID, r.ExpenseVersion, sc.userID, sc.now)
	if err != nil {
		return err
	}
	if !ok {
		return s.closeWith(ctx, sc, r, domain.StatusCancelled, domain.ReasonVersionConflict, needed)
	}
	if err := sc.audit(ctx, "expense.delete", "expense", r.TargetExpenseID,
		map[string]string{"requestId": r.ID, "date": st.Date, "version": fmt.Sprint(st.Version + 1)}); err != nil {
		return err
	}
	return s.closeWith(ctx, sc, r, domain.StatusApproved, "", needed)
}
