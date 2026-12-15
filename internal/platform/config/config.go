// Package config reads and validates configuration from environment variables.
// It fails fast with every problem listed. It never prints secret values.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type RateRule struct {
	Max    int
	Window time.Duration
}

type Config struct {
	Env  string // local | staging | production
	HTTP struct {
		Addr           string
		TLSCertFile    string
		TLSKeyFile     string
		TrustedProxies []*net.IPNet
	}
	DatabaseURL        string
	MigrateDatabaseURL string
	Valkey             struct {
		Addr, Username, Password, CAFile string
		TLS                              bool
	}
	SMTP struct {
		Host, Username, Password, From, TLSMode string
		Port                                    int
		Allowlist                               []string // empty means no restriction
	}
	Spaces struct {
		MaxPerUser      int
		DefaultTimezone string
		Limits          struct{ SpaceCreate, InviteCreate, JoinUser, JoinIP, ManageUser, ManageSpace RateRule }
	}
	Requests struct {
		Limits struct{ User, Space RateRule }
		// SweepEvery is how often the expiry sweep runs. Expiry is also applied lazily on every read and vote.
		SweepEvery time.Duration
	}
	Ledger struct {
		Limits struct{ WriteUser, WriteSpace RateRule }
	}
	Auth struct {
		JWTSecret, HMACSecret  string
		OTPTTL, OTPResendAfter time.Duration
		AccessTTL, RefreshTTL  time.Duration
		VerificationTTL        time.Duration
		Argon2Concurrency      int
		Limits                 struct {
			SendEmail, SendEmailIP, SendIP, VerifyEmail, VerifyEmailIP, VerifyIP, LoginEmail, LoginEmailIP, LoginIP, TokenIP RateRule
		}
	}
}

type loader struct {
	get  func(string) string
	errs []error
}

func (l *loader) bad(format string, a ...any) { l.errs = append(l.errs, fmt.Errorf(format, a...)) }

func (l *loader) str(key, def string) string {
	if v := strings.TrimSpace(l.get(key)); v != "" {
		return v
	}
	return def
}

func (l *loader) required(key string) string {
	v := strings.TrimSpace(l.get(key))
	if v == "" {
		l.bad("%s is required", key)
	}
	return v
}

func (l *loader) dur(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(l.get(key))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		l.bad("%s must be a positive duration like 120s", key)
		return def
	}
	return d
}

func (l *loader) integer(key string, def int) int {
	v := strings.TrimSpace(l.get(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		l.bad("%s must be a positive integer", key)
		return def
	}
	return n
}

func (l *loader) boolean(key string) bool {
	v := strings.ToLower(strings.TrimSpace(l.get(key)))
	switch v {
	case "", "false", "0":
		return false
	case "true", "1":
		return true
	}
	l.bad("%s must be true or false", key)
	return false
}

func (l *loader) secret(key string) string {
	v := l.required(key)
	if v == "" {
		return ""
	}
	if len(v) < 32 {
		l.bad("%s must be at least 32 characters", key)
	}
	low := strings.ToLower(v)
	for _, p := range placeholders {
		if strings.Contains(low, p) {
			l.bad("%s still has a placeholder value", key)
			break
		}
	}
	return v
}

var placeholders = []string{"changeme", "change-me", "replace-me", "your-secret", "placeholder", "example"}

func (l *loader) rule(prefix string, max int, window time.Duration) RateRule {
	return RateRule{Max: l.integer(prefix+"_MAX", max), Window: l.dur(prefix+"_WINDOW", window)}
}

// Load reads the environment through get (use os.Getenv in main).
func Load(get func(string) string) (Config, error) {
	l := &loader{get: get}
	var c Config

	c.Env = l.str("APP_ENV", "local")
	if c.Env != "local" && c.Env != "staging" && c.Env != "production" {
		l.bad("APP_ENV must be local, staging or production")
	}
	secure := c.Env != "local"

	c.HTTP.Addr = l.str("HTTP_ADDR", ":8443")
	c.HTTP.TLSCertFile = l.str("HTTP_TLS_CERT_FILE", "")
	c.HTTP.TLSKeyFile = l.str("HTTP_TLS_KEY_FILE", "")
	if (c.HTTP.TLSCertFile == "") != (c.HTTP.TLSKeyFile == "") {
		l.bad("HTTP_TLS_CERT_FILE and HTTP_TLS_KEY_FILE must be set together")
	}
	if secure && c.HTTP.TLSCertFile == "" && l.str("TRUSTED_PROXY_CIDRS", "") == "" {
		l.bad("HTTP TLS cert and key are required outside local, or set TRUSTED_PROXY_CIDRS when a trusted proxy terminates TLS")
	}
	for _, cidr := range strings.Split(l.str("TRUSTED_PROXY_CIDRS", ""), ",") {
		cidr = strings.TrimSpace(cidr)
		if cidr == "" {
			continue
		}
		_, n, err := net.ParseCIDR(cidr)
		if err != nil {
			l.bad("TRUSTED_PROXY_CIDRS contains an invalid CIDR")
			continue
		}
		c.HTTP.TrustedProxies = append(c.HTTP.TrustedProxies, n)
	}

	c.DatabaseURL = l.required("DATABASE_URL")
	c.MigrateDatabaseURL = l.str("MIGRATE_DATABASE_URL", "")
	for name, u := range map[string]string{"DATABASE_URL": c.DatabaseURL, "MIGRATE_DATABASE_URL": c.MigrateDatabaseURL} {
		if u == "" {
			continue
		}
		parsed, err := url.Parse(u)
		if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
			l.bad("%s must be a postgres:// URL", name)
			continue
		}
		mode := parsed.Query().Get("sslmode")
		if secure && mode != "verify-full" {
			l.bad("%s needs sslmode=verify-full outside local", name)
		}
	}

	c.Valkey.Addr = l.required("VALKEY_ADDR")
	c.Valkey.Username = l.str("VALKEY_USERNAME", "")
	c.Valkey.Password = l.str("VALKEY_PASSWORD", "")
	c.Valkey.TLS = l.boolean("VALKEY_TLS")
	c.Valkey.CAFile = l.str("VALKEY_CA_FILE", "")
	if secure && !c.Valkey.TLS {
		l.bad("VALKEY_TLS must be true outside local")
	}
	if secure && c.Valkey.Password == "" {
		l.bad("VALKEY_PASSWORD is required outside local")
	}

	c.SMTP.Host = l.required("SMTP_HOST")
	c.SMTP.Port = l.integer("SMTP_PORT", 1025)
	c.SMTP.Username = l.str("SMTP_USERNAME", "")
	c.SMTP.Password = l.str("SMTP_PASSWORD", "")
	c.SMTP.From = l.required("SMTP_FROM")
	c.SMTP.TLSMode = l.str("SMTP_TLS_MODE", "none")
	switch c.SMTP.TLSMode {
	case "none", "starttls", "tls":
	default:
		l.bad("SMTP_TLS_MODE must be none, starttls or tls")
	}
	if secure && c.SMTP.TLSMode == "none" {
		l.bad("SMTP_TLS_MODE must not be none outside local")
	}
	if c.SMTP.Username != "" && c.SMTP.Password == "" {
		l.bad("SMTP_PASSWORD is required when SMTP_USERNAME is set")
	}
	if c.SMTP.Username != "" && c.SMTP.TLSMode == "none" {
		l.bad("SMTP credentials must not be sent without TLS")
	}
	for _, a := range strings.Split(l.str("SMTP_RECIPIENT_ALLOWLIST", ""), ",") {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			c.SMTP.Allowlist = append(c.SMTP.Allowlist, a)
		}
	}

	c.Auth.JWTSecret = l.secret("AUTH_JWT_SECRET")
	c.Auth.HMACSecret = l.secret("AUTH_HMAC_SECRET")
	c.Auth.OTPTTL = l.dur("AUTH_OTP_TTL", 120*time.Second)
	c.Auth.OTPResendAfter = l.dur("AUTH_OTP_RESEND_AFTER", 60*time.Second)
	c.Auth.AccessTTL = l.dur("AUTH_ACCESS_TTL", 15*time.Minute)
	c.Auth.RefreshTTL = l.dur("AUTH_REFRESH_TTL", 720*time.Hour)
	c.Auth.VerificationTTL = l.dur("AUTH_VERIFICATION_TOKEN_TTL", 10*time.Minute)
	c.Auth.Argon2Concurrency = l.integer("AUTH_ARGON2_CONCURRENCY", 4)
	if c.Auth.Argon2Concurrency > 8 {
		l.bad("AUTH_ARGON2_CONCURRENCY must be at most 8 (each hash uses 64 MiB, the dev container has 1 GiB)")
	}
	if c.Auth.JWTSecret != "" && c.Auth.JWTSecret == c.Auth.HMACSecret {
		l.bad("AUTH_JWT_SECRET and AUTH_HMAC_SECRET must be different")
	}
	lim := &c.Auth.Limits
	// Per email and IP is the tight budget (an attacker only burns their own). Per email alone is a
	// high ceiling that still bounds email bombing from many addresses.
	lim.SendEmailIP = l.rule("AUTH_RL_SEND_EMAIL_IP", 5, time.Hour)
	lim.SendEmail = l.rule("AUTH_RL_SEND_EMAIL", 30, time.Hour)
	lim.SendIP = l.rule("AUTH_RL_SEND_IP", 20, time.Hour)
	lim.VerifyEmailIP = l.rule("AUTH_RL_VERIFY_EMAIL_IP", 8, 10*time.Minute)
	lim.VerifyEmail = l.rule("AUTH_RL_VERIFY_EMAIL", 40, 10*time.Minute)
	lim.VerifyIP = l.rule("AUTH_RL_VERIFY_IP", 40, 10*time.Minute)
	lim.LoginEmailIP = l.rule("AUTH_RL_LOGIN_EMAIL_IP", 10, 15*time.Minute)
	lim.LoginEmail = l.rule("AUTH_RL_LOGIN_EMAIL", 50, 15*time.Minute)
	lim.LoginIP = l.rule("AUTH_RL_LOGIN_IP", 60, 15*time.Minute)
	lim.TokenIP = l.rule("AUTH_RL_TOKEN_IP", 60, 10*time.Minute)

	sp := &c.Spaces
	sp.MaxPerUser = l.integer("SPACES_MAX_PER_USER", 50)
	if sp.MaxPerUser < 1 || sp.MaxPerUser > 1000 {
		l.bad("SPACES_MAX_PER_USER must be between 1 and 1000")
	}
	sp.DefaultTimezone = l.str("SPACES_DEFAULT_TIMEZONE", "Asia/Yangon")
	if _, err := time.LoadLocation(sp.DefaultTimezone); err != nil || sp.DefaultTimezone == "Local" {
		l.bad("SPACES_DEFAULT_TIMEZONE must be an IANA time zone name")
	}
	sp.Limits.SpaceCreate = l.rule("SPACES_RL_CREATE", 20, time.Hour)
	sp.Limits.InviteCreate = l.rule("SPACES_RL_INVITE", 30, time.Hour)
	sp.Limits.JoinUser = l.rule("SPACES_RL_JOIN_USER", 20, 10*time.Minute)
	sp.Limits.JoinIP = l.rule("SPACES_RL_JOIN_IP", 60, 10*time.Minute)
	// Space management writes (rename, role, leave): per user, and per Space for all members together.
	sp.Limits.ManageUser = l.rule("SPACES_RL_MANAGE_USER", 60, time.Minute)
	sp.Limits.ManageSpace = l.rule("SPACES_RL_MANAGE_SPACE", 120, time.Minute)
	// Requests (create, vote, cancel): the same two level pattern.
	c.Requests.Limits.User = l.rule("REQUESTS_RL_USER", 60, time.Minute)
	c.Requests.Limits.Space = l.rule("REQUESTS_RL_SPACE", 120, time.Minute)
	c.Requests.SweepEvery = l.dur("REQUESTS_SWEEP_EVERY", time.Minute)
	if c.Requests.SweepEvery < time.Second {
		l.bad("REQUESTS_SWEEP_EVERY must be at least 1s")
	}

	// Ledger write budgets: per user, and per Space for all members together (security review M1).
	c.Ledger.Limits.WriteUser = l.rule("LEDGER_RL_WRITE_USER", 120, time.Minute)
	c.Ledger.Limits.WriteSpace = l.rule("LEDGER_RL_WRITE_SPACE", 300, time.Minute)

	if len(l.errs) > 0 {
		return Config{}, fmt.Errorf("invalid configuration: %w", errors.Join(l.errs...))
	}
	return c, nil
}
