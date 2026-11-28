// Package db opens PostgreSQL pools and runs transactions that carry the request context into the
// database: every write transaction first sets app.actor_user_id, app.actor_kind,
// app.request_id, app.trace_id and app.change_reason, so the audit triggers stamp created_by /
// updated_by, the status histories and the change log (docs/database/README.md).
//
// Queries are written by hand with pgx and always use parameters ($1, $2, ...), never string
// building (ADR 0007).
package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Open connects a pool and checks the connection.
func Open(ctx context.Context, url, appName string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("db: invalid database URL: %w", err)
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = appName
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: cannot reach %s: %w", cfg.ConnConfig.Host, err)
	}
	return pool, nil
}

// Settings are the values written with set_config at the start of a transaction.
type Settings struct {
	ActorUserID  string
	ActorKind    string
	RequestID    string
	TraceID      string
	ChangeReason string
}

// SettingsFrom reads the transaction settings from the request context.
func SettingsFrom(ctx context.Context) Settings {
	s := Settings{
		ActorKind:    reqctx.ActorKind(ctx),
		RequestID:    reqctx.RequestID(ctx),
		TraceID:      reqctx.TraceID(ctx),
		ChangeReason: reqctx.Reason(ctx),
	}
	if p, ok := reqctx.PrincipalFrom(ctx); ok {
		s.ActorUserID = p.UserID.String()
	}
	return s
}

const setRequestContext = `SELECT set_config('app.actor_user_id', $1, true),
       set_config('app.actor_kind', $2, true),
       set_config('app.request_id', $3, true),
       set_config('app.trace_id', $4, true),
       set_config('app.change_reason', $5, true)`

// Querier is what repositories run SQL on: the pool, or the transaction in progress.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type txKey struct{}

// Q returns the transaction carried by ctx, or the pool. Repositories call it for every query,
// so they join a transaction started by any module's service.
func Q(ctx context.Context, pool *pgxpool.Pool) Querier {
	if tx, ok := ctx.Value(txKey{}).(pgx.Tx); ok {
		return tx
	}
	return pool
}

// Transactor runs functions in a transaction. Services depend on this interface, so their tests
// can run without a database.
type Transactor interface {
	InTx(ctx context.Context, fn func(ctx context.Context) error) error
}

// Pool wraps a pgx pool as a Transactor.
type Pool struct{ *pgxpool.Pool }

// InTx runs fn in a transaction with the request context set; repositories reach it through Q(ctx).
// Inside an existing transaction fn simply joins it, so services can call each other safely.
// fn's error rolls back; a panic rolls back and is re-raised.
func (p Pool) InTx(ctx context.Context, fn func(ctx context.Context) error) (err error) {
	if _, ok := ctx.Value(txKey{}).(pgx.Tx); ok {
		return fn(ctx)
	}
	tx, err := p.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			panic(r)
		}
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	s := SettingsFrom(ctx)
	if _, err = tx.Exec(ctx, setRequestContext, s.ActorUserID, s.ActorKind, s.RequestID, s.TraceID, s.ChangeReason); err != nil {
		return fmt.Errorf("db: set request context: %w", err)
	}
	if err = fn(context.WithValue(ctx, txKey{}, tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// NoTx is a Transactor for service tests: it just calls fn.
type NoTx struct{}

func (NoTx) InTx(ctx context.Context, fn func(ctx context.Context) error) error { return fn(ctx) }

// PostgreSQL error codes the modules turn into API errors.
const (
	CodeUniqueViolation    = "23505"
	CodeExclusionViolation = "23P01"
	CodeCheckViolation     = "23514"
	CodeForeignKey         = "23503"
)

// ConstraintError returns the violated constraint's name when err is one of the given codes.
func ConstraintError(err error, codes ...string) (constraint string, ok bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return "", false
	}
	for _, c := range codes {
		if pgErr.Code == c {
			return pgErr.ConstraintName, true
		}
	}
	return "", false
}
