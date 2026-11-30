// Command core-api runs the Icarri Core API: every Core API module behind one HTTP server.
//
// Local run (after `docker compose up -d` and creating the databases, see db/README.md):
//
//	go run ./cmd/core-api
//
// Settings come from environment variables; in local development a .env file (copied from
// .env.example) fills in the rest.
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

	"github.com/redis/go-redis/v9"

	"github.com/icarri/icarri-backend/contracts"
	"github.com/icarri/icarri-backend/internal/activity"
	"github.com/icarri/icarri-backend/internal/chat"
	"github.com/icarri/icarri-backend/internal/dispatch"
	"github.com/icarri/icarri-backend/internal/fleet"
	"github.com/icarri/icarri-backend/internal/identity"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/authn"
	"github.com/icarri/icarri-backend/internal/platform/config"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/idempotency"
	"github.com/icarri/icarri-backend/internal/platform/jobs"
	"github.com/icarri/icarri-backend/internal/platform/logx"
	"github.com/icarri/icarri-backend/internal/platform/objectstore"
	"github.com/icarri/icarri-backend/internal/platform/outbox"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/ratelimit"
	"github.com/icarri/icarri-backend/internal/platform/uploads"
	"github.com/icarri/icarri-backend/internal/profile"
	"github.com/icarri/icarri-backend/internal/reviews"
	"github.com/icarri/icarri-backend/internal/trips"
	"github.com/icarri/icarri-backend/internal/wallet"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "core-api:", err)
		os.Exit(1)
	}
}

func run() error {
	if env := os.Getenv("APP_ENV"); env == "" || env == config.EnvLocal {
		if err := config.LoadDotEnv(".env"); err != nil {
			return err
		}
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	log := logx.New(cfg.LogLevel, cfg.LogFormat, os.Stdout)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.Auth.OTPMode == config.OTPBypass {
		log.Warn("OTP bypass is on: any phone signs in with the bypass code (ADR 0005)", "env", cfg.Env)
	}

	pool, err := db.Open(ctx, cfg.CoreDatabaseURL, "core-api")
	if err != nil {
		return fmt.Errorf("%w (is the database running? docker compose up -d)", err)
	}
	defer pool.Close()

	redisOpts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return fmt.Errorf("REDIS_URL: %w", err)
	}
	rdb := redis.NewClient(redisOpts)
	defer rdb.Close()

	contract, err := httpx.LoadContract(contracts.OpenAPI)
	if err != nil {
		return err
	}

	cipher, err := pii.New(cfg.Crypto.FieldKeys, cfg.Crypto.ActiveFieldKey, cfg.Crypto.BlindIndexKey)
	if err != nil {
		return err
	}
	tokens := authn.NewTokens(cfg.Auth.Issuer, cfg.Auth.SigningKey, cfg.Auth.AccessTTL, cfg.Auth.StaffAccessTTL)

	// Modules. Identity builds the profile in its sign-in response, and profile reads accounts
	// from identity, so they are linked after both exist.
	// Staff actions are written to platform.audit_log in the same transaction.
	auditLog := audit.New(pool)
	identityMod := identity.New(identity.Deps{
		Config: identity.Config{
			OTPMode: cfg.Auth.OTPMode, BypassCode: cfg.Auth.OTPBypassCode,
			AppSessionTTL: cfg.Auth.SessionTTL, AppRefreshTTL: cfg.Auth.RefreshTTL,
			StaffSessionTTL: cfg.Auth.StaffRefreshTTL, StaffRefreshTTL: cfg.Auth.StaffRefreshTTL,
		},
		Pool: pool, PII: cipher, Tokens: tokens, Limits: ratelimit.NewRedis(rdb), Log: log, Audit: auditLog,
	})
	objects, err := objectstore.New(objectstore.Config(cfg.ObjectStore))
	if err != nil {
		return err
	}
	files := uploads.New(objects, uploads.NewRedisTickets(rdb), ratelimit.NewRedis(rdb))

	// Money lives in the Payments service; the Core API asks it over connect-go (ADR 0002). It is
	// not a readiness check: if Payments is down, only the money endpoints answer 503.
	paymentsClient := wallet.NewPaymentsClient(&http.Client{Timeout: 10 * time.Second}, cfg.Payments.URL, cfg.Payments.Token)

	fleetMod := fleet.New(pool, files, auditLog)
	profileMod := profile.New(pool, profile.Deps{
		Accounts: identityMod, Vehicles: fleetMod, Cipher: cipher, Uploads: files,
		Staff: identityMod, Fleet: fleetMod, Downloads: objects, Audit: auditLog,
	})
	identityMod.UseMe(profileMod.Me)
	fleetMod.UseNames(profileMod)
	walletMod := wallet.New(paymentsClient, profileMod)
	identityMod.UseAudit(profileMod, walletMod) // the audit view shows both databases' logs, with names
	tripsMod := trips.New(pool, trips.Deps{Vehicles: fleetMod, People: profileMod, Phones: identityMod, Payments: paymentsClient, Audit: auditLog})
	dispatchMod := dispatch.New(pool, dispatch.Deps{Vehicles: fleetMod, Trips: tripsMod, People: profileMod})
	profileMod.UseShifts(dispatchMod) // suspending a driver takes them offline
	// An account isn't deleted while a booking, trip, ride request, shift or debt is open.
	identityMod.UseDeletionBlockers(tripsMod, dispatchMod, walletMod)
	// Reviews reads bookings from trips, and trips shows ratings from reviews, so they are linked
	// after both exist.
	reviewsMod := reviews.New(pool, tripsMod, profileMod)
	tripsMod.UseRatings(reviewsMod)
	// Trips opens and closes each booking's chat, and chat names its bookings from trips.
	chatMod := chat.New(pool, tripsMod, log)
	tripsMod.UseChats(chatMod)
	activityMod := activity.New(pool, activity.Deps{Profiles: profileMod, Trips: tripsMod, Dispatch: dispatchMod, Payments: paymentsClient, Log: log})

	// Background jobs (ADR 0008): every instance may run them; an advisory lock lets one at a time
	// run each job. The relay feeds outbox events to Recent Activity.
	idem := idempotency.NewPGStore(pool)
	events := outbox.NewPGStore(pool)
	relay := outbox.NewRelay(db.Pool{Pool: pool}, events, log, activityMod.Projector())
	runner := jobs.New(log, jobs.PGLocks{Pool: pool})
	// Anonymising a deleted account removes their personal data from every module that holds it.
	identityMod.UseAnonymisers(profileMod, tripsMod, dispatchMod, chatMod, reviewsMod, activityMod)
	runner.Add(coreJobs(relay, identityMod, dispatchMod, chatMod, func(ctx context.Context) error {
		now := time.Now()
		if _, err := events.Purge(ctx, now, 1000); err != nil {
			return err
		}
		_, err := idem.Purge(ctx, now, 1000)
		return err
	})...)

	e := newServer(deps{
		log:            log,
		pool:           pool,
		redis:          rdb,
		tokens:         tokens,
		contract:       contract,
		objects:        objects,
		idem:           idem,
		profileGuard:   profileMod.RequireComplete(),
		approvedDriver: profileMod.RequireApprovedDriver(),
		can:            identityMod.RequirePermission,
		active:         identityMod.RequireActive(),
	}, identityMod, profileMod, fleetMod, walletMod, tripsMod, dispatchMod, reviewsMod, activityMod, chatMod)

	srv := httpx.Server(cfg.HTTPAddr, e)
	if cfg.JobsEnabled {
		jobsCtx, stopJobs := context.WithCancel(ctx)
		wait := runner.Start(jobsCtx)
		defer func() { // on any return: stop the jobs and let runs in flight finish before the pool closes
			stopJobs()
			wait()
		}()
		log.Info("background jobs started", "jobs", runner.Names())
	}
	errc := make(chan error, 1)
	go func() {
		log.Info("core-api listening", "addr", cfg.HTTPAddr, "env", cfg.Env)
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	log.Info("shutting down", "timeout", cfg.ShutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
