// Package dbtest gives repository integration tests a fresh, migrated database that they reach as
// the application role, so tests also prove the grants. It needs a disposable PostgreSQL 16 +
// PostGIS server (Docker Compose locally, a service container in CI):
//
//	TEST_DATABASE_ADMIN_URL=postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable
//
// Without that variable the tests are skipped. Only test files may import this package.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/db/dbtool"
)

// Core returns a pool on a fresh core database, acting as msr_core_app.
func Core(t *testing.T) *pgxpool.Pool { return fresh(t, dbtool.Core, "msr_core_app") }

// Payments returns a pool on a fresh payments database, acting as msr_payments_app.
func Payments(t *testing.T) *pgxpool.Pool { return fresh(t, dbtool.Payments, "msr_payments_app") }

func fresh(t *testing.T, database, role string) *pgxpool.Pool {
	t.Helper()
	admin := os.Getenv("TEST_DATABASE_ADMIN_URL")
	if admin == "" {
		t.Skip("TEST_DATABASE_ADMIN_URL is not set: needs PostgreSQL + PostGIS (docker compose up -d)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	name := "msr_" + database + "_it_" + hex.EncodeToString(suffix)
	if err := dbtool.Create(ctx, admin, name); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	t.Cleanup(func() {
		if err := dbtool.Drop(context.Background(), admin, name); err != nil {
			t.Logf("drop %s: %v", name, err)
		}
	})

	conn, err := dbtool.Connect(ctx, admin, name, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbtool.Migrate(ctx, conn, database); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)

	cfg, err := pgxpool.ParseConfig(admin)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
