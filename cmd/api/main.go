// Command api wires the server. No business logic lives here.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // embedded zone database: no tzdata package needed in Alpine images

	"github.com/labstack/echo/v5"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/adapter/crypto"
	authhttp "github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/adapter/http"
	authmail "github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/adapter/mail"
	authpg "github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/adapter/postgres"
	authvk "github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/adapter/valkey"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/usecase"
	ledgerhttp "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/adapter/http"
	ledgerids "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/adapter/ids"
	ledgerpg "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/adapter/postgres"
	ledgeruc "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/usecase"
	requestshttp "github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/adapter/http"
	requestspg "github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/adapter/postgres"
	requestsguard "github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/adapter/spacesguard"
	requestsuc "github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/usecase"
	spacescrypto "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/crypto"
	spaceshttp "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/http"
	spacesfacts "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/ledgerfacts"
	spacespg "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/adapter/postgres"
	spacesuc "github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/usecase"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/clock"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/config"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/logger"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/mailer"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/notify"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/valkey"
)

const bodyLimit = 1 << 20 // 1 MiB

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	log := logger.New(os.Stdout, cfg.Env)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := postgres.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	vkc, err := valkey.Open(ctx, valkey.Options{Addr: cfg.Valkey.Addr, Username: cfg.Valkey.Username,
		Password: cfg.Valkey.Password, CAFile: cfg.Valkey.CAFile, TLS: cfg.Valkey.TLS})
	if err != nil {
		return err
	}
	defer vkc.Close()

	queue := mailer.NewQueue(mailer.NewSMTP(mailer.SMTPConfig{
		Host: cfg.SMTP.Host, Port: cfg.SMTP.Port, Username: cfg.SMTP.Username, Password: cfg.SMTP.Password,
		From: cfg.SMTP.From, TLSMode: cfg.SMTP.TLSMode,
	}), log, cfg.SMTP.Allowlist, 2, 256)

	store := authvk.New(vkc, cfg.Auth.HMACSecret)
	l := cfg.Auth.Limits
	rule := func(r config.RateRule) usecase.Rule { return usecase.Rule{Max: r.Max, Window: r.Window} }
	svc := usecase.New(usecase.Deps{
		Users: authpg.NewUsers(db), Sessions: authpg.NewSessions(db),
		OTP: store, Tokens: store, Limiter: store,
		Issuer:  crypto.NewJWT(cfg.Auth.JWTSecret, cfg.Auth.AccessTTL),
		Hasher:  crypto.NewArgon2id(cfg.Auth.Argon2Concurrency),
		Secrets: crypto.NewSecrets(cfg.Auth.HMACSecret),
		Mailer:  authmail.New(queue),
		Clock:   clock.System{},
	}, usecase.Config{
		OTPTTL: cfg.Auth.OTPTTL, ResendAfter: cfg.Auth.OTPResendAfter, MaxAttempts: 5,
		RefreshTTL: cfg.Auth.RefreshTTL, VerificationTTL: cfg.Auth.VerificationTTL,
		Limits: usecase.Limits{
			SendEmail: rule(l.SendEmail), SendEmailIP: rule(l.SendEmailIP), SendIP: rule(l.SendIP),
			VerifyEmail: rule(l.VerifyEmail), VerifyEmailIP: rule(l.VerifyEmailIP), VerifyIP: rule(l.VerifyIP),
			LoginEmail: rule(l.LoginEmail), LoginEmailIP: rule(l.LoginEmailIP), LoginIP: rule(l.LoginIP), TokenIP: rule(l.TokenIP),
		},
	})

	e := echo.NewWithConfig(echo.Config{Router: httpx.NewRouter()})
	e.Logger = log
	if len(cfg.HTTP.TrustedProxies) > 0 {
		// Echo trusts loopback, link-local and private ranges by default. Trust only what is configured.
		opts := []echo.TrustOption{echo.TrustLoopback(false), echo.TrustLinkLocal(false), echo.TrustPrivateNet(false)}
		for _, n := range cfg.HTTP.TrustedProxies {
			opts = append(opts, echo.TrustIPRange(n))
		}
		e.IPExtractor = echo.ExtractIPFromXFFHeader(opts...)
	} else {
		e.IPExtractor = echo.ExtractIPDirect()
	}
	e.Pre(httpx.Envelope(log, bodyLimit, cfg.HTTP.TLSCertFile != ""))

	e.GET("/healthz", func(c *echo.Context) error { return httpx.OK(c, http.StatusOK, map[string]string{"status": "ok"}) })
	e.GET("/readyz", func(c *echo.Context) error {
		pctx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
		defer cancel()
		if err := db.PingContext(pctx); err != nil {
			return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable, "The service is temporarily unavailable.")
		}
		if err := vkc.Do(pctx, vkc.B().Ping().Build()).Error(); err != nil {
			return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable, "The service is temporarily unavailable.")
		}
		return httpx.OK(c, http.StatusOK, map[string]string{"status": "ready"})
	})
	authH := authhttp.New(svc)
	authH.Register(e)
	sl := cfg.Spaces.Limits
	srule := func(r config.RateRule) spacesuc.Rule { return spacesuc.Rule{Max: r.Max, Window: r.Window} }
	var notifier notify.Notifier = notify.Noop{} // hooks only: push and email come in a later phase
	ledgerStore := ledgerpg.New(db)
	spaceSvc := spacesuc.New(spacesuc.Deps{
		Store: spacespg.New(db), Limiter: store, Secrets: spacescrypto.New(), Clock: clock.System{},
		Ledger: spacesfacts.New(ledgerStore), Notifier: notifier,
	}, spacesuc.Config{
		MaxPerUser: cfg.Spaces.MaxPerUser, DefaultTimezone: cfg.Spaces.DefaultTimezone,
		Limits: spacesuc.Limits{SpaceCreate: srule(sl.SpaceCreate), InviteCreate: srule(sl.InviteCreate),
			JoinUser: srule(sl.JoinUser), JoinIP: srule(sl.JoinIP),
			ManageUser: srule(sl.ManageUser), ManageSpace: srule(sl.ManageSpace)},
	})
	spaceshttp.New(spaceSvc).Register(e, authH.RequireAuth())
	requestsSvc := requestsuc.New(requestsuc.Deps{
		Store: requestspg.New(db, requestsguard.New(clock.System{}).ReasonsOn), Clock: clock.System{}, Limiter: store, Notifier: notifier,
	}, requestsuc.Config{User: requestsuc.Rule(cfg.Requests.Limits.User), Space: requestsuc.Rule(cfg.Requests.Limits.Space)})
	requestshttp.New(requestsSvc).Register(e, authH.RequireAuth())
	go sweepExpired(ctx, requestsSvc, cfg.Requests.SweepEvery, log) // ends with ctx on shutdown
	ledgerSvc := ledgeruc.New(ledgeruc.Deps{Store: ledgerpg.New(db), Clock: clock.System{}, IDs: ledgerids.Gen{}, Limiter: store},
		ledgeruc.Config{WriteUser: ledgeruc.Rule(cfg.Ledger.Limits.WriteUser), WriteSpace: ledgeruc.Rule(cfg.Ledger.Limits.WriteSpace)})
	ledgerhttp.New(ledgerSvc).Register(e, authH.RequireAuth())
	registerTestHooks(e) // no-op unless built with -tags panichook (dev only)

	sc := echo.StartConfig{
		Address: cfg.HTTP.Addr, HideBanner: true, HidePort: true, GracefulTimeout: 15 * time.Second,
		BeforeServeFunc: func(s *http.Server) error {
			s.ReadHeaderTimeout = 5 * time.Second
			s.ReadTimeout = 15 * time.Second
			s.WriteTimeout = 30 * time.Second
			s.IdleTimeout = 60 * time.Second
			s.MaxHeaderBytes = 16 << 10
			return nil
		},
	}
	log.Info("listening", "addr", cfg.HTTP.Addr, "env", cfg.Env, "tls", cfg.HTTP.TLSCertFile != "")
	if cfg.HTTP.TLSCertFile != "" {
		cert, rerr := os.ReadFile(cfg.HTTP.TLSCertFile)
		key, kerr := os.ReadFile(cfg.HTTP.TLSKeyFile)
		if rerr != nil || kerr != nil {
			return errors.New("cannot read the TLS certificate or key file")
		}
		err = sc.StartTLS(ctx, e, cert, key)
	} else {
		err = sc.Start(ctx, e)
	}
	// Drain queued mail before exit.
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if qerr := queue.Shutdown(sctx); qerr != nil {
		log.Warn("mail queue shutdown", "error", qerr.Error())
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
