// Package dbtool creates, migrates and seeds databases from the embedded files in db/. The local
// database tool (cmd/devdb), the database tests and the repository integration tests use it, so
// they all build exactly what production builds. Production applies migrations with Atlas.
package dbtool

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/icarri/icarri-backend/db"
)

// Databases built from this repository.
const (
	Core     = "core"
	Payments = "payments"
)

// Database names go into DDL, which can't take parameters, so they must match this pattern.
var validName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

func checkName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("dbtool: invalid database name %q", name)
	}
	return nil
}

// Create creates an empty UTF-8 database on the admin URL's server.
func Create(ctx context.Context, adminURL, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	return withConn(ctx, adminURL, "", nil, func(c *pgx.Conn) error {
		_, err := c.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+" ENCODING 'UTF8' TEMPLATE template0")
		return err
	})
}

// Drop drops a database if it exists, closing its connections.
func Drop(ctx context.Context, adminURL, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	return withConn(ctx, adminURL, "", nil, func(c *pgx.Conn) error {
		_, err := c.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		return err
	})
}

// Connect opens a connection to database name on the admin URL's server.
func Connect(ctx context.Context, adminURL, name string, onNotice pgconn.NoticeHandler) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(adminURL)
	if err != nil {
		return nil, err
	}
	if name != "" {
		cfg.Database = name
	}
	cfg.OnNotice = onNotice
	return pgx.ConnectConfig(ctx, cfg)
}

func withConn(ctx context.Context, adminURL, name string, onNotice pgconn.NoticeHandler, fn func(*pgx.Conn) error) error {
	c, err := Connect(ctx, adminURL, name, onNotice)
	if err != nil {
		return err
	}
	defer c.Close(context.WithoutCancel(ctx))
	return fn(c)
}

// Migrate applies every migration of a database ("core" or "payments") in version order.
func Migrate(ctx context.Context, conn *pgx.Conn, database string) error {
	files, err := List(database + "/migrations")
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("dbtool: no migrations for %s", database)
	}
	for _, f := range files {
		if _, err := Exec(ctx, conn, f); err != nil {
			return fmt.Errorf("migration %s: %w", path.Base(f), err)
		}
	}
	return nil
}

// Seed loads the development seed of a database.
func Seed(ctx context.Context, conn *pgx.Conn, database string) error {
	_, err := Exec(ctx, conn, database+"/seeds/dev.sql")
	return err
}

// List returns the .sql files in an embedded directory, sorted by name.
func List(dir string) ([]string, error) {
	files, err := fs.Glob(db.Files, dir+"/*.sql")
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// Exec runs every statement of an embedded file with the simple query protocol, as psql and
// Atlas do, and stops at the first error.
func Exec(ctx context.Context, conn *pgx.Conn, file string) ([]*pgconn.Result, error) {
	b, err := fs.ReadFile(db.Files, file)
	if err != nil {
		return nil, err
	}
	return conn.PgConn().Exec(ctx, string(b)).ReadAll()
}
