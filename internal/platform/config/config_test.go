package config

import (
	"strings"
	"testing"
	"time"
)

func env(over map[string]string) func(string) string {
	base := map[string]string{
		"APP_ENV":          "local",
		"DATABASE_URL":     "postgres://app:pw@db:5432/zaywal?sslmode=disable",
		"VALKEY_ADDR":      "valkey:6379",
		"SMTP_HOST":        "mailpit",
		"SMTP_FROM":        "ZayWal <no-reply@zaywal.local>",
		"AUTH_JWT_SECRET":  strings.Repeat("j", 40),
		"AUTH_HMAC_SECRET": strings.Repeat("h", 40),
	}
	for k, v := range over {
		base[k] = v
	}
	return func(k string) string { return base[k] }
}

func TestLocalDefaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Auth.OTPTTL.Seconds() != 120 || c.Auth.OTPResendAfter.Seconds() != 60 || c.Auth.AccessTTL.Minutes() != 15 {
		t.Fatalf("defaults wrong: %+v", c.Auth)
	}
}

func TestFailsFast(t *testing.T) {
	prod := map[string]string{
		"APP_ENV": "production", "HTTP_TLS_CERT_FILE": "/c", "HTTP_TLS_KEY_FILE": "/k",
		"DATABASE_URL": "postgres://a:b@db/zaywal?sslmode=verify-full", "VALKEY_TLS": "true", "VALKEY_PASSWORD": "pw",
		"SMTP_TLS_MODE": "tls",
	}
	if _, err := Load(env(prod)); err != nil {
		t.Fatalf("a correct production config was refused: %v", err)
	}
	cases := map[string]map[string]string{
		"missing database":       {"DATABASE_URL": ""},
		"short secret":           {"AUTH_JWT_SECRET": "short"},
		"placeholder secret":     {"AUTH_HMAC_SECRET": "changeme" + strings.Repeat("0", 40)},
		"bad ttl":                {"AUTH_OTP_TTL": "soon"},
		"smtp creds without tls": {"SMTP_USERNAME": "u", "SMTP_PASSWORD": "p", "SMTP_TLS_MODE": "none"},
		"bad env":                {"APP_ENV": "dev"},
	}
	for name, over := range cases {
		if _, err := Load(env(over)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, drop := range map[string]string{"sslmode": "DATABASE_URL", "valkey tls": "VALKEY_TLS", "smtp tls": "SMTP_TLS_MODE", "http tls": "HTTP_TLS_CERT_FILE"} {
		p := map[string]string{}
		for k, v := range prod {
			p[k] = v
		}
		switch drop {
		case "DATABASE_URL":
			p[drop] = "postgres://a:b@db/zaywal?sslmode=require" // encrypts but does not verify
		default:
			p[drop] = ""
		}
		if _, err := Load(env(p)); err == nil {
			t.Errorf("production without %s was accepted", name)
		}
	}
}

func TestErrorNeverContainsSecrets(t *testing.T) {
	_, err := Load(env(map[string]string{"AUTH_JWT_SECRET": "tooShortSecretValue", "DATABASE_URL": "mysql://u:hunter2@x/y"}))
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "tooShortSecretValue") {
		t.Fatalf("config error leaked a value: %v", err)
	}
}

func TestSecretsMustDiffer(t *testing.T) {
	same := strings.Repeat("s", 40)
	if _, err := Load(env(map[string]string{"AUTH_JWT_SECRET": same, "AUTH_HMAC_SECRET": same})); err == nil {
		t.Fatal("identical JWT and HMAC secrets were accepted")
	}
}

func TestPlaceholderAnywhereIsRejected(t *testing.T) {
	for _, v := range []string{strings.Repeat("x", 30) + "changeme", "ChangeMe" + strings.Repeat("0", 40), "replace-me-with-a-real-secret-value-0000", "your-secret-here-your-secret-here-0000"} {
		if _, err := Load(env(map[string]string{"AUTH_JWT_SECRET": v})); err == nil {
			t.Errorf("placeholder-looking secret accepted: %q", v)
		}
	}
}

func TestNewLimitDefaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	l := c.Auth.Limits
	if l.SendEmailIP.Max != 5 || l.SendEmail.Max != 30 || l.LoginEmailIP.Max != 10 || l.LoginEmail.Max != 50 {
		t.Fatalf("limits %+v", l)
	}
	if c.Auth.Argon2Concurrency < 1 {
		t.Fatalf("argon2 concurrency %d", c.Auth.Argon2Concurrency)
	}
}

func TestArgon2ConcurrencyHasAnUpperBound(t *testing.T) {
	if _, err := Load(env(map[string]string{"AUTH_ARGON2_CONCURRENCY": "1000"})); err == nil {
		t.Fatal("a value that would exceed the container memory was accepted")
	}
}

func TestSpacesDefaultsFromSpec(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Spaces
	if s.MaxPerUser != 50 || s.DefaultTimezone != "Asia/Yangon" {
		t.Fatalf("%+v", s)
	}
	l := s.Limits
	if l.SpaceCreate != (RateRule{20, time.Hour}) || l.InviteCreate != (RateRule{30, time.Hour}) ||
		l.JoinUser != (RateRule{20, 10 * time.Minute}) || l.JoinIP != (RateRule{60, 10 * time.Minute}) {
		t.Fatalf("limits %+v", l)
	}
}

func TestSpacesSettingsFailFast(t *testing.T) {
	for name, over := range map[string]map[string]string{
		"unknown timezone": {"SPACES_DEFAULT_TIMEZONE": "Mars/Olympus"},
		"Local timezone":   {"SPACES_DEFAULT_TIMEZONE": "Local"},
		"limit too high":   {"SPACES_MAX_PER_USER": "5000"},
		"not a number":     {"SPACES_RL_JOIN_USER_MAX": "many"},
	} {
		if _, err := Load(env(over)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRequestsDefaultsAndFailFast(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Requests
	if r.Limits.User != (RateRule{60, time.Minute}) || r.Limits.Space != (RateRule{120, time.Minute}) || r.SweepEvery != time.Minute {
		t.Fatalf("%+v", r)
	}
	if c.Spaces.Limits.ManageUser != (RateRule{60, time.Minute}) || c.Spaces.Limits.ManageSpace != (RateRule{120, time.Minute}) {
		t.Fatalf("%+v", c.Spaces.Limits)
	}
	for name, over := range map[string]map[string]string{
		"sweep too fast": {"REQUESTS_SWEEP_EVERY": "10ms"},
		"not a duration": {"REQUESTS_SWEEP_EVERY": "soon"},
		"not a number":   {"REQUESTS_RL_USER_MAX": "many"},
	} {
		if _, err := Load(env(over)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
