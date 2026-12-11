// Package crypto implements the hashing, token and randomness ports.
package crypto

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2id hashes passwords in PHC string format.
type Argon2id struct {
	memoryKiB uint32
	time      uint32
	threads   uint8
	dummy     string
}

// NewArgon2id uses m=64 MiB, t=3, p=2. Tune to the deployment host.
func NewArgon2id() *Argon2id { return newArgon2id(64*1024, 3, 2) }

func newArgon2id(mem, t uint32, p uint8) *Argon2id {
	a := &Argon2id{memoryKiB: mem, time: t, threads: p}
	d, err := a.Hash("dummy-password-for-timing")
	if err != nil {
		panic("argon2: " + err.Error())
	}
	a.dummy = d
	return a
}

func (a *Argon2id) Hash(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, a.time, a.memoryKiB, a.threads, 32)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, a.memoryKiB, a.time, a.threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func (a *Argon2id) Compare(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var v int
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[2], "v=%d", &v); err != nil || v != argon2.Version {
		return false
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	// Refuse hashes that would let a stored value choose absurd work.
	if m > 1<<20 || t > 10 || p > 16 || m == 0 || t == 0 || p == 0 {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func (a *Argon2id) DummyCompare(password string) { a.Compare(password, a.dummy) }
