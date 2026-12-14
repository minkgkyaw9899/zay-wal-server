package main

import (
	"context"
	"log/slog"
	"time"
)

// expirer closes requests past their time. The use case applies it lazily on every read and vote too, so the sweep
// only makes sure requests nobody reads still end, and that their "decided" notification goes out.
type expirer interface {
	Expire(ctx context.Context) (int, error)
}

// sweepExpired runs until ctx ends. Two API instances may both run it: the store uses FOR UPDATE SKIP LOCKED, so a
// request is never processed twice. It needs no Valkey lock and logs only a count.
func sweepExpired(ctx context.Context, e expirer, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sweepOnce(ctx, e, log)
		}
	}
}

// sweepOnce is one tick. A panic inside it is recovered and logged as fixed text only (the panic value could hold
// personal data), so one bad tick can never kill the process.
func sweepOnce(ctx context.Context, e expirer, log *slog.Logger) {
	defer func() {
		if recover() != nil {
			log.Error("request expiry sweep panicked")
		}
	}()
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	n, err := e.Expire(sctx)
	if err != nil {
		log.Warn("request expiry sweep failed")
		return
	}
	if n > 0 {
		log.Info("request expiry sweep", "closed", n)
	}
}
