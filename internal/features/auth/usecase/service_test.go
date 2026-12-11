package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
)

var (
	ctx  = context.Background()
	meta = Meta{IP: "203.0.113.7", Language: domain.LangEn}
)

const demo = "demo@example.com"

func wantCode(t *testing.T, err error, code domain.Code) *domain.Error {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != code {
		t.Fatalf("want error code %s, got %v", code, err)
	}
	return de
}

// register runs the whole flow and returns the session.
func register(t *testing.T, h *harness, email, password string) Session {
	t.Helper()
	if _, err := h.svc.StartRegistration(ctx, email, meta); err != nil {
		t.Fatal(err)
	}
	tok, err := h.svc.VerifyRegistration(ctx, email, "123456", meta)
	if err != nil {
		t.Fatal(err)
	}
	s, err := h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo User", password, "en"}, meta)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestA1_RegisterHappyPath(t *testing.T) {
	h := newHarness()
	ch, err := h.svc.StartRegistration(ctx, "  Demo@Example.com ", meta)
	if err != nil {
		t.Fatal(err)
	}
	if ch.ExpiresIn != 120 || ch.ResendAfter != 60 {
		t.Fatalf("challenge %+v", ch)
	}
	if h.mail.kinds() != "otp" || h.mail.sent[0].to != demo {
		t.Fatalf("mail %+v", h.mail.sent)
	}
	h.clock.Advance(119 * time.Second)
	tok, err := h.svc.VerifyRegistration(ctx, demo, h.mail.sent[0].code, meta)
	if err != nil {
		t.Fatal(err)
	}
	s, err := h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo User", "password1", "my"}, meta)
	if err != nil {
		t.Fatal(err)
	}
	if s.AccessToken == "" || s.RefreshToken == "" || s.User.Email != demo || s.User.Language != domain.LangMy || s.ExpiresIn != 900 {
		t.Fatalf("session %+v", s)
	}
	if _, err := h.svc.Login(ctx, demo, "password1", meta); err != nil {
		t.Fatalf("login after register: %v", err)
	}
}

func TestA2_OTPExpiredAt120sAndOldCodeDiesOnResend(t *testing.T) {
	h := newHarness()
	h.secrets.codes = []string{"111111", "222222"}
	if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(120 * time.Second) // exactly the TTL: the code is gone
	_, err := h.svc.VerifyRegistration(ctx, demo, "111111", meta)
	wantCode(t, err, domain.CodeOTPExpired)

	if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil { // resend
		t.Fatalf("resend after expiry: %v", err)
	}
	_, err = h.svc.VerifyRegistration(ctx, demo, "111111", meta)
	if de := wantCode(t, err, domain.CodeOTPInvalid); *de.AttemptsLeft != 4 {
		t.Fatalf("old code should count as a wrong attempt, left=%d", *de.AttemptsLeft)
	}
	if _, err := h.svc.VerifyRegistration(ctx, demo, "222222", meta); err != nil {
		t.Fatalf("new code: %v", err)
	}
}

func TestA2_OTPStillValidJustBeforeExpiry(t *testing.T) {
	h := newHarness()
	h.svc.StartRegistration(ctx, demo, meta)
	h.clock.Advance(120*time.Second - time.Millisecond)
	if _, err := h.svc.VerifyRegistration(ctx, demo, "123456", meta); err != nil {
		t.Fatal(err)
	}
}

func TestOTPSingleUse(t *testing.T) {
	h := newHarness()
	h.svc.StartRegistration(ctx, demo, meta)
	if _, err := h.svc.VerifyRegistration(ctx, demo, "123456", meta); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.VerifyRegistration(ctx, demo, "123456", meta)
	wantCode(t, err, domain.CodeOTPExpired)
}

func TestA3_WrongOTPShowsAttemptsThenLocks(t *testing.T) {
	h := newHarness()
	h.svc.StartRegistration(ctx, demo, meta)
	for want := 4; want >= 1; want-- {
		_, err := h.svc.VerifyRegistration(ctx, demo, "000000", meta)
		if de := wantCode(t, err, domain.CodeOTPInvalid); *de.AttemptsLeft != want {
			t.Fatalf("attemptsLeft %d, want %d", *de.AttemptsLeft, want)
		}
	}
	_, err := h.svc.VerifyRegistration(ctx, demo, "000000", meta) // 5th wrong
	wantCode(t, err, domain.CodeOTPLocked)
	_, err = h.svc.VerifyRegistration(ctx, demo, "123456", meta) // right code, still locked
	wantCode(t, err, domain.CodeOTPLocked)

	h.clock.Advance(60 * time.Second) // a new code unlocks
	if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.VerifyRegistration(ctx, demo, "123456", meta); err != nil {
		t.Fatalf("new code after lock: %v", err)
	}
}

func TestA4_ResendBeforeCooldownIsRateLimited(t *testing.T) {
	h := newHarness()
	h.svc.StartRegistration(ctx, demo, meta)
	h.clock.Advance(30 * time.Second)
	_, err := h.svc.StartRegistration(ctx, demo, meta)
	de := wantCode(t, err, domain.CodeRateLimited)
	if de.RetryAfter != 30*time.Second {
		t.Fatalf("retryAfter %v", de.RetryAfter)
	}
	if len(h.mail.sent) != 1 {
		t.Fatal("a rejected resend must not send mail")
	}
	h.clock.Advance(30 * time.Second)
	if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil {
		t.Fatalf("resend at 60s: %v", err)
	}
}

func TestA5_ForgotPasswordSameForKnownAndUnknown(t *testing.T) {
	h := newHarness()
	register(t, h, demo, "password1")
	h.mail.sent = nil
	issuedBefore := h.otp.issued

	known, err1 := h.svc.StartPasswordReset(ctx, demo, meta)
	unknown, err2 := h.svc.StartPasswordReset(ctx, "nobody@example.com", meta)
	if err1 != nil || err2 != nil || known != unknown {
		t.Fatalf("known %+v %v, unknown %+v %v", known, err1, unknown, err2)
	}
	if h.otp.issued-issuedBefore != 2 {
		t.Fatal("both emails must store an OTP record (decoy for the unknown one)")
	}
	if h.mail.kinds() != "otp" || h.mail.sent[0].to != demo {
		t.Fatalf("only the known email gets a code: %+v", h.mail.sent)
	}
	// Verify gives the same answers for a wrong code on both.
	_, e1 := h.svc.VerifyPasswordReset(ctx, demo, "999999", meta)
	_, e2 := h.svc.VerifyPasswordReset(ctx, "nobody@example.com", "999999", meta)
	d1, d2 := wantCode(t, e1, domain.CodeOTPInvalid), wantCode(t, e2, domain.CodeOTPInvalid)
	if *d1.AttemptsLeft != *d2.AttemptsLeft {
		t.Fatal("attemptsLeft differs between known and unknown")
	}
	// A decoy can never be verified, whatever the code.
	for i := 0; i < 5; i++ {
		_, err := h.svc.VerifyPasswordReset(ctx, "nobody@example.com", "123456", meta)
		if err == nil {
			t.Fatal("decoy record accepted a code")
		}
	}
}

func TestA5_RegisterStartSameForKnownAndUnknown(t *testing.T) {
	h := newHarness()
	register(t, h, demo, "password1")
	h.mail.sent = nil
	h.clock.Advance(time.Hour)

	known, err1 := h.svc.StartRegistration(ctx, demo, meta)
	unknown, err2 := h.svc.StartRegistration(ctx, "new@example.com", meta)
	if err1 != nil || err2 != nil || known != unknown {
		t.Fatalf("known %+v %v, unknown %+v %v", known, err1, unknown, err2)
	}
	if h.mail.kinds() != "already,otp" {
		t.Fatalf("known email gets the 'already registered' mail, unknown gets a code: %v", h.mail.kinds())
	}
	if h.mail.sent[0].code != "" {
		t.Fatal("known email must never receive a code")
	}
	// Known email can never get through verify.
	for i := 0; i < 5; i++ {
		if _, err := h.svc.VerifyRegistration(ctx, demo, "123456", meta); err == nil {
			t.Fatal("known email verified at register")
		}
	}
}

func TestA6_PasswordResetRevokesAllSessions(t *testing.T) {
	h := newHarness()
	s1 := register(t, h, demo, "password1")
	s2, err := h.svc.Login(ctx, demo, "password1", meta)
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(time.Minute)
	h.svc.StartPasswordReset(ctx, demo, meta)
	rt, err := h.svc.VerifyPasswordReset(ctx, demo, "123456", meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.ResetPassword(ctx, rt, "newpassword1", meta); err != nil {
		t.Fatal(err)
	}
	for _, s := range []Session{s1, s2} {
		_, err := h.svc.Refresh(ctx, s.RefreshToken, meta)
		wantCode(t, err, domain.CodeTokenInvalid)
	}
	if _, err := h.svc.Login(ctx, demo, "password1", meta); err == nil {
		t.Fatal("old password still works")
	}
	if _, err := h.svc.Login(ctx, demo, "newpassword1", meta); err != nil {
		t.Fatalf("new password: %v", err)
	}
	// Reset token is single use.
	wantCode(t, h.svc.ResetPassword(ctx, rt, "another-pass1", meta), domain.CodeTokenExpired)
}

func TestA7_LoginFailureDoesNotSayWhichFieldWasWrong(t *testing.T) {
	h := newHarness()
	register(t, h, demo, "password1")
	_, e1 := h.svc.Login(ctx, demo, "wrong-password", meta)
	_, e2 := h.svc.Login(ctx, "nobody@example.com", "password1", meta)
	d1, d2 := wantCode(t, e1, domain.CodeInvalidCredentials), wantCode(t, e2, domain.CodeInvalidCredentials)
	if d1.Code != d2.Code || d1.Fields != nil || d2.Fields != nil {
		t.Fatal("login errors differ")
	}
	if h.hasher.dummy != 1 {
		t.Fatalf("unknown email must burn a dummy hash, got %d", h.hasher.dummy)
	}
}

func TestA8_RefreshRotationAndReuseRevokesFamily(t *testing.T) {
	h := newHarness()
	s0 := register(t, h, demo, "password1")
	s1, err := h.svc.Refresh(ctx, s0.RefreshToken, meta)
	if err != nil || s1.RefreshToken == s0.RefreshToken || s1.User.Email != demo {
		t.Fatalf("rotation failed: %+v %v", s1, err)
	}
	// Old token replayed: rejected and the whole family dies.
	_, err = h.svc.Refresh(ctx, s0.RefreshToken, meta)
	wantCode(t, err, domain.CodeTokenInvalid)
	_, err = h.svc.Refresh(ctx, s1.RefreshToken, meta)
	wantCode(t, err, domain.CodeTokenInvalid)
}

func TestRefreshExpiredAndUnknown(t *testing.T) {
	h := newHarness()
	s := register(t, h, demo, "password1")
	_, err := h.svc.Refresh(ctx, "never-issued", meta)
	wantCode(t, err, domain.CodeTokenInvalid)
	h.clock.Advance(720 * time.Hour)
	_, err = h.svc.Refresh(ctx, s.RefreshToken, meta)
	if de := wantCode(t, err, domain.CodeTokenExpired); de.Gone {
		t.Fatal("expired refresh token is 401, not 410")
	}
}

func TestLogoutRevokesFamilyAndIsIdempotent(t *testing.T) {
	h := newHarness()
	s := register(t, h, demo, "password1")
	if err := h.svc.Logout(ctx, s.RefreshToken, meta); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.Refresh(ctx, s.RefreshToken, meta)
	wantCode(t, err, domain.CodeTokenInvalid)
	if err := h.svc.Logout(ctx, "never-issued", meta); err != nil {
		t.Fatalf("unknown token must not be an oracle: %v", err)
	}
}

func TestRegistrationTokenSingleUseAndExpiry(t *testing.T) {
	h := newHarness()
	h.svc.StartRegistration(ctx, demo, meta)
	tok, _ := h.svc.VerifyRegistration(ctx, demo, "123456", meta)
	if _, err := h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo", "password1", "en"}, meta); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo", "password1", "en"}, meta)
	if de := wantCode(t, err, domain.CodeTokenExpired); !de.Gone {
		t.Fatal("verification token expiry is 410")
	}

	h.clock.Advance(time.Hour)
	h.svc.StartRegistration(ctx, "second@example.com", meta)
	tok2, _ := h.svc.VerifyRegistration(ctx, "second@example.com", "123456", meta)
	h.clock.Advance(10 * time.Minute)
	_, err = h.svc.CompleteRegistration(ctx, CompleteInput{tok2, "Demo", "password1", "en"}, meta)
	wantCode(t, err, domain.CodeTokenExpired)
}

func TestInvalidInputDoesNotBurnRegistrationToken(t *testing.T) {
	h := newHarness()
	h.svc.StartRegistration(ctx, demo, meta)
	tok, _ := h.svc.VerifyRegistration(ctx, demo, "123456", meta)
	_, err := h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo", "short", "en"}, meta)
	wantCode(t, err, domain.CodeWeakPassword)
	_, err = h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo", "password1", "xx"}, meta)
	wantCode(t, err, domain.CodeValidation)
	if _, err := h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo", "password1", "vi"}, meta); err != nil {
		t.Fatalf("token should still work: %v", err)
	}
}

func TestCompleteRegistrationEmailTakenIsConflict(t *testing.T) {
	h := newHarness()
	h.svc.StartRegistration(ctx, demo, meta)
	tok, _ := h.svc.VerifyRegistration(ctx, demo, "123456", meta)
	h.store.Create(ctx, struct {
		Email, DisplayName, PasswordHash string
		Language                         domain.Language
	}(struct {
		Email, DisplayName, PasswordHash string
		Language                         domain.Language
	}{demo, "Racer", "x", domain.LangEn}), h.clock.Now())
	_, err := h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo", "password1", "en"}, meta)
	wantCode(t, err, domain.CodeConflict)
}

func TestLoginRateLimited(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.LoginEmail = Rule{Max: 3, Window: 15 * time.Minute}
	for i := 0; i < 3; i++ {
		_, err := h.svc.Login(ctx, demo, "x-password-1", meta)
		wantCode(t, err, domain.CodeInvalidCredentials)
	}
	_, err := h.svc.Login(ctx, demo, "x-password-1", meta)
	if de := wantCode(t, err, domain.CodeRateLimited); de.RetryAfter <= 0 {
		t.Fatal("retryAfter missing")
	}
}

func TestDependencyDownFailsClosed(t *testing.T) {
	h := newHarness()
	h.limiter.down = true
	_, err := h.svc.StartRegistration(ctx, demo, meta)
	wantCode(t, err, domain.CodeUnavailable)
	_, err = h.svc.Login(ctx, demo, "password1", meta)
	wantCode(t, err, domain.CodeUnavailable)
	if h.store.calls != 0 {
		t.Fatal("a failed rate-limit check must stop the request before any user lookup")
	}
	h.limiter.down, h.otp.down = false, true
	_, err = h.svc.VerifyRegistration(ctx, demo, "123456", meta)
	wantCode(t, err, domain.CodeUnavailable)
}

func TestValidationRejectsBadEmailAndOTPFormat(t *testing.T) {
	h := newHarness()
	for _, bad := range []string{"", "no-at-sign", "a@b", "Name <a@b.co>", "a@.com"} {
		_, err := h.svc.StartRegistration(ctx, bad, meta)
		wantCode(t, err, domain.CodeValidation)
	}
	h.svc.StartRegistration(ctx, demo, meta)
	for _, bad := range []string{"12345", "1234567", "12345a", "١٢٣٤٥٦"} {
		_, err := h.svc.VerifyRegistration(ctx, demo, bad, meta)
		wantCode(t, err, domain.CodeValidation)
	}
}
