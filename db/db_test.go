// Package db_test builds both PostgreSQL databases from the migration files
// and proves the rules the design relies on: no double booking, balanced
// ledger, no overdraft, audit trail, privilege boundaries, and a dev seed
// that passes every integrity check.
//
// It needs a disposable PostgreSQL 16 server with PostGIS, such as the
// Docker Compose service or the CI service container:
//
//	TEST_DATABASE_ADMIN_URL=postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable \
//	    go test ./db/... -count=1 -v
//
// Without TEST_DATABASE_ADMIN_URL the tests are skipped.
package db_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/icarri/icarri-backend/db/dbtool"
)

var databases = []string{dbtool.Core, dbtool.Payments}

func TestMigrationsAndRules(t *testing.T) {
	admin := adminURL(t)
	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()

			conn, log := freshDatabase(ctx, t, admin, "msr_"+database+"_test")
			if err := dbtool.Migrate(ctx, conn, database); err != nil {
				t.Fatal(err)
			}
			tests, err := dbtool.List(database + "/tests")
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range tests {
				if _, err := dbtool.Exec(ctx, conn, f); err != nil {
					t.Fatalf("%s: %v", path.Base(f), err)
				}
				for _, m := range log.take() {
					t.Log(m)
				}
			}
			assertIntegrity(ctx, t, conn, database)
		})
	}
}

func TestDevSeed(t *testing.T) {
	admin := adminURL(t)
	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()

			conn, _ := freshDatabase(ctx, t, admin, "msr_"+database+"_seed")
			if err := dbtool.Migrate(ctx, conn, database); err != nil {
				t.Fatal(err)
			}
			if err := dbtool.Seed(ctx, conn, database); err != nil {
				t.Fatalf("dev seed: %v", err)
			}
			assertIntegrity(ctx, t, conn, database)
		})
	}
}

func adminURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("TEST_DATABASE_ADMIN_URL")
	if u == "" {
		t.Skip("TEST_DATABASE_ADMIN_URL is not set; see db/README.md")
	}
	return u
}

// noticeLog collects NOTICE messages ("PASS …") raised by the SQL tests.
type noticeLog struct {
	mu   sync.Mutex
	msgs []string
}

func (l *noticeLog) add(_ *pgconn.PgConn, n *pgconn.Notice) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, n.Message)
}

func (l *noticeLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	msgs := l.msgs
	l.msgs = nil
	return msgs
}

// freshDatabase creates an empty database with a random name, connects to it,
// and drops it when the test ends.
func freshDatabase(ctx context.Context, t *testing.T, admin, prefix string) (*pgx.Conn, *noticeLog) {
	t.Helper()
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	name := prefix + "_" + hex.EncodeToString(suffix)
	if err := dbtool.Create(ctx, admin, name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		if err := dbtool.Drop(context.Background(), admin, name); err != nil {
			t.Logf("drop %s: %v", name, err)
		}
	})
	log := &noticeLog{}
	conn, err := dbtool.Connect(ctx, admin, name, log.add)
	if err != nil {
		t.Fatalf("connect to %s: %v", name, err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn, log
}

// assertIntegrity runs the nightly checks. Each check returns only the rows
// that break a rule, so any row is a failure.
func assertIntegrity(ctx context.Context, t *testing.T, conn *pgx.Conn, database string) {
	t.Helper()
	if _, err := conn.Exec(ctx, "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	results, err := dbtool.Exec(ctx, conn, database+"/checks/integrity.sql")
	if err != nil {
		t.Fatalf("integrity checks: %v", err)
	}
	for _, r := range results {
		for _, row := range r.Rows {
			cols := make([]string, len(row))
			for i, v := range row {
				cols[i] = string(v)
			}
			t.Errorf("integrity violation: %s", strings.Join(cols, " | "))
		}
	}
}
