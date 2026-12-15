package http

import (
	"errors"
	"testing"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
)

func TestLimitKeyGroupsIPv6ByPrefix(t *testing.T) {
	cases := map[string]string{
		"203.0.113.7":               "203.0.113.7",
		"::ffff:203.0.113.7":        "203.0.113.7", // IPv4 seen through a dual-stack socket
		"2001:db8:1:2:aaaa::1":      "2001:db8:1:2::/64",
		"2001:db8:1:2:bbbb:cccc::9": "2001:db8:1:2::/64", // same /64, same key
		"2001:db8:1:3::1":           "2001:db8:1:3::/64", // another /64, another key
		"not-an-ip":                 "not-an-ip",
	}
	for in, want := range cases {
		if got := limitKey(in); got != want {
			t.Errorf("limitKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewSpaceCodesMapToTheirContractStatus(t *testing.T) {
	want := map[domain.Code]int{
		domain.CodeMemberNotFound:    404,
		domain.CodeOwnerRoleLocked:   403,
		domain.CodeOwnerMustTransfer: 422,
	}
	for code, status := range want {
		var api *httpx.APIError
		if err := mapError(&domain.Error{Code: code}); !errors.As(err, &api) || api.Status != status || api.Code != string(code) || api.Message == "" {
			t.Errorf("%s: %v", code, err)
		}
	}
}
