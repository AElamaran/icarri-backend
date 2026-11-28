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

	"github.com/redis/go-redis/v9"

	"github.com/icarri/icarri-backend/contracts"
	"github.com/icarri/icarri-backend/internal/platform/authn"
	"github.com/icarri/icarri-backend/internal/platform/config"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/idempotency"
	"github.com/icarri/icarri-backend/internal/platform/logx"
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

	e := newServer(deps{
		log:      log,
		pool:     pool,
		redis:    rdb,
		tokens:   authn.NewTokens(cfg.Auth.Issuer, cfg.Auth.SigningKey, cfg.Auth.AccessTTL, cfg.Auth.StaffAccessTTL),
		contract: contract,
		idem:     idempotency.NewPGStore(pool),
	})

	srv := httpx.Server(cfg.HTTPAddr, e)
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
