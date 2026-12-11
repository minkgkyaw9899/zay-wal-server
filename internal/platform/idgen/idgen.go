// Package idgen creates request ids.
package idgen

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
)

var safe = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

// RequestID returns 32 random hex characters.
func RequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("idgen: crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// SafeClientID reports whether a client supplied X-Request-ID is safe to echo and log.
func SafeClientID(s string) bool { return safe.MatchString(s) }
