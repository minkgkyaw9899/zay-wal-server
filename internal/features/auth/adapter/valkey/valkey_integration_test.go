//go:build integration

package valkey

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
	pv "github.com/minkgkyaw9899/zay-wal-server/internal/platform/valkey"
)

func store(t *testing.T) *Store {
	t.Helper()
	c, err := pv.Open(context.Background(), pv.Options{Addr: os.Getenv("VALKEY_ADDR"), Password: os.Getenv("VALKEY_PASSWORD")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return New(c, strings.Repeat("i", 32))
}

func uniq(t *testing.T) string {
	return strings.ReplaceAll(t.Name(), "/", "_") + time.Now().Format("150405.000000") + "@example.com"
}

// 50 goroutines guess wrong at once: exactly 5 attempts may be counted, never more.
func TestIntegration_OTPAttemptsAreAtomic(t *testing.T) {
	s, ctx, email := store(t), context.Background(), uniq(t)
	if ra, err := s.Issue(ctx, domain.PurposeRegister, email, "right", 30*time.Second, time.Second); err != nil || ra != 0 {
		t.Fatalf("issue: %v %v", ra, err)
	}
	var invalid, locked int64
	left := make(chan int, 50)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.Verify(ctx, domain.PurposeRegister, email, "wrong", 5)
			if err != nil {
				t.Error(err)
				return
			}
			switch r.Status {
			case port.VerifyInvalid:
				atomic.AddInt64(&invalid, 1)
				left <- r.AttemptsLeft
			case port.VerifyLocked:
				atomic.AddInt64(&locked, 1)
			}
		}()
	}
	wg.Wait()
	close(left)
	if invalid != 4 || locked != 46 {
		t.Fatalf("invalid=%d locked=%d, want 4 and 46", invalid, locked)
	}
	seen := map[int]bool{}
	for l := range left {
		if seen[l] {
			t.Fatalf("attemptsLeft %d returned twice: counter is not atomic", l)
		}
		seen[l] = true
	}
	// Correct code is refused once locked.
	if r, _ := s.Verify(ctx, domain.PurposeRegister, email, "right", 5); r.Status != port.VerifyLocked {
		t.Fatalf("locked OTP accepted the right code: %+v", r)
	}
}

func TestIntegration_OTPSingleUseAndRealTTL(t *testing.T) {
	s, ctx, email := store(t), context.Background(), uniq(t)
	s.Issue(ctx, domain.PurposeReset, email, "h1", 1500*time.Millisecond, 100*time.Millisecond)
	if r, _ := s.Verify(ctx, domain.PurposeReset, email, "h1", 5); r.Status != port.VerifyOK {
		t.Fatalf("first verify: %+v", r)
	}
	if r, _ := s.Verify(ctx, domain.PurposeReset, email, "h1", 5); r.Status != port.VerifyExpired {
		t.Fatalf("second verify must find nothing: %+v", r)
	}
	time.Sleep(150 * time.Millisecond)
	s.Issue(ctx, domain.PurposeReset, email, "h2", 500*time.Millisecond, 100*time.Millisecond)
	time.Sleep(700 * time.Millisecond)
	if r, _ := s.Verify(ctx, domain.PurposeReset, email, "h2", 5); r.Status != port.VerifyExpired {
		t.Fatalf("code outlived its TTL: %+v", r)
	}
}

func TestIntegration_ResendCooldownIsAtomic(t *testing.T) {
	s, ctx, email := store(t), context.Background(), uniq(t)
	var stored int64
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ra, err := s.Issue(ctx, domain.PurposeRegister, email, "h", time.Minute, 2*time.Second)
			if err != nil {
				t.Error(err)
			} else if ra == 0 {
				atomic.AddInt64(&stored, 1)
			}
		}()
	}
	wg.Wait()
	if stored != 1 {
		t.Fatalf("%d concurrent issues were accepted, want exactly 1", stored)
	}
}

func TestIntegration_TokenConsumeIsSingleUse(t *testing.T) {
	s, ctx := store(t), context.Background()
	h := []byte(uniq(t))
	if err := s.Put(ctx, domain.PurposeRegister, h, "demo@example.com", time.Minute); err != nil {
		t.Fatal(err)
	}
	var ok int64
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e, err := s.Consume(ctx, domain.PurposeRegister, h); err == nil && e == "demo@example.com" {
				atomic.AddInt64(&ok, 1)
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("token consumed %d times", ok)
	}
	if _, err := s.Consume(ctx, domain.PurposeReset, h); err == nil {
		t.Fatal("a register token must not work as a reset token")
	}
}

func TestIntegration_RateLimitWindow(t *testing.T) {
	s, ctx, subj := store(t), context.Background(), uniq(t)
	var limited int64
	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ra, err := s.Hit(ctx, "it", subj, 10, 2*time.Second); err != nil {
				t.Error(err)
			} else if ra > 0 {
				atomic.AddInt64(&limited, 1)
			}
		}()
	}
	wg.Wait()
	if limited != 15 {
		t.Fatalf("limited=%d, want 15 of 25 with max 10", limited)
	}
	time.Sleep(2100 * time.Millisecond)
	if ra, _ := s.Hit(ctx, "it", subj, 10, 2*time.Second); ra != 0 {
		t.Fatal("window did not reset")
	}
}

// Peek is read-only: it never creates or advances a counter, and refuses exactly when Hit would.
func TestIntegration_PeekIsReadOnly(t *testing.T) {
	s, ctx, subj := store(t), context.Background(), uniq(t)
	for i := 0; i < 5; i++ {
		if d, err := s.Peek(ctx, "peek", subj, 2, time.Minute); err != nil || d != 0 {
			t.Fatalf("peek on an empty counter: %v %v", d, err)
		}
	}
	for i := 0; i < 2; i++ {
		if d, _ := s.Hit(ctx, "peek", subj, 2, time.Minute); d != 0 {
			t.Fatalf("hit %d refused", i+1)
		}
	}
	d, err := s.Peek(ctx, "peek", subj, 2, time.Minute)
	if err != nil || d <= 0 || d > time.Minute {
		t.Fatalf("peek at the limit: %v %v", d, err)
	}
	if d, _ := s.Hit(ctx, "peek", subj, 2, time.Minute); d <= 0 {
		t.Fatal("hit after peek was not refused")
	}
}
