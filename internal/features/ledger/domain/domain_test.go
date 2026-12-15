package domain

import (
	"math/big"
	"math/rand/v2"
	"testing"
)

func d(s string) Day {
	v, err := ParseDay(s)
	if err != nil {
		panic(err)
	}
	return v
}

func m(s string) Month {
	v, err := ParseMonth(s)
	if err != nil {
		panic(err)
	}
	return v
}

// members returns n members "m1".."mn", all active since 2026-01-01.
func members(n int) []Member {
	out := make([]Member, n)
	for i := range out {
		out[i] = Member{ID: "m" + string(rune('1'+i)), Windows: []Window{{From: d("2026-01-01"), To: NoEnd}}}
	}
	return out
}

func figures(t *testing.T, r Result, id string) MemberFigures {
	t.Helper()
	for _, f := range r.Members {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("no figures for %s", id)
	return MemberFigures{}
}

func mustCompute(t *testing.T, l Ledger, today Day, month Month) Result {
	t.Helper()
	r, err := Compute(l, today, month)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	return r
}

func shares(r Result) []int64 {
	out := make([]int64, len(r.Members))
	for i, f := range r.Members {
		out[i] = f.Share
	}
	return out
}

func equalInts(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDays(t *testing.T) {
	if got := d("2026-12-14").String(); got != "2026-12-14" {
		t.Fatalf("round trip: %s", got)
	}
	if d("2026-12-15")-d("2026-12-14") != 1 || d("2027-01-01")-d("2026-12-31") != 1 {
		t.Fatal("consecutive days differ by one")
	}
	if m("2026-12").First() != d("2026-12-01") || m("2026-12").Last() != d("2026-12-31") || m("2028-02").Last() != d("2028-02-29") {
		t.Fatal("month bounds")
	}
	if d("2026-12-14").Month() != m("2026-12") {
		t.Fatal("day month")
	}
	for _, bad := range []string{"", "2026-2-1", "2026-13-01", "2026-02-30", "26-01-01", "2026-01-01T00:00:00Z", " 2026-01-01"} {
		if _, err := ParseDay(bad); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
	for _, bad := range []string{"", "2026-1", "2026-00", "2026-13", "2026-12-01"} {
		if _, err := ParseMonth(bad); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

// BUSINESS_LOGIC 17.3 and L4: 100,000 among 3 gives 33,334 / 33,333 / 33,333, extra unit to the earliest join.
func TestA3_ExactAmounts(t *testing.T) {
	l := Ledger{Members: members(3), Expenses: []Expense{{ID: "e1", Seq: 1, Amount: 100000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-10")}}}
	r := mustCompute(t, l, d("2026-12-14"), m("2026-12"))
	if got := shares(r); !equalInts(got, []int64{33334, 33333, 33333}) {
		t.Fatalf("shares %v", got)
	}
}

// Ties go to the earlier join date, then the smaller member id.
func TestA3_TieBreakJoinDateThenID(t *testing.T) {
	ms := []Member{
		{ID: "b", Windows: []Window{{From: d("2026-01-02"), To: NoEnd}}},
		{ID: "c", Windows: []Window{{From: d("2026-01-01"), To: NoEnd}}},
		{ID: "a", Windows: []Window{{From: d("2026-01-02"), To: NoEnd}}},
	}
	l := Ledger{Members: ms, Expenses: []Expense{{ID: "e1", Seq: 1, Amount: 100001, Funding: FundingFund, PayerID: "a", Date: d("2026-12-10")}}}
	r := mustCompute(t, l, d("2026-12-14"), m("2026-12"))
	// 100001 / 3 = 33333.67: every remainder ties, two extra units go to c (earliest join) then a (id).
	want := map[string]int64{"c": 33334, "a": 33334, "b": 33333}
	for id, w := range want {
		if got := figures(t, r, id).Share; got != w {
			t.Fatalf("%s share %d want %d", id, got, w)
		}
	}
}

// 17.2: 4 members, 7 days, D absent on the last day, cost 100,000.
func TestA2_PersonDaySplit(t *testing.T) {
	l := Ledger{
		Members:  members(4),
		Expenses: []Expense{{ID: "e1", Seq: 1, Amount: 100000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-03")}},
		Marks:    []Mark{{MemberID: "m4", Day: d("2026-12-07"), Present: false}},
	}
	// The month is read up to day 7 (today), so 7 days, D present 6 of them.
	r := mustCompute(t, l, d("2026-12-07"), m("2026-12"))
	if got := shares(r); !equalInts(got, []int64{25926, 25926, 25926, 22222}) {
		t.Fatalf("shares %v", got)
	}
}

// 17.15: a new member is charged only for days since joining.
func TestA15_NewMemberChargedFromJoin(t *testing.T) {
	ms := members(2)
	ms[1].Windows = []Window{{From: d("2026-12-05"), To: NoEnd}}
	l := Ledger{Members: ms, Expenses: []Expense{{ID: "e1", Seq: 1, Amount: 70000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-06")}}}
	r := mustCompute(t, l, d("2026-12-07"), m("2026-12"))
	// m1 7 days, m2 3 days (5, 6, 7): 70,000 * 7/10 and 3/10.
	if got := shares(r); !equalInts(got, []int64{49000, 21000}) {
		t.Fatalf("shares %v", got)
	}
}

// 17.16: a leaver is charged through the leave date inclusive and not after.
func TestA16_LeaverChargedThroughLeaveDate(t *testing.T) {
	ms := members(2)
	ms[1].Windows = []Window{{From: d("2026-01-01"), To: d("2026-12-03")}}
	l := Ledger{Members: ms, Expenses: []Expense{{ID: "e1", Seq: 1, Amount: 100000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-06")}}}
	r := mustCompute(t, l, d("2026-12-07"), m("2026-12"))
	// m1 7 days, m2 3 days (1, 2, 3).
	if got := shares(r); !equalInts(got, []int64{70000, 30000}) {
		t.Fatalf("shares %v", got)
	}
}

// A person who left and rejoined is charged for both stays and not for the gap.
func TestRejoinHasTwoWindows(t *testing.T) {
	ms := members(2)
	ms[1].Windows = []Window{{From: d("2026-01-01"), To: d("2026-12-02")}, {From: d("2026-12-06"), To: NoEnd}}
	l := Ledger{Members: ms, Expenses: []Expense{{ID: "e1", Seq: 1, Amount: 90000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-06")}}}
	r := mustCompute(t, l, d("2026-12-07"), m("2026-12"))
	// m1 7 days, m2 days 1, 2, 6, 7 = 4: 90,000 * 7/11 = 57272.7, 4/11 = 32727.3.
	if got := shares(r); !equalInts(got, []int64{57273, 32727}) {
		t.Fatalf("shares %v", got)
	}
}

// L14: an absent day lowers that member's share and the shares still sum to the cost.
func TestL14_AbsenceLowersShare(t *testing.T) {
	base := Ledger{Members: members(3), Expenses: []Expense{{ID: "e1", Seq: 1, Amount: 60000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-02")}}}
	r0 := mustCompute(t, base, d("2026-12-06"), m("2026-12"))
	base.Marks = []Mark{{MemberID: "m3", Day: d("2026-12-02"), Present: false}, {MemberID: "m3", Day: d("2026-12-03"), Present: true}}
	r1 := mustCompute(t, base, d("2026-12-06"), m("2026-12"))
	if figures(t, r1, "m3").Share >= figures(t, r0, "m3").Share {
		t.Fatalf("absent member must pay less: %d vs %d", figures(t, r1, "m3").Share, figures(t, r0, "m3").Share)
	}
	var sum int64
	for _, s := range shares(r1) {
		sum += s
	}
	if sum != 60000 {
		t.Fatalf("shares sum %d", sum)
	}
}

// If nobody is present on any day the cost is split equally among the members of that month (7.2).
func TestNobodyPresentSplitsEqually(t *testing.T) {
	l := Ledger{Members: members(3), Expenses: []Expense{{ID: "e1", Seq: 1, Amount: 90000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-01")}}}
	for _, id := range []string{"m1", "m2", "m3"} {
		l.Marks = append(l.Marks, Mark{MemberID: id, Day: d("2026-12-01"), Present: false})
	}
	r := mustCompute(t, l, d("2026-12-01"), m("2026-12"))
	if got := shares(r); !equalInts(got, []int64{30000, 30000, 30000}) {
		t.Fatalf("shares %v", got)
	}
}

// 17.4: F = 80,000, FUND expense 100,000 gives F = 0 and an Advance of 20,000 for the payer.
func TestA4_FundShortfallMakesAdvance(t *testing.T) {
	l := Ledger{Members: members(4),
		TopUps:   []TopUp{{ID: "t1", Seq: 1, MemberID: "m1", Amount: 80000, Date: d("2026-12-01")}},
		Expenses: []Expense{{ID: "e1", Seq: 2, Amount: 100000, Funding: FundingFund, PayerID: "m2", Date: d("2026-12-02")}}}
	r := mustCompute(t, l, d("2026-12-03"), m("2026-12"))
	if r.Fund != 0 || r.Advances != 20000 {
		t.Fatalf("F=%d AO=%d", r.Fund, r.Advances)
	}
}

// 17.5 and worked example 7.7: red, over by 20,000, balances -6,111 x3 and -1,667.
func TestA5_RedStatusWorkedExample(t *testing.T) {
	l := Ledger{Members: members(4),
		Expenses: []Expense{{ID: "e1", Seq: 5, Amount: 120000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-07")}},
		Marks:    []Mark{{MemberID: "m4", Day: d("2026-12-07"), Present: false}}}
	for i, id := range []string{"m1", "m2", "m3", "m4"} {
		l.TopUps = append(l.TopUps, TopUp{ID: "t" + id, Seq: int64(i + 1), MemberID: id, Amount: 25000, Date: d("2026-12-01")})
	}
	r := mustCompute(t, l, d("2026-12-07"), m("2026-12"))
	if r.Status != (Status{Available: 100000, Spent: 120000, Over: 20000, Left: 0}) {
		t.Fatalf("status %+v", r.Status)
	}
	want := map[string]int64{"m1": -6111, "m2": -6111, "m3": -6111, "m4": -1667}
	for id, b := range want {
		if got := figures(t, r, id).Balance; got != b {
			t.Fatalf("%s balance %d want %d", id, got, b)
		}
	}
	// Top-ups of 20,000 in all repay the Advance, the status turns green with 0 left.
	l.TopUps = append(l.TopUps, TopUp{ID: "x1", Seq: 6, MemberID: "m2", Amount: 6111, Date: d("2026-12-07")},
		TopUp{ID: "x2", Seq: 7, MemberID: "m3", Amount: 6111, Date: d("2026-12-07")},
		TopUp{ID: "x3", Seq: 8, MemberID: "m4", Amount: 1667, Date: d("2026-12-07")},
		TopUp{ID: "x4", Seq: 9, MemberID: "m1", Amount: 6111, Date: d("2026-12-07")})
	r = mustCompute(t, l, d("2026-12-07"), m("2026-12"))
	if r.Status.Over != 0 || r.Status.Left != 0 || r.Status.Available != 120000 || r.Status.Spent != 120000 {
		t.Fatalf("status %+v", r.Status)
	}
}

// 17.6 and worked example 7.8: green, 20,000 left, credit +5,000 each.
func TestA6_GreenStatusWorkedExample(t *testing.T) {
	l := Ledger{Members: members(4), Expenses: []Expense{{ID: "e1", Seq: 5, Amount: 80000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-07")}}}
	for i, id := range []string{"m1", "m2", "m3", "m4"} {
		l.TopUps = append(l.TopUps, TopUp{ID: "t" + id, Seq: int64(i + 1), MemberID: id, Amount: 25000, Date: d("2026-12-01")})
	}
	r := mustCompute(t, l, d("2026-12-07"), m("2026-12"))
	if r.Status != (Status{Available: 100000, Spent: 80000, Over: 0, Left: 20000}) {
		t.Fatalf("status %+v", r.Status)
	}
	for _, f := range r.Members {
		if f.Share != 20000 || f.Balance != 5000 {
			t.Fatalf("%+v", f)
		}
	}
}

// Exactly equal is green with 0 left.
func TestExactlyEqualIsGreen(t *testing.T) {
	l := Ledger{Members: members(2),
		TopUps:   []TopUp{{ID: "t1", Seq: 1, MemberID: "m1", Amount: 5000, Date: d("2026-12-01")}},
		Expenses: []Expense{{ID: "e1", Seq: 2, Amount: 5000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-02")}}}
	r := mustCompute(t, l, d("2026-12-03"), m("2026-12"))
	if r.Status != (Status{Available: 5000, Spent: 5000}) {
		t.Fatalf("status %+v", r.Status)
	}
}

// 17.9 and L12: a top-up repays outstanding Advances oldest first, the rest goes to the Fund, paid in grows by the full amount.
func TestA9_TopUpRepaysOldestAdvanceFirst(t *testing.T) {
	l := Ledger{Members: members(3), Expenses: []Expense{
		{ID: "e1", Seq: 1, Amount: 12000, Funding: FundingPersonal, PayerID: "m1", Date: d("2026-12-01")},
		{ID: "e2", Seq: 2, Amount: 8000, Funding: FundingPersonal, PayerID: "m2", Date: d("2026-12-02")},
	}, TopUps: []TopUp{{ID: "t1", Seq: 3, MemberID: "m3", Amount: 25000, Date: d("2026-12-03")}}}
	r := mustCompute(t, l, d("2026-12-03"), m("2026-12"))
	if r.Advances != 0 || r.Fund != 5000 {
		t.Fatalf("F=%d AO=%d", r.Fund, r.Advances)
	}
	if got := figures(t, r, "m3").PaidIn; got != 25000 {
		t.Fatalf("paid in %d", got)
	}
	// A smaller top-up clears the oldest Advance (m1, 12,000) first and part of the next (m2), Fund stays zero.
	l.TopUps[0].Amount = 15000
	r = mustCompute(t, l, d("2026-12-03"), m("2026-12"))
	if r.Advances != 5000 || r.Fund != 0 || len(r.Owed) != 1 || r.Owed[0] != (Owed{LenderID: "m2", Amount: 5000}) {
		t.Fatalf("partial: F=%d AO=%d owed=%v", r.Fund, r.Advances, r.Owed)
	}
}

// R-FUND-2: PERSONAL leaves the Fund alone and over is reported even while F > 0, left is then 0.
func TestPersonalExpenseWithFundOpen(t *testing.T) {
	l := Ledger{Members: members(2),
		TopUps:   []TopUp{{ID: "t1", Seq: 1, MemberID: "m1", Amount: 10000, Date: d("2026-12-01")}},
		Expenses: []Expense{{ID: "e1", Seq: 2, Amount: 3000, Funding: FundingPersonal, PayerID: "m2", Date: d("2026-12-02")}}}
	r := mustCompute(t, l, d("2026-12-03"), m("2026-12"))
	if r.Fund != 10000 || r.Advances != 3000 || r.Status.Over != 3000 || r.Status.Left != 0 {
		t.Fatalf("%+v F=%d AO=%d", r.Status, r.Fund, r.Advances)
	}
}

// 6.2: replay follows the order entries were recorded (Seq), not their date.
func TestRecordingOrderNotDate(t *testing.T) {
	// A PERSONAL expense dated before a top-up but recorded after it: the Advance exists while the Fund is full.
	l := Ledger{Members: members(2),
		Expenses: []Expense{{ID: "e1", Seq: 2, Amount: 4000, Funding: FundingPersonal, PayerID: "m1", Date: d("2026-12-01")}},
		TopUps:   []TopUp{{ID: "t1", Seq: 1, MemberID: "m2", Amount: 5000, Date: d("2026-12-05")}}}
	r := mustCompute(t, l, d("2026-12-06"), m("2026-12"))
	if r.Fund != 5000 || r.Advances != 4000 {
		t.Fatalf("expense recorded after the top-up: F=%d AO=%d", r.Fund, r.Advances)
	}
	// Recorded the other way round, the top-up repays the Advance first (R-FUND-3) even though it is dated later.
	l.Expenses[0].Seq, l.TopUps[0].Seq = 1, 2
	r = mustCompute(t, l, d("2026-12-06"), m("2026-12"))
	if r.Fund != 1000 || r.Advances != 0 {
		t.Fatalf("top-up recorded after the expense: F=%d AO=%d", r.Fund, r.Advances)
	}
}

// 13 and R-EXP-5: a deleted expense never counts.
func TestDeletedExpenseIgnored(t *testing.T) {
	l := Ledger{Members: members(2), Expenses: []Expense{
		{ID: "e1", Seq: 1, Amount: 9000, Funding: FundingPersonal, PayerID: "m1", Date: d("2026-12-01")},
		{ID: "e2", Seq: 2, Amount: 7000, Funding: FundingPersonal, PayerID: "m1", Date: d("2026-12-01"), Deleted: true},
	}}
	r := mustCompute(t, l, d("2026-12-02"), m("2026-12"))
	if r.Status.Spent != 9000 || r.Advances != 9000 || r.Month.Spent != 9000 {
		t.Fatalf("%+v AO=%d month=%+v", r.Status, r.Advances, r.Month)
	}
}

// 17.27: Nov top-ups 100,000 and spending 120,000, Dec spending 30,000: red over by 50,000, December alone 30,000.
func TestA27_RunningBalanceCarries(t *testing.T) {
	l := Ledger{Members: members(4), Expenses: []Expense{
		{ID: "e1", Seq: 2, Amount: 120000, Funding: FundingFund, PayerID: "m1", Date: d("2026-11-20")},
		{ID: "e2", Seq: 3, Amount: 30000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-05")},
	}, TopUps: []TopUp{{ID: "t1", Seq: 1, MemberID: "m1", Amount: 100000, Date: d("2026-11-01")}}}
	r := mustCompute(t, l, d("2026-12-14"), m("2026-12"))
	if r.Status != (Status{Available: 100000, Spent: 150000, Over: 50000, Left: 0}) {
		t.Fatalf("status %+v", r.Status)
	}
	if r.Month != (MonthTotals{Spent: 30000, TopUps: 0}) {
		t.Fatalf("month %+v", r.Month)
	}
	var monthSum int64
	for _, f := range r.Members {
		monthSum += f.MonthShare
	}
	if monthSum != 30000 {
		t.Fatalf("month shares sum %d", monthSum)
	}
}

// 17.28 and L26: after a reset the Fund, Advances, paid in, shares and status start from zero. History is intact.
func TestA28_ResetStartsFromZero(t *testing.T) {
	l := Ledger{Members: members(2),
		TopUps: []TopUp{{ID: "t1", Seq: 1, MemberID: "m1", Amount: 50000, Date: d("2026-12-01")}},
		Expenses: []Expense{
			{ID: "e1", Seq: 2, Amount: 30000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-02")},
		},
		Reset: &Reset{Seq: 3, Date: d("2026-12-10")}}
	r := mustCompute(t, l, d("2026-12-10"), m("2026-12"))
	if r.Status != (Status{}) || r.Fund != 0 || r.Advances != 0 {
		t.Fatalf("status %+v", r.Status)
	}
	for _, f := range r.Members {
		if f.Share != 0 || f.PaidIn != 0 || f.Balance != 0 {
			t.Fatalf("%+v", f)
		}
	}
	// Month figures read by date still show the earlier entries.
	if r.Month != (MonthTotals{Spent: 30000, TopUps: 50000}) {
		t.Fatalf("month %+v", r.Month)
	}
	// New entries after the reset start a fresh balance: shares only count person-days from the reset date.
	l.Expenses = append(l.Expenses, Expense{ID: "e2", Seq: 4, Amount: 8000, Funding: FundingFund, PayerID: "m2", Date: d("2026-12-11")})
	r = mustCompute(t, l, d("2026-12-12"), m("2026-12"))
	if r.Status != (Status{Available: 0, Spent: 8000, Over: 8000, Left: 0}) || r.Advances != 8000 {
		t.Fatalf("status %+v AO=%d", r.Status, r.Advances)
	}
	if got := shares(r); !equalInts(got, []int64{4000, 4000}) {
		t.Fatalf("shares %v", got)
	}
}

func TestAllocate(t *testing.T) {
	got, err := Allocate(10, []int64{1, 1, 1}, []int{2, 0, 1})
	if err != nil || !equalInts(got, []int64{3, 4, 3}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := Allocate(7, []int64{0, 0, 0}, []int{0, 1, 2}); err == nil {
		t.Fatal("a positive total with no weight must not vanish")
	}
	if got, err := Allocate(0, []int64{0, 0}, []int{0, 1}); err != nil || !equalInts(got, []int64{0, 0}) {
		t.Fatalf("zero total: %v %v", got, err)
	}
	if _, err := Allocate(-1, []int64{1}, []int{0}); err == nil {
		t.Fatal("negative total must be refused")
	}
	// Large values do not overflow: 10^12 * 31 would not fit a naive int64 product of sums, 128-bit math is exact.
	got, err = Allocate(1_000_000_000_000_000, []int64{31, 31, 29}, []int{0, 1, 2})
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, g := range got {
		sum += g
	}
	if sum != 1_000_000_000_000_000 {
		t.Fatalf("sum %d", sum)
	}
}

func TestInputValidation(t *testing.T) {
	ok := Ledger{Members: members(2)}
	cases := map[string]Ledger{
		"negative amount": {Members: members(1), Expenses: []Expense{{ID: "e", Seq: 1, Amount: -5, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-01")}}},
		"zero top-up":     {Members: members(1), TopUps: []TopUp{{ID: "t", Seq: 1, MemberID: "m1", Amount: 0, Date: d("2026-12-01")}}},
		"unknown payer":   {Members: members(1), Expenses: []Expense{{ID: "e", Seq: 1, Amount: 5, Funding: FundingFund, PayerID: "zz", Date: d("2026-12-01")}}},
		"unknown funding": {Members: members(1), Expenses: []Expense{{ID: "e", Seq: 1, Amount: 5, Funding: "BANK", PayerID: "m1", Date: d("2026-12-01")}}},
		"duplicate seq": {Members: members(1), Expenses: []Expense{{ID: "e", Seq: 1, Amount: 5, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-01")}},
			TopUps: []TopUp{{ID: "t", Seq: 1, MemberID: "m1", Amount: 5, Date: d("2026-12-01")}}},
		"overflow": {Members: members(1), Expenses: []Expense{
			{ID: "e1", Seq: 1, Amount: 1 << 62, Funding: FundingPersonal, PayerID: "m1", Date: d("2026-12-01")},
			{ID: "e2", Seq: 2, Amount: 1 << 62, Funding: FundingPersonal, PayerID: "m1", Date: d("2026-12-01")}}},
		"zero seq":               {Members: members(1), Expenses: []Expense{{ID: "e", Seq: 0, Amount: 5, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-01")}}},
		"negative seq":           {Members: members(1), TopUps: []TopUp{{ID: "t", Seq: -3, MemberID: "m1", Amount: 5, Date: d("2026-12-01")}}},
		"duplicate member":       {Members: []Member{members(1)[0], members(1)[0]}},
		"inverted window":        {Members: []Member{{ID: "a", Windows: []Window{{From: d("2026-12-10"), To: d("2026-12-05")}}}}},
		"duplicate mark":         {Members: members(1), Marks: []Mark{{MemberID: "m1", Day: d("2026-12-02"), Present: false}, {MemberID: "m1", Day: d("2026-12-02"), Present: true}}},
		"mark of unknown member": {Members: members(1), Marks: []Mark{{MemberID: "zz", Day: d("2026-12-02")}}},
		"reset in the future":    {Members: members(1), Reset: &Reset{Seq: 0, Date: d("2027-03-01")}},
		"entry dated before the reset": {Members: members(1), Reset: &Reset{Seq: 1, Date: d("2026-12-10")},
			Expenses: []Expense{{ID: "e", Seq: 2, Amount: 5, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-05")}}},
		"entry dated in the future": {Members: members(1), Expenses: []Expense{{ID: "e", Seq: 1, Amount: 5, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-30")}}},
		"date out of range":         {Members: members(1), TopUps: []TopUp{{ID: "t", Seq: 1, MemberID: "m1", Amount: 5, Date: NoEnd}}},
		"cost without members":      {Expenses: []Expense{{ID: "e", Seq: 1, Amount: 5, Funding: FundingPersonal, PayerID: "m1", Date: d("2026-12-01")}}},
	}
	for name, l := range cases {
		if _, err := Compute(l, d("2026-12-02"), m("2026-12")); err == nil {
			t.Fatalf("%s must be refused", name)
		}
	}
	if _, err := Compute(ok, d("2026-12-02"), m("2026-12")); err != nil {
		t.Fatal(err)
	}
}

// Input order never matters, only Seq.
func TestShuffleInvariant(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 7))
	l := randomLedger(rng)
	want := mustCompute(t, l, d("2026-12-20"), m("2026-12"))
	for i := 0; i < 20; i++ {
		c := l
		c.Expenses = append([]Expense(nil), l.Expenses...)
		c.TopUps = append([]TopUp(nil), l.TopUps...)
		rng.Shuffle(len(c.Expenses), func(a, b int) { c.Expenses[a], c.Expenses[b] = c.Expenses[b], c.Expenses[a] })
		rng.Shuffle(len(c.TopUps), func(a, b int) { c.TopUps[a], c.TopUps[b] = c.TopUps[b], c.TopUps[a] })
		got := mustCompute(t, c, d("2026-12-20"), m("2026-12"))
		if got.Status != want.Status || got.Fund != want.Fund || got.Advances != want.Advances || !equalInts(shares(got), shares(want)) {
			t.Fatalf("order changed the result")
		}
	}
}

// randomLedger builds a valid random ledger around December 2026 (members join and leave, absences, a reset).
func randomLedger(rng *rand.Rand) Ledger {
	nMembers := 1 + rng.IntN(8)
	var l Ledger
	for i := 0; i < nMembers; i++ {
		from := d("2026-10-01") + Day(rng.IntN(70))
		w := Window{From: from, To: NoEnd}
		if rng.IntN(3) == 0 {
			w.To = from + Day(rng.IntN(40))
		}
		mem := Member{ID: "u" + string(rune('a'+i)), Windows: []Window{w}}
		if rng.IntN(5) == 0 { // a rejoin
			mem.Windows = append(mem.Windows, Window{From: w.To + 3 + Day(rng.IntN(5)), To: NoEnd})
			if w.To == NoEnd {
				mem.Windows = mem.Windows[:1]
			}
		}
		l.Members = append(l.Members, mem)
	}
	seq := int64(0)
	next := func() int64 { seq++; return seq }
	nEntries := rng.IntN(40)
	for i := 0; i < nEntries; i++ {
		date := d("2026-11-01") + Day(rng.IntN(50))
		who := l.Members[rng.IntN(nMembers)].ID
		amount := int64(1 + rng.IntN(200000))
		if rng.IntN(3) == 0 {
			l.TopUps = append(l.TopUps, TopUp{ID: "t", Seq: next(), MemberID: who, Amount: amount, Date: date})
			continue
		}
		f := FundingFund
		if rng.IntN(3) == 0 {
			f = FundingPersonal
		}
		l.Expenses = append(l.Expenses, Expense{ID: "e", Seq: next(), Amount: amount, Funding: f, PayerID: who, Date: date, Deleted: rng.IntN(8) == 0})
	}
	for i := 0; i < rng.IntN(30); i++ {
		l.Marks = append(l.Marks, Mark{MemberID: l.Members[rng.IntN(nMembers)].ID, Day: d("2026-11-01") + Day(rng.IntN(50)), Present: rng.IntN(3) == 0})
	}
	// Deduplicate marks per (member, day): the database primary key allows one.
	seen := map[[2]any]bool{}
	var marks []Mark
	for _, mk := range l.Marks {
		k := [2]any{mk.MemberID, mk.Day}
		if !seen[k] {
			seen[k] = true
			marks = append(marks, mk)
		}
	}
	l.Marks = marks
	if rng.IntN(3) == 0 {
		l.Reset = &Reset{Seq: int64(rng.IntN(int(seq) + 1)), Date: d("2026-11-15") + Day(rng.IntN(20))}
		// 6.4: nothing recorded after a reset can be dated before it.
		for i := range l.Expenses {
			if l.Expenses[i].Seq > l.Reset.Seq && l.Expenses[i].Date < l.Reset.Date {
				l.Expenses[i].Date = l.Reset.Date
			}
		}
	}
	return l
}

// 13 and 17.7: for any ledger, F >= 0, AO >= 0, sum of balances = F - AO, shares sum exactly to the cost,
// over and left are never both above 0.
func TestA7_InvariantsProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(2026, 12))
	for i := 0; i < 3000; i++ {
		l := randomLedger(rng)
		today := d("2026-12-20")
		month := m("2026-12")
		r, err := Compute(l, today, month)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if r.Fund < 0 || r.Advances < 0 {
			t.Fatalf("case %d: F=%d AO=%d", i, r.Fund, r.Advances)
		}
		var balances, share, paid, monthShare int64
		for _, f := range r.Members {
			balances += f.Balance
			share += f.Share
			paid += f.PaidIn
			monthShare += f.MonthShare
		}
		if balances != r.Fund-r.Advances {
			t.Fatalf("case %d: sum balances %d != F-AO %d", i, balances, r.Fund-r.Advances)
		}
		if share != r.Status.Spent || paid != r.Status.Available {
			t.Fatalf("case %d: shares %d spent %d paid %d available %d", i, share, r.Status.Spent, paid, r.Status.Available)
		}
		if monthShare != r.Month.Spent {
			t.Fatalf("case %d: month shares %d != month spent %d", i, monthShare, r.Month.Spent)
		}
		if r.Status.Over > 0 && r.Status.Left > 0 {
			t.Fatalf("case %d: over and left both above 0", i)
		}
		if r.Status.Over != r.Advances {
			t.Fatalf("case %d: over %d AO %d", i, r.Status.Over, r.Advances)
		}
	}
}

// Largest remainder: each share is floor or floor+1 of the exact proportion, and the sum is exact.
func TestAllocateProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 5000; i++ {
		n := 1 + rng.IntN(12)
		w := make([]int64, n)
		rank := rng.Perm(n)
		var wsum int64
		for j := range w {
			w[j] = int64(rng.IntN(32))
			wsum += w[j]
		}
		total := int64(rng.IntN(1 << 40))
		got, err := Allocate(total, w, rank)
		if wsum == 0 && total > 0 {
			if err == nil {
				t.Fatal("a positive total with no weight must be refused")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var sum int64
		for j, g := range got {
			sum += g
			if wsum > 0 {
				lo := total / wsum * w[j] // floor(total*w/wsum) is at least this
				if g < lo {
					t.Fatalf("share %d below floor bound %d", g, lo)
				}
			}
		}
		if wsum > 0 && sum != total {
			t.Fatalf("sum %d want %d", sum, total)
		}
	}
}

// Independent check (the invariants alone hold by construction and cannot catch a wrong charge):
// recompute every MonthShare with exact rationals and plain loops that share no code with the engine.
// Each share must be the exact proportion rounded down or up, and the equal split fallback must match too.
func TestMonthShareMatchesExactRationals(t *testing.T) {
	rng := rand.New(rand.NewPCG(99, 5))
	today := d("2026-12-20")
	for i := 0; i < 2000; i++ {
		l := randomLedger(rng)
		month := m("2026-12")
		r, err := Compute(l, today, month)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		var pool int64
		for _, e := range l.Expenses {
			if !e.Deleted && e.Date.Month() == month {
				pool += e.Amount
			}
		}
		// Naive person-days.
		pd := make([]int64, len(l.Members))
		var total int64
		for mi, mem := range l.Members {
			for day := month.First(); day <= month.Last() && day <= today; day++ {
				in := false
				for _, w := range mem.Windows {
					if day >= w.From && day <= w.To {
						in = true
					}
				}
				present := true
				for _, mk := range l.Marks {
					if mk.MemberID == mem.ID && mk.Day == day {
						present = mk.Present
					}
				}
				if in && present {
					pd[mi]++
					total++
				}
			}
		}
		if pool == 0 || total == 0 {
			continue // the equal split fallback is covered by TestNobodyPresentSplitsEqually
		}
		for mi, f := range r.Members {
			exact := new(big.Rat).SetFrac(new(big.Int).Mul(big.NewInt(pool), big.NewInt(pd[mi])), big.NewInt(total))
			lo := new(big.Int).Quo(exact.Num(), exact.Denom()) // floor, the value is not negative
			got := big.NewInt(f.MonthShare)
			if got.Cmp(lo) < 0 || got.Cmp(new(big.Int).Add(lo, big.NewInt(1))) > 0 {
				t.Fatalf("case %d member %s: share %d, exact %s", i, f.ID, f.MonthShare, exact.FloatString(3))
			}
			if pd[mi] == 0 && f.MonthShare != 0 {
				t.Fatalf("case %d: member %s never present but charged %d", i, f.ID, f.MonthShare)
			}
		}
	}
}

// The same ledger gives the same money whatever order the marks arrive in.
func TestMarkOrderDoesNotMatter(t *testing.T) {
	base := Ledger{Members: members(2), Expenses: []Expense{{ID: "e", Seq: 1, Amount: 100, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-01")}},
		Marks: []Mark{{MemberID: "m1", Day: d("2026-12-02"), Present: false}, {MemberID: "m2", Day: d("2026-12-03"), Present: false}}}
	a := mustCompute(t, base, d("2026-12-04"), m("2026-12"))
	base.Marks[0], base.Marks[1] = base.Marks[1], base.Marks[0]
	b := mustCompute(t, base, d("2026-12-04"), m("2026-12"))
	if !equalInts(shares(a), shares(b)) {
		t.Fatalf("%v vs %v", shares(a), shares(b))
	}
}
