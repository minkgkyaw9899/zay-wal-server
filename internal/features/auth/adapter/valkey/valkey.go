// Package valkey implements the OTP, verification token and rate limit ports.
// Every multi-step operation is a single Lua script, so it is atomic.
// Keys never contain raw emails or IPs: they use an HMAC of the value.
// Any Valkey error becomes domain.Unavailable, so a check is never skipped.
package valkey

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	vk "github.com/valkey-io/valkey-go"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/adapter/crypto"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
)

// issue: KEYS[1]=otp, KEYS[2]=cooldown. ARGV: hash, ttl_ms, cooldown_ms.
// Returns remaining cooldown ms (> 0, nothing stored) or 0 (stored).
var issueScript = vk.NewLuaScript(`
local pttl = redis.call('PTTL', KEYS[2])
if pttl > 0 then return pttl end
redis.call('DEL', KEYS[1])
redis.call('HSET', KEYS[1], 'h', ARGV[1], 'a', 0)
redis.call('PEXPIRE', KEYS[1], ARGV[2])
redis.call('SET', KEYS[2], '1', 'PX', ARGV[3])
return 0`)

// verify: KEYS[1]=otp. ARGV: hash, max_attempts.
// Returns {status, attemptsLeft}: 0 expired, 1 ok, 2 locked, 3 invalid.
var verifyScript = vk.NewLuaScript(`
local d = redis.call('HMGET', KEYS[1], 'h', 'a')
if not d[1] then return {0, 0} end
local max = tonumber(ARGV[2])
local a = tonumber(d[2])
if a >= max then return {2, 0} end
if d[1] == ARGV[1] then
  redis.call('DEL', KEYS[1])
  return {1, 0}
end
a = redis.call('HINCRBY', KEYS[1], 'a', 1)
if a >= max then return {2, 0} end
return {3, max - a}`)

// hit: KEYS[1]=counter. ARGV: limit, window_ms. Returns retry ms (> 0 limited) or 0.
var hitScript = vk.NewLuaScript(`
local c = redis.call('INCR', KEYS[1])
if c == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[2]) end
local pttl = redis.call('PTTL', KEYS[1])
if pttl < 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
  pttl = tonumber(ARGV[2])
end
if c > tonumber(ARGV[1]) then return pttl end
return 0`)

// Store implements port.OTPStore, port.VerificationTokenStore and port.RateLimiter.
type Store struct {
	c   vk.Client
	key []byte
}

func New(c vk.Client, hmacSecret string) *Store { return &Store{c: c, key: []byte(hmacSecret)} }

var (
	_ port.OTPStore               = (*Store)(nil)
	_ port.VerificationTokenStore = (*Store)(nil)
	_ port.RateLimiter            = (*Store)(nil)
)

func down(err error) error { return domain.Unavailable(fmt.Errorf("valkey: %w", err)) }

func ms(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }

func (s *Store) otpKey(p domain.Purpose, email string) string {
	return "otp:" + string(p) + ":" + crypto.KeyHMAC(s.key, "otp", string(p), email)
}

func (s *Store) cooldownKey(p domain.Purpose, email string) string {
	return "otpcd:" + string(p) + ":" + crypto.KeyHMAC(s.key, "otpcd", string(p), email)
}

func (s *Store) Issue(ctx context.Context, p domain.Purpose, email, hash string, ttl, resendAfter time.Duration) (time.Duration, error) {
	n, err := issueScript.Exec(ctx, s.c, []string{s.otpKey(p, email), s.cooldownKey(p, email)},
		[]string{hash, ms(ttl), ms(resendAfter)}).AsInt64()
	if err != nil {
		return 0, down(err)
	}
	return time.Duration(n) * time.Millisecond, nil
}

func (s *Store) Verify(ctx context.Context, p domain.Purpose, email, hash string, maxAttempts int) (port.VerifyResult, error) {
	r, err := verifyScript.Exec(ctx, s.c, []string{s.otpKey(p, email)}, []string{hash, strconv.Itoa(maxAttempts)}).AsIntSlice()
	if err != nil {
		return port.VerifyResult{}, down(err)
	}
	if len(r) != 2 {
		return port.VerifyResult{}, down(errors.New("unexpected script reply"))
	}
	switch r[0] {
	case 0:
		return port.VerifyResult{Status: port.VerifyExpired}, nil
	case 1:
		return port.VerifyResult{Status: port.VerifyOK}, nil
	case 2:
		return port.VerifyResult{Status: port.VerifyLocked}, nil
	case 3:
		return port.VerifyResult{Status: port.VerifyInvalid, AttemptsLeft: int(r[1])}, nil
	}
	return port.VerifyResult{}, down(errors.New("unexpected script status"))
}

func (s *Store) tokenKey(p domain.Purpose, h []byte) string {
	return "vt:" + string(p) + ":" + hex.EncodeToString(h)
}

func (s *Store) Put(ctx context.Context, p domain.Purpose, tokenHash []byte, email string, ttl time.Duration) error {
	cmd := s.c.B().Set().Key(s.tokenKey(p, tokenHash)).Value(email).Px(ttl).Build()
	if err := s.c.Do(ctx, cmd).Error(); err != nil {
		return down(err)
	}
	return nil
}

func (s *Store) Consume(ctx context.Context, p domain.Purpose, tokenHash []byte) (string, error) {
	v, err := s.c.Do(ctx, s.c.B().Getdel().Key(s.tokenKey(p, tokenHash)).Build()).ToString()
	if vk.IsValkeyNil(err) {
		return "", domain.ErrVerificationExpired
	}
	if err != nil {
		return "", down(err)
	}
	return v, nil
}

// peekScript: KEYS[1]=counter. ARGV: limit, window_ms. Returns the wait in ms when the counter already
// reached the limit (the next hit would be refused), else 0. It never writes.
// It is a script on purpose: valkey-go retries plain read-only commands until the context deadline, so a
// GET would hang for the whole request timeout when Valkey is down. Scripts fail fast (503 unavailable).
var peekScript = vk.NewLuaScript(`
local c = tonumber(redis.call('GET', KEYS[1]) or '0')
if c < tonumber(ARGV[1]) then return 0 end
local pttl = redis.call('PTTL', KEYS[1])
if pttl < 0 then return tonumber(ARGV[2]) end
return pttl`)

// Peek is read-only: it returns the wait when the next Hit would be refused.
func (s *Store) Peek(ctx context.Context, scope, subject string, max int, window time.Duration) (time.Duration, error) {
	key := "rl:" + scope + ":" + crypto.KeyHMAC(s.key, "rl", scope, subject)
	n, err := peekScript.Exec(ctx, s.c, []string{key}, []string{strconv.Itoa(max), ms(window)}).AsInt64()
	if err != nil {
		return 0, down(err)
	}
	return time.Duration(n) * time.Millisecond, nil
}

func (s *Store) Hit(ctx context.Context, scope, subject string, max int, window time.Duration) (time.Duration, error) {
	key := "rl:" + scope + ":" + crypto.KeyHMAC(s.key, "rl", scope, subject)
	n, err := hitScript.Exec(ctx, s.c, []string{key}, []string{strconv.Itoa(max), ms(window)}).AsInt64()
	if err != nil {
		return 0, down(err)
	}
	return time.Duration(n) * time.Millisecond, nil
}
