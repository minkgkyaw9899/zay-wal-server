package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type countingExpirer struct {
	calls atomic.Int32
	fail  bool
}

func (c *countingExpirer) Expire(context.Context) (int, error) {
	c.calls.Add(1)
	if c.fail {
		return 0, errors.New("db down")
	}
	return 1, nil
}

func TestSweepRunsOnATimerSurvivesErrorsAndStopsWithTheContext(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := &countingExpirer{fail: true}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sweepExpired(ctx, e, 10*time.Millisecond, log); close(done) }()
	deadline := time.After(2 * time.Second)
	for e.calls.Load() < 3 {
		select {
		case <-deadline:
			t.Fatal("the sweep did not keep running after errors")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the sweep did not stop with its context")
	}
}

type panickingExpirer struct{ calls atomic.Int32 }

func (p *panickingExpirer) Expire(context.Context) (int, error) {
	p.calls.Add(1)
	panic("boom with a secret value: demo@example.com")
}

// L4: a panic inside one tick must not kill the process, the sweep keeps ticking, and the log holds no panic value.
func TestL4_SweepSurvivesAPanicAndLogsNoValue(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	e := &panickingExpirer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sweepExpired(ctx, e, 10*time.Millisecond, log); close(done) }()
	deadline := time.After(2 * time.Second)
	for e.calls.Load() < 3 {
		select {
		case <-deadline:
			t.Fatal("the sweep did not keep ticking after a panic")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	<-done
	out := buf.String()
	if !strings.Contains(out, "request expiry sweep panicked") || strings.Contains(out, "demo@example.com") || strings.Contains(out, "boom") {
		t.Fatalf("log must carry fixed text only: %q", out)
	}
}
