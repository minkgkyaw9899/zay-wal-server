package usecase

import (
	"context"
	"errors"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/port"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/notify"
)

const (
	scopeManageUser  = "spaces_manage_user"
	scopeManageSpace = "spaces_manage_space"
	// limiterTimeout bounds one Valkey call, so a stuck Valkey fails the write fast with 503.
	limiterTimeout = 500 * time.Millisecond
)

// manage runs one Space management write. Same order as the ledger writes:
//  1. the user budget, 2. a lock free read (not a member is 404, a role that may not do this is 403),
//  3. the Space budget, spent only by a request that will be allowed, 4. the transaction with the Space lock
//     (the same key the ledger uses) and the authoritative re-check.
//
// Valkey is never called while a transaction or the lock is open. If Valkey fails the write is refused with 503.
func (s *Service) manage(ctx context.Context, userID, rawSpaceID string, allow func(domain.Role) bool,
	fn func(tx port.Tx, spaceID string, role domain.Role, now time.Time) error) error {
	sid, ok := domain.ParseUUID(rawSpaceID)
	if !ok {
		return domain.ErrNotFound
	}
	if err := s.limitBounded(ctx, scopeManageUser, userID, s.cfg.Limits.ManageUser); err != nil {
		return err
	}
	pre, member, err := s.Store.RoleOf(ctx, userID, sid)
	if err != nil {
		return err
	}
	if !member {
		return domain.ErrNotFound
	}
	if !allow(pre) {
		return domain.ErrForbidden
	}
	if err := s.limitBounded(ctx, scopeManageSpace, sid, s.cfg.Limits.ManageSpace); err != nil {
		return err
	}
	now := s.Clock.Now().UTC().Truncate(time.Second)
	return s.Store.InTx(ctx, func(tx port.Tx) error {
		if err := tx.LockSpace(ctx, sid); err != nil {
			return err
		}
		role, member, err := tx.ActiveRole(ctx, sid, userID) // the role may have changed since the lock free read
		if err != nil {
			return err
		}
		if !member {
			return domain.ErrNotFound
		}
		if !allow(role) {
			return domain.ErrForbidden
		}
		return fn(tx, sid, role, now)
	})
}

func (s *Service) limitBounded(ctx context.Context, scope, subject string, r Rule) error {
	lctx, cancel := context.WithTimeout(ctx, limiterTimeout)
	defer cancel()
	return s.limit(lctx, scope, subject, r)
}

func isOwner(r domain.Role) bool { return r == domain.RoleOwner }
func anyMember(domain.Role) bool { return true }

// ---- rename ----

// RenameSpace changes the Space name. Owner only, no approval (R-ROLE-5, 0.11).
func (s *Service) RenameSpace(ctx context.Context, userID, rawSpaceID, rawName string) (domain.Space, error) {
	name, ok := domain.NormalizeName(rawName)
	if !ok {
		return domain.Space{}, domain.ErrValidation(map[string]string{"name": "invalid"})
	}
	var sid string
	err := s.manage(ctx, userID, rawSpaceID, isOwner, func(tx port.Tx, spaceID string, _ domain.Role, now time.Time) error {
		sid = spaceID
		if err := tx.Rename(ctx, spaceID, name); err != nil {
			return err
		}
		return tx.Audit(ctx, port.AuditEntry{SpaceID: spaceID, ActorID: userID, Action: "space.rename", Entity: "space", EntityID: spaceID, At: now})
	})
	if err != nil {
		return domain.Space{}, err
	}
	sp, found, err := s.Store.Space(ctx, userID, sid)
	if err != nil {
		return domain.Space{}, err
	}
	if !found {
		return domain.Space{}, domain.ErrNotFound
	}
	return sp, nil
}

// ---- role change ----

// Member is the Member of features/ledger/spec.md as the role endpoint answers it.
type Member struct {
	ID, DisplayName string
	Role            domain.Role
	IsMe            bool
	domain.Figures
}

// ChangeRole applies R-ROLE-5. Setting the role a member already has is a no-op that still answers 200.
func (s *Service) ChangeRole(ctx context.Context, userID, rawSpaceID, rawMemberID, rawRole string) (Member, error) {
	sid, okSpace := domain.ParseUUID(rawSpaceID)
	if !okSpace {
		return Member{}, domain.ErrNotFound
	}
	// Membership first: an outsider gets 404 whatever the body says, so a bad body never tells them anything.
	if _, member, err := s.Store.RoleOf(ctx, userID, sid); err != nil {
		return Member{}, err
	} else if !member {
		return Member{}, domain.ErrNotFound
	}
	target, ok := domain.ParseUUID(rawMemberID)
	if !ok {
		return Member{}, domain.ErrMemberNotFound
	}
	next, verr := domain.ParseRoleInput(rawRole)
	if verr != nil {
		return Member{}, verr
	}
	changed := false
	err := s.manage(ctx, userID, rawSpaceID, anyMember, func(tx port.Tx, spaceID string, actor domain.Role, now time.Time) error {
		sid = spaceID
		// A member who is not the Owner may only touch their own row: say 403 before looking anyone up.
		if actor != domain.RoleOwner && target != userID {
			return domain.ErrForbidden
		}
		cur, found, err := tx.ActiveRole(ctx, spaceID, target)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrMemberNotFound
		}
		if cerr := domain.CheckRoleChange(actor, userID, target, cur, next); cerr != nil {
			return cerr
		}
		if cur == next {
			return nil
		}
		if ok, err := tx.SetRole(ctx, spaceID, target, next, now); err != nil {
			return err
		} else if !ok {
			return errors.New("active membership vanished under the Space lock")
		}
		changed = true
		return tx.Audit(ctx, port.AuditEntry{SpaceID: spaceID, ActorID: userID, Action: "member.role_change", Entity: "member", EntityID: target,
			Meta: map[string]string{"memberId": target, "from": string(cur), "to": string(next)}, At: now})
	})
	if err != nil {
		return Member{}, err
	}
	if changed {
		notify.Send(ctx, s.Notifier, notify.Event{Kind: notify.RoleChanged, SpaceID: sid, ActorID: userID, TargetIDs: []string{target}})
	}
	return s.memberView(ctx, sid, userID, target)
}

func (s *Service) memberView(ctx context.Context, spaceID, me, memberID string) (Member, error) {
	info, found, err := s.Store.MemberInfo(ctx, spaceID, memberID)
	if err != nil {
		return Member{}, err
	}
	if !found {
		return Member{}, domain.ErrMemberNotFound
	}
	tz, found, err := s.Store.SpaceTimezone(ctx, spaceID)
	if err != nil {
		return Member{}, err
	}
	if !found {
		return Member{}, domain.ErrNotFound
	}
	facts, err := s.Ledger.Facts(ctx, spaceID, tz, s.Clock.Now().UTC())
	if err != nil {
		return Member{}, err
	}
	return Member{ID: info.ID, DisplayName: info.DisplayName, Role: info.Role, IsMe: info.ID == me, Figures: facts.Members[info.ID]}, nil
}

// ---- leave ----

// Leave ends the caller's membership. The Owner must transfer ownership first (9.1, 9.4).
// The member becomes a former member: history and past shares stay, shares stop after the leave date (9.3).
func (s *Service) Leave(ctx context.Context, userID, rawSpaceID string) error {
	return s.manage(ctx, userID, rawSpaceID, anyMember, func(tx port.Tx, spaceID string, role domain.Role, now time.Time) error {
		if role == domain.RoleOwner {
			return domain.ErrOwnerMustTransfer
		}
		if ok, err := tx.Leave(ctx, spaceID, userID, now); err != nil {
			return err
		} else if !ok {
			return domain.ErrNotFound
		}
		if err := tx.CancelRequestsOf(ctx, spaceID, userID, now); err != nil {
			return err
		}
		return tx.Audit(ctx, port.AuditEntry{SpaceID: spaceID, ActorID: userID, Action: "member.leave", Entity: "member", EntityID: userID,
			Meta: map[string]string{"memberId": userID}, At: now})
	})
}

// ---- delete check ----

// DeleteCheck answers the Owner whether the Space may be deleted, with every reason that blocks it (10.2).
func (s *Service) DeleteCheck(ctx context.Context, userID, rawSpaceID string) ([]string, error) {
	sid, ok := domain.ParseUUID(rawSpaceID)
	if !ok {
		return nil, domain.ErrNotFound
	}
	role, member, err := s.Store.RoleOf(ctx, userID, sid)
	if err != nil {
		return nil, err
	}
	if !member {
		return nil, domain.ErrNotFound
	}
	if role != domain.RoleOwner {
		return nil, domain.ErrForbidden
	}
	return s.DeleteReasons(ctx, sid)
}

// DeleteReasons is the delete rule without a caller. The requests feature calls it (through a wiring adapter)
// when a delete request is created and again when the last approval arrives. It is a safety rail, not an approval.
func (s *Service) DeleteReasons(ctx context.Context, spaceID string) ([]string, error) {
	tz, found, err := s.Store.SpaceTimezone(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.ErrNotFound
	}
	now := s.Clock.Now().UTC()
	facts, err := s.Ledger.Facts(ctx, spaceID, tz, now)
	if err != nil {
		return nil, err
	}
	recent, err := s.Store.ActivityWithin(ctx, spaceID, now.Add(-domain.RecentActivityDays*24*time.Hour))
	if err != nil {
		return nil, err
	}
	return ReasonsOf(facts, recent), nil
}

// ReasonsOf applies the delete rule to facts that somebody already read. The wiring adapter that reads on a
// transaction's own connection calls it, so the rule has one home.
func ReasonsOf(facts port.LedgerFacts, recentActivity bool) []string {
	owing := 0
	for _, f := range facts.Members {
		if f.Balance < 0 {
			owing++
		}
	}
	return domain.DeleteReasons(domain.DeleteFacts{Fund: facts.Fund, Advances: facts.Advances, OwingMembers: owing, RecentActivity: recentActivity})
}
