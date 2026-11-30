// Command payments runs the Payments & Wallet service: wallets, the ledger, earnings and payouts,
// on its own database. Only the Core API calls it (connect-go, service credential); locally it
// also serves the fake card provider's checkout page.
//
// Local run (after `go run ./cmd/devdb reset`), next to the Core API:
//
//	go run ./cmd/payments            # http://localhost:8090/healthz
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

	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/payments"
	"github.com/icarri/icarri-backend/internal/platform/config"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/jobs"
	"github.com/icarri/icarri-backend/internal/platform/logx"
	"github.com/icarri/icarri-backend/internal/platform/pii"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "payments:", err)
		os.Exit(1)
	}
}

func run() error {
	if env := os.Getenv("APP_ENV"); env == "" || env == config.EnvLocal {
		if err := config.LoadDotEnv(".env"); err != nil {
			return err
		}
	}
	cfg, err := config.LoadPayments(os.Getenv)
	if err != nil {
		return err
	}
	log := logx.New(cfg.LogLevel, cfg.LogFormat, os.Stdout)
	slog.SetDefault(log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cfg.CardProvider == "fake" {
		log.Warn("card payments use the fake provider: no real money moves", "env", cfg.Env)
	}

	pool, err := db.Open(ctx, cfg.DatabaseURL, "payments")
	if err != nil {
		return fmt.Errorf("%w (is the database running? docker compose up -d)", err)
	}
	defer pool.Close()

	cipher, err := pii.New(cfg.Crypto.FieldKeys, cfg.Crypto.ActiveFieldKey, cfg.Crypto.BlindIndexKey)
	if err != nil {
		return err
	}
	mod := payments.New(pool, payments.Deps{
		Config: payments.DefaultConfig(), Cipher: cipher, ServiceToken: cfg.ServiceToken, PublicURL: cfg.PublicURL, Log: log,
	})

	e := newServer(log, []httpx.Check{{Name: "database", Fn: pool.Ping}}, mod.Handler())
	srv := httpx.Server(cfg.HTTPAddr, e)

	// Background jobs (ADR 0008): one instance at a time runs each, under an advisory lock.
	runner := jobs.New(log, jobs.PGLocks{Pool: pool})
	runner.Add(jobs.Job{Name: "payouts.weekly", Every: time.Hour, Run: mod.WeeklyPayouts})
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
		log.Info("payments listening", "addr", cfg.HTTPAddr, "env", cfg.Env)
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

// newServer puts the service behind the shared HTTP stack: request ids, access logs, recovery,
// /healthz and /readyz.
func newServer(log *slog.Logger, ready []httpx.Check, service http.Handler) *echo.Echo {
	e := httpx.New(httpx.Options{Logger: log, Ready: ready})
	e.Any("/*", echo.WrapHandler(service))
	return e
}
