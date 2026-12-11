package config

import (
	"strings"
	"testing"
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
