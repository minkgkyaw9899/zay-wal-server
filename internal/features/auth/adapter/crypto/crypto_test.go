package crypto

import (
	"strings"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
)

func TestArgon2idRoundTrip(t *testing.T) {
	a := newArgon2id(8*1024, 1, 1) // light parameters keep the test fast
	h, err := a.Hash("correct horse")
	if err != nil || !strings.HasPrefix(h, "$argon2id$v=19$") {
		t.Fatalf("hash %q %v", h, err)
	}
	if !a.Compare("correct horse", h) || a.Compare("wrong", h) {
		t.Fatal("compare wrong")
	}
	h2, _ := a.Hash("correct horse")
	if h == h2 {
		t.Fatal("salt must differ")
	}
	for _, bad := range []string{"", "$argon2id$v=19$m=99999999,t=1,p=1$AAAA$AAAA", "garbage", "$argon2id$v=19$m=8,t=1,p=1$!!$!!"} {
		if a.Compare("x", bad) {
			t.Fatalf("accepted malformed hash %q", bad)
		}
	}
	a.DummyCompare("anything")
}

func TestJWTIssueVerify(t *testing.T) {
	j := NewJWT(strings.Repeat("k", 32), 15*time.Minute)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	tok, ttl, err := j.Issue("user-1", "sess-1", now)
	if err != nil || ttl != 15*time.Minute {
		t.Fatal(err)
	}
	c, err := j.Verify(tok, now.Add(14*time.Minute))
	if err != nil || c.UserID != "user-1" || c.SessionID != "sess-1" {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := j.Verify(tok, now.Add(15*time.Minute+time.Second)); err == nil {
		t.Fatal("expired token accepted")
	}
	other := NewJWT(strings.Repeat("z", 32), time.Minute)
	if _, err := other.Verify(tok, now); err == nil {
		t.Fatal("token signed with another key accepted")
	}
	if _, err := j.Verify("a.b.c", now); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestSecrets(t *testing.T) {
	s := NewSecrets(strings.Repeat("h", 32))
	for i := 0; i < 200; i++ {
		if !domain.ValidOTPFormat(s.OTPCode()) {
			t.Fatal("bad otp format")
		}
	}
	a := s.OTPHash(domain.PurposeRegister, "demo@example.com", "123456")
	if a != s.OTPHash(domain.PurposeRegister, "demo@example.com", "123456") {
		t.Fatal("hash not deterministic")
	}
	if a == s.OTPHash(domain.PurposeReset, "demo@example.com", "123456") ||
		a == s.OTPHash(domain.PurposeRegister, "other@example.com", "123456") ||
		a == s.OTPHash(domain.PurposeRegister, "demo@example.com", "123457") {
		t.Fatal("hash must bind purpose, email and code")
	}
	if NewSecrets(strings.Repeat("x", 32)).OTPHash(domain.PurposeRegister, "demo@example.com", "123456") == a {
		t.Fatal("hash must depend on the key")
	}
	if s.OpaqueToken() == s.OpaqueToken() || s.DecoyHash() == s.DecoyHash() {
		t.Fatal("randomness repeated")
	}
	if len(s.TokenHash("x")) != 32 {
		t.Fatal("token hash length")
	}
}
