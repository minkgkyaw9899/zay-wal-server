package usecase

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
)

// Read caps. A day holds at most 200 expenses in the reply, the top-up list at most 500 rows.
const (
	maxExpensesPerDay = 200
	maxTopUpsListed   = 500
)

// readScope is what a read needs once the caller is known to be an active member.
type readScope struct {
	rx     port.ReadTx
	acc    port.Access
	loc    *time.Location
	today  domain.Day
	userID string
}

// read runs one lock free, read only snapshot. A non-member, a former member and a missing Space all answer
// not_found. Parameters are validated inside fn, after membership is proven, so a bad parameter never tells an
// outsider anything. Reads spend no write budget and take no Space lock.
func (s *Service) read(ctx context.Context, userID, spaceID string, fn func(readScope) error) error {
	sid, ok := domain.ParseUUID(spaceID)
	if !ok {
		return domain.ErrNotFound
	}
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	found, err := s.d.Store.Read(rctx, sid, userID, func(acc port.Access, rx port.ReadTx) error {
		loc, err := time.LoadLocation(acc.Timezone)
		if err != nil {
			return fmt.Errorf("ledger: stored timezone is not loadable: %w", err)
		}
		now := s.d.Clock.Now().UTC()
		return fn(readScope{rx: rx, acc: acc, loc: loc, today: domain.DayOf(now.In(loc)), userID: userID})
	})
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	return nil
}

// parseMonth reads ?month=. Empty means the current month. summaryOnly limits it to the current and previous month (6.4).
func parseMonth(raw string, today domain.Day, summaryOnly bool) (domain.Month, *domain.Error) {
	cur := today.Month()
	if raw == "" {
		return cur, nil
	}
	m, err := domain.ParseMonth(raw)
	if err != nil || m > cur || m < domain.EarliestMonth || (summaryOnly && m < cur-1) {
		return 0, domain.Validation(map[string]string{"month": "invalid"})
	}
	return m, nil
}

// Summary is GET summary?month=. Only the current and previous month.
func (s *Service) Summary(ctx context.Context, userID, spaceID, month string) (SummaryView, error) {
	var out SummaryView
	err := s.read(ctx, userID, spaceID, func(rs readScope) error {
		m, verr := parseMonth(month, rs.today, true)
		if verr != nil {
			return verr
		}
		snap, err := rs.rx.Snapshot(ctx, rs.acc.SpaceID, m)
		if err != nil {
			return err
		}
		out, _, err = buildSummary(snap, rs.loc, rs.today, userID, m)
		return err
	})
	return out, err
}

var roleRank = map[domain.Role]int{domain.RoleOwner: 0, domain.RoleEditor: 1, domain.RoleViewer: 2}

// Members is GET members?month=: the active members with their figures since the last reset and for the month.
func (s *Service) Members(ctx context.Context, userID, spaceID, month string) ([]MemberView, error) {
	out := []MemberView{}
	err := s.read(ctx, userID, spaceID, func(rs readScope) error {
		m, verr := parseMonth(month, rs.today, false)
		if verr != nil {
			return verr
		}
		snap, err := rs.rx.Snapshot(ctx, rs.acc.SpaceID, m)
		if err != nil {
			return err
		}
		res, err := compute(snap, rs.loc, rs.today, m)
		if err != nil {
			return err
		}
		figures := make(map[string]domain.MemberFigures, len(res.Members))
		for _, f := range res.Members {
			figures[f.ID] = f
		}
		for _, mem := range snap.Members {
			if !mem.Active {
				continue
			}
			f := figures[mem.ID]
			out = append(out, MemberView{ID: mem.ID, DisplayName: mem.DisplayName, Role: string(mem.Role), IsMe: mem.ID == userID,
				Share: f.Share, MonthShare: f.MonthShare, PaidIn: f.PaidIn, Balance: f.Balance})
		}
		sort.Slice(out, func(a, b int) bool {
			if ra, rb := roleRank[domain.Role(out[a].Role)], roleRank[domain.Role(out[b].Role)]; ra != rb {
				return ra < rb
			}
			if out[a].DisplayName != out[b].DisplayName {
				return out[a].DisplayName < out[b].DisplayName
			}
			return out[a].ID < out[b].ID
		})
		return nil
	})
	return out, err
}

func dateParam(raw, field string, bad map[string]string) domain.Day {
	if raw == "" {
		bad[field] = "required"
		return 0
	}
	d, err := domain.ParseDay(raw)
	if err != nil {
		bad[field] = "invalid"
	}
	return d
}

func nameBookOf(members []port.MemberRow) nameBook {
	out := make(nameBook, len(members))
	for _, m := range members {
		out[m.ID] = m.DisplayName
	}
	return out
}

// Expenses is GET expenses?date=: one day, oldest first, deleted ones left out so the list matches the day total.
func (s *Service) Expenses(ctx context.Context, userID, spaceID, date string) ([]ExpenseView, error) {
	out := []ExpenseView{}
	err := s.read(ctx, userID, spaceID, func(rs readScope) error {
		bad := map[string]string{}
		day := dateParam(date, "date", bad)
		if len(bad) > 0 {
			return domain.Validation(bad)
		}
		rows, err := rs.rx.ExpensesOn(ctx, rs.acc.SpaceID, day, maxExpensesPerDay)
		if err != nil {
			return err
		}
		members, err := rs.rx.Members(ctx, rs.acc.SpaceID)
		if err != nil {
			return err
		}
		n := nameBookOf(members)
		for _, r := range rows {
			out = append(out, expenseView(r, n))
		}
		return nil
	})
	return out, err
}

// TopUps is GET topups: everything recorded since the last reset, newest first.
func (s *Service) TopUps(ctx context.Context, userID, spaceID string) ([]TopUpView, error) {
	out := []TopUpView{}
	err := s.read(ctx, userID, spaceID, func(rs readScope) error {
		rows, err := rs.rx.TopUpsSinceReset(ctx, rs.acc.SpaceID, maxTopUpsListed)
		if err != nil {
			return err
		}
		members, err := rs.rx.Members(ctx, rs.acc.SpaceID)
		if err != nil {
			return err
		}
		n := nameBookOf(members)
		for _, r := range rows {
			out = append(out, TopUpView{ID: r.ID, Member: n.person(r.MemberID), Amount: r.Amount, Date: r.Date.String(), RecordedBy: n.person(r.RecordedBy)})
		}
		return nil
	})
	return out, err
}

// Day is GET days/{date}: the same Day object the attendance reply carries. Any date, read only.
func (s *Service) Day(ctx context.Context, userID, spaceID, date string) (DayDetail, error) {
	var out DayDetail
	err := s.read(ctx, userID, spaceID, func(rs readScope) error {
		bad := map[string]string{}
		day := dateParam(date, "date", bad)
		if len(bad) > 0 {
			return domain.Validation(bad)
		}
		snap, err := rs.rx.DaySnapshot(ctx, rs.acc.SpaceID, day)
		if err != nil {
			return err
		}
		view, err := domain.SplitDay(ledgerOf(snap, rs.loc), day)
		if err != nil {
			return fmt.Errorf("ledger: day split: %w", err)
		}
		out = dayDetail(view, names(snap), userID)
		return nil
	})
	return out, err
}

// Days is GET days?from&to&payerId: one row per day, newest first, zeros included. The payer filter changes the
// totals only, never the status. At most 62 days, none older than 3 years.
func (s *Service) Days(ctx context.Context, userID, spaceID, from, to, payerID string) (DaysResult, error) {
	out := DaysResult{Items: []DayTotal{}}
	err := s.read(ctx, userID, spaceID, func(rs readScope) error {
		bad := map[string]string{}
		f := dateParam(from, "from", bad)
		t := dateParam(to, "to", bad)
		payer := ""
		if payerID != "" {
			id, ok := domain.ParseUUID(payerID)
			if !ok {
				bad["payerId"] = "invalid"
			}
			payer = id
		}
		if bad["from"] == "" && bad["to"] == "" {
			switch {
			case f > t:
				bad["to"] = "invalid"
			case int(t-f)+1 > domain.MaxDaysRange:
				bad["to"] = "range_too_large"
			case f < rs.today.AddYears(-domain.MaxHistoryYears):
				bad["from"] = "too_old"
			}
		}
		if len(bad) > 0 {
			return domain.Validation(bad)
		}
		aggs, err := rs.rx.DayTotals(ctx, rs.acc.SpaceID, f, t, payer)
		if err != nil {
			return err
		}
		by := make(map[domain.Day]port.DayAgg, len(aggs))
		for _, a := range aggs {
			by[a.Day] = a
		}
		for d := t; d >= f; d-- {
			a := by[d]
			out.Items = append(out.Items, DayTotal{Date: d.String(), Total: a.Total, Count: a.Count})
			out.Total += a.Total
		}
		return nil
	})
	return out, err
}

// History is GET history. Rows are the groups that hold at least one live expense or top-up, newest first, 20 per
// page, clipped to the range so they add up to the total (R-HIST-2, R-HIST-4). The database does the grouping.
func (s *Service) History(ctx context.Context, userID, spaceID, from, to, group, cursor string) (HistoryResult, error) {
	out := HistoryResult{Items: []HistoryRow{}, Resets: []ResetView{}}
	err := s.read(ctx, userID, spaceID, func(rs readScope) error {
		bad := map[string]string{}
		f := dateParam(from, "from", bad)
		t := dateParam(to, "to", bad)
		g, ok := domain.ParseGroup(group)
		if !ok {
			bad["group"] = "invalid"
		}
		if bad["from"] == "" && bad["to"] == "" {
			if f > t {
				bad["to"] = "invalid"
			} else if t > f.AddYears(domain.MaxHistoryYears) {
				bad["to"] = "range_too_large"
			}
		}
		var before domain.Day
		hasBefore := false
		if cursor != "" {
			cg, cd, ok := domain.DecodeHistoryCursor(cursor)
			if !ok || (bad["group"] == "" && cg != g) {
				bad["cursor"] = "invalid"
			}
			before, hasBefore = cd, ok
		}
		if len(bad) > 0 {
			return domain.Validation(bad)
		}
		spent, tops, n, err := rs.rx.HistoryTotal(ctx, rs.acc.SpaceID, f, t)
		if err != nil {
			return err
		}
		out.Total = HistoryTotal{Spent: spent, TopUps: tops, ExpenseCount: n}
		aggs, err := rs.rx.HistoryPage(ctx, port.HistoryQuery{SpaceID: rs.acc.SpaceID, From: f, To: t, Group: g,
			Before: before, HasBefore: hasBefore, Limit: domain.HistoryPageSize + 1})
		if err != nil {
			return err
		}
		if len(aggs) > domain.HistoryPageSize {
			aggs = aggs[:domain.HistoryPageSize]
			out.NextCursor = domain.EncodeHistoryCursor(g, aggs[len(aggs)-1].Start)
		}
		for _, a := range aggs {
			start, end := domain.Clip(a.Start, domain.BucketEnd(a.Start, g), f, t)
			out.Items = append(out.Items, HistoryRow{Key: domain.BucketKey(a.Start, g), Group: string(g), StartDate: start.String(), EndDate: end.String(),
				Spent: a.Spent, TopUps: a.TopUps, ExpenseCount: a.Expenses})
		}
		resets, err := rs.rx.Resets(ctx, rs.acc.SpaceID, f, t)
		if err != nil {
			return err
		}
		for _, r := range resets {
			out.Resets = append(out.Resets, ResetView{Date: r.Date.String(), Left: r.Left, Over: r.Over, Note: r.Note})
		}
		return nil
	})
	return out, err
}
