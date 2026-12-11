package crypto

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
)

// Secrets implements port.Secrets with crypto/rand and HMAC-SHA256.
type Secrets struct{ hmacKey []byte }

func NewSecrets(hmacSecret string) *Secrets { return &Secrets{hmacKey: []byte(hmacSecret)} }

func mustRead(b []byte) {
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
}

// OTPCode returns a uniformly random six digit code.
func (s *Secrets) OTPCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return fmt.Sprintf("%06d", n.Int64())
}

// OTPHash is HMAC-SHA256 keyed with the server secret. Six digits are brute
// forceable offline from a plain hash, the key makes a Valkey leak useless.
func (s *Secrets) OTPHash(p domain.Purpose, email, code string) string {
	m := hmac.New(sha256.New, s.hmacKey)
	m.Write([]byte("otp\x00" + string(p) + "\x00" + email + "\x00" + code))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Secrets) DecoyHash() string {
	b := make([]byte, 32)
	mustRead(b)
	return hex.EncodeToString(b)
}

func (s *Secrets) OpaqueToken() string {
	b := make([]byte, 32)
	mustRead(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Secrets) TokenHash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// KeyHMAC derives a Valkey key part so keys never contain raw emails or IPs.
func KeyHMAC(key []byte, parts ...string) string {
	m := hmac.New(sha256.New, key)
	for _, p := range parts {
		m.Write([]byte(p))
		m.Write([]byte{0})
	}
	return hex.EncodeToString(m.Sum(nil))
}
