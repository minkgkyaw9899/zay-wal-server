package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
)

const (
	S1  = "11111111-1111-4111-8111-111111111111"
	S2  = "22222222-2222-4222-8222-222222222222"
	uA  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" // Owner
	uB  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" // Editor
	uC  = "cccccccc-cccc-4ccc-8ccc-cccccccccccc" // Editor
	uV  = "dddddddd-dddd-4ddd-8ddd-dddddddddddd" // Viewer
	uX  = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee" // not a member
	id1 = "0f8fad5b-d9cb-469f-a165-70867728950e"
	id2 = "1f8fad5b-d9cb-469f-a165-70867728950e"
	id3 = "2f8fad5b-d9cb-469f-a165-70867728950e"
)

var ctx = context.Background()

type env struct {
	svc   *Service
	store *fakeStore
	clock *fakeClock
}

func addMember(st *state, space, id, name string, role domain.Role) {
	st.members[space+"|"+id] = &fakeMember{space: space, MemberRow: port.MemberRow{ID: id, DisplayName: name, Role: role, Active: true,
		Stays: []port.Stay{{From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}}}
}

// newEnv: Space S1 (Asia/Yangon, UTC+6:30) with A owner and collector, B and C editors, V viewer. Clock 2026-12-14 10:00 UTC.
func newEnv() *env {
	st := newState()
	for _, sp := range []string{S1, S2} {
		st.spaces[sp] = port.Access{SpaceID: sp, Name: "Our House", Timezone: "Asia/Yangon", Currency: "MMK"}
		st.active[sp] = true
	}
	addMember(st, S1, uA, "Aye", domain.RoleOwner)
	addMember(st, S1, uB, "Bo", domain.RoleEditor)
	addMember(st, S1, uC, "Chaw", domain.RoleEditor)
	addMember(st, S1, uV, "Dee", domain.RoleViewer)
	addMember(st, S2, uX, "Xi", domain.RoleOwner)
	store := &fakeStore{st: st}
	clock := &fakeClock{t: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)}
	svc := New(Deps{Store: store, Clock: clock, IDs: &fakeIDs{}, Limiter: &fakeLimiter{counts: map[string]int{}}},
		Config{WriteUser: Rule{Max: 100000, Window: time.Minute}, WriteSpace: Rule{Max: 100000, Window: time.Minute}})
	return &env{svc: svc, store: store, clock: clock}
}

func code(t *testing.T, err error) domain.Code {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) {
		t.Fatalf("not a domain error: %v", err)
	}
	return de.Code
}

func wantCode(t *testing.T, err error, c domain.Code) {
	t.Helper()
	if err == nil || code(t, err) != c {
		t.Fatalf("got %v, want %s", err, c)
	}
}

func fundIn(amount int64, date string) ExpenseInput {
	return ExpenseInput{Amount: amount, FundingSource: "FUND", PayerID: uA, Date: date}
}

// L1: the owner (a collector) adds 15,000 with defaults, the reply carries the server's summary.
func TestL1_AddExpenseDefaults(t *testing.T) {
	e := newEnv()
	r, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 15000, Note: "  Rice "})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Created || r.Expense.Amount != 15000 || r.Expense.FundingSource != "FUND" || r.Expense.Payer.ID != uA ||
		r.Expense.Date != "2026-12-14" || r.Expense.Note != "Rice" || r.Expense.Version != 1 || r.Expense.Payer.DisplayName != "Aye" {
		t.Fatalf("%+v", r.Expense)
	}
	if r.Summary.Status.Spent != 15000 || r.Summary.Status.Over != 15000 || len(r.Summary.Days) != 1 || r.Summary.Days[0].Total != 15000 {
		t.Fatalf("%+v", r.Summary)
	}
	if r.Summary.Period.Month != "2026-12" || r.Summary.Period.EditableFrom != "2026-11-01" || r.Summary.LastReset != nil {
		t.Fatalf("%+v", r.Summary.Period)
	}
}

// 6.1: today is read in the Space timezone. 20:00 UTC is already the next day in Yangon.
func TestSpaceTimezoneDecidesToday(t *testing.T) {
	e := newEnv()
	e.clock.t = time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	r, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 100})
	if err != nil || r.Expense.Date != "2026-12-15" {
		t.Fatalf("%+v %v", r.Expense, err)
	}
	_, err = e.svc.CreateExpense(ctx, uA, S1, fundIn(100, "2026-12-16"))
	wantCode(t, err, domain.CodeDateInFuture)
}

// Owner decision 2026-12-14: there is no collector role. A FUND expense may be paid by any active member.
func TestL11_FundPayerIsAnyActiveMember(t *testing.T) {
	e := newEnv()
	for _, in := range []ExpenseInput{{Amount: 500}, {Amount: 500, PayerID: uA}, {Amount: 500, PayerID: uC}, {Amount: 500, FundingSource: "PERSONAL"}} {
		if _, err := e.svc.CreateExpense(ctx, uB, S1, in); err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
	}
	_, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 500, PayerID: uX})
	wantCode(t, err, domain.CodeMemberNotFound)
}

// L10 and 17.21: a Viewer cannot write, a non-member and a missing Space both answer not_found.
func TestL10_ViewerAndOutsiders(t *testing.T) {
	e := newEnv()
	_, err := e.svc.CreateExpense(ctx, uV, S1, fundIn(1, ""))
	wantCode(t, err, domain.CodeForbidden)
	_, err = e.svc.CreateExpense(ctx, uX, S1, fundIn(1, ""))
	wantCode(t, err, domain.CodeNotFound)
	_, err = e.svc.CreateExpense(ctx, uA, "33333333-3333-4333-8333-333333333333", fundIn(1, ""))
	wantCode(t, err, domain.CodeNotFound)
	_, err = e.svc.CreateExpense(ctx, uA, "not-a-uuid", fundIn(1, ""))
	wantCode(t, err, domain.CodeNotFound)
	r, _ := e.svc.CreateExpense(ctx, uA, S1, fundIn(100, ""))
	_, err = e.svc.UpdateExpense(ctx, uV, S1, r.Expense.ID, ExpenseInput{Version: 1, Amount: 5, FundingSource: "FUND", PayerID: uA, Date: "2026-12-14"})
	wantCode(t, err, domain.CodeForbidden)
	_, err = e.svc.DeleteExpense(ctx, uV, S1, r.Expense.ID, 1)
	wantCode(t, err, domain.CodeForbidden)
	// The same expense id read from another Space is not found, never forbidden or conflict.
	_, err = e.svc.DeleteExpense(ctx, uX, S2, r.Expense.ID, 1)
	wantCode(t, err, domain.CodeNotFound)
	// A removed member loses access at once.
	e.store.st.members[S1+"|"+uC].Active = false
	_, err = e.svc.CreateExpense(ctx, uC, S1, ExpenseInput{Amount: 1, FundingSource: "PERSONAL"})
	wantCode(t, err, domain.CodeNotFound)
}

func TestValidation(t *testing.T) {
	e := newEnv()
	for name, in := range map[string]ExpenseInput{
		"zero amount":   {Amount: 0},
		"huge amount":   {Amount: domain.MaxAmount + 1},
		"bad funding":   {Amount: 1, FundingSource: "BANK"},
		"bad payer":     {Amount: 1, PayerID: "x"},
		"bad date":      {Amount: 1, Date: "14/12/2026"},
		"long note":     {Amount: 1, Note: string(make([]rune, 201))},
		"control note":  {Amount: 1, Note: "a\x00b"},
		"bad client id": {Amount: 1, ID: "123"},
		"v1 not v4 id":  {Amount: 1, ID: "0f8fad5b-d9cb-169f-a165-70867728950e"},
	} {
		_, err := e.svc.CreateExpense(ctx, uA, S1, in)
		if err == nil || code(t, err) != domain.CodeValidation {
			t.Fatalf("%s: %v", name, err)
		}
	}
	var de *domain.Error
	_, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 0, Date: "bad"})
	errors.As(err, &de)
	if de.Fields["amount"] != "invalid" || de.Fields["date"] != "invalid" {
		t.Fatalf("fields %v", de.Fields)
	}
}

// L9 and O3, O9: the same id and body is a replay, a different body or another user or Space is a conflict.
func TestL9_IdempotentCreate(t *testing.T) {
	e := newEnv()
	in := ExpenseInput{ID: id1, Amount: 7000, FundingSource: "FUND", PayerID: uA, Date: "2026-12-10", Note: "Oil"}
	first, err := e.svc.CreateExpense(ctx, uA, S1, in)
	if err != nil || !first.Created {
		t.Fatalf("%+v %v", first, err)
	}
	for i := 0; i < 2; i++ {
		again, err := e.svc.CreateExpense(ctx, uA, S1, in)
		if err != nil || again.Created || again.Expense.ID != id1 || again.Expense.Version != 1 {
			t.Fatalf("replay %d: %+v %v", i, again, err)
		}
	}
	if len(e.store.st.expenses) != 1 || len(e.store.st.audit) != 1 {
		t.Fatalf("expenses %d audit %d", len(e.store.st.expenses), len(e.store.st.audit))
	}
	if e.store.st.seq[S1] != 1 {
		t.Fatalf("a replay must not burn a seq: %d", e.store.st.seq[S1])
	}
	changed := in
	changed.Amount = 7001
	_, err = e.svc.CreateExpense(ctx, uA, S1, changed)
	wantCode(t, err, domain.CodeConflict)
	// Another user, same id and body: the same conflict, so existence is not revealed.
	addMember(e.store.st, S1, uX, "Xi", domain.RoleEditor)
	_, err = e.svc.CreateExpense(ctx, uX, S1, in) // the byte for byte same body from another user
	wantCode(t, err, domain.CodeConflict)
	// Security review L1: an id is scoped to its Space. Space 2 can use the same id, it is a new expense there,
	// so nothing about Space 1 is revealed and an id cannot be squatted from another Space.
	x2, err := e.svc.CreateExpense(ctx, uX, S2, ExpenseInput{ID: id1, Amount: 7000, FundingSource: "FUND", PayerID: uX, Date: "2026-12-10"})
	if err != nil || !x2.Created || x2.Expense.Amount != 7000 {
		t.Fatalf("%+v %v", x2.Expense, err)
	}
	if again, err := e.svc.CreateExpense(ctx, uA, S1, in); err != nil || again.Created || again.Expense.Payer.ID != uA {
		t.Fatalf("space 1 expense changed by space 2: %+v %v", again.Expense, err)
	}
	// The server made id is used when none is sent, and two creates make two expenses.
	a, _ := e.svc.CreateExpense(ctx, uA, S1, fundIn(100, ""))
	b, _ := e.svc.CreateExpense(ctx, uA, S1, fundIn(100, ""))
	if a.Expense.ID == b.Expense.ID {
		t.Fatal("generated ids must differ")
	}
}

// L5 and L6: another member edits (version goes up), a stale edit gets version_conflict with the latest expense.
func TestL5_L6_EditAndStaleVersion(t *testing.T) {
	e := newEnv()
	created, _ := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{ID: id1, Amount: 10000, Date: "2026-12-10"})
	edit := ExpenseInput{Version: 1, Amount: 12000, FundingSource: "FUND", PayerID: uA, Date: "2026-12-10", Note: "Chicken"}
	r, err := e.svc.UpdateExpense(ctx, uC, S1, id1, edit)
	if err != nil || r.Expense.Version != 2 || r.Expense.Amount != 12000 || r.Summary.Status.Spent != 12000 || r.Expense.CreatedBy.ID != uA {
		t.Fatalf("%+v %v", r, err)
	}
	_ = created
	// A second device still holds version 1.
	_, err = e.svc.UpdateExpense(ctx, uB, S1, id1, ExpenseInput{Version: 1, Amount: 99, FundingSource: "FUND", PayerID: uA, Date: "2026-12-10"})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeVersionConflict {
		t.Fatalf("%v", err)
	}
	cur, ok := de.Current.(ExpenseView)
	if !ok || cur.Version != 2 || cur.Amount != 12000 || cur.Note != "Chicken" {
		t.Fatalf("details.current %+v", de.Current)
	}
	// Nothing changed, one audit row per real write.
	if got := e.store.st.expenses[S1+"|"+id1]; got.Amount != 12000 || got.Version != 2 {
		t.Fatalf("%+v", got)
	}
	// update needs every field.
	_, err = e.svc.UpdateExpense(ctx, uA, S1, id1, ExpenseInput{Version: 2, Amount: 5})
	wantCode(t, err, domain.CodeValidation)
	_, err = e.svc.UpdateExpense(ctx, uA, S1, "33333333-3333-4333-8333-333333333333", edit)
	wantCode(t, err, domain.CodeNotFound)
}

// L8: delete lowers the totals, restore brings the expense back, repeating either is harmless.
func TestL8_DeleteAndRestore(t *testing.T) {
	e := newEnv()
	e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{ID: id2, Amount: 4000, Date: "2026-12-12"})
	r, _ := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{ID: id1, Amount: 9000, Date: "2026-12-12"})
	if r.Summary.Days[0].Total != 13000 || r.Summary.Days[0].Count != 2 {
		t.Fatalf("%+v", r.Summary.Days)
	}
	del, err := e.svc.DeleteExpense(ctx, uA, S1, id1, 1)
	if err != nil || !del.Expense.Deleted || del.Expense.Version != 2 || del.Summary.Days[0].Total != 4000 || del.Summary.Status.Spent != 4000 {
		t.Fatalf("%+v %v", del, err)
	}
	again, err := e.svc.DeleteExpense(ctx, uA, S1, id1, 2)
	if err != nil || again.Expense.Version != 2 || !again.Expense.Deleted {
		t.Fatalf("a repeated delete is a no-op: %+v %v", again, err)
	}
	_, err = e.svc.DeleteExpense(ctx, uA, S1, id1, 1)
	wantCode(t, err, domain.CodeVersionConflict)
	_, err = e.svc.UpdateExpense(ctx, uA, S1, id1, ExpenseInput{Version: 2, Amount: 5, FundingSource: "FUND", PayerID: uA, Date: "2026-12-12"})
	wantCode(t, err, domain.CodeVersionConflict) // a deleted expense is edited only after a restore
	back, err := e.svc.RestoreExpense(ctx, uA, S1, id1, 2)
	if err != nil || back.Expense.Deleted || back.Expense.Version != 3 || back.Summary.Status.Spent != 13000 || back.Summary.Days[0].Count != 2 {
		t.Fatalf("%+v %v", back, err)
	}
}

// 17.14, L28, L30: the edit window. Last month and this month, not before the last reset, not after today.
func TestA14_PeriodLockedAndFuture(t *testing.T) {
	e := newEnv()
	for _, ok := range []string{"2026-11-01", "2026-11-30", "2026-12-01", "2026-12-14"} {
		if _, err := e.svc.CreateExpense(ctx, uA, S1, fundIn(100, ok)); err != nil {
			t.Fatalf("%s: %v", ok, err)
		}
	}
	_, err := e.svc.CreateExpense(ctx, uA, S1, fundIn(100, "2026-10-31"))
	wantCode(t, err, domain.CodePeriodLocked)
	_, err = e.svc.CreateExpense(ctx, uA, S1, fundIn(100, "2026-12-15"))
	wantCode(t, err, domain.CodeDateInFuture)
	_, err = e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: uB, Amount: 5, Date: "2026-10-01"})
	wantCode(t, err, domain.CodePeriodLocked)
	_, err = e.svc.SetAttendance(ctx, uA, S1, "2026-12-20", uB, false)
	wantCode(t, err, domain.CodeDateInFuture)
	// A reset on 2026-12-10 locks everything before that date, 28 Nov expenses can no longer be edited either.
	e.store.st.reset[S1] = &port.ResetRow{Seq: 99, Date: domain.DayOf(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))}
	_, err = e.svc.CreateExpense(ctx, uA, S1, fundIn(100, "2026-12-09"))
	wantCode(t, err, domain.CodePeriodLocked)
	if _, err = e.svc.CreateExpense(ctx, uA, S1, fundIn(100, "2026-12-10")); err != nil {
		t.Fatal(err)
	}
	var old string
	for _, ex := range e.store.st.expenses {
		if ex.Date.String() == "2026-11-01" {
			old = ex.ID
		}
	}
	_, err = e.svc.DeleteExpense(ctx, uA, S1, old, 1)
	wantCode(t, err, domain.CodePeriodLocked)
	_, err = e.svc.UpdateExpense(ctx, uA, S1, old, ExpenseInput{Version: 1, Amount: 5, FundingSource: "FUND", PayerID: uA, Date: "2026-12-12"})
	wantCode(t, err, domain.CodePeriodLocked)
}

// L12 and 17.9: a collector records 25,000 from B with an open Advance of 20,000. The Advance is repaid, 5,000 goes to the Fund.
func TestL12_TopUpRepaysAdvance(t *testing.T) {
	e := newEnv()
	e.svc.CreateExpense(ctx, uB, S1, ExpenseInput{Amount: 20000, FundingSource: "PERSONAL"})
	r, err := e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{ID: id1, MemberID: uB, Amount: 25000})
	if err != nil || !r.Created {
		t.Fatalf("%+v %v", r, err)
	}
	if r.Summary.Status.Over != 0 || r.Summary.Status.Left != 5000 || r.Summary.Status.Available != 25000 || r.Summary.Month.TopUps != 25000 {
		t.Fatalf("%+v", r.Summary)
	}
	if r.TopUp.Member.ID != uB || r.TopUp.RecordedBy.ID != uA || r.TopUp.Date != "2026-12-14" || r.TopUp.Member.DisplayName != "Bo" {
		t.Fatalf("%+v", r.TopUp)
	}
	// The recorder's own paid in is not B's: A's card shows no paid in.
	if r.Summary.Me.PaidIn != 0 {
		t.Fatalf("me %+v", r.Summary.Me)
	}
	// Replay.
	again, err := e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{ID: id1, MemberID: uB, Amount: 25000})
	if err != nil || again.Created || len(e.store.st.topups) != 1 {
		t.Fatalf("%+v %v", again, err)
	}
	_, err = e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{ID: id1, MemberID: uB, Amount: 25001})
	wantCode(t, err, domain.CodeConflict)
	_, err = e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: uX, Amount: 5})
	wantCode(t, err, domain.CodeMemberNotFound)
}

// L13 and 17.11: an Editor who is not a collector gets forbidden, a Viewer collector would still be allowed by the matrix only if marked.
func TestL13_NotCollectorTopUp(t *testing.T) {
	e := newEnv()
	_, err := e.svc.RecordTopUp(ctx, uB, S1, TopUpInput{MemberID: uC, Amount: 100})
	wantCode(t, err, domain.CodeForbidden)
	_, err = e.svc.RecordTopUp(ctx, uV, S1, TopUpInput{MemberID: uC, Amount: 100})
	wantCode(t, err, domain.CodeForbidden)
	_, err = e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: "x", Amount: 100})
	wantCode(t, err, domain.CodeValidation)
}

// L14 and 17.2: D marked absent on one day, that day's per person share rises and the cycle shares still add up.
func TestL14_AttendanceChangesShares(t *testing.T) {
	e := newEnv()
	e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 90000, Date: "2026-12-12"})
	r, err := e.svc.SetAttendance(ctx, uB, S1, "2026-12-12", uC, false)
	if err != nil {
		t.Fatal(err)
	}
	if r.Day.Total != 90000 || r.Day.PresentCount != 3 || r.Day.PerPerson != 30000 {
		t.Fatalf("%+v", r.Day)
	}
	var cRow DayMemberView
	for _, m := range r.Day.Members {
		if m.ID == uC {
			cRow = m
		}
	}
	if cRow.Present || cRow.Share != 0 || cRow.DisplayName != "Chaw" {
		t.Fatalf("%+v", cRow)
	}
	if r.Summary.Status.Spent != 90000 {
		t.Fatalf("%+v", r.Summary.Status)
	}
	// Back to present is the same call with present true (an upsert).
	back, _ := e.svc.SetAttendance(ctx, uB, S1, "2026-12-12", uC, true)
	if back.Day.PresentCount != 4 || back.Day.PerPerson != 22500 {
		t.Fatalf("%+v", back.Day)
	}
	// A day before the member joined is refused, a stranger is member_not_found.
	e.store.st.members[S1+"|"+uC].Stays = []port.Stay{{From: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)}}
	_, err = e.svc.SetAttendance(ctx, uB, S1, "2026-12-12", uC, false)
	wantCode(t, err, domain.CodeValidation)
	_, err = e.svc.SetAttendance(ctx, uB, S1, "2026-12-12", uX, false)
	wantCode(t, err, domain.CodeMemberNotFound)
}

// L15: a Viewer cannot change attendance.
func TestL15_ViewerAttendance(t *testing.T) {
	e := newEnv()
	_, err := e.svc.SetAttendance(ctx, uV, S1, "2026-12-12", uB, false)
	wantCode(t, err, domain.CodeForbidden)
	_, err = e.svc.SetAttendance(ctx, uX, S1, "2026-12-12", uB, false)
	wantCode(t, err, domain.CodeNotFound)
}

// 11: every write leaves an audit row with ids and codes only, never a note or an amount.
func TestAuditTrail(t *testing.T) {
	e := newEnv()
	e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{ID: id1, Amount: 7777, Note: "secret note", Date: "2026-12-10"})
	e.svc.UpdateExpense(ctx, uB, S1, id1, ExpenseInput{Version: 1, Amount: 8888, FundingSource: "FUND", PayerID: uA, Date: "2026-12-10", Note: "other secret"})
	e.svc.DeleteExpense(ctx, uA, S1, id1, 2)
	e.svc.RestoreExpense(ctx, uA, S1, id1, 3)
	e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: uB, Amount: 5555})
	e.svc.SetAttendance(ctx, uA, S1, "2026-12-12", uB, false)
	want := []string{"expense.create", "expense.update", "expense.delete", "expense.restore", "topup.create", "attendance.set"}
	got := e.store.st.audit
	if len(got) != len(want) {
		t.Fatalf("%d rows", len(got))
	}
	allowed := map[string]bool{"memberId": true, "date": true, "version": true, "to": true}
	for i, a := range got {
		if a.Action != want[i] || a.SpaceID != S1 || a.ActorID == "" || a.At.IsZero() {
			t.Fatalf("%d: %+v", i, a)
		}
		for k, v := range a.Meta {
			if !allowed[k] || v == "secret note" || v == "7777" || v == "8888" || v == "5555" || len(v) > 64 {
				t.Fatalf("%d: meta %s=%q", i, k, v)
			}
		}
	}
}

// A write that fails half way leaves nothing behind: the expense, the seq and the audit row all roll back.
func TestWriteIsAtomic(t *testing.T) {
	e := newEnv()
	e.store.failNext = "expense.create"
	_, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 100})
	if !errors.Is(err, errBoom) {
		t.Fatalf("%v", err)
	}
	if len(e.store.st.expenses) != 0 || e.store.st.seq[S1] != 0 || len(e.store.st.audit) != 0 {
		t.Fatalf("not rolled back: %d expenses, seq %d", len(e.store.st.expenses), e.store.st.seq[S1])
	}
	e.store.down = true
	_, err = e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 100})
	wantCode(t, err, domain.CodeUnavailable)
}

// 6.2: recording order (seq) is what the engine replays, and a Space's writes number from 1 without gaps.
func TestRecordingOrderIsSeq(t *testing.T) {
	e := newEnv()
	// Dated earlier but recorded later: the PERSONAL expense is recorded first, then the top-up repays it.
	e.svc.CreateExpense(ctx, uB, S1, ExpenseInput{Amount: 4000, FundingSource: "PERSONAL", Date: "2026-12-10"})
	r, _ := e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: uC, Amount: 5000, Date: "2026-12-01"})
	if r.Summary.Status.Over != 0 || r.Summary.Status.Left != 1000 {
		t.Fatalf("%+v", r.Summary.Status)
	}
	if e.store.st.seq[S1] != 2 {
		t.Fatalf("seq %d", e.store.st.seq[S1])
	}
	// Per Space counters are independent.
	e.svc.CreateExpense(ctx, uX, S2, ExpenseInput{Amount: 1, PayerID: uX})
	if e.store.st.seq[S2] != 1 {
		t.Fatalf("seq %d", e.store.st.seq[S2])
	}
}

// Me figures: overBy and credit come from the caller's own share and paid in since the reset.
func TestSummaryMeFigures(t *testing.T) {
	e := newEnv()
	e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: uB, Amount: 10000})
	r, _ := e.svc.CreateExpense(ctx, uB, S1, ExpenseInput{Amount: 40000, PayerID: uA, Date: "2026-12-14"})
	// B paid in 10,000 and owes a quarter of 40,000 (4 members, all present since 2026-01-01).
	if r.Summary.Me.YourCost != 10000 || r.Summary.Me.PaidIn != 10000 || r.Summary.Me.OverBy != 0 || r.Summary.Me.Credit != 0 || r.Summary.Me.MonthCost != 10000 {
		t.Fatalf("%+v", r.Summary.Me)
	}
	e2, _ := e.svc.CreateExpense(ctx, uB, S1, ExpenseInput{Amount: 4000, PayerID: uA, Date: "2026-12-14"})
	if e2.Summary.Me.YourCost != 11000 || e2.Summary.Me.OverBy != 1000 {
		t.Fatalf("%+v", e2.Summary.Me)
	}
}

// Owner decision 2026-12-14: only the Owner deletes or restores directly. An Editor's delete waits for the
// requests feature (another Editor or the Owner approves). A Reader never writes.
func TestL8_OnlyOwnerDeletesDirectly(t *testing.T) {
	e := newEnv()
	r, err := e.svc.CreateExpense(ctx, uB, S1, ExpenseInput{Amount: 500})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{uB, uV} {
		_, err = e.svc.DeleteExpense(ctx, u, S1, r.Expense.ID, 1)
		wantCode(t, err, domain.CodeForbidden)
	}
	if _, err = e.svc.DeleteExpense(ctx, uA, S1, r.Expense.ID, 1); err != nil {
		t.Fatalf("owner delete: %v", err)
	}
	_, err = e.svc.RestoreExpense(ctx, uB, S1, r.Expense.ID, 2)
	wantCode(t, err, domain.CodeForbidden)
}

// Owner decision 2026-12-14: only the Owner records top-ups. An Editor is refused.
func TestL13_OnlyOwnerTopsUp(t *testing.T) {
	e := newEnv()
	_, err := e.svc.RecordTopUp(ctx, uB, S1, TopUpInput{MemberID: uC, Amount: 100})
	wantCode(t, err, domain.CodeForbidden)
	if _, err := e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: uC, Amount: 100}); err != nil {
		t.Fatalf("owner: %v", err)
	}
}

// ---- write rate limits (security review M1) ----

type fakeLimiter struct {
	counts   map[string]int
	down     bool
	block    bool       // hangs until the context ends, like a stuck Valkey
	store    *fakeStore // when set, Hit notes whether a transaction was open
	hitsInTx int
}

func (f *fakeLimiter) Hit(ctx context.Context, scope, subject string, max int, window time.Duration) (time.Duration, error) {
	if f.block {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	if f.store != nil {
		if f.store.mu.TryLock() {
			f.store.mu.Unlock()
		} else {
			f.hitsInTx++ // InTx holds the store mutex, so the limiter ran inside a transaction
		}
	}
	if f.down {
		return 0, errBoom
	}
	k := scope + "|" + subject
	f.counts[k]++
	if f.counts[k] > max {
		return window, nil
	}
	return 0, nil
}

func limitedEnv(user, space int) (*env, *fakeLimiter) {
	e := newEnv()
	lim := &fakeLimiter{counts: map[string]int{}, store: e.store}
	e.svc = New(Deps{Store: e.store, Clock: e.clock, IDs: &fakeIDs{}, Limiter: lim},
		Config{WriteUser: Rule{Max: user, Window: time.Minute}, WriteSpace: Rule{Max: space, Window: time.Minute}})
	return e, lim
}

func TestWritesAreRateLimitedPerUserAndPerSpace(t *testing.T) {
	e, _ := limitedEnv(2, 3)
	add := func(u string) error { _, err := e.svc.CreateExpense(ctx, u, S1, ExpenseInput{Amount: 1}); return err }
	if err := add(uB); err != nil {
		t.Fatal(err)
	}
	if err := add(uB); err != nil {
		t.Fatal(err)
	}
	err := add(uB) // third write by one user
	wantCode(t, err, domain.CodeRateLimited)
	var de *domain.Error
	if !errors.As(err, &de) || de.RetryAfter != time.Minute {
		t.Fatalf("retry after: %+v", de)
	}
	if err := add(uA); err != nil { // another user is not affected, space has 3 so far
		t.Fatal(err)
	}
	wantCode(t, add(uA), domain.CodeRateLimited) // the 4th write in the Space is refused for everyone
	// Top-up, attendance, update and delete share the same budget.
	_, err = e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: uC, Amount: 1})
	wantCode(t, err, domain.CodeRateLimited)
	_, err = e.svc.SetAttendance(ctx, uA, S1, "2026-12-14", uC, false)
	wantCode(t, err, domain.CodeRateLimited)
	// A different Space has its own budget.
	if _, err := e.svc.CreateExpense(ctx, uX, S2, ExpenseInput{Amount: 1, PayerID: uX}); err != nil {
		t.Fatal(err)
	}
}

func TestLimiterDownIsUnavailableNeverSkipped(t *testing.T) {
	e, lim := limitedEnv(10, 10)
	lim.down = true
	_, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 1})
	wantCode(t, err, domain.CodeUnavailable)
	if len(e.store.st.expenses) != 0 {
		t.Fatal("a write went through while the limiter was down")
	}
}

// Reads are not limited by this rule and an outsider cannot burn a Space budget.
func TestOutsiderCannotBurnTheSpaceBudget(t *testing.T) {
	e, lim := limitedEnv(5, 5)
	for i := 0; i < 20; i++ {
		_, _ = e.svc.CreateExpense(ctx, uX, S1, ExpenseInput{Amount: 1})
	}
	if lim.counts["ledger_write_space|"+S1] != 0 {
		t.Fatalf("outsider hits counted on the Space budget: %v", lim.counts)
	}
}

// Security review M1: requests that will be refused never spend the shared Space budget, so a Reader cannot lock the Owner out.
func TestReaderRefusalsDoNotBurnTheSpaceBudget(t *testing.T) {
	e, lim := limitedEnv(1000, 3)
	for i := 0; i < 20; i++ {
		_, err := e.svc.CreateExpense(ctx, uV, S1, ExpenseInput{Amount: 1})
		wantCode(t, err, domain.CodeForbidden)
	}
	if _, err := e.svc.RecordTopUp(ctx, uB, S1, TopUpInput{MemberID: uC, Amount: 1}); err == nil { // Editor, owner only action
		t.Fatal("editor top-up must be refused")
	}
	if n := lim.counts["ledger_write_space|"+S1]; n != 0 {
		t.Fatalf("refused requests charged the Space budget %d times", n)
	}
	for i := 0; i < 3; i++ {
		if _, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 1}); err != nil {
			t.Fatalf("owner write %d: %v", i, err)
		}
	}
}

// Security review L1: an outsider is refused before the Space lock or a transaction is taken.
func TestOutsiderDoesNotTakeTheSpaceLock(t *testing.T) {
	e, _ := limitedEnv(1000, 1000)
	for i := 0; i < 5; i++ {
		_, err := e.svc.CreateExpense(ctx, uX, S1, ExpenseInput{Amount: 1})
		wantCode(t, err, domain.CodeNotFound)
	}
	if e.store.locks != 0 {
		t.Fatalf("outsider took the Space lock %d times", e.store.locks)
	}
}

// Security review M2: Valkey is never called while a transaction (and the Space lock) is open.
func TestLimiterRunsOutsideTheTransaction(t *testing.T) {
	e, lim := limitedEnv(100, 100)
	if _, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 1}); err != nil {
		t.Fatal(err)
	}
	if lim.counts["ledger_write_user|"+uA] != 1 || lim.counts["ledger_write_space|"+S1] != 1 || lim.hitsInTx != 0 {
		t.Fatalf("counts %v, hits inside a transaction: %d", lim.counts, lim.hitsInTx)
	}
}

// Security review M2: a stuck Valkey fails the write fast with 503 instead of holding anything.
func TestStuckLimiterFailsFast(t *testing.T) {
	e, lim := limitedEnv(100, 100)
	lim.block = true
	start := time.Now()
	_, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 1})
	wantCode(t, err, domain.CodeUnavailable)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
	if e.store.locks != 0 || len(e.store.st.expenses) != 0 {
		t.Fatal("nothing may be locked or written")
	}
}
