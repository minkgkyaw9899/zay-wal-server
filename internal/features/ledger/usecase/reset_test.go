package usecase

import (
	"testing"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
)

// seedCredit: B pays in 100,000, 80,000 is spent. The Fund holds 20,000 and nobody owes anything.
func seedCredit(t *testing.T, e *env) {
	t.Helper()
	if _, err := e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: uB, Amount: 100000, Date: "2026-12-10"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateExpense(ctx, uA, S1, fundIn(80000, "2026-12-11")); err != nil {
		t.Fatal(err)
	}
}

// L26, 17.28: the Owner resets with 20,000 left. Status, paid in and shares start again from zero, the credit is
// forgiven, the reset stores the figures, History keeps every earlier entry.
func TestL26_ResetClearsStatusAndKeepsHistory(t *testing.T) {
	e := newEnv()
	seedCredit(t, e)
	r, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House", Note: "  New year "})
	if err != nil {
		t.Fatal(err)
	}
	if r.LastReset != (ResetView{Date: "2026-12-14", Left: 20000, Over: 0, Note: "New year"}) {
		t.Fatalf("%+v", r.LastReset)
	}
	s := r.Summary
	if s.LastReset == nil || *s.LastReset != r.LastReset {
		t.Fatalf("%+v", s.LastReset)
	}
	if s.Status != (domain.Status{}) || s.Me.YourCost != 0 || s.Me.PaidIn != 0 {
		t.Fatalf("status must restart at zero: %+v %+v", s.Status, s.Me)
	}
	if s.Month.Spent != 80000 || s.Month.TopUps != 100000 { // the month view is by date, not cut by the reset (R-HIST-3)
		t.Fatalf("%+v", s.Month)
	}
	ms, _ := e.svc.Members(ctx, uV, S1, "")
	var monthShares int64
	for _, m := range ms {
		if m.PaidIn != 0 || m.Share != 0 || m.Balance != 0 {
			t.Fatalf("member positions start again: %+v", m)
		}
		monthShares += m.MonthShare
	}
	if monthShares != 80000 {
		t.Fatalf("month share is still the whole month: %d", monthShares)
	}
	h, _ := e.svc.History(ctx, uV, S1, "2026-12-01", "2026-12-14", "month", "")
	if h.Total.Spent != 80000 || h.Total.TopUps != 100000 || len(h.Resets) != 1 || h.Resets[0] != (ResetView{Date: "2026-12-14", Left: 20000, Note: "New year"}) {
		t.Fatalf("%+v", h)
	}
	// A new expense after the reset is the only thing in the running balance.
	w, err := e.svc.CreateExpense(ctx, uA, S1, fundIn(5000, "2026-12-14"))
	if err != nil || w.Summary.Status.Spent != 5000 || w.Summary.Status.Over != 5000 || w.Summary.Status.Available != 0 {
		t.Fatalf("%+v %v", w.Summary.Status, err)
	}
}

// 6.3: with outstanding Advances the reset stores the amount over and forgives it.
func TestL26_ResetStoresOverAndForgivesDebt(t *testing.T) {
	e := newEnv()
	if _, err := e.svc.CreateExpense(ctx, uB, S1, ExpenseInput{Amount: 30000, FundingSource: "PERSONAL", Date: "2026-12-12"}); err != nil {
		t.Fatal(err)
	}
	r, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House"})
	if err != nil || r.LastReset.Over != 30000 || r.LastReset.Left != 0 || r.Summary.Status.Over != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

// L27, 17.11: only the Owner resets. Refused before the name is looked at, before any lock and before the Space budget.
func TestL27_OnlyOwnerResets(t *testing.T) {
	e := newEnv()
	seedCredit(t, e)
	locks := e.store.locks
	for _, u := range []string{uB, uC, uV} {
		_, err := e.svc.Reset(ctx, u, S1, ResetInput{ConfirmName: "Our House"})
		wantCode(t, err, domain.CodeForbidden)
		_, err = e.svc.Reset(ctx, u, S1, ResetInput{ConfirmName: "wrong"})
		wantCode(t, err, domain.CodeForbidden) // the name is never a hint to a non-Owner
	}
	_, err := e.svc.Reset(ctx, uX, S1, ResetInput{ConfirmName: "Our House"})
	wantCode(t, err, domain.CodeNotFound)
	if e.store.locks != locks || e.store.st.reset[S1] != nil {
		t.Fatal("a refused reset must not lock or write")
	}
}

func TestL26_ConfirmNameMustMatchExactly(t *testing.T) {
	e := newEnv()
	for _, name := range []string{"", "our house", "Our House ", " Our House", "Our  House", "Our Hous"} {
		_, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: name})
		if fieldsOf(t, err)["confirmName"] == "" {
			t.Fatalf("%q accepted", name)
		}
	}
	_, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House", Note: string(make([]rune, 201))})
	if fieldsOf(t, err)["note"] == "" {
		t.Fatal("note over 200 runes")
	}
	if e.store.st.reset[S1] != nil {
		t.Fatal("nothing may be stored")
	}
	long := make([]rune, 200)
	for i := range long {
		long[i] = 'မ'
	}
	if _, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House", Note: string(long)}); err != nil {
		t.Fatalf("200 runes (multi byte) are fine: %v", err)
	}
}

// 17.28, 6.4: entries dated before the reset can no longer be changed, and the edit window starts at the reset
// date when that is later than the first of last month.
func TestL26_ResetLocksOlderEntriesAndMovesEditWindow(t *testing.T) {
	e := newEnv()
	old, _ := e.svc.CreateExpense(ctx, uA, S1, fundIn(1000, "2026-12-12"))
	oldNov, _ := e.svc.CreateExpense(ctx, uA, S1, fundIn(1000, "2026-11-05"))
	r, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Summary.Period.EditableFrom != "2026-12-14" {
		t.Fatalf("%+v", r.Summary.Period)
	}
	for _, id := range []string{old.Expense.ID, oldNov.Expense.ID} {
		_, err = e.svc.UpdateExpense(ctx, uA, S1, id, ExpenseInput{Version: 1, Amount: 5, FundingSource: "FUND", PayerID: uA, Date: "2026-12-14"})
		wantCode(t, err, domain.CodePeriodLocked)
		_, err = e.svc.DeleteExpense(ctx, uA, S1, id, 1)
		wantCode(t, err, domain.CodePeriodLocked)
	}
	_, err = e.svc.CreateExpense(ctx, uA, S1, fundIn(1, "2026-12-13"))
	wantCode(t, err, domain.CodePeriodLocked)
	_, err = e.svc.RecordTopUp(ctx, uA, S1, TopUpInput{MemberID: uB, Amount: 1, Date: "2026-12-13"})
	wantCode(t, err, domain.CodePeriodLocked)
	_, err = e.svc.SetAttendance(ctx, uA, S1, "2026-12-13", uB, false)
	wantCode(t, err, domain.CodePeriodLocked)
	if _, err = e.svc.CreateExpense(ctx, uA, S1, fundIn(1, "2026-12-14")); err != nil {
		t.Fatalf("today is inside the window: %v", err)
	}
	// An older reset does not narrow the window: a reset on 2026-11-20 leaves "first of last month" when today is in January.
	e2 := newEnv()
	e2.clock.t = e2.clock.t.AddDate(0, 0, 40) // 2027-01-23
	e2.store.st.reset[S1] = nil
	r2, err := e2.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House"})
	if err != nil || r2.Summary.Period.EditableFrom != "2027-01-23" {
		t.Fatalf("%+v %v", r2.Summary.Period, err)
	}
}

// A reset whose day is before the first of last month does not widen the window.
func TestEditableFromKeepsLastMonthWhenResetIsOlder(t *testing.T) {
	e := newEnv()
	e.store.st.reset[S1] = nil
	if from := domain.EditableFrom(mustDay(t, "2026-12-14"), &domain.Reset{Seq: 1, Date: mustDay(t, "2026-10-01")}); from.String() != "2026-11-01" {
		t.Fatal(from)
	}
}

// Reset takes the next seq, so an entry recorded before it is out of scope even if it is dated today (6.2).
func TestL26_ResetTakesNextSeqAndScopesBySeq(t *testing.T) {
	e := newEnv()
	before, _ := e.svc.CreateExpense(ctx, uA, S1, fundIn(7000, "2026-12-14"))
	r, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House"})
	if err != nil {
		t.Fatal(err)
	}
	if e.store.st.reset[S1].Seq != 2 || e.store.st.seq[S1] != 2 {
		t.Fatalf("seq %d %d", e.store.st.reset[S1].Seq, e.store.st.seq[S1])
	}
	if r.Summary.Status.Spent != 0 || before.Expense.Amount != 7000 {
		t.Fatalf("%+v", r.Summary.Status)
	}
	// Two resets on one day are two rows with rising seq.
	if _, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House"}); err != nil {
		t.Fatal(err)
	}
	if len(e.store.st.resetLog[S1]) != 2 || e.store.st.reset[S1].Seq != 3 {
		t.Fatalf("%+v", e.store.st.resetLog[S1])
	}
}

// 11: one audit row in the same transaction, ids and codes only.
func TestResetAuditRowAndAtomicity(t *testing.T) {
	e := newEnv()
	e.store.failNext = "balance.reset"
	_, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House", Note: "secret note"})
	if err == nil || e.store.st.reset[S1] != nil || len(e.store.st.resetLog[S1]) != 0 || e.store.st.seq[S1] != 0 {
		t.Fatalf("a failed audit must roll the reset back: %v", err)
	}
	if _, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House", Note: "secret note"}); err != nil {
		t.Fatal(err)
	}
	a := e.store.st.audit[len(e.store.st.audit)-1]
	if a.Action != "balance.reset" || a.Entity != "reset" || a.ActorID != uA || a.EntityID == "" {
		t.Fatalf("%+v", a)
	}
	allowed := map[string]bool{"requestId": true, "targetId": true, "memberId": true, "type": true, "role": true, "from": true, "to": true, "reason": true, "date": true, "version": true}
	for k, v := range a.Meta {
		if !allowed[k] || v == "secret note" || v == "Our House" {
			t.Fatalf("meta %s=%s", k, v)
		}
	}
}

// Reset is a write: it spends the user and Space budgets like any other write.
func TestResetIsRateLimited(t *testing.T) {
	e, lim := limitedEnv(1, 100)
	_ = lim
	if _, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Reset(ctx, uA, S1, ResetInput{ConfirmName: "Our House"})
	wantCode(t, err, domain.CodeRateLimited)
}
