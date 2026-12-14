// Package usecase implements the auth flows. It depends on ports only.
package usecase

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
)

type Rule struct {
	Max    int
	Window time.Duration
}

type Limits struct {
	SendEmail, SendEmailIP, SendIP, VerifyEmail, VerifyEmailIP, VerifyIP, LoginEmail, LoginEmailIP, LoginIP, TokenIP Rule
}

type Config struct {
	OTPTTL          time.Duration
	ResendAfter     time.Duration
	MaxAttempts     int
	RefreshTTL      time.Duration
	VerificationTTL time.Duration
	Limits          Limits
}

type Deps struct {
	Users    port.UserRepo
	Sessions port.SessionRepo
	OTP      port.OTPStore
	Tokens   port.VerificationTokenStore
	Limiter  port.RateLimiter
	Issuer   port.TokenIssuer
	Hasher   port.PasswordHasher
	Secrets  port.Secrets
	Mailer   port.Mailer
	Clock    port.Clock
}

type Service struct {
	Deps
	cfg Config
}

// New panics at startup when a rate-limit rule is unset, so a wiring slip can never leave a limit silently off.
func New(d Deps, cfg Config) *Service {
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = 5
	}
	l := cfg.Limits
	for name, r := range map[string]Rule{
		"SendEmail": l.SendEmail, "SendEmailIP": l.SendEmailIP, "SendIP": l.SendIP,
		"VerifyEmail": l.VerifyEmail, "VerifyEmailIP": l.VerifyEmailIP, "VerifyIP": l.VerifyIP,
		"LoginEmail": l.LoginEmail, "LoginEmailIP": l.LoginEmailIP, "LoginIP": l.LoginIP, "TokenIP": l.TokenIP,
	} {
		if r.Max <= 0 || r.Window <= 0 {
			panic("auth: rate limit rule " + name + " is not set")
		}
	}
	return &Service{Deps: d, cfg: cfg}
}

type Challenge struct{ ExpiresIn, ResendAfter int }

type Session struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
	User         domain.User
}

// Meta is request context the use case needs. IP is for rate limits only and is never stored.
type Meta struct {
	IP       string
	Language domain.Language
}

func (s *Service) limit(ctx context.Context, scope, subject string, r Rule) error {
	ra, err := s.Limiter.Hit(ctx, scope, subject, r.Max, r.Window)
	if err != nil {
		return err
	}
	if ra > 0 {
		return domain.ErrRateLimited(ceilSeconds(ra))
	}
	return nil
}

func ceilSeconds(d time.Duration) time.Duration {
	sec := (d + time.Second - 1) / time.Second
	if sec < 1 {
		sec = 1
	}
	return sec * time.Second
}

func emailError() error { return domain.ErrValidation(map[string]string{"email": "invalid"}) }

// ---- OTP issue ----

func (s *Service) StartRegistration(ctx context.Context, rawEmail string, m Meta) (Challenge, error) {
	email, ok := domain.NormalizeEmail(rawEmail)
	if !ok {
		return Challenge{}, emailError()
	}
	if err := s.checkSend(ctx, email, m); err != nil {
		return Challenge{}, err
	}
	exists, err := s.userExists(ctx, email)
	if err != nil {
		return Challenge{}, err
	}
	// A known email gets no code, only a "you already have an account" email.
	return s.issue(ctx, domain.PurposeRegister, email, m, !exists, exists)
}

func (s *Service) StartPasswordReset(ctx context.Context, rawEmail string, m Meta) (Challenge, error) {
	email, ok := domain.NormalizeEmail(rawEmail)
	if !ok {
		return Challenge{}, emailError()
	}
	if err := s.checkSend(ctx, email, m); err != nil {
		return Challenge{}, err
	}
	exists, err := s.userExists(ctx, email)
	if err != nil {
		return Challenge{}, err
	}
	// An unknown email gets nothing, but a decoy record is stored so every
	// later response is identical to the known case.
	return s.issue(ctx, domain.PurposeReset, email, m, exists, false)
}

// sendBudgets are the three send limits: per IP, per (email, IP) and per email. The per (email, IP)
// budget is tight so an attacker only burns their own, the per-email one is a high ceiling that still
// bounds email bombing from many addresses.
func (s *Service) sendBudgets(email string, m Meta) []budget {
	l := s.cfg.Limits
	return []budget{
		{"send_ip", m.IP, l.SendIP},
		{"send_email_ip", email + "|" + m.IP, l.SendEmailIP},
		{"send_email", email, l.SendEmail},
	}
}

type budget struct {
	scope, subject string
	rule           Rule
}

// checkSend refuses when a send budget is already spent. It only reads, so a refused request costs nothing.
func (s *Service) checkSend(ctx context.Context, email string, m Meta) error {
	for _, b := range s.sendBudgets(email, m) {
		ra, err := s.Limiter.Peek(ctx, b.scope, b.subject, b.rule.Max, b.rule.Window)
		if err != nil {
			return err
		}
		if ra > 0 {
			return domain.ErrRateLimited(ceilSeconds(ra))
		}
	}
	return nil
}

// countSend charges the budgets, and only runs after a code was really issued. The resend cooldown is
// claimed atomically by OTP.Issue, so parallel requests cannot all get here: refused requests (cooldown,
// over budget) never count, and a burst cannot drain someone else's hourly allowance.
func (s *Service) countSend(ctx context.Context, email string, m Meta) error {
	for _, b := range s.sendBudgets(email, m) {
		if _, err := s.Limiter.Hit(ctx, b.scope, b.subject, b.rule.Max, b.rule.Window); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) userExists(ctx context.Context, email string) (bool, error) {
	_, err := s.Users.FindByEmail(ctx, email)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, domain.ErrUserNotFound):
		return false, nil
	}
	return false, err
}

// issue always stores an OTP record. deliverCode false stores a decoy hash.
func (s *Service) issue(ctx context.Context, p domain.Purpose, email string, m Meta, deliverCode, notifyExisting bool) (Challenge, error) {
	code := s.Secrets.OTPCode()
	hash := s.Secrets.DecoyHash()
	if deliverCode {
		hash = s.Secrets.OTPHash(p, email, code)
	}
	ra, err := s.OTP.Issue(ctx, p, email, hash, s.cfg.OTPTTL, s.cfg.ResendAfter)
	if err != nil {
		return Challenge{}, err
	}
	if ra > 0 {
		return Challenge{}, domain.ErrRateLimited(ceilSeconds(ra))
	}
	if err := s.countSend(ctx, email, m); err != nil {
		return Challenge{}, err
	}
	switch {
	case deliverCode:
		s.Mailer.SendOTP(email, m.Language, p, code, s.cfg.OTPTTL)
	case notifyExisting:
		s.Mailer.SendAlreadyRegistered(email, m.Language)
	}
	return Challenge{ExpiresIn: int(s.cfg.OTPTTL.Seconds()), ResendAfter: int(s.cfg.ResendAfter.Seconds())}, nil
}

// ---- OTP verify ----

func (s *Service) VerifyRegistration(ctx context.Context, rawEmail, code string, m Meta) (string, error) {
	return s.verify(ctx, domain.PurposeRegister, rawEmail, code, m)
}

func (s *Service) VerifyPasswordReset(ctx context.Context, rawEmail, code string, m Meta) (string, error) {
	return s.verify(ctx, domain.PurposeReset, rawEmail, code, m)
}

func (s *Service) verify(ctx context.Context, p domain.Purpose, rawEmail, code string, m Meta) (string, error) {
	email, ok := domain.NormalizeEmail(rawEmail)
	if !ok {
		return "", emailError()
	}
	if !domain.ValidOTPFormat(code) {
		return "", domain.ErrValidation(map[string]string{"otp": "invalid"})
	}
	// Tight budget per (email, IP) so one IP cannot block the owner, plus a higher per-email ceiling.
	// The 5-attempt cap on the code itself is the real brute-force defence.
	if err := s.limit(ctx, "verify_ip", m.IP, s.cfg.Limits.VerifyIP); err != nil {
		return "", err
	}
	if err := s.limit(ctx, "verify_email_ip", email+"|"+m.IP, s.cfg.Limits.VerifyEmailIP); err != nil {
		return "", err
	}
	if err := s.limit(ctx, "verify_email", email, s.cfg.Limits.VerifyEmail); err != nil {
		return "", err
	}
	res, err := s.OTP.Verify(ctx, p, email, s.Secrets.OTPHash(p, email, code), s.cfg.MaxAttempts)
	if err != nil {
		return "", err
	}
	switch res.Status {
	case port.VerifyExpired:
		return "", domain.ErrOTPExpired
	case port.VerifyLocked:
		return "", domain.ErrOTPLocked
	case port.VerifyInvalid:
		return "", domain.ErrOTPInvalid(res.AttemptsLeft)
	}
	token := s.Secrets.OpaqueToken()
	if err := s.Tokens.Put(ctx, p, s.Secrets.TokenHash(token), email, s.cfg.VerificationTTL); err != nil {
		return "", err
	}
	return token, nil
}

// ---- Register complete, login ----

type CompleteInput struct {
	RegistrationToken string
	DisplayName       string
	Password          string
	Language          string
}

func (s *Service) CompleteRegistration(ctx context.Context, in CompleteInput, m Meta) (Session, error) {
	if err := s.limit(ctx, "token_ip", m.IP, s.cfg.Limits.TokenIP); err != nil {
		return Session{}, err
	}
	// Validate everything before the token is consumed, so a typo does not burn it.
	name, ok := domain.ValidDisplayName(in.DisplayName)
	if !ok {
		return Session{}, domain.ErrValidation(map[string]string{"displayName": "invalid"})
	}
	lang, ok := domain.ParseLanguage(in.Language)
	if !ok {
		return Session{}, domain.ErrValidation(map[string]string{"language": "invalid"})
	}
	if err := domain.ValidatePassword(in.Password); err != nil {
		return Session{}, err
	}
	// Hash first: a busy hasher (503) must not burn the single-use token.
	hash, err := s.Hasher.Hash(ctx, in.Password)
	if err != nil {
		return Session{}, hasherError(err)
	}
	email, err := s.Tokens.Consume(ctx, domain.PurposeRegister, s.Secrets.TokenHash(in.RegistrationToken))
	if err != nil {
		return Session{}, err
	}
	now := s.Clock.Now()
	user, err := s.Users.Create(ctx, port.NewUser{Email: email, DisplayName: name, PasswordHash: hash, Language: lang}, now)
	if errors.Is(err, domain.ErrEmailTaken) {
		return Session{}, domain.ErrConflict
	}
	if err != nil {
		return Session{}, err
	}
	return s.newSession(ctx, user)
}

func (s *Service) Login(ctx context.Context, rawEmail, password string, m Meta) (Session, error) {
	email, ok := domain.NormalizeEmail(rawEmail)
	if !ok {
		return Session{}, emailError()
	}
	if len(password) > domain.MaxPasswordBytes {
		return Session{}, domain.ErrInvalidCredentials
	}
	// Tight budget per (email, IP) so an attacker only burns their own, plus a higher per-email ceiling.
	if err := s.limit(ctx, "login_ip", m.IP, s.cfg.Limits.LoginIP); err != nil {
		return Session{}, err
	}
	if err := s.limit(ctx, "login_email_ip", email+"|"+m.IP, s.cfg.Limits.LoginEmailIP); err != nil {
		return Session{}, err
	}
	if err := s.limit(ctx, "login_email", email, s.cfg.Limits.LoginEmail); err != nil {
		return Session{}, err
	}
	user, err := s.Users.FindByEmail(ctx, email)
	if errors.Is(err, domain.ErrUserNotFound) {
		if err := s.Hasher.DummyCompare(ctx, password); err != nil {
			return Session{}, hasherError(err)
		}
		return Session{}, domain.ErrInvalidCredentials
	}
	if err != nil {
		return Session{}, err
	}
	ok, err = s.Hasher.Compare(ctx, password, user.PasswordHash)
	if err != nil {
		return Session{}, hasherError(err)
	}
	if !ok {
		return Session{}, domain.ErrInvalidCredentials
	}
	return s.newSession(ctx, user)
}

func (s *Service) newSession(ctx context.Context, user domain.User) (Session, error) {
	now := s.Clock.Now()
	refresh := s.Secrets.OpaqueToken()
	sid, err := s.Sessions.Create(ctx, user.ID, s.Secrets.TokenHash(refresh), now.Add(s.cfg.RefreshTTL), now)
	if err != nil {
		return Session{}, err
	}
	access, ttl, err := s.Issuer.Issue(user.ID, sid, now)
	if err != nil {
		return Session{}, err
	}
	return Session{AccessToken: access, RefreshToken: refresh, ExpiresIn: int(ttl.Seconds()), User: user}, nil
}

// ---- Access token (used by the auth middleware of every protected route) ----

// Authenticate validates an Authorization header value and returns the user id.
// Missing or malformed gives token_invalid, an expired token gives token_expired (401),
// a revoked session gives token_invalid, a database failure gives unavailable (never skipped).
func (s *Service) Authenticate(ctx context.Context, authorization string) (string, error) {
	const prefix = "Bearer "
	if len(authorization) <= len(prefix) || !strings.EqualFold(authorization[:len(prefix)], prefix) {
		return "", domain.ErrTokenInvalid
	}
	claims, err := s.Issuer.Verify(strings.TrimSpace(authorization[len(prefix):]), s.Clock.Now())
	switch {
	case errors.Is(err, port.ErrAccessExpired):
		return "", domain.ErrAccessExpired
	case err != nil:
		return "", domain.ErrTokenInvalid
	}
	active, err := s.Sessions.IsActive(ctx, claims.SessionID, claims.UserID)
	if err != nil {
		return "", err
	}
	if !active {
		return "", domain.ErrTokenInvalid
	}
	return claims.UserID, nil
}

// ---- Password reset ----

func (s *Service) ResetPassword(ctx context.Context, resetToken, newPassword string, m Meta) error {
	if err := s.limit(ctx, "token_ip", m.IP, s.cfg.Limits.TokenIP); err != nil {
		return err
	}
	if err := domain.ValidatePassword(newPassword); err != nil {
		return err
	}
	// Hash first: a busy hasher (503) must not burn the single-use token.
	hash, err := s.Hasher.Hash(ctx, newPassword)
	if err != nil {
		return hasherError(err)
	}
	email, err := s.Tokens.Consume(ctx, domain.PurposeReset, s.Secrets.TokenHash(resetToken))
	if err != nil {
		return err
	}
	err = s.Users.ResetPassword(ctx, email, hash, s.Clock.Now())
	if errors.Is(err, domain.ErrUserNotFound) {
		return domain.ErrVerificationExpired
	}
	return err
}

// ---- Refresh, logout ----

func (s *Service) Refresh(ctx context.Context, refreshToken string, m Meta) (Session, error) {
	if err := s.limit(ctx, "token_ip", m.IP, s.cfg.Limits.TokenIP); err != nil {
		return Session{}, err
	}
	now := s.Clock.Now()
	next := s.Secrets.OpaqueToken()
	res, err := s.Sessions.Rotate(ctx, s.Secrets.TokenHash(refreshToken), s.Secrets.TokenHash(next), now.Add(s.cfg.RefreshTTL), now)
	if err != nil {
		return Session{}, err
	}
	switch res.Outcome {
	case port.Expired:
		return Session{}, domain.ErrRefreshExpired
	case port.Reuse, port.Invalid:
		return Session{}, domain.ErrTokenInvalid
	}
	user, err := s.Users.FindByID(ctx, res.UserID)
	if err != nil {
		return Session{}, err
	}
	access, ttl, err := s.Issuer.Issue(user.ID, res.SessionID, now)
	if err != nil {
		return Session{}, err
	}
	return Session{AccessToken: access, RefreshToken: next, ExpiresIn: int(ttl.Seconds()), User: user}, nil
}

// Logout revokes the session family of the token. Unknown tokens succeed too, so it is no oracle.
func (s *Service) Logout(ctx context.Context, refreshToken string, m Meta) error {
	if err := s.limit(ctx, "token_ip", m.IP, s.cfg.Limits.TokenIP); err != nil {
		return err
	}
	return s.Sessions.RevokeByTokenHash(ctx, s.Secrets.TokenHash(refreshToken), s.Clock.Now())
}

// hasherError turns a busy hasher into 503 unavailable. A check is never skipped.
func hasherError(err error) error {
	if errors.Is(err, port.ErrBusy) {
		return domain.Unavailable(err)
	}
	return err
}
