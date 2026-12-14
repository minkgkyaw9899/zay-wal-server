package http

import (
	"encoding/json"
	"errors"
	nethttp "net/http"
	"strings"
	"testing"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/usecase"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
)

// The stable code to status table of features/ledger/spec.md and features/spaces/spec.md.
func TestMapErrorStatuses(t *testing.T) {
	want := map[domain.Code]int{
		domain.CodeValidation: 400, domain.CodeForbidden: 403, domain.CodeNotFound: 404, domain.CodeMemberNotFound: 404,
		domain.CodeVersionConflict: 409, domain.CodeConflict: 409, domain.CodePeriodLocked: 422, domain.CodeDateInFuture: 422,
		domain.CodeRateLimited: 429, domain.CodeUnavailable: 503,
	}
	for code, status := range want {
		err := mapError(&domain.Error{Code: code, Cause: errors.New("db detail")})
		var api *httpx.APIError
		if !errors.As(err, &api) || api.Status != status || api.Code != string(code) || api.Message == "" {
			t.Fatalf("%s: %+v", code, err)
		}
		if strings.Contains(api.Message, "db detail") {
			t.Fatalf("%s leaks the cause", code)
		}
	}
	if err := mapError(errors.New("plain")); err == nil || err.Error() != "plain" {
		t.Fatal("non domain errors pass through to become 500")
	}
}

// version_conflict carries the latest expense in details.current (L6).
func TestVersionConflictDetails(t *testing.T) {
	cur := usecase.ExpenseView{ID: "e1", Amount: 5, FundingSource: "FUND", Version: 3, Payer: usecase.Person{ID: "p", DisplayName: "Aye"}}
	var api *httpx.APIError
	if !errors.As(mapError(domain.VersionConflict(cur)), &api) {
		t.Fatal("not an api error")
	}
	got, ok := api.Details["current"].(expenseResp)
	if !ok || got.Version != 3 || got.Allocation != "SHARED" || got.Payer.DisplayName != "Aye" {
		t.Fatalf("%+v", api.Details)
	}
}

// Lists are never null and lastReset is null without a reset (CONVENTIONS: no surprises for clients).
func TestSummaryJSONShape(t *testing.T) {
	raw, err := json.Marshal(toSummary(usecase.SummaryView{}))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if days, ok := m["days"].([]any); !ok || len(days) != 0 {
		t.Fatalf("days %v", m["days"])
	}
	if v, ok := m["lastReset"]; !ok || v != nil {
		t.Fatalf("lastReset %v", m["lastReset"])
	}
	for _, k := range []string{"period", "status", "month", "me"} {
		if _, ok := m[k].(map[string]any); !ok {
			t.Fatalf("%s missing", k)
		}
	}
	day, _ := json.Marshal(toDay(usecase.DayDetail{}))
	if !strings.Contains(string(day), `"members":[]`) {
		t.Fatalf("%s", day)
	}
	_ = nethttp.StatusOK
}

// The activity reply: items is never null, nextCursor is null on the last page and carries no detail fields.
func TestActivityJSONShape(t *testing.T) {
	raw, _ := json.Marshal(toActivity(usecase.ActivityResult{}))
	if string(raw) != `{"items":[],"nextCursor":null}` {
		t.Fatalf("%s", raw)
	}
	raw, _ = json.Marshal(toActivity(usecase.ActivityResult{
		Items:      []usecase.ActivityItem{{ID: "i1", Actor: usecase.Person{ID: "p1", DisplayName: "Aye"}, Action: "expense.delete", At: "2026-12-14T10:00:00Z"}},
		NextCursor: "abc"}))
	if string(raw) != `{"items":[{"id":"i1","actor":{"id":"p1","displayName":"Aye"},"action":"expense.delete","at":"2026-12-14T10:00:00Z"}],"nextCursor":"abc"}` {
		t.Fatalf("%s", raw)
	}
}

// Verifier finding: limit=0 is a bad value (400), only an absent or empty limit means the default.
func TestParseLimit(t *testing.T) {
	for raw, want := range map[string]int{"": 0, "1": 1, "30": 30, "50": 50} {
		got, err := parseLimit(raw)
		if err != nil || got != want {
			t.Fatalf("%q: %d %v", raw, got, err)
		}
	}
	for _, raw := range []string{"0", "-1", "abc", "1.5", "99999999999999999999", " 5"} {
		if _, err := parseLimit(raw); err == nil || err.Fields["limit"] != "invalid" {
			t.Fatalf("%q must be rejected with fields.limit invalid, got %v", raw, err)
		}
	}
}

// History: lists are never null, nextCursor is null on the last page, total is an object.
func TestHistoryJSONShape(t *testing.T) {
	raw, _ := json.Marshal(toHistory(usecase.HistoryResult{}))
	if string(raw) != `{"items":[],"nextCursor":null,"total":{"spent":0,"topUps":0,"expenseCount":0},"resets":[]}` {
		t.Fatalf("%s", raw)
	}
	raw, _ = json.Marshal(toHistory(usecase.HistoryResult{
		Items:      []usecase.HistoryRow{{Key: "2026-12-07", Group: "week", StartDate: "2026-12-07", EndDate: "2026-12-13", Spent: 5, TopUps: 6, ExpenseCount: 2}},
		NextCursor: "abc", Resets: []usecase.ResetView{{Date: "2026-11-20", Left: 4000, Note: "New year"}}}))
	want := `{"items":[{"key":"2026-12-07","group":"week","startDate":"2026-12-07","endDate":"2026-12-13","spent":5,"topUps":6,"expenseCount":2}],` +
		`"nextCursor":"abc","total":{"spent":0,"topUps":0,"expenseCount":0},"resets":[{"date":"2026-11-20","left":4000,"over":0,"note":"New year"}]}`
	if string(raw) != want {
		t.Fatalf("%s", raw)
	}
}
