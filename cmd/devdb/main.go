// Command devdb builds the local development databases in one step:
//
//	go run ./cmd/devdb reset
//
// It drops and recreates msr_core and msr_payments on the local server from .env, applies every
// migration, loads the dev seeds, and re-keys the seeds' personal-data placeholders with the real
// encryption and blind-index keys from .env, so the seeded users (Ishan +94771234567, Nimal
// +94771230002, ...) can sign in with the bypass code.
//
// It refuses to run unless APP_ENV is local and the database host is this machine.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/db/dbtool"
	"github.com/icarri/icarri-backend/internal/platform/config"
	"github.com/icarri/icarri-backend/internal/platform/pii"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "reset" {
		fmt.Fprintln(os.Stderr, "usage: go run ./cmd/devdb reset")
		os.Exit(2)
	}
	if err := reset(); err != nil {
		fmt.Fprintln(os.Stderr, "devdb:", err)
		os.Exit(1)
	}
}

func reset() error {
	if err := config.LoadDotEnv(".env"); err != nil {
		return err
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.Env != config.EnvLocal {
		return errors.New("refusing to run: APP_ENV must be local")
	}
	cipher, err := pii.New(cfg.Crypto.FieldKeys, cfg.Crypto.ActiveFieldKey, cfg.Crypto.BlindIndexKey)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	targets := map[string]string{dbtool.Core: cfg.CoreDatabaseURL, dbtool.Payments: os.Getenv("PAYMENTS_DATABASE_URL")}
	for _, database := range []string{dbtool.Core, dbtool.Payments} {
		admin, name, err := adminFor(targets[database])
		if err != nil {
			return fmt.Errorf("%s: %w", database, err)
		}
		fmt.Printf("%-8s recreating %s ... ", database, name)
		if err := dbtool.Drop(ctx, admin, name); err != nil {
			return err
		}
		if err := dbtool.Create(ctx, admin, name); err != nil {
			return err
		}
		conn, err := dbtool.Connect(ctx, admin, name, nil)
		if err != nil {
			return err
		}
		err = build(ctx, conn, database, cipher)
		conn.Close(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", database, err)
		}
		fmt.Println("done")
	}
	fmt.Println("\nReady. Sign in with code", cfg.Auth.OTPBypassCode, "as Ishan +94771234567 (customer) or Nimal +94771230002 (driver).")
	return nil
}

func build(ctx context.Context, conn *pgx.Conn, database string, cipher *pii.Cipher) error {
	if err := dbtool.Migrate(ctx, conn, database); err != nil {
		return err
	}
	if err := dbtool.Seed(ctx, conn, database); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	return rekey(ctx, conn, database, cipher)
}

// adminFor returns a URL for the server's maintenance database and the target database name,
// refusing anything but this machine.
func adminFor(url string) (admin, name string, err error) {
	if url == "" {
		return "", "", errors.New("database URL is not set in .env")
	}
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return "", "", err
	}
	switch cfg.Host {
	case "localhost", "127.0.0.1", "::1":
	default:
		return "", "", fmt.Errorf("refusing to reset a database on %s: only this machine is allowed", cfg.Host)
	}
	name = cfg.Database
	admin = strings.Replace(url, "/"+name, "/postgres", 1)
	return admin, name, nil
}

// placeholder describes one encrypted column of the seeds. The column bindings must match the
// ones the modules use when they encrypt (pii.Seal).
type placeholder struct {
	database, table, enc, bidx, hint, domain, column string
	mask                                             func(string) string
}

var placeholders = []placeholder{
	{dbtool.Core, "identity.users", "phone_enc", "phone_bidx", "phone_hint", pii.DomainPhone, "identity.users.phone", pii.PhoneHint},
	{dbtool.Core, "identity.users", "email_enc", "email_bidx", "email_hint", pii.DomainEmail, "identity.users.email", pii.EmailHint},
	{dbtool.Core, "profile.emergency_contacts", "phone_enc", "phone_bidx", "phone_hint", pii.DomainPhone, "profile.emergency_contacts.phone", pii.PhoneHint},
	{dbtool.Core, "profile.driver_documents", "document_number_enc", "document_number_bidx", "document_number_hint", pii.DomainDocument, "profile.driver_documents.document_number", pii.NumberHint},
	{dbtool.Payments, "payments.payout_accounts", "account_number_enc", "account_number_bidx", "account_number_hint", pii.DomainAccount, "payments.payout_accounts.account_number", pii.NumberHint},
}

// rekey replaces every 'dev:<plaintext>' placeholder with real ciphertext, blind index and hint.
// Table and column names come from the fixed list above, never from input.
func rekey(ctx context.Context, conn *pgx.Conn, database string, cipher *pii.Cipher) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.actor_kind', 'SYSTEM', true), set_config('app.change_reason', 'dev seed re-key', true)`); err != nil {
		return err
	}
	for _, p := range placeholders {
		if p.database != database {
			continue
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(
			`SELECT id, convert_from(substring(%s from 5), 'UTF8') FROM %s WHERE substring(%s from 1 for 4) = 'dev:'::bytea`,
			p.enc, p.table, p.enc))
		if err != nil {
			return err
		}
		type item struct {
			id    any
			plain string
		}
		items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (item, error) {
			var it item
			return it, r.Scan(&it.id, &it.plain)
		})
		if err != nil {
			return err
		}
		for _, it := range items {
			enc, err := cipher.Seal(it.plain, p.column)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = $2, %s = $3, %s = $4 WHERE id = $1`, p.table, p.enc, p.bidx, p.hint),
				it.id, enc, cipher.BlindIndex(p.domain, it.plain), p.mask(it.plain)); err != nil {
				return fmt.Errorf("re-key %s.%s: %w", p.table, p.enc, err)
			}
		}
	}
	return tx.Commit(ctx)
}
