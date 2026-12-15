package http

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/usecase"
)

// D4: targetExpenseId is sent only for expense_delete, never as null.
func TestD4_TargetExpenseIDIsOmittedUnlessExpenseDelete(t *testing.T) {
	base := usecase.View{ID: "r1", Type: domain.TypeRemoval, Status: domain.StatusOpen, CreatedAt: time.Now(), ExpiresAt: time.Now()}
	b, err := json.Marshal(toResp(base))
	if err != nil || strings.Contains(string(b), "targetExpenseId") {
		t.Fatalf("removal must not carry targetExpenseId: %s %v", b, err)
	}
	base.Type, base.TargetExpenseID = domain.TypeExpenseDelete, "11111111-1111-4111-8111-111111111111"
	b, _ = json.Marshal(toResp(base))
	if !strings.Contains(string(b), `"targetExpenseId":"11111111-1111-4111-8111-111111111111"`) {
		t.Fatalf("expense_delete must carry it: %s", b)
	}
}

// E1: an expense_delete Request names what it deletes so the approver can decide: date, amount and note of the target.
// Other types never carry the field.
func TestE1_TargetExpenseSummaryIsOnlyForExpenseDelete(t *testing.T) {
	base := usecase.View{ID: "r1", Type: domain.TypeRemoval, Status: domain.StatusOpen, CreatedAt: time.Now(), ExpiresAt: time.Now()}
	b, _ := json.Marshal(toResp(base))
	if strings.Contains(string(b), "targetExpense\"") {
		t.Fatalf("removal must not carry targetExpense: %s", b)
	}
	base.Type, base.TargetExpenseID = domain.TypeExpenseDelete, "11111111-1111-4111-8111-111111111111"
	base.TargetExpense = &usecase.ExpenseBrief{Date: "2026-12-14", Amount: 9000, Note: "Rice"}
	b, _ = json.Marshal(toResp(base))
	if !strings.Contains(string(b), `"targetExpense":{"date":"2026-12-14","amount":9000,"note":"Rice"}`) {
		t.Fatalf("expense_delete must carry the summary: %s", b)
	}
	base.TargetExpense.Note = ""
	b, _ = json.Marshal(toResp(base))
	if !strings.Contains(string(b), `"note":null`) {
		t.Fatalf("an empty note is null: %s", b)
	}
}
