// Package crypto implements the hashing, token and randomness ports.
package crypto

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"time"

	"golang.org/x/crypto/argon2"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
)

// ErrBusy is returned when no hashing slot frees up in time.
var ErrBusy = port.ErrBusy

const acquireTimeout = 2 * time.Second

// Absolute ceilings for the parameters read from a stored hash. They do not follow the tuning above, so
// lowering the parameters later never locks out existing users, and a tampered row still cannot ask
// for gigabytes of memory.
const (
	maxMemoryKiB = 256 * 1024
	maxTime      = 10
	maxThreads   = 8
)

// Argon2id hashes passwords in PHC string format.
type Argon2id struct {
	memoryKiB uint32
	time      uint32
	threads   uint8
	dummy     string
	sem       chan struct{} // bounds concurrent argon2id runs (each uses memoryKiB of RAM)
}

// NewArgon2id uses m=64 MiB, t=3, p=2 and at most `concurrency` hashes at once.
// Memory use is bounded by concurrency x 64 MiB. Tune to the deployment host.
func NewArgon2id(concurrency int) *Argon2id { return newArgon2id(64*1024, 3, 2, concurrency) }

func newArgon2id(mem, t uint32, p uint8, concurrency int) *Argon2id {
	if concurrency < 1 {
		concurrency = 1
	}
	a := &Argon2id{memoryKiB: mem, time: t, threads: p, sem: make(chan struct{}, concurrency)}
	d, err := a.Hash(context.Background(), "dummy-password-for-timing")
	if err != nil {
		panic("argon2: " + err.Error())
	}
	a.dummy = d
	return a
}

// acquire takes a slot or fails with ErrBusy after a short wait.
func (a *Argon2id) acquire(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, acquireTimeout)
	defer cancel()
	select {
	case a.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ErrBusy
	}
}

func (a *Argon2id) release() { <-a.sem }

func (a *Argon2id) Hash(ctx context.Context, password string) (string, error) {
	if err := a.acquire(ctx); err != nil {
		return "", err
	}
	defer a.release()
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, a.time, a.memoryKiB, a.threads, 32)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, a.memoryKiB, a.time, a.threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// Compare checks a password. Malformed hashes and hashes asking for more work than the absolute ceilings are refused before any hashing, so a tampered row cannot choose the cost.
func (a *Argon2id) Compare(ctx context.Context, password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, nil
	}
	var v int
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[2], "v=%d", &v); err != nil || v != argon2.Version {
		return false, nil
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false, nil
	}
	if m == 0 || t == 0 || p == 0 || m > maxMemoryKiB || t > maxTime || p > maxThreads {
		return false, nil
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false, nil
	}
	if err := a.acquire(ctx); err != nil {
		return false, err
	}
	defer a.release()
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

func (a *Argon2id) DummyCompare(ctx context.Context, password string) error {
	_, err := a.Compare(ctx, password, a.dummy)
	return err
}
