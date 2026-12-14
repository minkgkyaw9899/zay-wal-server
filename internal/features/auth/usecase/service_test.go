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

// M1: an attacker must not be able to lock the real owner out of getting codes.
func TestM1_AttackerCannotBlockVictimsCodes(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.SendEmailIP = Rule{Max: 5, Window: time.Hour}
	h.svc.cfg.Limits.SendEmail = Rule{Max: 30, Window: time.Hour}
	attacker := Meta{IP: "198.51.100.9", Language: domain.LangEn}
	victim := Meta{IP: "203.0.113.50", Language: domain.LangEn}
	for i := 0; i < 5; i++ {
		if _, err := h.svc.StartRegistration(ctx, demo, attacker); err != nil {
			t.Fatalf("attacker request %d: %v", i, err)
		}
		h.clock.Advance(61 * time.Second)
	}
	_, err := h.svc.StartRegistration(ctx, demo, attacker)
	wantCode(t, err, domain.CodeRateLimited) // attacker is capped for itself
	if _, err := h.svc.StartRegistration(ctx, demo, victim); err != nil {
		t.Fatalf("the real owner was blocked by someone else's requests: %v", err)
	}
}

// Requests refused by the resend cooldown must not eat the hourly budget.
func TestM1_CooldownRejectionsDoNotConsumeBudget(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.SendEmailIP = Rule{Max: 3, Window: time.Hour}
	h.svc.cfg.Limits.SendEmail = Rule{Max: 30, Window: time.Hour}
	if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ { // impatient double clicks inside the cooldown
		_, err := h.svc.StartRegistration(ctx, demo, meta)
		wantCode(t, err, domain.CodeRateLimited)
	}
	h.clock.Advance(61 * time.Second)
	if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil {
		t.Fatalf("budget was eaten by cooldown rejections: %v", err)
	}
}

// The per-email ceiling still bounds email bombing from many IPs.
func TestM1_PerEmailCeilingStillBoundsBombing(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.SendEmail = Rule{Max: 4, Window: time.Hour}
	var last error
	for i := 0; i < 6; i++ {
		_, last = h.svc.StartRegistration(ctx, demo, Meta{IP: "198.51.100." + string(rune('1'+i)), Language: domain.LangEn})
		h.clock.Advance(61 * time.Second)
	}
	wantCode(t, last, domain.CodeRateLimited)
	if got := len(h.mail.sent); got != 4 {
		t.Fatalf("%d emails sent, ceiling is 4", got)
	}
}

// M2: wrong passwords from one address must not lock the real owner out.
func TestM2_AttackerCannotLockOwnerOutOfLogin(t *testing.T) {
	h := newHarness()
	register(t, h, demo, "password1")
	h.svc.cfg.Limits.LoginEmailIP = Rule{Max: 10, Window: 15 * time.Minute}
	h.svc.cfg.Limits.LoginEmail = Rule{Max: 50, Window: 15 * time.Minute}
	attacker := Meta{IP: "198.51.100.9", Language: domain.LangEn}
	for i := 0; i < 10; i++ {
		_, err := h.svc.Login(ctx, demo, "wrong-guess-1", attacker)
		wantCode(t, err, domain.CodeInvalidCredentials)
	}
	_, err := h.svc.Login(ctx, demo, "wrong-guess-1", attacker)
	wantCode(t, err, domain.CodeRateLimited)
	owner := Meta{IP: "203.0.113.50", Language: domain.LangEn}
	if _, err := h.svc.Login(ctx, demo, "password1", owner); err != nil {
		t.Fatalf("the owner was locked out by the attacker: %v", err)
	}
}

func TestM2_PerEmailCeilingStillBoundsDistributedGuessing(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.LoginEmail = Rule{Max: 6, Window: 15 * time.Minute}
	var last error
	for i := 0; i < 8; i++ {
		_, last = h.svc.Login(ctx, demo, "wrong-guess-1", Meta{IP: "198.51.100." + string(rune('1'+i)), Language: domain.LangEn})
	}
	wantCode(t, last, domain.CodeRateLimited)
}

// M3: a busy hasher fails closed with unavailable, never skips the check.
func TestM3_BusyHasherFailsClosed(t *testing.T) {
	h := newHarness()
	register(t, h, demo, "password1")
	h.hasher.busy = true
	_, err := h.svc.Login(ctx, demo, "password1", meta)
	wantCode(t, err, domain.CodeUnavailable)
	_, err = h.svc.Login(ctx, "nobody@example.com", "password1", meta)
	wantCode(t, err, domain.CodeUnavailable)
}

func TestNewRefusesAnUnsetRateLimitRule(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("an unset rule must stop startup, not turn a limit off")
		}
	}()
	h := newHarness()
	cfg := h.svc.cfg
	cfg.Limits.LoginEmailIP = Rule{}
	New(h.svc.Deps, cfg)
}

// M-A: hammering verify for someone's email from one IP must not block that person's own verification.
// (Five wrong codes still lock a code by design, A3. The owner recovers with Resend.)
func TestMA_AttackerCannotBlockVictimVerification(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.VerifyEmailIP = Rule{Max: 8, Window: 10 * time.Minute}
	h.svc.cfg.Limits.VerifyEmail = Rule{Max: 40, Window: 10 * time.Minute}
	attacker := Meta{IP: "198.51.100.9", Language: domain.LangEn}
	var last error
	for i := 0; i < 12; i++ { // no code exists yet for this email
		_, last = h.svc.VerifyRegistration(ctx, demo, "000000", attacker)
	}
	wantCode(t, last, domain.CodeRateLimited) // the attacker is capped for itself
	owner := Meta{IP: "203.0.113.50", Language: domain.LangEn}
	if _, err := h.svc.StartRegistration(ctx, demo, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.VerifyRegistration(ctx, demo, "123456", owner); err != nil {
		t.Fatalf("the owner could not verify: %v", err)
	}
}

// M-B: a busy hasher must not burn the single-use token.
func TestMB_BusyHasherDoesNotBurnRegistrationToken(t *testing.T) {
	h := newHarness()
	if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil {
		t.Fatal(err)
	}
	tok, err := h.svc.VerifyRegistration(ctx, demo, "123456", meta)
	if err != nil {
		t.Fatal(err)
	}
	h.hasher.busy = true
	_, err = h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo User", "password1", "en"}, meta)
	wantCode(t, err, domain.CodeUnavailable)
	h.hasher.busy = false
	if _, err := h.svc.CompleteRegistration(ctx, CompleteInput{tok, "Demo User", "password1", "en"}, meta); err != nil {
		t.Fatalf("token was burned by the 503: %v", err)
	}
}

func TestMB_BusyHasherDoesNotBurnResetToken(t *testing.T) {
	h := newHarness()
	register(t, h, demo, "password1")
	h.clock.Advance(61 * time.Second)
	if _, err := h.svc.StartPasswordReset(ctx, demo, meta); err != nil {
		t.Fatal(err)
	}
	tok, err := h.svc.VerifyPasswordReset(ctx, demo, "123456", meta)
	if err != nil {
		t.Fatal(err)
	}
	h.hasher.busy = true
	wantCode(t, h.svc.ResetPassword(ctx, tok, "new-password-2", meta), domain.CodeUnavailable)
	h.hasher.busy = false
	if err := h.svc.ResetPassword(ctx, tok, "new-password-2", meta); err != nil {
		t.Fatalf("token was burned by the 503: %v", err)
	}
}

// M-C: only a code that was really issued costs budget, including the per-IP one.
func TestMC_RefusedRequestsCostNoBudgetAtAll(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.SendIP = Rule{Max: 3, Window: time.Hour}
	if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		_, err := h.svc.StartRegistration(ctx, demo, meta)
		wantCode(t, err, domain.CodeRateLimited)
	}
	for i := 0; i < 2; i++ { // two more real sends fit in a budget of 3
		h.clock.Advance(61 * time.Second)
		if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil {
			t.Fatalf("real send %d refused, refusals ate the budget: %v", i+2, err)
		}
	}
	h.clock.Advance(61 * time.Second)
	_, err := h.svc.StartRegistration(ctx, demo, meta)
	wantCode(t, err, domain.CodeRateLimited) // the 4th real send is over budget
}

// A request refused for budget must not issue a code or invalidate the owner's code.
func TestMC_OverBudgetDoesNotIssueOrInvalidate(t *testing.T) {
	h := newHarness()
	h.svc.cfg.Limits.SendEmailIP = Rule{Max: 1, Window: time.Hour}
	if _, err := h.svc.StartRegistration(ctx, demo, meta); err != nil {
		t.Fatal(err)
	}
	sent := len(h.mail.sent)
	h.clock.Advance(61 * time.Second)
	_, err := h.svc.StartRegistration(ctx, demo, meta)
	wantCode(t, err, domain.CodeRateLimited)
	if len(h.mail.sent) != sent {
		t.Fatal("a mail went out for a refused request")
	}
	if _, err := h.svc.VerifyRegistration(ctx, demo, "123456", meta); err != nil {
		t.Fatalf("the earlier code was invalidated by a refused request: %v", err)
	}
}

// ---- access token middleware (M1 to M7) ----

func TestM1_MissingOrEmptyHeader(t *testing.T) {
	h := newHarness()
	for _, v := range []string{"", "Bearer", "Bearer ", "Basic abc"} {
		_, err := h.svc.Authenticate(ctx, v)
		de := wantCode(t, err, domain.CodeTokenInvalid)
		if de.Gone {
			t.Fatal("must be 401")
		}
	}
}

func TestM2_MalformedToken(t *testing.T) {
	h := newHarness()
	_, err := h.svc.Authenticate(ctx, "Bearer not-a-token")
	wantCode(t, err, domain.CodeTokenInvalid)
}

func TestM3_ExpiredToken(t *testing.T) {
	h := newHarness()
	_, err := h.svc.Authenticate(ctx, "Bearer expired")
	de := wantCode(t, err, domain.CodeTokenExpired)
	if de.Gone {
		t.Fatal("an expired access token is 401, not 410")
	}
}

func TestM4_RevokedSession(t *testing.T) {
	h := newHarness()
	s := register(t, h, demo, "correct horse battery 9")
	if _, err := h.svc.Authenticate(ctx, "Bearer "+s.AccessToken); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Logout(ctx, s.RefreshToken, meta); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.Authenticate(ctx, "Bearer "+s.AccessToken)
	wantCode(t, err, domain.CodeTokenInvalid)
}

func TestM5_ValidTokenGivesUserID(t *testing.T) {
	h := newHarness()
	s := register(t, h, demo, "correct horse battery 9")
	uid, err := h.svc.Authenticate(ctx, "bearer "+s.AccessToken) // scheme is case-insensitive
	if err != nil || uid != s.User.ID {
		t.Fatalf("uid=%q err=%v", uid, err)
	}
}

func TestM6_PostgresDownIs503NotSkipped(t *testing.T) {
	h := newHarness()
	s := register(t, h, demo, "correct horse battery 9")
	h.store.down = true
	_, err := h.svc.Authenticate(ctx, "Bearer "+s.AccessToken)
	wantCode(t, err, domain.CodeUnavailable)
}

func TestM7_TokenOfAnotherUsersSession(t *testing.T) {
	h := newHarness()
	a := register(t, h, demo, "correct horse battery 9")
	// right session id, wrong user id
	_, err := h.svc.Authenticate(ctx, "Bearer access-someone-else-"+sessionOf(a.AccessToken))
	wantCode(t, err, domain.CodeTokenInvalid)
}

func sessionOf(access string) string { return access[len(access)-len("sess-1"):] }
