// Package usecase implements the requests flows. It depends on ports only: no Echo, sqlx or Valkey.
package usecase

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/port"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/notify"
)

// Rule is a fixed window rate limit.
type Rule struct {
	Max    int
	Window time.Duration
}

// Config holds the two write budgets: one per user and one per Space for all members together.
type Config struct{ User, Space Rule }

type Deps struct {
	Store    port.Store
	Clock    port.Clock
	Limiter  port.RateLimiter
	Notifier notify.Notifier // nil means no notifications
}

type Service struct {
	d   Deps
	cfg Config
}

// New panics at startup when a dependency or a rule is missing, so a wiring slip can never leave writes unlimited.
func New(d Deps, cfg Config) *Service {
	if d.Store == nil || d.Clock == nil || d.Limiter == nil {
		panic("requests: store, clock or limiter is not set")
	}
	for name, r := range map[string]Rule{"User": cfg.User, "Space": cfg.Space} {
		if r.Max <= 0 || r.Window <= 0 {
			panic("requests: rate limit rule " + name + " is not set")
		}
	}
	return &Service{d: d, cfg: cfg}
}

const (
	scopeUser  = "requests_user"
	scopeSpace = "requests_space"
	// limiterTimeout bounds one Valkey call, so a stuck Valkey fails the write fast with 503.
	limiterTimeout = 500 * time.Millisecond
	// expireBatch bounds one lazy or sweep pass.
	expireBatch = 200
)

// limit never skips: if Valkey fails the write is refused with 503.
func (s *Service) limit(ctx context.Context, scope, subject string, r Rule) error {
	lctx, cancel := context.WithTimeout(ctx, limiterTimeout)
	defer cancel()
	ra, err := s.d.Limiter.Hit(lctx, scope, subject, r.Max, r.Window)
	if err != nil {
		return domain.Unavailable(fmt.Errorf("rate limiter: %w", err))
	}
	if ra > 0 {
		return domain.ErrRateLimited(((ra + time.Second - 1) / time.Second) * time.Second)
	}
	return nil
}

// ---- views ----

// Person is a member reference in a reply. Names are personal data: never logged.
type Person struct{ ID, DisplayName string }

// View is the Request of features/spaces/spec.md Slice 4.
type View struct {
	ID              string
	Type            domain.Type
	Status          domain.Status
	RequestedBy     Person
	Target          *Person
	TargetExpenseID string // expense_delete only
	CreatedAt       time.Time
	ExpiresAt       time.Time
	Approvals       int
	Needed          int
	TargetExpense   *ExpenseBrief // expense_delete only
	MyVote          string        // approve, reject or none
	CanVote         bool
	CanCancel       bool
	Reason          string // empty means null
}

// ExpenseBrief is the summary of the expense an expense_delete request targets.
type ExpenseBrief = port.ExpenseBrief

func personOf(names map[string]string, id string) Person {
	return Person{ID: id, DisplayName: names[id]}
}

// view derives approvals, needed, myVote, canVote and canCancel exactly as the server decides them.
// Open: live tally over the current voters. Closed: the approvals actually cast, and the needed count frozen when it closed.
func view(it port.Item, me string, names map[string]string) View {
	r := it.Request
	v := View{ID: r.ID, Type: r.Type, Status: r.Status, RequestedBy: personOf(names, r.RequestedBy), TargetExpenseID: r.TargetExpenseID,
		CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt, MyVote: "none", Reason: r.Reason, TargetExpense: it.TargetExpense}
	if r.TargetID != "" {
		p := personOf(names, r.TargetID)
		v.Target = &p
	}
	if mv, ok := it.Votes[me]; ok {
		v.MyVote = string(mv)
	}
	tl := domain.Evaluate(r, it.Members, it.Votes)
	if r.Open() {
		v.Approvals, v.Needed = tl.Approvals, tl.Needed
		v.CanVote = domain.CanVote(r, me, it.Members, it.Votes)
		v.CanCancel = r.RequestedBy == me
		return v
	}
	for _, vote := range it.Votes {
		if vote == domain.VoteApprove {
			v.Approvals++
		}
	}
	v.Needed = tl.Needed
	if r.NeededFinal != nil {
		v.Needed = *r.NeededFinal
	}
	return v
}

func (s *Service) viewOf(ctx context.Context, items []port.Item, me string) ([]View, error) {
	ids := map[string]bool{}
	for _, it := range items {
		ids[it.Request.RequestedBy] = true
		if it.Request.TargetID != "" {
			ids[it.Request.TargetID] = true
		}
	}
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	sort.Strings(list)
	names, err := s.d.Store.Names(ctx, list)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(items))
	for _, it := range items {
		out = append(out, view(it, me, names))
	}
	return out, nil
}

// ---- reads ----

// Expire closes every open request past its time. The sweep goroutine calls it on a timer, and reads and votes call
// a narrower form of it first, so an expired request never answers as open.
func (s *Service) Expire(ctx context.Context) (int, error) {
	n, err := s.expire(ctx, "", "")
	return n, err
}

func (s *Service) expire(ctx context.Context, spaceID, userID string) (int, error) {
	done, err := s.d.Store.Expire(ctx, s.d.Clock.Now().UTC(), spaceID, userID, expireBatch)
	if err != nil {
		return 0, err
	}
	for _, e := range done {
		notify.Send(ctx, s.d.Notifier, notify.Event{Kind: notify.RequestDecided, SpaceID: e.SpaceID, RequestID: e.ID})
	}
	return len(done), nil
}

// List answers GET requests?status=open|closed. Any active member reads all of the Space's requests, the target of a
// removal included (they see it and have no vote buttons). Closed ones stay for 30 days.
func (s *Service) List(ctx context.Context, userID, rawSpaceID, status string) ([]View, error) {
	sid, ok := domain.ParseUUID(rawSpaceID)
	if !ok {
		return nil, domain.ErrNotFound
	}
	if status == "" {
		status = "open"
	}
	if status != "open" && status != "closed" {
		return nil, domain.ErrValidation(map[string]string{"status": "invalid"})
	}
	if _, found, err := s.d.Store.Access(ctx, sid, userID); err != nil {
		return nil, err
	} else if !found {
		return nil, domain.ErrNotFound
	}
	if _, err := s.expire(ctx, sid, ""); err != nil {
		return nil, err
	}
	now := s.d.Clock.Now().UTC()
	items, err := s.d.Store.List(ctx, sid, status == "open", now.Add(-domain.ClosedVisible))
	if err != nil {
		return nil, err
	}
	return s.viewOf(ctx, items, userID)
}

// OpenCount answers GET /v1/requests/open-count: open requests in my Spaces that wait for MY vote
// (I am a voter and have not voted). It is for a badge, not push.
func (s *Service) OpenCount(ctx context.Context, userID string) (int, error) {
	if _, err := s.expire(ctx, "", userID); err != nil {
		return 0, err
	}
	items, err := s.d.Store.OpenFor(ctx, userID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, it := range items {
		if _, voted := it.Votes[userID]; !voted && domain.CanVote(it.Request, userID, it.Members, it.Votes) {
			n++
		}
	}
	return n, nil
}

// ---- writes ----

// scope is what every write needs once the caller is known to be an active member.
type scope struct {
	tx     port.Tx
	acc    port.Access
	now    time.Time
	userID string
	events []notify.Event
}

// emit queues an event for after the commit. Only ids, never names.
func (sc *scope) emit(k notify.Kind, requestID string, targets ...string) {
	ids := []string{}
	for _, t := range targets {
		if t != "" {
			ids = append(ids, t)
		}
	}
	sc.events = append(sc.events, notify.Event{Kind: k, SpaceID: sc.acc.SpaceID, ActorID: sc.userID, TargetIDs: ids, RequestID: requestID})
}

func (sc *scope) audit(ctx context.Context, action, entity, entityID string, meta map[string]string) error {
	return sc.tx.Audit(ctx, port.AuditEntry{SpaceID: sc.acc.SpaceID, ActorID: sc.userID, Action: action, Entity: entity, EntityID: entityID, Meta: meta, At: sc.now})
}

// run does everything that can refuse a request before it can cost anything, then runs the write.
//  1. the user budget, 2. a lock free read (not a member is 404, a role that may not do this is 403),
//  3. the Space budget, spent only by a request that will be allowed, 4. lazy expiry of this Space (own transaction),
//  5. the transaction, the Space lock and the authoritative re-check.
//
// Valkey is never called while a transaction or the lock is open. Events are sent only after the commit.
func (s *Service) run(ctx context.Context, userID, rawSpaceID string, allow func(domain.Role) bool, fn func(*scope) error) error {
	sid, ok := domain.ParseUUID(rawSpaceID)
	if !ok {
		return domain.ErrNotFound
	}
	if err := s.limit(ctx, scopeUser, userID, s.cfg.User); err != nil {
		return err
	}
	pre, found, err := s.d.Store.Access(ctx, sid, userID)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	if !allow(pre.Role) {
		return domain.ErrForbidden
	}
	if err := s.limit(ctx, scopeSpace, sid, s.cfg.Space); err != nil {
		return err
	}
	if _, err := s.expire(ctx, sid, ""); err != nil {
		return err
	}
	var sc *scope
	err = s.d.Store.InTx(ctx, func(tx port.Tx) error {
		if err := tx.LockSpace(ctx, sid); err != nil {
			return err
		}
		acc, found, err := tx.Access(ctx, sid, userID) // the role may have changed since the lock free read
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		if !allow(acc.Role) {
			return domain.ErrForbidden
		}
		sc = &scope{tx: tx, acc: acc, now: s.d.Clock.Now().UTC().Truncate(time.Second), userID: userID}
		return fn(sc)
	})
	if err != nil {
		return err
	}
	for _, e := range sc.events {
		notify.Send(ctx, s.d.Notifier, e)
	}
	return nil
}

func anyMember(domain.Role) bool { return true }

// ---- create ----

// CreateInput is the body of POST requests after JSON decoding. Strings are raw client text.
type CreateInput struct {
	ID              string
	Type            string
	TargetMemberID  string
	ConfirmName     string
	TargetExpenseID string
	Version         int
}

// Result is a request reply. Created is false for a replay of the same id and body.
type Result struct {
	View    View
	Created bool
}

type parsed struct {
	id, target, expense string
	typ                 domain.Type
	version             int
	confirm             string
}

func parseCreate(in CreateInput) (parsed, *domain.Error) {
	bad := map[string]string{}
	p := parsed{typ: domain.Type(in.Type)}
	if id, ok := domain.ParseClientID(in.ID); ok {
		p.id = id
	} else {
		bad["id"] = "invalid"
	}
	if !p.typ.Valid() {
		bad["type"] = "invalid"
	}
	// A field that does not belong to the type is refused, never ignored: a client that sends one has a bug, and the
	// idempotency comparison must only ever see the fields the type uses.
	foreign := func(names ...string) {
		has := map[string]bool{"targetMemberId": in.TargetMemberID != "", "confirmName": in.ConfirmName != "",
			"targetExpenseId": in.TargetExpenseID != "", "version": in.Version != 0}
		for _, n := range names {
			if has[n] {
				bad[n] = "invalid"
			}
		}
	}
	switch p.typ {
	case domain.TypeRemoval, domain.TypeOwnershipTransfer:
		foreign("confirmName", "targetExpenseId", "version")
		if in.TargetMemberID == "" {
			bad["targetMemberId"] = "required"
		} else if id, ok := domain.ParseUUID(in.TargetMemberID); ok {
			p.target = id
		} else {
			bad["targetMemberId"] = "invalid"
		}
	case domain.TypeDeleteSpace:
		foreign("targetMemberId", "targetExpenseId", "version")
		if in.ConfirmName == "" {
			bad["confirmName"] = "required"
		}
		p.confirm = in.ConfirmName
	case domain.TypeExpenseDelete:
		foreign("targetMemberId", "confirmName")
		if id, ok := domain.ParseUUID(in.TargetExpenseID); ok {
			p.expense = id
		} else {
			bad["targetExpenseId"] = "invalid"
		}
		if in.Version < 1 {
			bad["version"] = "invalid"
		}
		p.version = in.Version
	}
	if len(bad) > 0 {
		return p, domain.ErrValidation(bad)
	}
	return p, nil
}

func startersOf(t domain.Type) func(domain.Role) bool {
	switch t {
	case domain.TypeRemoval, domain.TypeExpenseDelete:
		return func(r domain.Role) bool { return r == domain.RoleOwner || r == domain.RoleEditor }
	}
	return func(r domain.Role) bool { return r == domain.RoleOwner }
}

// Create starts a request. Idempotent on the client id: 201 the first time, 200 for the same body again,
// 409 conflict for another body, another caller or another Space.
func (s *Service) Create(ctx context.Context, userID, spaceID string, in CreateInput) (Result, error) {
	p, verr := parseCreate(in)
	if verr != nil {
		return Result{}, verr
	}
	var res Result
	err := s.run(ctx, userID, spaceID, startersOf(p.typ), func(sc *scope) error {
		if prev, found, err := sc.tx.RequestByID(ctx, p.id); err != nil {
			return err
		} else if found {
			// A replay answers with the request as it is now. Anything else is one identical conflict,
			// so another Space's request id is never revealed.
			if prev.SpaceID != sc.acc.SpaceID || prev.RequestedBy != userID || prev.Type != p.typ ||
				prev.TargetID != p.target || prev.TargetExpenseID != p.expense || prev.ExpenseVersion != p.version {
				return domain.ErrConflict
			}
			v, err := s.load(ctx, sc, p.id)
			res = Result{View: v, Created: false}
			return err
		}
		members, err := sc.tx.Members(ctx, sc.acc.SpaceID)
		if err != nil {
			return err
		}
		if err := s.checkStart(ctx, sc, p, members); err != nil {
			return err
		}
		r := domain.Request{ID: p.id, SpaceID: sc.acc.SpaceID, Type: p.typ, Status: domain.StatusOpen, RequestedBy: userID,
			TargetID: p.target, TargetExpenseID: p.expense, ExpenseVersion: p.version,
			CreatedAt: sc.now, ExpiresAt: sc.now.Add(domain.TTL(p.typ))}
		inserted, err := sc.tx.InsertRequest(ctx, r)
		if err != nil {
			return err
		}
		if !inserted {
			return domain.ErrRequestExists // an open removal for that target, or an open delete or transfer, exists
		}
		if err := sc.audit(ctx, "request.create", "request", r.ID, auditMeta(r)); err != nil {
			return err
		}
		sc.emit(notify.RequestCreated, r.ID, p.target)
		alone := domain.OwnerActsAlone(p.typ, sc.acc.Role)
		if p.typ == domain.TypeRemoval && !alone { // the requester counts as the first approval (9.2)
			if err := sc.tx.SetVote(ctx, r.ID, userID, domain.VoteApprove, sc.now); err != nil {
				return err
			}
		}
		votes, err := sc.tx.Votes(ctx, r.ID)
		if err != nil {
			return err
		}
		tl := domain.Evaluate(r, members, votes)
		if alone { // no vote at all (0.11 item 2); the delete rail already passed
			tl.Needed, tl.Decision = 0, domain.Approved
		}
		if err := s.settle(ctx, sc, r, members, tl, true); err != nil {
			return err
		}
		v, err := s.load(ctx, sc, r.ID)
		res = Result{View: v, Created: true}
		return err
	})
	return res, err
}

func auditMeta(r domain.Request) map[string]string {
	m := map[string]string{"requestId": r.ID, "type": string(r.Type)}
	if r.TargetID != "" {
		m["targetId"] = r.TargetID
	}
	if r.TargetExpenseID != "" {
		m["targetId"] = r.TargetExpenseID
		m["version"] = fmt.Sprint(r.ExpenseVersion)
	}
	return m
}

func isActive(members []domain.Member, id string) (domain.Member, bool) {
	for _, m := range members {
		if m.ID == id {
			return m, true
		}
	}
	return domain.Member{}, false
}

// checkStart applies the per type rules before anything is written.
func (s *Service) checkStart(ctx context.Context, sc *scope, p parsed, members []domain.Member) error {
	switch p.typ {
	case domain.TypeRemoval:
		t, ok := isActive(members, p.target)
		if !ok {
			return domain.ErrMemberNotFound
		}
		if p.target == sc.userID {
			return domain.ErrValidation(map[string]string{"targetMemberId": "invalid"}) // leave instead
		}
		if t.Role == domain.RoleOwner {
			return domain.ErrOwnerRoleLocked // the Owner leaves only by ownership_transfer, then leave
		}
	case domain.TypeOwnershipTransfer:
		if _, ok := isActive(members, p.target); !ok {
			return domain.ErrMemberNotFound
		}
		if p.target == sc.userID {
			return domain.ErrValidation(map[string]string{"targetMemberId": "invalid"})
		}
	case domain.TypeDeleteSpace:
		if p.confirm != sc.acc.SpaceName {
			return domain.ErrValidation(map[string]string{"confirmName": "invalid"})
		}
		reasons, err := sc.tx.DeleteReasons(ctx, sc.acc.SpaceID)
		if err != nil {
			return err
		}
		if len(reasons) > 0 {
			return domain.ErrDeleteBlocked(reasons)
		}
	case domain.TypeExpenseDelete:
		st, found, err := sc.tx.ExpenseState(ctx, sc.acc.SpaceID, p.expense, sc.now)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		if st.Deleted {
			return domain.ErrConflict
		}
		if st.Version != p.version {
			return domain.ErrVersionConflict
		}
		switch st.Window {
		case string(domain.CodePeriodLocked):
			return domain.ErrPeriodLocked
		case string(domain.CodeDateInFuture):
			return domain.ErrDateInFuture
		}
	}
	return nil
}

func (s *Service) load(ctx context.Context, sc *scope, id string) (View, error) {
	it, found, err := sc.tx.Item(ctx, sc.acc.SpaceID, id)
	if err != nil {
		return View{}, err
	}
	if !found {
		return View{}, errors.New("requests: request vanished inside its transaction")
	}
	ids := []string{it.Request.RequestedBy}
	if it.Request.TargetID != "" {
		ids = append(ids, it.Request.TargetID)
	}
	names, err := sc.tx.Names(ctx, ids)
	if err != nil {
		return View{}, err
	}
	return view(it, sc.userID, names), nil
}

// ---- vote and cancel ----

// Vote records approve or reject. One transaction locks the Space and the request row, so two last votes at once
// complete the request exactly once.
func (s *Service) Vote(ctx context.Context, userID, spaceID, requestID string, vote domain.Vote) (View, error) {
	rid, ok := domain.ParseUUID(requestID)
	if !ok {
		return View{}, domain.ErrNotFound
	}
	var out View
	err := s.run(ctx, userID, spaceID, anyMember, func(sc *scope) error {
		r, found, err := sc.tx.RequestForUpdate(ctx, sc.acc.SpaceID, rid)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		if !r.Open() || domain.Expired(r, sc.now) {
			return domain.ErrRequestClosed
		}
		members, err := sc.tx.Members(ctx, sc.acc.SpaceID)
		if err != nil {
			return err
		}
		votes, err := sc.tx.Votes(ctx, rid)
		if err != nil {
			return err
		}
		if !domain.CanVote(r, userID, members, nil) {
			return domain.ErrNotAVoter
		}
		if !domain.CanCast(votes[userID], vote) {
			return domain.ErrAlreadyVoted
		}
		if err := sc.tx.SetVote(ctx, rid, userID, vote, sc.now); err != nil {
			return err
		}
		votes[userID] = vote
		action := "request.approve"
		if vote == domain.VoteReject {
			action = "request.reject"
		}
		if err := sc.audit(ctx, action, "request", rid, auditMeta(r)); err != nil {
			return err
		}
		if err := s.settle(ctx, sc, r, members, domain.Evaluate(r, members, votes), false); err != nil {
			return err
		}
		out, err = s.load(ctx, sc, rid)
		return err
	})
	return out, err
}

// Cancel ends an open request. Only the requester may.
func (s *Service) Cancel(ctx context.Context, userID, spaceID, requestID string) (View, error) {
	rid, ok := domain.ParseUUID(requestID)
	if !ok {
		return View{}, domain.ErrNotFound
	}
	var out View
	err := s.run(ctx, userID, spaceID, anyMember, func(sc *scope) error {
		r, found, err := sc.tx.RequestForUpdate(ctx, sc.acc.SpaceID, rid)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		if !r.Open() || domain.Expired(r, sc.now) {
			return domain.ErrRequestClosed
		}
		if r.RequestedBy != userID {
			return domain.ErrForbidden
		}
		members, err := sc.tx.Members(ctx, sc.acc.SpaceID)
		if err != nil {
			return err
		}
		votes, err := sc.tx.Votes(ctx, rid)
		if err != nil {
			return err
		}
		if err := s.closeWith(ctx, sc, r, domain.StatusCancelled, domain.ReasonRequesterCancel, domain.Evaluate(r, members, votes).Needed); err != nil {
			return err
		}
		if err := sc.audit(ctx, "request.cancel", "request", rid, auditMeta(r)); err != nil {
			return err
		}
		out, err = s.load(ctx, sc, rid)
		return err
	})
	return out, err
}

// closeWith ends the request and queues the decided event.
func (s *Service) closeWith(ctx context.Context, sc *scope, r domain.Request, st domain.Status, reason string, needed int) error {
	ok, err := sc.tx.CloseRequest(ctx, r.ID, st, reason, needed, sc.now)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("requests: closing a request that was not open under its lock")
	}
	sc.emit(notify.RequestDecided, r.ID, r.TargetID)
	return nil
}

// settle applies a tally: pending does nothing, rejected closes, approved completes the action exactly once.
// atCreate is true for the Owner who acts alone or a request that is decided the moment it is made.
func (s *Service) settle(ctx context.Context, sc *scope, r domain.Request, members []domain.Member, tl domain.Tally, atCreate bool) error {
	switch tl.Decision {
	case domain.Pending:
		return nil
	case domain.Rejected:
		return s.closeWith(ctx, sc, r, domain.StatusRejected, tl.CloseReason, tl.Needed)
	}
	return s.complete(ctx, sc, r, members, tl.Needed, atCreate)
}
