// Package usecase implements the Spaces flows. It depends on ports only.
package usecase

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/port"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/notify"
)

type Rule struct {
	Max    int
	Window time.Duration
}

type Limits struct {
	SpaceCreate, InviteCreate, JoinUser, JoinIP Rule
	// ManageUser and ManageSpace are the two budgets of Space management writes (rename, role, leave):
	// one per user, one per Space for all members together, the same pattern as ledger writes.
	ManageUser, ManageSpace Rule
}

type Config struct {
	MaxPerUser      int
	DefaultTimezone string
	Limits          Limits
}

type Deps struct {
	Store   port.Store
	Limiter port.RateLimiter
	Secrets port.Secrets
	Clock   port.Clock
	// Ledger gives read-only ledger figures (delete rule, Member reply). Required.
	Ledger port.LedgerReader
	// Notifier is called after a commit. nil means no notifications.
	Notifier notify.Notifier
}

type Service struct {
	Deps
	cfg Config
}

// New panics at startup when a setting is unset, so a wiring slip can never leave a limit silently off.
func New(d Deps, cfg Config) *Service {
	l := cfg.Limits
	for name, r := range map[string]Rule{"SpaceCreate": l.SpaceCreate, "InviteCreate": l.InviteCreate, "JoinUser": l.JoinUser, "JoinIP": l.JoinIP,
		"ManageUser": l.ManageUser, "ManageSpace": l.ManageSpace} {
		if r.Max <= 0 || r.Window <= 0 {
			panic("spaces: rate limit rule " + name + " is not set")
		}
	}
	if cfg.MaxPerUser <= 0 || !domain.ValidTimezone(cfg.DefaultTimezone) {
		panic("spaces: MaxPerUser or DefaultTimezone is not set")
	}
	if d.Ledger == nil || d.Limiter == nil {
		panic("spaces: ledger reader or limiter is not set")
	}
	return &Service{Deps: d, cfg: cfg}
}

// Meta is request context the use case needs. IP is for rate limits only and is never stored.
type Meta struct{ IP string }

// Rate limit scopes. Preview and accept share one budget so tokens cannot be probed faster than the limit.
const (
	scopeCreate   = "space_create"
	scopeInvite   = "invite_create"
	scopeJoin     = "invite_join"
	scopeJoinByIP = "invite_join_ip"
)

func (s *Service) limit(ctx context.Context, scope, subject string, r Rule) error {
	ra, err := s.Limiter.Hit(ctx, scope, subject, r.Max, r.Window)
	if err != nil {
		return domain.Unavailable(fmt.Errorf("rate limiter: %w", err)) // never skip the check
	}
	if ra > 0 {
		sec := (ra + time.Second - 1) / time.Second
		if sec < 1 {
			sec = 1
		}
		return domain.ErrRateLimited(sec * time.Second)
	}
	return nil
}

// ---- Spaces ----

func (s *Service) ListSpaces(ctx context.Context, userID string) ([]domain.Space, error) {
	return s.Store.ListSpaces(ctx, userID)
}

func (s *Service) GetSpace(ctx context.Context, userID, rawSpaceID string) (domain.Space, error) {
	id, ok := domain.ParseUUID(rawSpaceID)
	if !ok {
		return domain.Space{}, domain.ErrNotFound
	}
	sp, found, err := s.Store.Space(ctx, userID, id)
	if err != nil {
		return domain.Space{}, err
	}
	if !found {
		return domain.Space{}, domain.ErrNotFound // same reply for missing and not a member
	}
	return sp, nil
}

type CreateInput struct {
	ID       string // optional client id, UUID v4
	Name     string
	Currency string // empty means MMK
	Timezone string // empty or unknown means the server default
}

// CreateSpace is idempotent on the client id (api/CONVENTIONS.md 0.4). created is true only for the first time.
func (s *Service) CreateSpace(ctx context.Context, userID string, in CreateInput, m Meta) (sp domain.Space, created bool, err error) {
	if err := s.limit(ctx, scopeCreate, userID, s.cfg.Limits.SpaceCreate); err != nil {
		return domain.Space{}, false, err
	}
	fields := map[string]string{}
	name, ok := domain.NormalizeName(in.Name)
	if !ok {
		fields["name"] = "invalid"
	}
	currency := in.Currency
	if currency == "" {
		currency = domain.DefaultCurrency
	}
	if !domain.ValidCurrency(currency) {
		fields["currency"] = "invalid"
	}
	id := ""
	if in.ID != "" {
		if id, ok = domain.ParseClientID(in.ID); !ok {
			fields["id"] = "invalid"
		}
	}
	if len(fields) > 0 {
		return domain.Space{}, false, domain.ErrValidation(fields)
	}
	tz := in.Timezone
	if !domain.ValidTimezone(tz) {
		tz = s.cfg.DefaultTimezone // plan open decision 1: fall back instead of refusing
	}
	now := s.Clock.Now().UTC().Truncate(time.Second)

	err = s.Store.InTx(ctx, func(tx port.Tx) error {
		if err := tx.LockUser(ctx, userID); err != nil {
			return err
		}
		// Replay is decided before the per-user limit: a user at the limit can still replay.
		if id != "" {
			if row, found, err := tx.SpaceByID(ctx, id); err != nil {
				return err
			} else if found {
				sp, err = s.replay(ctx, tx, row, userID, name, currency, tz)
				return err
			}
		}
		n, err := tx.CountUserSpaces(ctx, userID)
		if err != nil {
			return err
		}
		if n >= s.cfg.MaxPerUser {
			return domain.ErrSpaceLimit
		}
		newID, inserted, err := tx.InsertSpace(ctx, port.NewSpace{ID: id, Name: name, Currency: currency, Timezone: tz, CreatedBy: userID, Now: now})
		if err != nil {
			return err
		}
		if !inserted {
			// Another request took the id between our read and insert. Compare with what it stored.
			row, found, err := tx.SpaceByID(ctx, id)
			if err != nil {
				return err
			}
			if !found {
				return errors.New("space id conflict without a row")
			}
			sp, err = s.replay(ctx, tx, row, userID, name, currency, tz)
			return err
		}
		if _, err := tx.AddMember(ctx, newID, userID, domain.RoleOwner, true, now); err != nil {
			return err
		}
		if err := tx.Audit(ctx, port.AuditEntry{SpaceID: newID, ActorID: userID, Action: "space.create", Entity: "space", EntityID: newID, At: now}); err != nil {
			return err
		}
		view, found, err := tx.SpaceView(ctx, userID, newID)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("created space not visible to its owner")
		}
		sp, created = view, true
		return nil
	})
	if err != nil {
		return domain.Space{}, false, err
	}
	return sp, created, nil
}

// replay answers a repeated id: the same user and body gets the original, anything else gets one
// identical conflict so existence of another user's id is not revealed.
func (s *Service) replay(ctx context.Context, tx port.Tx, row port.SpaceRow, userID, name, currency, tz string) (domain.Space, error) {
	if row.CreatedBy != userID || row.Name != name || row.Currency != currency || row.Timezone != tz {
		return domain.Space{}, domain.ErrConflict
	}
	view, found, err := tx.SpaceView(ctx, userID, row.ID)
	if err != nil {
		return domain.Space{}, err
	}
	if !found {
		return domain.Space{}, domain.ErrConflict
	}
	return view, nil
}

// ---- Invites ----

type InviteInput struct {
	ExpiresIn *int // seconds, nil means 24 hours
	MaxUses   *int // nil means unlimited
}

func (s *Service) CreateInvite(ctx context.Context, userID, rawSpaceID string, in InviteInput, m Meta) (domain.Invite, error) {
	spaceID, ok := domain.ParseUUID(rawSpaceID)
	if !ok {
		return domain.Invite{}, domain.ErrNotFound
	}
	if err := s.limit(ctx, scopeInvite, userID, s.cfg.Limits.InviteCreate); err != nil {
		return domain.Invite{}, err
	}
	role, member, err := s.Store.RoleOf(ctx, userID, spaceID)
	if err != nil {
		return domain.Invite{}, err
	}
	if !member {
		return domain.Invite{}, domain.ErrNotFound
	}
	if !role.CanInvite() {
		return domain.Invite{}, domain.ErrForbidden
	}
	secs := domain.InviteDefaultSecs
	fields := map[string]string{}
	if in.ExpiresIn != nil {
		secs = *in.ExpiresIn
		if secs < domain.InviteMinSecs || secs > domain.InviteMaxSecs {
			fields["expiresIn"] = "invalid"
		}
	}
	if in.MaxUses != nil && (*in.MaxUses < 1 || *in.MaxUses > domain.InviteMaxUsesLimit) {
		fields["maxUses"] = "invalid"
	}
	if len(fields) > 0 {
		return domain.Invite{}, domain.ErrValidation(fields)
	}
	token := s.Secrets.InviteToken()
	now := s.Clock.Now().UTC().Truncate(time.Second)
	exp := now.Add(time.Duration(secs) * time.Second)
	id, err := s.Store.InsertInvite(ctx, port.NewInvite{SpaceID: spaceID, CreatedBy: userID,
		TokenHash: s.Secrets.TokenHash(token), ExpiresAt: exp, MaxUses: in.MaxUses, Now: now})
	if err != nil {
		return domain.Invite{}, err
	}
	return domain.Invite{ID: id, Token: token, ExpiresAt: exp, MaxUses: in.MaxUses}, nil
}

func (s *Service) RevokeInvite(ctx context.Context, userID, rawSpaceID, rawInviteID string) error {
	spaceID, ok := domain.ParseUUID(rawSpaceID)
	if !ok {
		return domain.ErrNotFound
	}
	inviteID, ok2 := domain.ParseUUID(rawInviteID)
	role, member, err := s.Store.RoleOf(ctx, userID, spaceID)
	if err != nil {
		return err
	}
	if !member {
		return domain.ErrNotFound
	}
	if role != domain.RoleOwner {
		return domain.ErrForbidden
	}
	if !ok2 {
		return domain.ErrNotFound
	}
	found, err := s.Store.RevokeInvite(ctx, spaceID, inviteID, s.Clock.Now().UTC())
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	return nil
}

// Preview is what a signed-in user sees before tapping Join. It has no side effect.
type Preview struct {
	SpaceName     string
	MemberCount   int
	ExpiresAt     time.Time
	AlreadyMember bool
}

func (s *Service) joinLimits(ctx context.Context, userID string, m Meta) error {
	if err := s.limit(ctx, scopeJoin, userID, s.cfg.Limits.JoinUser); err != nil {
		return err
	}
	return s.limit(ctx, scopeJoinByIP, m.IP, s.cfg.Limits.JoinIP)
}

// valid reports ErrInviteInvalid for a revoked invite or a hash that does not match. Revocation
// ends the link for everyone, members included.
func valid(r port.InviteRow, hash []byte) error {
	if r.Revoked || subtle.ConstantTimeCompare(r.TokenHash, hash) != 1 {
		return domain.ErrInviteInvalid
	}
	return nil
}

// live reports ErrInviteExpired for an invite past its time or used up. An active member is never
// asked this question: alreadyMember wins, so a retried accept after a lost response (even of the
// last use of a single-use invite) still answers 200.
func live(r port.InviteRow, now time.Time) error {
	if !now.Before(r.ExpiresAt) || (r.MaxUses != nil && r.Uses >= *r.MaxUses) {
		return domain.ErrInviteExpired
	}
	return nil
}

func (s *Service) PreviewInvite(ctx context.Context, userID, token string, m Meta) (Preview, error) {
	if err := s.joinLimits(ctx, userID, m); err != nil {
		return Preview{}, err
	}
	if !domain.ValidInviteToken(token) {
		return Preview{}, domain.ErrValidation(map[string]string{"token": "invalid"})
	}
	hash := s.Secrets.TokenHash(token)
	info, found, err := s.Store.InviteByHash(ctx, hash, userID)
	if err != nil {
		return Preview{}, err
	}
	if !found {
		return Preview{}, domain.ErrInviteInvalid
	}
	if err := valid(info.InviteRow, hash); err != nil {
		return Preview{}, err
	}
	if !info.AlreadyMember {
		if err := live(info.InviteRow, s.Clock.Now()); err != nil {
			return Preview{}, err
		}
	}
	return Preview{SpaceName: info.SpaceName, MemberCount: info.MemberCount, ExpiresAt: info.ExpiresAt.UTC(), AlreadyMember: info.AlreadyMember}, nil
}

type Accepted struct {
	Space         domain.Space
	AlreadyMember bool
}

// AcceptInvite joins the caller as Editor. Check order: token shape, unknown or revoked, already a member
// (answer alreadyMember, nothing consumed, even if the invite is expired or used up), expired or used up,
// Space full, per-user limit, then consume one use and join.
func (s *Service) AcceptInvite(ctx context.Context, userID, token string, m Meta) (Accepted, error) {
	if err := s.joinLimits(ctx, userID, m); err != nil {
		return Accepted{}, err
	}
	if !domain.ValidInviteToken(token) {
		return Accepted{}, domain.ErrValidation(map[string]string{"token": "invalid"})
	}
	hash := s.Secrets.TokenHash(token)
	now := s.Clock.Now().UTC().Truncate(time.Second)
	var out Accepted
	err := s.Store.InTx(ctx, func(tx port.Tx) error {
		if err := tx.LockUser(ctx, userID); err != nil {
			return err
		}
		inv, found, err := tx.InviteForUpdate(ctx, hash)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrInviteInvalid
		}
		if err := valid(inv, hash); err != nil {
			return err
		}
		member, err := tx.IsMember(ctx, inv.SpaceID, userID)
		if err != nil {
			return err
		}
		if !member {
			if err := live(inv, now); err != nil {
				return err
			}
			if err := tx.LockSpace(ctx, inv.SpaceID); err != nil {
				return err
			}
			if n, err := tx.CountMembers(ctx, inv.SpaceID); err != nil {
				return err
			} else if n >= domain.MaxMembers {
				return domain.ErrSpaceFull
			}
			if n, err := tx.CountUserSpaces(ctx, userID); err != nil {
				return err
			} else if n >= s.cfg.MaxPerUser {
				return domain.ErrSpaceLimit
			}
			if ok, err := tx.ConsumeInviteUse(ctx, inv.ID, now); err != nil {
				return err
			} else if !ok {
				return domain.ErrInviteExpired
			}
			added, err := tx.AddMember(ctx, inv.SpaceID, userID, domain.RoleEditor, false, now)
			if err != nil {
				return err
			}
			if !added {
				// Cannot happen under the user and Space locks. Roll back so no use is consumed.
				return errors.New("active membership appeared under lock")
			}
			if err := tx.Audit(ctx, port.AuditEntry{SpaceID: inv.SpaceID, ActorID: userID, Action: "member.join", Entity: "member", EntityID: userID, At: now}); err != nil {
				return err
			}
		}
		out.AlreadyMember = member
		view, found, err := tx.SpaceView(ctx, userID, inv.SpaceID)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("joined space not visible to the member")
		}
		out.Space = view
		return nil
	})
	if err != nil {
		return Accepted{}, err
	}
	return out, nil
}
