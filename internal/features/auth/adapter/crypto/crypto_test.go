package crypto

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
)

func TestArgon2idRoundTrip(t *testing.T) {
	a := newArgon2id(8*1024, 1, 1, 2) // light parameters keep the test fast
	h, err := a.Hash(bg, "correct horse")
	if err != nil || !strings.HasPrefix(h, "$argon2id$v=19$") {
		t.Fatalf("hash %q %v", h, err)
	}
	if ok, err := a.Compare(bg, "correct horse", h); !ok || err != nil {
		t.Fatal("compare wrong")
	}
	if ok, _ := a.Compare(bg, "wrong", h); ok {
		t.Fatal("wrong password accepted")
	}
	h2, _ := a.Hash(bg, "correct horse")
	if h == h2 {
		t.Fatal("salt must differ")
	}
	for _, bad := range []string{"", "$argon2id$v=19$m=99999999,t=1,p=1$AAAA$AAAA", "garbage", "$argon2id$v=19$m=8,t=1,p=1$!!$!!"} {
		if ok, _ := a.Compare(bg, "x", bad); ok {
			t.Fatalf("accepted malformed hash %q", bad)
		}
	}
	if err := a.DummyCompare(bg, "anything"); err != nil {
		t.Fatal(err)
	}
}

func TestJWTIssueVerify(t *testing.T) {
	j := NewJWT(strings.Repeat("k", 32), 15*time.Minute)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	tok, ttl, err := j.Issue("00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", now)
	if err != nil || ttl != 15*time.Minute {
		t.Fatal(err)
	}
	c, err := j.Verify(tok, now.Add(14*time.Minute))
	if err != nil || c.UserID != "00000000-0000-4000-8000-000000000001" || c.SessionID != "00000000-0000-4000-8000-000000000002" {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := j.Verify(tok, now.Add(15*time.Minute+time.Second)); !errors.Is(err, port.ErrAccessExpired) {
		t.Fatalf("expired token: %v", err)
	}
	other := NewJWT(strings.Repeat("z", 32), time.Minute)
	if _, err := other.Verify(tok, now); !errors.Is(err, port.ErrAccessInvalid) {
		t.Fatalf("token signed with another key: %v", err)
	}
	// An expired token signed with another key is invalid, never "expired" (no refresh hint for forgeries).
	if _, err := other.Verify(tok, now.Add(time.Hour)); !errors.Is(err, port.ErrAccessInvalid) {
		t.Fatalf("forged and expired: %v", err)
	}
	if _, err := j.Verify("a.b.c", now); !errors.Is(err, port.ErrAccessInvalid) {
		t.Fatalf("garbage: %v", err)
	}
}

func TestJWTRejectsNonUUIDClaims(t *testing.T) {
	j := NewJWT(strings.Repeat("k", 32), 15*time.Minute)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	for _, c := range [][2]string{{"user-1", "00000000-0000-4000-8000-000000000002"}, {"00000000-0000-4000-8000-000000000001", "sess-1"}, {"", ""}} {
		tok, _, err := j.Issue(c[0], c[1], now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := j.Verify(tok, now); !errors.Is(err, port.ErrAccessInvalid) {
			t.Fatalf("%q %q: %v", c[0], c[1], err)
		}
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

var bg = context.Background()

// L7: a stored hash must not be able to choose absurd work for the verifier, and the ceiling is fixed,
// so tuning the parameters down later never locks existing users out.
func TestArgon2StoredParameterCeiling(t *testing.T) {
	a := newArgon2id(8*1024, 1, 1, 2)
	for _, enc := range []string{
		"$argon2id$v=19$m=300000,t=1,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=8192,t=11,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=8192,t=1,p=9$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	} {
		start := time.Now()
		if ok, _ := a.Compare(bg, "x", enc); ok || time.Since(start) > 50*time.Millisecond {
			t.Fatalf("hash above the absolute ceiling was processed: %s", enc)
		}
	}
	// A hash made with heavier parameters than the current tuning still verifies.
	heavy := newArgon2id(64*1024, 3, 2, 1)
	h, err := heavy.Hash(bg, "pw")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Compare(bg, "pw", h); !ok || err != nil {
		t.Fatalf("lowering the tuning locked out an existing hash: %v %v", ok, err)
	}
}

// M3: bounded concurrency. When every slot is busy the caller gets ErrBusy instead of piling up memory.
func TestArgon2ConcurrencyIsBounded(t *testing.T) {
	a := newArgon2id(8*1024, 1, 1, 1)
	valid, _ := a.Hash(bg, "pw")
	a.sem <- struct{}{} // the only slot is taken
	ctx, cancel := context.WithTimeout(bg, 30*time.Millisecond)
	defer cancel()
	if _, err := a.Hash(ctx, "pw"); !errors.Is(err, ErrBusy) {
		t.Fatalf("Hash: want ErrBusy, got %v", err)
	}
	if _, err := a.Compare(ctx, "pw", valid); !errors.Is(err, ErrBusy) {
		t.Fatalf("Compare: want ErrBusy, got %v", err)
	}
	if err := a.DummyCompare(ctx, "pw"); !errors.Is(err, ErrBusy) {
		t.Fatalf("DummyCompare: want ErrBusy, got %v", err)
	}
	<-a.sem
	if _, err := a.Hash(bg, "pw"); err != nil {
		t.Fatal(err)
	}
}
