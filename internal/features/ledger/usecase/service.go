// Package usecase holds the ledger write use cases. It depends on ports only: no Echo, sqlx or Valkey.
package usecase

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
)

type Deps struct {
	Store   port.Store
	Clock   domain.Clock
	IDs     port.IDs
	Limiter port.RateLimiter
}

// Rule is a fixed window rate limit.
type Rule struct {
	Max    int
	Window time.Duration
}

// Config holds the write limits: one budget per user and one per Space (all members together).
type Config struct{ WriteUser, WriteSpace Rule }

type Service struct {
	d   Deps
	cfg Config
}

// New panics at startup when the limiter or a rule is missing, so a wiring slip can never leave writes unlimited.
func New(d Deps, cfg Config) *Service {
	if d.Limiter == nil || cfg.WriteUser.Max <= 0 || cfg.WriteUser.Window <= 0 || cfg.WriteSpace.Max <= 0 || cfg.WriteSpace.Window <= 0 {
		panic("ledger: rate limiter or write limits are not set")
	}
	return &Service{d: d, cfg: cfg}
}

const (
	scopeWriteUser  = "ledger_write_user"
	scopeWriteSpace = "ledger_write_space"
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

// scope is what every write needs once the caller is known to be an active member.
type scope struct {
	tx     port.Tx
	acc    port.Access
	loc    *time.Location
	now    time.Time
	today  domain.Day
	userID string
}

// isOwner and canEdit are the role gates a write passes before it can spend any budget or take any lock.
func isOwner(r domain.Role) bool { return r == domain.RoleOwner }

// limiterTimeout bounds one Valkey call, so a stuck Valkey fails the write fast with 503.
const limiterTimeout = 500 * time.Millisecond

// run does everything that can refuse a request before it can cost anything, then runs the write.
//  1. the user budget (an attacker spends only their own),
//  2. a lock free read: not a member of an active Space is 404, a role that may not do this is 403,
//  3. the Space budget, spent only by a request that will be allowed, so refused requests cannot lock members out,
//  4. only then the transaction, the Space lock and the authoritative re-check.
//
// Valkey is never called while a transaction or the Space lock is open. Writes in one Space are serialised.
func (s *Service) run(ctx context.Context, userID, spaceID string, allow func(domain.Role) bool, fn func(scope) error) error {
	sid, ok := domain.ParseUUID(spaceID)
	if !ok {
		return domain.ErrNotFound
	}
	if err := s.limit(ctx, scopeWriteUser, userID, s.cfg.WriteUser); err != nil {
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
	if err := s.limit(ctx, scopeWriteSpace, sid, s.cfg.WriteSpace); err != nil {
		return err
	}
	return s.d.Store.InTx(ctx, func(tx port.Tx) error {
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
		loc, err := time.LoadLocation(acc.Timezone)
		if err != nil {
			return fmt.Errorf("ledger: stored timezone is not loadable: %w", err)
		}
		now := s.d.Clock.Now().UTC()
		return fn(scope{tx: tx, acc: acc, loc: loc, now: now, today: domain.DayOf(now.In(loc)), userID: userID})
	})
}

func (sc scope) editableFrom(ctx context.Context) (domain.Day, error) {
	reset, err := sc.tx.LastReset(ctx, sc.acc.SpaceID)
	if err != nil {
		return 0, err
	}
	var r *domain.Reset
	if reset != nil {
		r = &domain.Reset{Seq: reset.Seq, Date: reset.Date}
	}
	return domain.EditableFrom(sc.today, r), nil
}

func (sc scope) checkWindow(ctx context.Context, dates ...domain.Day) error {
	from, err := sc.editableFrom(ctx)
	if err != nil {
		return err
	}
	for _, d := range dates {
		if e := domain.CheckEditable(d, sc.today, from); e != nil {
			return e
		}
	}
	return nil
}

func (sc scope) audit(ctx context.Context, action, entity, entityID string, meta map[string]string) error {
	return sc.tx.InsertAudit(ctx, port.AuditEntry{SpaceID: sc.acc.SpaceID, ActorID: sc.userID,
		Action: action, Entity: entity, EntityID: entityID, Meta: meta, At: sc.now})
}

func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// ---- expenses ----

// ExpenseInput is a create or update body after JSON decoding. Strings are raw client text.
type ExpenseInput struct {
	ID            string // create only, optional UUID v4
	Version       int    // update only
	Amount        int64
	FundingSource string
	PayerID       string
	Date          string
	Note          string
}

type expenseFields struct {
	amount  int64
	funding domain.Funding
	payer   string // empty: default to the caller
	date    domain.Day
	hasDate bool
	note    string
}

// parseExpense checks the shape before any database work. update demands every field (it replaces them all).
func parseExpense(in ExpenseInput, update bool) (expenseFields, *domain.Error) {
	bad := map[string]string{}
	f := expenseFields{amount: in.Amount}
	if !domain.ValidAmount(in.Amount) {
		bad["amount"] = "invalid"
	}
	fund, ok := domain.ParseFunding(in.FundingSource, !update)
	if !ok {
		bad["fundingSource"] = "invalid"
	}
	f.funding = fund
	if in.PayerID != "" {
		if id, ok := domain.ParseUUID(in.PayerID); ok {
			f.payer = id
		} else {
			bad["payerId"] = "invalid"
		}
	} else if update {
		bad["payerId"] = "required"
	}
	if in.Date != "" {
		if d, err := domain.ParseDay(in.Date); err == nil {
			f.date, f.hasDate = d, true
		} else {
			bad["date"] = "invalid"
		}
	} else if update {
		bad["date"] = "required"
	}
	note, ok := domain.NormalizeNote(in.Note)
	if !ok {
		bad["note"] = "invalid"
	}
	f.note = note
	if update && in.Version < 1 {
		bad["version"] = "invalid"
	}
	if len(bad) > 0 {
		return f, domain.Validation(bad)
	}
	return f, nil
}

// CreateExpense adds an expense (Owner, Editor). A repeat of the same id and body is a replay (Created false).
func (s *Service) CreateExpense(ctx context.Context, userID, spaceID string, in ExpenseInput) (ExpenseResult, error) {
	f, verr := parseExpense(in, false)
	id := ""
	if in.ID != "" {
		cid, ok := domain.ParseClientID(in.ID)
		if !ok {
			if verr == nil {
				verr = domain.Validation(map[string]string{})
			}
			verr.Fields["id"] = "invalid"
		}
		id = cid
	}
	if verr != nil {
		return ExpenseResult{}, verr
	}
	var res ExpenseResult
	err := s.run(ctx, userID, spaceID, domain.Role.CanEdit, func(sc scope) error {
		payer := f.payer
		if payer == "" {
			payer = userID
		}
		date := f.date
		if !f.hasDate {
			date = sc.today
		}
		if id == "" {
			id = s.d.IDs.NewID()
		}
		if prev, found, err := sc.tx.ExpenseByID(ctx, sc.acc.SpaceID, id); err != nil {
			return err
		} else if found {
			if prev.CreatedBy != userID || !sameBody(prev, f, payer, date) {
				return domain.ErrConflict
			}
			return s.expenseReply(ctx, sc, prev, false, &res)
		}
		if err := sc.checkWindow(ctx, date); err != nil {
			return err
		}
		if err := s.checkPayer(ctx, sc, payer); err != nil {
			return err
		}
		seq, err := sc.tx.NextSeq(ctx, sc.acc.SpaceID)
		if err != nil {
			return err
		}
		row := port.ExpenseRow{ID: id, SpaceID: sc.acc.SpaceID, Seq: seq, Amount: f.amount, Funding: f.funding, PayerID: payer,
			Date: date, Note: f.note, Version: 1, CreatedBy: userID, UpdatedBy: userID, CreatedAt: sc.now, UpdatedAt: sc.now}
		inserted, err := sc.tx.InsertExpense(ctx, row)
		if err != nil {
			return err
		}
		if !inserted { // cannot happen under the Space lock, kept so a race still answers conflict
			return domain.ErrConflict
		}
		if err := sc.audit(ctx, "expense.create", "expense", id, map[string]string{"memberId": payer, "date": date.String(), "version": "1"}); err != nil {
			return err
		}
		return s.expenseReply(ctx, sc, row, true, &res)
	})
	return res, err
}

func sameBody(prev port.ExpenseRow, f expenseFields, payer string, date domain.Day) bool {
	return prev.Amount == f.amount && prev.Funding == f.funding && prev.PayerID == payer && prev.Date == date && prev.Note == f.note
}

// checkPayer enforces that the payer is an active member. Any active member may pay, there is no collector role.
func (s *Service) checkPayer(ctx context.Context, sc scope, payer string) error {
	m, found, err := sc.tx.Member(ctx, sc.acc.SpaceID, payer)
	if err != nil {
		return err
	}
	if !found || !m.Active {
		return domain.ErrMemberNotFound
	}
	return nil
}

// UpdateExpense replaces every editable field. A stale version answers version_conflict with the latest expense.
func (s *Service) UpdateExpense(ctx context.Context, userID, spaceID, expenseID string, in ExpenseInput) (ExpenseResult, error) {
	f, verr := parseExpense(in, true)
	eid, ok := domain.ParseUUID(expenseID)
	if !ok {
		return ExpenseResult{}, domain.ErrNotFound
	}
	if verr != nil {
		return ExpenseResult{}, verr
	}
	var res ExpenseResult
	err := s.run(ctx, userID, spaceID, domain.Role.CanEdit, func(sc scope) error {
		cur, found, err := sc.tx.ExpenseByID(ctx, sc.acc.SpaceID, eid)
		if err != nil {
			return err
		}
		if !found || cur.SpaceID != sc.acc.SpaceID {
			return domain.ErrNotFound
		}
		if cur.Version != in.Version || cur.Deleted {
			return s.conflict(ctx, sc, cur)
		}
		if err := sc.checkWindow(ctx, cur.Date, f.date); err != nil {
			return err
		}
		if err := s.checkPayer(ctx, sc, f.payer); err != nil {
			return err
		}
		next := cur
		next.Amount, next.Funding, next.PayerID, next.Date, next.Note = f.amount, f.funding, f.payer, f.date, f.note
		next.Version, next.UpdatedBy, next.UpdatedAt = cur.Version+1, userID, sc.now
		ok, err := sc.tx.UpdateExpense(ctx, next)
		if err != nil {
			return err
		}
		if !ok {
			return s.conflict(ctx, sc, cur)
		}
		if err := sc.audit(ctx, "expense.update", "expense", eid, map[string]string{"memberId": f.payer, "date": f.date.String(), "version": fmt.Sprint(next.Version)}); err != nil {
			return err
		}
		return s.expenseReply(ctx, sc, next, true, &res)
	})
	return res, err
}

// DeleteExpense soft deletes and RestoreExpense undoes it, both with the version the client last saw.
// Only the Owner does this directly. An Editor's delete is a request that another Editor or the Owner approves (requests feature).
func (s *Service) DeleteExpense(ctx context.Context, userID, spaceID, expenseID string, version int) (ExpenseResult, error) {
	return s.setDeleted(ctx, userID, spaceID, expenseID, version, true)
}

func (s *Service) RestoreExpense(ctx context.Context, userID, spaceID, expenseID string, version int) (ExpenseResult, error) {
	return s.setDeleted(ctx, userID, spaceID, expenseID, version, false)
}

func (s *Service) setDeleted(ctx context.Context, userID, spaceID, expenseID string, version int, deleted bool) (ExpenseResult, error) {
	eid, ok := domain.ParseUUID(expenseID)
	if !ok {
		return ExpenseResult{}, domain.ErrNotFound
	}
	if version < 1 {
		return ExpenseResult{}, domain.Validation(map[string]string{"version": "invalid"})
	}
	action := "expense.restore"
	if deleted {
		action = "expense.delete"
	}
	var res ExpenseResult
	err := s.run(ctx, userID, spaceID, isOwner, func(sc scope) error {
		cur, found, err := sc.tx.ExpenseByID(ctx, sc.acc.SpaceID, eid)
		if err != nil {
			return err
		}
		if !found || cur.SpaceID != sc.acc.SpaceID {
			return domain.ErrNotFound
		}
		if cur.Version != version {
			return s.conflict(ctx, sc, cur)
		}
		if cur.Deleted == deleted { // already in the wanted state: nothing to do, same reply
			return s.expenseReply(ctx, sc, cur, false, &res)
		}
		if err := sc.checkWindow(ctx, cur.Date); err != nil {
			return err
		}
		ok, err := sc.tx.SetExpenseDeleted(ctx, eid, sc.acc.SpaceID, version, deleted, userID, sc.now)
		if err != nil {
			return err
		}
		if !ok {
			return s.conflict(ctx, sc, cur)
		}
		cur.Deleted, cur.Version, cur.UpdatedBy, cur.UpdatedAt = deleted, version+1, userID, sc.now
		if err := sc.audit(ctx, action, "expense", eid, map[string]string{"date": cur.Date.String(), "version": fmt.Sprint(cur.Version)}); err != nil {
			return err
		}
		return s.expenseReply(ctx, sc, cur, true, &res)
	})
	return res, err
}

// conflict builds version_conflict carrying the latest expense, read fresh in the same transaction.
func (s *Service) conflict(ctx context.Context, sc scope, stale port.ExpenseRow) error {
	latest, found, err := sc.tx.ExpenseByID(ctx, sc.acc.SpaceID, stale.ID)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	snap, err := sc.tx.Snapshot(ctx, sc.acc.SpaceID, latest.Date.Month())
	if err != nil {
		return err
	}
	return domain.VersionConflict(expenseView(latest, names(snap)))
}

func (s *Service) expenseReply(ctx context.Context, sc scope, row port.ExpenseRow, created bool, out *ExpenseResult) error {
	sum, snap, err := s.summary(ctx, sc, sc.today.Month())
	if err != nil {
		return err
	}
	*out = ExpenseResult{Expense: expenseView(row, names(snap)), Summary: sum, Created: created}
	return nil
}

// ---- top-ups ----

type TopUpInput struct {
	ID       string
	MemberID string
	Amount   int64
	Date     string
}

// RecordTopUp records cash received from a member. Owner only (owner decision 2026-12-14, R-FUND-3 is applied by the engine on read).
func (s *Service) RecordTopUp(ctx context.Context, userID, spaceID string, in TopUpInput) (TopUpResult, error) {
	bad := map[string]string{}
	member, ok := domain.ParseUUID(in.MemberID)
	if !ok {
		bad["memberId"] = "invalid"
	}
	if !domain.ValidAmount(in.Amount) {
		bad["amount"] = "invalid"
	}
	var date domain.Day
	hasDate := false
	if in.Date != "" {
		d, err := domain.ParseDay(in.Date)
		if err != nil {
			bad["date"] = "invalid"
		}
		date, hasDate = d, err == nil
	}
	id := ""
	if in.ID != "" {
		cid, ok := domain.ParseClientID(in.ID)
		if !ok {
			bad["id"] = "invalid"
		}
		id = cid
	}
	if len(bad) > 0 {
		return TopUpResult{}, domain.Validation(bad)
	}
	var res TopUpResult
	err := s.run(ctx, userID, spaceID, isOwner, func(sc scope) error {
		if !hasDate {
			date = sc.today
		}
		if id == "" {
			id = s.d.IDs.NewID()
		}
		if prev, found, err := sc.tx.TopUpByID(ctx, sc.acc.SpaceID, id); err != nil {
			return err
		} else if found {
			if prev.RecordedBy != userID || prev.MemberID != member || prev.Amount != in.Amount || prev.Date != date {
				return domain.ErrConflict
			}
			return s.topUpReply(ctx, sc, prev, false, &res)
		}
		if err := sc.checkWindow(ctx, date); err != nil {
			return err
		}
		m, found, err := sc.tx.Member(ctx, sc.acc.SpaceID, member)
		if err != nil {
			return err
		}
		if !found || !m.Active {
			return domain.ErrMemberNotFound
		}
		seq, err := sc.tx.NextSeq(ctx, sc.acc.SpaceID)
		if err != nil {
			return err
		}
		row := port.TopUpRow{ID: id, SpaceID: sc.acc.SpaceID, Seq: seq, MemberID: member, Amount: in.Amount, Date: date, RecordedBy: userID, CreatedAt: sc.now}
		inserted, err := sc.tx.InsertTopUp(ctx, row)
		if err != nil {
			return err
		}
		if !inserted {
			return domain.ErrConflict
		}
		if err := sc.audit(ctx, "topup.create", "topup", id, map[string]string{"memberId": member, "date": date.String()}); err != nil {
			return err
		}
		return s.topUpReply(ctx, sc, row, true, &res)
	})
	return res, err
}

func (s *Service) topUpReply(ctx context.Context, sc scope, row port.TopUpRow, created bool, out *TopUpResult) error {
	sum, snap, err := s.summary(ctx, sc, sc.today.Month())
	if err != nil {
		return err
	}
	n := names(snap)
	*out = TopUpResult{TopUp: TopUpView{ID: row.ID, Member: n.person(row.MemberID), Amount: row.Amount, Date: row.Date.String(),
		RecordedBy: n.person(row.RecordedBy)}, Summary: sum, Created: created}
	return nil
}

// ---- attendance ----

// SetAttendance marks one member present or absent for one day (7.1). Owner and Editor.
func (s *Service) SetAttendance(ctx context.Context, userID, spaceID, date, memberID string, present bool) (AttendanceResult, error) {
	bad := map[string]string{}
	day, err := domain.ParseDay(date)
	if err != nil {
		bad["date"] = "invalid"
	}
	member, ok := domain.ParseUUID(memberID)
	if !ok {
		bad["memberId"] = "invalid"
	}
	if len(bad) > 0 {
		return AttendanceResult{}, domain.Validation(bad)
	}
	var res AttendanceResult
	err = s.run(ctx, userID, spaceID, domain.Role.CanEdit, func(sc scope) error {
		if err := sc.checkWindow(ctx, day); err != nil {
			return err
		}
		m, found, err := sc.tx.Member(ctx, sc.acc.SpaceID, member)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrMemberNotFound
		}
		if !inStay(m.Stays, day, sc.loc) {
			return domain.Validation(map[string]string{"memberId": "invalid"})
		}
		if err := sc.tx.UpsertAttendance(ctx, sc.acc.SpaceID, member, day, present, userID, sc.now); err != nil {
			return err
		}
		to := "absent"
		if present {
			to = "present"
		}
		if err := sc.audit(ctx, "attendance.set", "attendance", "", map[string]string{"memberId": member, "date": day.String(), "to": to}); err != nil {
			return err
		}
		sum, snap, err := s.summary(ctx, sc, sc.today.Month())
		if err != nil {
			return err
		}
		view, err := domain.SplitDay(ledgerOf(snap, sc.loc), day)
		if err != nil {
			return err
		}
		res = AttendanceResult{Day: dayDetail(view, names(snap), userID), Summary: sum}
		return nil
	})
	return res, err
}

func inStay(stays []port.Stay, day domain.Day, loc *time.Location) bool {
	for _, st := range stays {
		from, to := domain.DayOf(st.From.In(loc)), domain.NoEnd
		if st.To != nil {
			to = domain.DayOf(st.To.In(loc))
		}
		if day >= from && day <= to {
			return true
		}
	}
	return false
}

// ---- summary and views ----

type nameBook map[string]string

func (n nameBook) person(id string) Person { return Person{ID: id, DisplayName: n[id]} }

func names(snap port.Snapshot) nameBook {
	out := make(nameBook, len(snap.Members))
	for _, m := range snap.Members {
		out[m.ID] = m.DisplayName
	}
	return out
}

func expenseView(r port.ExpenseRow, n nameBook) ExpenseView {
	return ExpenseView{ID: r.ID, Amount: r.Amount, FundingSource: string(r.Funding), Payer: n.person(r.PayerID), Date: r.Date.String(),
		Note: r.Note, CreatedBy: n.person(r.CreatedBy), Version: r.Version, Deleted: r.Deleted,
		CreatedAt: rfc3339(r.CreatedAt), UpdatedAt: rfc3339(r.UpdatedAt)}
}

func dayDetail(v domain.DayView, n nameBook, me string) DayDetail {
	out := DayDetail{Date: v.Date.String(), Total: v.Total, PresentCount: v.PresentCount, PerPerson: v.PerPerson, Members: []DayMemberView{}}
	for _, m := range v.Members {
		out.Members = append(out.Members, DayMemberView{ID: m.ID, DisplayName: n[m.ID], IsMe: m.ID == me, Present: m.Present, Share: m.Share})
	}
	return out
}

// ledgerOf turns a snapshot into the engine's input, converting instants to days in the Space timezone.
func ledgerOf(snap port.Snapshot, loc *time.Location) domain.Ledger {
	var l domain.Ledger
	for _, m := range snap.Members {
		mem := domain.Member{ID: m.ID}
		for _, st := range m.Stays {
			w := domain.Window{From: domain.DayOf(st.From.In(loc)), To: domain.NoEnd}
			if st.To != nil {
				w.To = domain.DayOf(st.To.In(loc))
			}
			mem.Windows = append(mem.Windows, w)
		}
		l.Members = append(l.Members, mem)
	}
	for _, e := range snap.Expenses {
		l.Expenses = append(l.Expenses, domain.Expense{ID: e.ID, Seq: e.Seq, Amount: e.Amount, Funding: e.Funding, PayerID: e.PayerID, Date: e.Date, Deleted: e.Deleted})
	}
	for _, t := range snap.TopUps {
		l.TopUps = append(l.TopUps, domain.TopUp{ID: t.ID, Seq: t.Seq, MemberID: t.MemberID, Amount: t.Amount, Date: t.Date})
	}
	l.Marks = snap.Marks
	if snap.Reset != nil {
		l.Reset = &domain.Reset{Seq: snap.Reset.Seq, Date: snap.Reset.Date}
	}
	return l
}

// summary reads the ledger inside the current transaction and derives the figures with the engine.
func (s *Service) summary(ctx context.Context, sc scope, month domain.Month) (SummaryView, port.Snapshot, error) {
	snap, err := sc.tx.Snapshot(ctx, sc.acc.SpaceID, month)
	if err != nil {
		return SummaryView{}, snap, err
	}
	v, _, err := buildSummary(snap, sc.loc, sc.today, sc.userID, month)
	return v, snap, err
}

// compute runs the engine on a snapshot. A ledger the engine refuses is a server fault, never a client error.
func compute(snap port.Snapshot, loc *time.Location, today domain.Day, month domain.Month) (domain.Result, error) {
	res, err := domain.Compute(ledgerOf(snap, loc), today, month)
	if err != nil {
		if errors.Is(err, domain.ErrInvariant) || errors.Is(err, domain.ErrInvalid) || errors.Is(err, domain.ErrOverflow) || errors.Is(err, domain.ErrNoMembers) {
			return res, fmt.Errorf("ledger: engine refused the stored ledger: %w", err)
		}
		return res, err
	}
	return res, nil
}

// buildSummary is the summary object of every write reply and of GET summary, from one snapshot.
func buildSummary(snap port.Snapshot, loc *time.Location, today domain.Day, userID string, month domain.Month) (SummaryView, domain.Result, error) {
	res, err := compute(snap, loc, today, month)
	if err != nil {
		return SummaryView{}, res, err
	}
	var reset *domain.Reset
	if snap.Reset != nil {
		reset = &domain.Reset{Seq: snap.Reset.Seq, Date: snap.Reset.Date}
	}
	v := SummaryView{
		Period: PeriodView{Month: month.String(), StartDate: month.First().String(), EndDate: month.Last().String(),
			EditableFrom: domain.EditableFrom(today, reset).String()},
		Status: res.Status, Month: res.Month, Days: monthDays(snap, month),
	}
	for _, f := range res.Members {
		if f.ID == userID {
			v.Me = MeView{YourCost: f.Share, PaidIn: f.PaidIn, MonthCost: f.MonthShare,
				OverBy: max(0, f.Share-f.PaidIn), Credit: max(0, f.PaidIn-f.Share)}
		}
	}
	if snap.Reset != nil {
		v.LastReset = &ResetView{Date: snap.Reset.Date.String(), Left: snap.Reset.Left, Over: snap.Reset.Over, Note: snap.Reset.Note}
	}
	return v, res, nil
}

// monthDays is one row per day of the month that has at least one live expense, newest first.
func monthDays(snap port.Snapshot, month domain.Month) []DayTotal {
	byDay := map[domain.Day]*DayTotal{}
	for _, e := range snap.Expenses {
		if e.Deleted || e.Date.Month() != month {
			continue
		}
		row := byDay[e.Date]
		if row == nil {
			row = &DayTotal{Date: e.Date.String()}
			byDay[e.Date] = row
		}
		row.Total += e.Amount
		row.Count++
	}
	days := make([]domain.Day, 0, len(byDay))
	for d := range byDay {
		days = append(days, d)
	}
	sort.Slice(days, func(a, b int) bool { return days[a] > days[b] })
	out := make([]DayTotal, 0, len(days))
	for _, d := range days {
		out = append(out, *byDay[d])
	}
	return out
}
