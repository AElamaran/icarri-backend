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
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var databases = []string{"core", "payments"}

func TestMigrationsAndRules(t *testing.T) {
	admin := adminURL(t)
	for _, db := range databases {
		t.Run(db, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()

			conn, log := freshDatabase(ctx, t, admin, "msr_"+db+"_test")
			migrate(ctx, t, conn, db)
			for _, f := range sqlFiles(t, filepath.Join(db, "tests")) {
				if _, err := execFile(ctx, conn, f); err != nil {
					t.Fatalf("%s: %v", filepath.Base(f), err)
				}
				for _, m := range log.take() {
					t.Log(m)
				}
			}
			assertIntegrity(ctx, t, conn, db)
		})
	}
}

func TestDevSeed(t *testing.T) {
	admin := adminURL(t)
	for _, db := range databases {
		t.Run(db, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()

			conn, _ := freshDatabase(ctx, t, admin, "msr_"+db+"_seed")
			migrate(ctx, t, conn, db)
			if _, err := execFile(ctx, conn, filepath.Join(db, "seeds", "dev.sql")); err != nil {
				t.Fatalf("dev seed: %v", err)
			}
			assertIntegrity(ctx, t, conn, db)
		})
	}
}

func adminURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("TEST_DATABASE_ADMIN_URL")
	if u == "" {
		t.Skip("TEST_DATABASE_ADMIN_URL is not set; see backend/db/README.md")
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

	ac, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect as admin: %v", err)
	}
	defer ac.Close(ctx)
	if _, err := ac.Exec(ctx, "CREATE DATABASE "+name+" ENCODING 'UTF8' TEMPLATE template0"); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			t.Logf("drop %s: %v", name, err)
			return
		}
		defer c.Close(context.Background())
		if _, err := c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Logf("drop %s: %v", name, err)
		}
	})

	cfg, err := pgx.ParseConfig(admin)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database = name
	log := &noticeLog{}
	cfg.OnNotice = log.add
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect to %s: %v", name, err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn, log
}

// migrate applies <db>/migrations/*.sql in version order, one file at a time,
// as Atlas does.
func migrate(ctx context.Context, t *testing.T, conn *pgx.Conn, db string) {
	t.Helper()
	files := sqlFiles(t, filepath.Join(db, "migrations"))
	if len(files) == 0 {
		t.Fatalf("no migrations in %s/migrations", db)
	}
	for _, f := range files {
		if _, err := execFile(ctx, conn, f); err != nil {
			t.Fatalf("migration %s: %v", filepath.Base(f), err)
		}
	}
}

// assertIntegrity runs the nightly checks. Each check returns only the rows
// that break a rule, so any row is a failure.
func assertIntegrity(ctx context.Context, t *testing.T, conn *pgx.Conn, db string) {
	t.Helper()
	if _, err := conn.Exec(ctx, "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	results, err := execFile(ctx, conn, filepath.Join(db, "checks", "integrity.sql"))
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

// execFile runs every statement in a file with the simple query protocol,
// the way psql and Atlas do, and stops at the first error.
func execFile(ctx context.Context, conn *pgx.Conn, path string) ([]*pgconn.Result, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return conn.PgConn().Exec(ctx, string(b)).ReadAll()
}

func sqlFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	return files
}
