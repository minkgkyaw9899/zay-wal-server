package usecase

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
)

// seedActivity: owner adds, an editor edits, the owner deletes. Three rows, same instant, so the id breaks the tie.
func seedActivity(t *testing.T, e *env) string {
	t.Helper()
	r, err := e.svc.CreateExpense(ctx, uA, S1, ExpenseInput{Amount: 15000, Note: "Rice for the house"})
	if err != nil {
		t.Fatal(err)
	}
	id := r.Expense.ID
	if _, err := e.svc.UpdateExpense(ctx, uB, S1, id, ExpenseInput{Version: 1, Amount: 16000, FundingSource: "FUND", PayerID: uA, Date: "2026-12-14", Note: "Rice for the house"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeleteExpense(ctx, uA, S1, id, 2); err != nil {
		t.Fatal(err)
	}
	return id
}

// Activity log: every member, a Reader too, sees who did what and when, newest first, and no detail.
func TestActivity_NewestFirstWithoutDetail(t *testing.T) {
	e := newEnv()
	seedActivity(t, e)
	res, err := e.svc.Activity(ctx, uV, S1, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 3 || res.NextCursor != "" {
		t.Fatalf("%+v", res)
	}
	got := []string{res.Items[0].Action, res.Items[1].Action, res.Items[2].Action}
	want := []string{"expense.delete", "expense.update", "expense.create"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order %v", got)
		}
	}
	if res.Items[0].Actor.DisplayName != "Aye" || res.Items[1].Actor.DisplayName != "Bo" || res.Items[0].At != "2026-12-14T10:00:00Z" {
		t.Fatalf("%+v", res.Items)
	}
	raw, _ := json.Marshal(res)
	for _, leak := range []string{"Rice", "15000", "16000", "amount", "note", "meta"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("activity leaks %q: %s", leak, raw)
		}
	}
}

func TestActivity_Paging(t *testing.T) {
	e := newEnv()
	seedActivity(t, e)
	p1, err := e.svc.Activity(ctx, uA, S1, 2, "")
	if err != nil || len(p1.Items) != 2 || p1.NextCursor == "" || p1.Items[0].Action != "expense.delete" {
		t.Fatalf("%+v %v", p1, err)
	}
	p2, err := e.svc.Activity(ctx, uA, S1, 2, p1.NextCursor)
	if err != nil || len(p2.Items) != 1 || p2.NextCursor != "" || p2.Items[0].Action != "expense.create" {
		t.Fatalf("%+v %v", p2, err)
	}
	for _, bad := range []struct {
		limit  int
		cursor string
	}{{-1, ""}, {51, ""}, {10, "not-a-cursor"}, {10, strings.Repeat("A", 500)}} {
		_, err := e.svc.Activity(ctx, uA, S1, bad.limit, bad.cursor)
		wantCode(t, err, domain.CodeValidation)
	}
}

func TestActivity_OutsidersAndOtherSpaces(t *testing.T) {
	e := newEnv()
	seedActivity(t, e)
	_, err := e.svc.Activity(ctx, uX, S1, 10, "")
	wantCode(t, err, domain.CodeNotFound)
	_, err = e.svc.Activity(ctx, uA, "not-a-uuid", 10, "")
	wantCode(t, err, domain.CodeNotFound)
	own, err := e.svc.Activity(ctx, uX, S2, 10, "")
	if err != nil || len(own.Items) != 0 {
		t.Fatalf("space 2 must not show space 1 rows: %+v %v", own, err)
	}
	if own.Items == nil {
		t.Fatal("items must be an empty list, not null")
	}
}

// Retention: entries older than one year are no longer shown, even before the purge job removes them.
func TestActivity_OneYearWindow(t *testing.T) {
	e := newEnv()
	seedActivity(t, e)
	e.clock.t = e.clock.t.AddDate(1, 0, -1)
	if res, err := e.svc.Activity(ctx, uA, S1, 10, ""); err != nil || len(res.Items) != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	e.clock.t = e.clock.t.Add(48 * time.Hour)
	res, err := e.svc.Activity(ctx, uA, S1, 10, "")
	if err != nil || len(res.Items) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}
