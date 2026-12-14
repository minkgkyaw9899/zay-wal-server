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
