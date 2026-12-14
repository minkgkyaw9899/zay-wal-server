//go:build integration

package postgres

import (
	"context"
	"crypto/rand"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
	pg "github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

func setup(t *testing.T) (*Users, *Sessions, string) {
	t.Helper()
	db, err := pg.Open(context.Background(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	u := NewUsers(db)
	email := "it-" + time.Now().Format("150405.000000") + "@example.com"
	user, err := u.Create(context.Background(), port.NewUser{Email: email, DisplayName: "It", PasswordHash: "x", Language: domain.LangEn}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return u, NewSessions(db), user.ID
}

// hash returns 32 random bytes so repeated runs never collide on the unique token hash.
func hash(string) []byte { b := make([]byte, 32); _, _ = rand.Read(b); return b }

func TestIntegration_EmailUniqueAndCaseRule(t *testing.T) {
	u, _, _ := setup(t)
	ctx := context.Background()
	_, err := u.Create(ctx, port.NewUser{Email: "dup@example.com", DisplayName: "A", PasswordHash: "x", Language: domain.LangEn}, time.Now())
	if err != nil && err != domain.ErrEmailTaken {
		t.Fatal(err)
	}
	if _, err := u.Create(ctx, port.NewUser{Email: "dup@example.com", DisplayName: "A", PasswordHash: "x", Language: domain.LangEn}, time.Now()); err != domain.ErrEmailTaken {
		t.Fatalf("want ErrEmailTaken, got %v", err)
	}
	// The lowercase CHECK is a safety net for bugs. The app normalizes first, so it is not exercised
	// here (a violation would make Postgres log the row, which is exactly what we avoid).
}

// Ten goroutines refresh with the same token: exactly one rotates, every other call is rejected
// (Reuse for the first loser that revokes the family, Invalid for later ones, both are 401), family dies.
func TestIntegration_RefreshRotationRaceAndReuse(t *testing.T) {
	_, s, uid := setup(t)
	ctx, now := context.Background(), time.Now().UTC()
	t0 := hash("tok-0")
	sid, err := s.Create(ctx, uid, t0, now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	var rotated, reuse, invalid int64
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			nh := hash("new")
			r, err := s.Rotate(ctx, t0, nh, now.Add(time.Hour), now)
			if err != nil {
				t.Error(err)
				return
			}
			switch r.Outcome {
			case port.Rotated:
				atomic.AddInt64(&rotated, 1)
			case port.Reuse:
				atomic.AddInt64(&reuse, 1)
			case port.Invalid:
				atomic.AddInt64(&invalid, 1)
			}
			if r.Outcome == port.Rotated && (r.SessionID != sid || r.UserID != uid) {
				t.Errorf("wrong ids %+v", r)
			}
		}(i)
	}
	wg.Wait()
	if rotated != 1 || reuse < 1 || reuse+invalid != 9 {
		t.Fatalf("rotated=%d reuse=%d invalid=%d, want 1 winner, at least 1 reuse, 9 rejected in total", rotated, reuse, invalid)
	}
	// The family is revoked, so even a fresh token of it is dead.
	var revoked string
	if err := s.db.Get(&revoked, `SELECT revoke_reason FROM sessions WHERE id = $1::uuid`, sid); err != nil || revoked != "reuse_detected" {
		t.Fatalf("session state %q %v", revoked, err)
	}
}

func TestIntegration_ExpiredAndUnknownAndLogoutAndReset(t *testing.T) {
	u, s, uid := setup(t)
	ctx, now := context.Background(), time.Now().UTC()
	tk := hash("exp")
	if _, err := s.Create(ctx, uid, tk, now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Rotate(ctx, tk, hash("n1"), now.Add(time.Hour), now.Add(2*time.Minute)); r.Outcome != port.Expired {
		t.Fatalf("want Expired, got %v", r.Outcome)
	}
	if r, _ := s.Rotate(ctx, hash("unknown-token"), hash("n2"), now.Add(time.Hour), now); r.Outcome != port.Invalid {
		t.Fatalf("want Invalid, got %v", r.Outcome)
	}
	// Logout revokes, then rotate is invalid.
	lt := hash("lo")
	s.Create(ctx, uid, lt, now.Add(time.Hour), now)
	if err := s.RevokeByTokenHash(ctx, lt, now); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Rotate(ctx, lt, hash("n3"), now.Add(time.Hour), now); r.Outcome != port.Invalid {
		t.Fatalf("after logout want Invalid, got %v", r.Outcome)
	}
	if err := s.RevokeByTokenHash(ctx, hash("never"), now); err != nil {
		t.Fatalf("unknown token logout must not error: %v", err)
	}
	// Reset revokes every active session of the user in one transaction.
	rt := hash("rs")
	s.Create(ctx, uid, rt, now.Add(time.Hour), now)
	user, _ := u.FindByID(ctx, uid)
	if err := u.ResetPassword(ctx, user.Email, "newhash", now); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Rotate(ctx, rt, hash("n4"), now.Add(time.Hour), now); r.Outcome != port.Invalid {
		t.Fatalf("after reset want Invalid, got %v", r.Outcome)
	}
	if err := u.ResetPassword(ctx, "ghost-user@example.com", "h", now); err != domain.ErrUserNotFound {
		t.Fatalf("want ErrUserNotFound, got %v", err)
	}
}

// M4 on the real schema: IsActive is true for the owner of a live session only.
func TestIntegration_SessionIsActive(t *testing.T) {
	u, s, uid := setup(t)
	ctx, now := context.Background(), time.Now().UTC()
	h := hash("active")
	sid, err := s.Create(ctx, uid, h, now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	other, err := u.Create(ctx, port.NewUser{Email: "other-" + time.Now().Format("150405.000000") + "@example.com", DisplayName: "O", PasswordHash: "x", Language: domain.LangEn}, now)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.IsActive(ctx, sid, uid); err != nil || !ok {
		t.Fatalf("live session: %v %v", ok, err)
	}
	if ok, err := s.IsActive(ctx, sid, other.ID); err != nil || ok {
		t.Fatalf("another user's id must not match: %v %v", ok, err)
	}
	if err := s.RevokeByTokenHash(ctx, h, now); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.IsActive(ctx, sid, uid); err != nil || ok {
		t.Fatalf("revoked session: %v %v", ok, err)
	}
}
