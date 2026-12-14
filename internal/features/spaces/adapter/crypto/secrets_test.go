package crypto

import (
	"encoding/base64"
	"testing"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
)

func TestInviteToken(t *testing.T) {
	s := New()
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		tok := s.InviteToken()
		if !domain.ValidInviteToken(tok) {
			t.Fatalf("shape: %q", tok)
		}
		raw, err := base64.RawURLEncoding.DecodeString(tok)
		if err != nil || len(raw) != 32 {
			t.Fatalf("32 bytes expected: %v %d", err, len(raw))
		}
		if seen[tok] {
			t.Fatal("duplicate token")
		}
		seen[tok] = true
	}
}

func TestTokenHashIsStableSHA256(t *testing.T) {
	s := New()
	a, b := s.TokenHash("x"), s.TokenHash("x")
	if len(a) != 32 || string(a) != string(b) || string(a) == string(s.TokenHash("y")) {
		t.Fatal("hash must be 32 stable bytes that depend on the input")
	}
}
