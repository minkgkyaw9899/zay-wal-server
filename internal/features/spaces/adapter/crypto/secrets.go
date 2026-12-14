// Package crypto creates and hashes invite tokens.
package crypto

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
)

type Secrets struct{}

func New() Secrets { return Secrets{} }

// InviteToken is 32 bytes from crypto/rand as base64url without padding (43 characters).
func (Secrets) InviteToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// TokenHash is SHA-256. The token has 256 bits of entropy, so a slow hash adds nothing.
func (Secrets) TokenHash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}
