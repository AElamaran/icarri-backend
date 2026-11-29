// Package repository is the Payments service's database access: ledger accounts and postings,
// payment intents and provider events, earnings, payout accounts, payouts and the outbox. Only
// the payments package can import it. Every query is parameterised (ADR 0007), and the database
// enforces the money rules: balanced transactions, no overdraft, one post per idempotency key.
package repository

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Errors the service acts on.
var (
	ErrNotFound          = errors.New("payments: not found")
	ErrDuplicate         = errors.New("payments: idempotency key already used")
	ErrInsufficientFunds = errors.New("payments: insufficient funds")
	ErrAlreadyPaid       = errors.New("payments: booking already paid")
)

// Account types and their normal side (the side that increases the balance).
const (
	CustomerWallet  = "CUSTOMER_WALLET"
	DriverEarnings  = "DRIVER_EARNINGS"
	CashReceivable  = "CASH_RECEIVABLE_FROM_DRIVER"
	BookingEscrow   = "BOOKING_ESCROW"
	PlatformRevenue = "PLATFORM_REVENUE"
	CardClearing    = "PAYHERE_CLEARING"
	PayoutClearing  = "PAYOUT_CLEARING"
	PlatformBank    = "PLATFORM_BANK"
)

var normalSide = map[string]string{CustomerWallet: "CREDIT", DriverEarnings: "CREDIT", CashReceivable: "DEBIT"}

// Repository implements the payments service's storage on PostgreSQL.
type Repository struct{ pool *pgxpool.Pool }

// New returns a Repository.
func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// Account is a ledger account with its balance.
type Account struct {
	ID       uuid.UUID
	Type     string
	Currency string
	Status   string
	Balance  int64
}

func scanAccount(row pgx.Row) (Account, error) {
	var a Account
	err := row.Scan(&a.ID, &a.Type, &a.Currency, &a.Status, &a.Balance)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	return a, err
}

const accountColumns = `a.id, a.account_type, a.currency, a.status, b.balance_cents`

// UserAccount returns a user's account of the type, or ErrNotFound.
func (r *Repository) UserAccount(ctx context.Context, accountType string, owner uuid.UUID, currency string) (Account, error) {
	return scanAccount(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+accountColumns+` FROM ledger.accounts a JOIN ledger.account_balances b ON b.account_id = a.id
		 WHERE a.account_type = $1 AND a.owner_user_id = $2 AND a.currency = $3`, accountType, owner, currency))
}

// EnsureUserAccount returns a user's account of the type, opening it first if needed.
func (r *Repository) EnsureUserAccount(ctx context.Context, accountType string, owner uuid.UUID, currency string) (Account, error) {
	if _, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO ledger.accounts (account_type, owner_user_id, currency, normal_side)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT ON CONSTRAINT accounts_owner_type_key DO NOTHING`, accountType, owner, currency, normalSide[accountType]); err != nil {
		return Account{}, err
	}
	return r.UserAccount(ctx, accountType, owner, currency)
}

// PlatformAccount returns one of the platform's own accounts (seeded by migration).
func (r *Repository) PlatformAccount(ctx context.Context, accountType, currency string) (Account, error) {
	return scanAccount(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+accountColumns+` FROM ledger.accounts a JOIN ledger.account_balances b ON b.account_id = a.id
		 WHERE a.account_type = $1 AND a.owner_user_id IS NULL AND a.currency = $2`, accountType, currency))
}

// LockAccount locks an account row until the transaction ends, so checks that read its balance
// (such as "is this payout covered?") can't race each other.
func (r *Repository) LockAccount(ctx context.Context, id uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `SELECT 1 FROM ledger.accounts WHERE id = $1 FOR UPDATE`, id)
	return err
}

// Posting is a balanced journal transaction.
type Posting struct {
	Type           string // WALLET_TOPUP, BOOKING_CHARGE, BOOKING_RELEASE, COMMISSION, CASH_COMMISSION_DUE…
	ReferenceType  string // BOOKING, PAYMENT_INTENT, PAYOUT
	ReferenceID    uuid.UUID
	IdempotencyKey string
	Memo           *string
	Reverses       *uuid.UUID // a REVERSAL names the transaction it undoes (at most once)
	Entries        []Entry
}

// Entry is one side of a posting.
type Entry struct {
	AccountID uuid.UUID
	Side      string // DEBIT or CREDIT
	Amount    int64
	Currency  string
}

// Post writes a journal transaction. The database applies each entry to its balance, refuses an
// overdraft (ErrInsufficientFunds) and checks the transaction balances at commit. ErrDuplicate
// when the idempotency key was already posted. Run it in a transaction.
func (r *Repository) Post(ctx context.Context, p Posting) (uuid.UUID, error) {
	q := db.Q(ctx, r.pool)
	var id uuid.UUID
	err := q.QueryRow(ctx, `
		INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, memo, reverses_txn_id, posted_by_service)
		VALUES ($1, $2, $3, $4, $5, $6, 'payments-api') RETURNING id`,
		p.Type, p.ReferenceType, p.ReferenceID, p.IdempotencyKey, p.Memo, p.Reverses).Scan(&id)
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "journal_transactions_idempotency_key_key" {
		return uuid.Nil, ErrDuplicate
	}
	if err != nil {
		return uuid.Nil, err
	}
	for _, e := range p.Entries {
		_, err := q.Exec(ctx, `
			INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES ($1, $2, $3, $4, $5)`,
			id, e.AccountID, e.Side, e.Amount, e.Currency)
		if isOverdraft(err) {
			return uuid.Nil, ErrInsufficientFunds
		}
		if err != nil {
			return uuid.Nil, err
		}
	}
	return id, nil
}

// isOverdraft recognises ledger.apply_entry refusing to take an account below zero.
func isOverdraft(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == db.CodeCheckViolation && strings.Contains(pgErr.Message, "insufficient funds")
}

// WalletEntry is one movement of a wallet with the balance after it.
type WalletEntry struct {
	EntryID       int64
	TxnID         uuid.UUID
	TxnType       string
	ReferenceType string
	ReferenceID   uuid.UUID
	Side          string
	Amount        int64
	Currency      string
	BalanceAfter  int64
	At            time.Time
}

// WalletEntries returns an account's entries newest first, before the given entry id (0 for the
// first page). The balance after each entry is a running sum, so it is exact on every page.
func (r *Repository) WalletEntries(ctx context.Context, accountID uuid.UUID, before int64, limit int) ([]WalletEntry, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		WITH e AS (
		    SELECT je.id, je.txn_id, je.side, je.amount_cents, je.currency, je.created_at,
		           sum(CASE WHEN je.side = a.normal_side THEN je.amount_cents ELSE -je.amount_cents END)
		               OVER (ORDER BY je.id)::bigint AS balance_after
		      FROM ledger.journal_entries je
		      JOIN ledger.accounts a ON a.id = je.account_id
		     WHERE je.account_id = $1)
		SELECT e.id, t.id, t.txn_type, t.reference_type, t.reference_id, e.side, e.amount_cents, e.currency, e.balance_after, e.created_at
		  FROM e JOIN ledger.journal_transactions t ON t.id = e.txn_id
		 WHERE $2::bigint = 0 OR e.id < $2
		 ORDER BY e.id DESC
		 LIMIT $3`, accountID, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (WalletEntry, error) {
		var w WalletEntry
		return w, r.Scan(&w.EntryID, &w.TxnID, &w.TxnType, &w.ReferenceType, &w.ReferenceID, &w.Side, &w.Amount, &w.Currency, &w.BalanceAfter, &w.At)
	})
}

// Emit adds an event to the transactional outbox; it is published after the transaction commits.
// Payloads carry ids and amounts only, never personal data.
func (r *Repository) Emit(ctx context.Context, aggregateType string, aggregateID uuid.UUID, eventType string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO platform.outbox_events (aggregate_type, aggregate_id, event_type, ordering_key, payload)
		VALUES ($1, $2, $3, $4, $5)`, aggregateType, aggregateID, eventType, aggregateID.String(), raw)
	return err
}
