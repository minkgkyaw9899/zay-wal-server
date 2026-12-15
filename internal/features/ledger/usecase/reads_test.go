package usecase

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
)

func mustDay(t *testing.T, s string) domain.Day {
	t.Helper()
	d, err := domain.ParseDay(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// put writes an expense straight into the fake store, so a test can date it outside the edit window.
func (e *env) put(t *testing.T, n int, date string, amount int64, payer string) {
	t.Helper()
	seq := e.store.st.seq[S1] + 1
	e.store.st.seq[S1] = seq
	id := fmt.Sprintf("00000000-0000-4000-a000-%012d", n)
	e.store.st.expenses[S1+"|"+id] = port.ExpenseRow{ID: id, SpaceID: S1, Seq: seq, Amount: amount, Funding: domain.FundingFund,
		PayerID: payer, Date: mustDay(t, date), Version: 1, CreatedBy: payer, UpdatedBy: payer, CreatedAt: e.clock.t, UpdatedAt: e.clock.t}
}

func (e *env) putTop(t *testing.T, n int, date string, amount int64, member string) {
	t.Helper()
	seq := e.store.st.seq[S1] + 1
	e.store.st.seq[S1] = seq
	id := fmt.Sprintf("00000000-0000-4000-b000-%012d", n)
	e.store.st.topups[S1+"|"+id] = port.TopUpRow{ID: id, SpaceID: S1, Seq: seq, MemberID: member, Amount: amount, Date: mustDay(t, date), RecordedBy: uA, CreatedAt: e.clock.t}
}

func fieldsOf(t *testing.T, err error) map[string]string {
	t.Helper()
	wantCode(t, err, domain.CodeValidation)
	return err.(*domain.Error).Fields
}

// ---- days ----

// L16, 17.24: one row per day from..to, newest first, zeros included, total is the sum. A payer filter changes
// day totals but never the status card.
func TestL16_DaysZerosIncludedAndPayerFilterKeepsStatus(t *testing.T) {
	e := newEnv()
	e.put(t, 1, "2026-12-12", 9000, uB)
	e.put(t, 2, "2026-12-12", 1000, uC)
	e.put(t, 3, "2026-12-14", 500, uB)
	r, err := e.svc.Days(ctx, uV, S1, "2026-12-10", "2026-12-14", "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range r.Items {
		got = append(got, fmt.Sprintf("%s:%d:%d", d.Date, d.Total, d.Count))
	}
	want := []string{"2026-12-14:500:1", "2026-12-13:0:0", "2026-12-12:10000:2", "2026-12-11:0:0", "2026-12-10:0:0"}
	if !reflect.DeepEqual(got, want) || r.Total != 10500 {
		t.Fatalf("%v total %d", got, r.Total)
	}
	f, err := e.svc.Days(ctx, uA, S1, "2026-12-10", "2026-12-14", uB)
	if err != nil || f.Total != 9500 || f.Items[2].Total != 9000 || f.Items[2].Count != 1 {
		t.Fatalf("%+v %v", f, err)
	}
	a, _ := e.svc.Summary(ctx, uA, S1, "")
	if a.Status.Spent != 10500 {
		t.Fatalf("status must not follow the payer filter: %+v", a.Status)
	}
}

func TestL16_DaysSkipDeletedExpenses(t *testing.T) {
	e := newEnv()
	r, _ := e.svc.CreateExpense(ctx, uA, S1, fundIn(700, "2026-12-14"))
	if _, err := e.svc.DeleteExpense(ctx, uA, S1, r.Expense.ID, 1); err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.Days(ctx, uA, S1, "2026-12-14", "2026-12-14", "")
	if err != nil || d.Total != 0 || len(d.Items) != 1 || d.Items[0].Count != 0 {
		t.Fatalf("%+v %v", d, err)
	}
}

// 6.6: at most 62 days, at most 3 years back, from not after to.
func TestL28_DaysRangeLimits(t *testing.T) {
	e := newEnv()
	if r, err := e.svc.Days(ctx, uA, S1, "2026-10-14", "2026-12-14", ""); err != nil || len(r.Items) != 62 {
		t.Fatalf("62 days must pass: %d %v", len(r.Items), err)
	}
	if _, err := e.svc.Days(ctx, uA, S1, "2026-10-13", "2026-12-14", ""); fieldsOf(t, err)["to"] == "" {
		t.Fatal("63 days must fail on to")
	}
	if _, err := e.svc.Days(ctx, uA, S1, "2023-12-14", "2023-12-20", ""); err != nil {
		t.Fatalf("exactly 3 years back is fine: %v", err)
	}
	if _, err := e.svc.Days(ctx, uA, S1, "2023-12-13", "2023-12-20", ""); fieldsOf(t, err)["from"] == "" {
		t.Fatal("older than 3 years must fail on from")
	}
	if _, err := e.svc.Days(ctx, uA, S1, "2026-12-14", "2026-12-13", ""); fieldsOf(t, err)["to"] == "" {
		t.Fatal("from after to")
	}
	for _, c := range [][3]string{{"", "2026-12-14", ""}, {"2026-12-01", "x", ""}, {"2026-12-01", "2026-12-14", "nope"}} {
		if _, err := e.svc.Days(ctx, uA, S1, c[0], c[1], c[2]); err == nil || code(t, err) != domain.CodeValidation {
			t.Fatalf("%v: %v", c, err)
		}
	}
}

// ---- history ----

func seedHistory(t *testing.T, e *env) {
	e.put(t, 1, "2026-11-02", 1000, uB)  // Monday, first week of the range
	e.put(t, 2, "2026-11-30", 2000, uB)  // Monday, last day of November
	e.put(t, 3, "2026-12-01", 4000, uC)  // same week as 11-30
	e.put(t, 4, "2026-12-14", 8000, uC)  // Monday, today
	e.put(t, 5, "2026-10-31", 99999, uC) // outside the range
	e.putTop(t, 1, "2026-11-05", 50000, uB)
	e.putTop(t, 2, "2026-12-02", 7000, uC)
	e.putTop(t, 3, "2026-10-01", 123, uC) // outside
}

// L29, 17.26, R-HIST-1 to 4: months and weeks over 1 Nov to 14 Dec add up to the same total, and a week
// spanning two months is one Weeks row (key = its Monday) and two Months rows.
func TestL29_HistoryMonthsAndWeeksAddUp(t *testing.T) {
	e := newEnv()
	seedHistory(t, e)
	months, err := e.svc.History(ctx, uV, S1, "2026-11-01", "2026-12-14", "month", "")
	if err != nil {
		t.Fatal(err)
	}
	if months.Total.Spent != 15000 || months.Total.TopUps != 57000 || months.Total.ExpenseCount != 4 || months.NextCursor != "" {
		t.Fatalf("%+v", months.Total)
	}
	if len(months.Items) != 2 || months.Items[0].Key != "2026-12" || months.Items[0].StartDate != "2026-12-01" || months.Items[0].EndDate != "2026-12-14" ||
		months.Items[0].Spent != 12000 || months.Items[0].TopUps != 7000 || months.Items[0].ExpenseCount != 2 ||
		months.Items[1].Key != "2026-11" || months.Items[1].StartDate != "2026-11-01" || months.Items[1].EndDate != "2026-11-30" || months.Items[1].Spent != 3000 {
		t.Fatalf("%+v", months.Items)
	}
	weeks, err := e.svc.History(ctx, uV, S1, "2026-11-01", "2026-12-14", "week", "")
	if err != nil {
		t.Fatal(err)
	}
	var sum, tops int64
	var n int
	for _, w := range weeks.Items {
		sum, tops, n = sum+w.Spent, tops+w.TopUps, n+w.ExpenseCount
	}
	if sum != weeks.Total.Spent || tops != weeks.Total.TopUps || n != 4 || sum != months.Total.Spent {
		t.Fatalf("weeks do not add up: %d %d %d %+v", sum, tops, n, weeks.Items)
	}
	// 11-02 week, the 11-30 week (holds 11-30, 12-01 and the top-up of 12-02), the 12-14 week.
	if len(weeks.Items) != 3 {
		t.Fatalf("%+v", weeks.Items)
	}
	if w := weeks.Items[1]; w.Key != "2026-11-30" || w.StartDate != "2026-11-30" || w.EndDate != "2026-12-06" || w.Spent != 6000 || w.TopUps != 7000 || w.Group != "week" {
		t.Fatalf("%+v", w)
	}
	if w := weeks.Items[2]; w.Key != "2026-11-02" || w.StartDate != "2026-11-02" || w.Spent != 1000 || w.TopUps != 50000 {
		t.Fatalf("%+v", w)
	}
	years, _ := e.svc.History(ctx, uV, S1, "2026-11-01", "2026-12-14", "year", "")
	if len(years.Items) != 1 || years.Items[0].Key != "2026" || years.Items[0].StartDate != "2026-11-01" || years.Items[0].EndDate != "2026-12-14" || years.Items[0].Spent != 15000 {
		t.Fatalf("%+v", years.Items)
	}
}

// R-HIST-2: a week that starts before the range only counts its days inside it, and its row is cut to the range.
func TestL29_HistoryWeekIsClippedToRange(t *testing.T) {
	e := newEnv()
	seedHistory(t, e)
	r, err := e.svc.History(ctx, uA, S1, "2026-11-04", "2026-12-14", "week", "")
	if err != nil {
		t.Fatal(err)
	}
	last := r.Items[len(r.Items)-1]
	if last.Key != "2026-11-02" || last.StartDate != "2026-11-04" || last.EndDate != "2026-11-08" || last.Spent != 0 || last.TopUps != 50000 {
		t.Fatalf("%+v", last)
	}
	if r.Total.Spent != 14000 { // the 1000 on 11-02 is outside the range and in no row
		t.Fatalf("%+v", r.Total)
	}
	first := r.Items[0]
	if first.StartDate != "2026-12-14" || first.EndDate != "2026-12-14" {
		t.Fatalf("the current week must stop at the range end: %+v", first)
	}
}

func TestL29_HistoryPagesAndCursor(t *testing.T) {
	e := newEnv()
	d := mustDay(t, "2026-12-14")
	for i := 0; i < 45; i++ { // one expense in each of 45 weeks
		e.put(t, i+1, (d - domain.Day(7*i)).String(), 100, uB)
	}
	var keys []string
	cursor := ""
	pages := 0
	for {
		r, err := e.svc.History(ctx, uA, S1, "2025-01-01", "2026-12-14", "week", cursor)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if r.Total.ExpenseCount != 45 || len(r.Items) > domain.HistoryPageSize {
			t.Fatalf("%+v", r)
		}
		for _, it := range r.Items {
			keys = append(keys, it.Key)
		}
		if r.NextCursor == "" {
			break
		}
		cursor = r.NextCursor
	}
	seen := map[string]bool{}
	for _, k := range keys {
		if seen[k] {
			t.Fatalf("duplicate row %s", k)
		}
		seen[k] = true
	}
	if pages != 3 || len(keys) != 45 {
		t.Fatalf("pages %d rows %d", pages, len(keys))
	}
	for i := 1; i < len(keys); i++ {
		if keys[i] >= keys[i-1] {
			t.Fatalf("not newest first: %v", keys)
		}
	}
	// A cursor of another grouping, or a forged one, is refused.
	r, _ := e.svc.History(ctx, uA, S1, "2025-01-01", "2026-12-14", "week", "")
	if _, err := e.svc.History(ctx, uA, S1, "2025-01-01", "2026-12-14", "month", r.NextCursor); fieldsOf(t, err)["cursor"] == "" {
		t.Fatal("cursor from another group")
	}
	if _, err := e.svc.History(ctx, uA, S1, "2025-01-01", "2026-12-14", "week", "###"); fieldsOf(t, err)["cursor"] == "" {
		t.Fatal("forged cursor")
	}
}

func TestL29_HistoryRangeAndParams(t *testing.T) {
	e := newEnv()
	if _, err := e.svc.History(ctx, uA, S1, "2023-12-14", "2026-12-14", "year", ""); err != nil {
		t.Fatalf("exactly 3 years: %v", err)
	}
	if _, err := e.svc.History(ctx, uA, S1, "2023-12-13", "2026-12-14", "year", ""); fieldsOf(t, err)["to"] == "" {
		t.Fatal("over 3 years")
	}
	for _, c := range [][3]string{{"", "2026-12-14", "week"}, {"2026-12-01", "", "week"}, {"2026-12-01", "2026-12-14", ""}, {"2026-12-01", "2026-12-14", "decade"}, {"2026-12-14", "2026-12-01", "week"}} {
		if _, err := e.svc.History(ctx, uA, S1, c[0], c[1], c[2], ""); err == nil || code(t, err) != domain.CodeValidation {
			t.Fatalf("%v: %v", c, err)
		}
	}
	r, err := e.svc.History(ctx, uA, S1, "2026-12-01", "2026-12-14", "month", "")
	if err != nil || r.Items == nil || r.Resets == nil || len(r.Items) != 0 || r.Total.Spent != 0 {
		t.Fatalf("empty history must be empty lists, not null: %+v %v", r, err)
	}
}

// Deleting an expense lowers its rows at once (17.26).
func TestL29_HistorySkipsDeletedExpenses(t *testing.T) {
	e := newEnv()
	x, _ := e.svc.CreateExpense(ctx, uA, S1, fundIn(700, "2026-12-14"))
	_, _ = e.svc.CreateExpense(ctx, uA, S1, fundIn(300, "2026-12-13"))
	if _, err := e.svc.DeleteExpense(ctx, uA, S1, x.Expense.ID, 1); err != nil {
		t.Fatal(err)
	}
	r, _ := e.svc.History(ctx, uA, S1, "2026-12-01", "2026-12-14", "month", "")
	if r.Total.Spent != 300 || r.Total.ExpenseCount != 1 || r.Items[0].Spent != 300 {
		t.Fatalf("%+v", r)
	}
}

// ---- summary, members ----

func TestSummaryMonthWindow(t *testing.T) {
	e := newEnv()
	if r, err := e.svc.Summary(ctx, uV, S1, ""); err != nil || r.Period.Month != "2026-12" {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := e.svc.Summary(ctx, uV, S1, "2026-11"); err != nil || r.Period.Month != "2026-11" || r.Period.EndDate != "2026-11-30" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, m := range []string{"2026-10", "2027-01", "2026-13", "2026-1", "x"} {
		if _, err := e.svc.Summary(ctx, uV, S1, m); fieldsOf(t, err)["month"] == "" {
			t.Fatalf("%s", m)
		}
	}
}

// Same figures as a write reply: the read and the write agree.
func TestSummaryEqualsWriteReply(t *testing.T) {
	e := newEnv()
	w, _ := e.svc.CreateExpense(ctx, uA, S1, fundIn(15000, "2026-12-14"))
	r, err := e.svc.Summary(ctx, uA, S1, "")
	if err != nil || !reflect.DeepEqual(r, w.Summary) {
		t.Fatalf("%+v vs %+v (%v)", r, w.Summary, err)
	}
}

func TestMembersAnyPastMonth(t *testing.T) {
	e := newEnv()
	e.put(t, 1, "2026-03-10", 4000, uB)
	r, err := e.svc.Members(ctx, uV, S1, "2026-03")
	if err != nil || len(r) != 4 {
		t.Fatalf("%+v %v", r, err)
	}
	var share, total int64
	me := 0
	roles := map[string]bool{}
	for _, m := range r {
		share += m.MonthShare
		total += m.PaidIn
		roles[m.Role] = true
		if m.IsMe {
			me++
			if m.ID != uV {
				t.Fatal("isMe on the wrong member")
			}
		}
		if m.DisplayName == "" {
			t.Fatal("name missing")
		}
	}
	if share != 4000 || me != 1 || !roles["viewer"] || !roles["owner"] || !roles["editor"] {
		t.Fatalf("%d %d %v", share, me, roles)
	}
	if r[0].Role != "owner" {
		t.Fatalf("owner first: %+v", r)
	}
	for _, m := range []string{"2027-01", "1999-12", "x"} {
		if _, err := e.svc.Members(ctx, uA, S1, m); fieldsOf(t, err)["month"] == "" {
			t.Fatalf("%s", m)
		}
	}
	if _, err := e.svc.Members(ctx, uA, S1, ""); err != nil {
		t.Fatal(err)
	}
}

// ---- lists and day ----

func TestExpensesOnOneDayOldestFirst(t *testing.T) {
	e := newEnv()
	a, _ := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 1, Date: "2026-12-14", Note: "first"})
	b, _ := e.svc.CreateExpense(ctx, uB, S1, ExpenseInput{Amount: 2, Date: "2026-12-14"})
	c, _ := e.svc.CreateExpense(ctx, uB, S1, ExpenseInput{Amount: 3, Date: "2026-12-14"})
	_, _ = e.svc.CreateExpense(ctx, uB, S1, ExpenseInput{Amount: 4, Date: "2026-12-13"})
	if _, err := e.svc.DeleteExpense(ctx, uA, S1, c.Expense.ID, 1); err != nil {
		t.Fatal(err)
	}
	r, err := e.svc.Expenses(ctx, uV, S1, "2026-12-14")
	if err != nil || len(r) != 2 || r[0].ID != a.Expense.ID || r[1].ID != b.Expense.ID || r[0].Note != "first" || r[0].Payer.DisplayName != "Aye" {
		t.Fatalf("%+v %v", r, err)
	}
	if r, _ := e.svc.Expenses(ctx, uV, S1, "2026-01-01"); r == nil || len(r) != 0 {
		t.Fatal("an empty day is an empty list, not null")
	}
	for _, d := range []string{"", "2026-13-01", "14-12-2026"} {
		if _, err := e.svc.Expenses(ctx, uV, S1, d); fieldsOf(t, err)["date"] == "" {
			t.Fatalf("%q", d)
		}
	}
}

func TestTopUpsSinceLastResetNewestFirst(t *testing.T) {
	e := newEnv()
	e.putTop(t, 1, "2026-12-01", 100, uB)
	e.putTop(t, 2, "2026-12-02", 200, uC)
	r, err := e.svc.TopUps(ctx, uV, S1)
	if err != nil || len(r) != 2 || r[0].Amount != 200 || r[1].Amount != 100 || r[0].Member.DisplayName != "Chaw" || r[0].RecordedBy.DisplayName != "Aye" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.svc.TopUps(ctx, uV, S1); r == nil || len(r) != 0 {
		t.Fatalf("a reset starts the list again: %+v", r)
	}
}

// The Day of GET days/{date} is the same object the attendance reply carries.
func TestDayReadMatchesAttendanceReply(t *testing.T) {
	e := newEnv()
	_, _ = e.svc.CreateExpense(ctx, uA, S1, fundIn(9000, "2026-12-14"))
	w, err := e.svc.SetAttendance(ctx, uA, S1, "2026-12-14", uB, false)
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.Day(ctx, uA, S1, "2026-12-14")
	if err != nil || !reflect.DeepEqual(d, w.Day) {
		t.Fatalf("%+v vs %+v (%v)", d, w.Day, err)
	}
	old, err := e.svc.Day(ctx, uA, S1, "2024-05-05") // any age, read only
	if err != nil || old.Total != 0 {
		t.Fatalf("%+v %v", old, err)
	}
	if _, err := e.svc.Day(ctx, uA, S1, "bad"); fieldsOf(t, err)["date"] == "" {
		t.Fatal("bad date")
	}
}

// ---- access ----

// Every read answers an outsider and a missing Space the same, even with bad parameters (no oracle), takes no
// Space lock and spends no write budget.
func TestReadsAreMemberOnlyLockFreeAndUnlimited(t *testing.T) {
	e := newEnv()
	lim := &fakeLimiter{counts: map[string]int{}}
	e.svc.d.Limiter = lim
	missing := "33333333-3333-4333-8333-333333333333"
	calls := map[string]func(user, space string) error{
		"summary":  func(u, s string) error { _, err := e.svc.Summary(ctx, u, s, "bad"); return err },
		"members":  func(u, s string) error { _, err := e.svc.Members(ctx, u, s, "bad"); return err },
		"expenses": func(u, s string) error { _, err := e.svc.Expenses(ctx, u, s, "bad"); return err },
		"topups":   func(u, s string) error { _, err := e.svc.TopUps(ctx, u, s); return err },
		"day":      func(u, s string) error { _, err := e.svc.Day(ctx, u, s, "bad"); return err },
		"days":     func(u, s string) error { _, err := e.svc.Days(ctx, u, s, "bad", "bad", ""); return err },
		"history":  func(u, s string) error { _, err := e.svc.History(ctx, u, s, "bad", "bad", "bad", ""); return err },
	}
	for name, call := range calls {
		for _, c := range [][2]string{{uX, S1}, {uA, missing}, {uA, "not-a-uuid"}} {
			if err := call(c[0], c[1]); err == nil || code(t, err) != domain.CodeNotFound {
				t.Fatalf("%s %v: %v", name, c, err)
			}
		}
		err := call(uV, S1) // a Reader passes access, then the bad parameter shows (topups has none)
		if name == "topups" && err != nil || name != "topups" && (err == nil || code(t, err) != domain.CodeValidation) {
			t.Fatalf("%s reader: %v", name, err)
		}
	}
	if e.store.locks != 0 || len(lim.counts) != 0 {
		t.Fatalf("locks %d limiter %v", e.store.locks, lim.counts)
	}
}

func TestReadsAnswer503WhenStoreIsDown(t *testing.T) {
	e := newEnv()
	e.store.down = true
	_, err := e.svc.Summary(ctx, uA, S1, "")
	wantCode(t, err, domain.CodeUnavailable)
	_, err = e.svc.History(ctx, uA, S1, "2026-12-01", "2026-12-14", "week", "")
	wantCode(t, err, domain.CodeUnavailable)
}
