package http

import (
	"errors"
	nethttp "net/http"
	"testing"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
)

// The code to status pairs are a stable contract (features/spaces/spec.md Slice 4, handoff section 4).
func TestStableCodeStatusPairs(t *testing.T) {
	want := map[domain.Code]int{
		domain.CodeValidation:      400,
		domain.CodeForbidden:       403,
		domain.CodeNotAVoter:       403,
		domain.CodeNotFound:        404,
		domain.CodeMemberNotFound:  404,
		domain.CodeConflict:        409,
		domain.CodeRequestExists:   409,
		domain.CodeRequestClosed:   409,
		domain.CodeAlreadyVoted:    409,
		domain.CodeDeleteBlocked:   409,
		domain.CodeVersionConflict: 409,
		domain.CodePeriodLocked:    422,
		domain.CodeDateInFuture:    422,
		domain.CodeRateLimited:     429,
		domain.CodeUnavailable:     503,
	}
	for code, status := range want {
		err := mapError(&domain.Error{Code: code})
		var api *httpx.APIError
		if !errors.As(err, &api) || api.Status != status || api.Code != string(code) || api.Message == "" {
			t.Errorf("%s: %v", code, err)
		}
	}
}

func TestDeleteBlockedCarriesEveryReason(t *testing.T) {
	var api *httpx.APIError
	if !errors.As(mapError(domain.ErrDeleteBlocked([]string{"fund_not_zero", "open_dues"})), &api) {
		t.Fatal("not an api error")
	}
	reasons, _ := api.Details["reasons"].([]string)
	if api.Status != nethttp.StatusConflict || len(reasons) != 2 || reasons[0] != "fund_not_zero" {
		t.Fatalf("%+v", api)
	}
	if !errors.As(mapError(domain.ErrDeleteBlocked(nil)), &api) {
		t.Fatal("not an api error")
	}
	if r, ok := api.Details["reasons"].([]string); !ok || r == nil {
		t.Fatal("reasons must be an empty list, never null")
	}
}

func TestUnknownErrorsStayInternal(t *testing.T) {
	plain := errors.New("boom")
	if mapError(plain) != plain {
		t.Fatal("a non domain error must pass through to become 500 internal_error")
	}
}
