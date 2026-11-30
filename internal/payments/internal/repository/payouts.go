package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// PayoutAccount is a driver's bank account for payouts. The number is held only encrypted.
type PayoutAccount struct {
	ID           uuid.UUID
	OwnerID      uuid.UUID // the driver
	BankCode     string
	BranchCode   string
	Holder       string
	NumberBidx   []byte
	NumberHint   string
	Status       string
	AllowedAfter time.Time
}

const payoutAccountColumns = `id, user_id, bank_code, branch_code, account_holder_name, account_number_bidx, account_number_hint, status, payouts_allowed_after`

func scanPayoutAccount(row pgx.Row) (PayoutAccount, error) {
	var a PayoutAccount
	err := row.Scan(&a.ID, &a.OwnerID, &a.BankCode, &a.BranchCode, &a.Holder, &a.NumberBidx, &a.NumberHint, &a.Status, &a.AllowedAfter)
	if errors.Is(err, pgx.ErrNoRows) {
		return PayoutAccount{}, ErrNotFound
	}
	return a, err
}

// PayoutAccount returns the driver's current (default, not disabled) payout account.
func (r *Repository) PayoutAccount(ctx context.Context, driverID uuid.UUID) (PayoutAccount, error) {
	return scanPayoutAccount(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+payoutAccountColumns+` FROM payments.payout_accounts
		 WHERE user_id = $1 AND is_default AND status <> 'DISABLED'`, driverID))
}

// NewPayoutAccount is a bank account to set as the driver's payout account.
type NewPayoutAccount struct {
	DriverID   uuid.UUID
	BankCode   string
	BranchCode string
	Holder     string
	NumberEnc  []byte
	NumberBidx []byte
	NumberHint string
	CoolDown   time.Duration
}

// SavePayoutAccount makes the account the driver's payout account, waiting for verification and
// blocked for the cool-down. The previous account is disabled; an account entered before is
// reused. Run it in a transaction.
func (r *Repository) SavePayoutAccount(ctx context.Context, n NewPayoutAccount) (PayoutAccount, error) {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx, `
		UPDATE payments.payout_accounts SET is_default = false, status = 'DISABLED'
		 WHERE user_id = $1 AND account_number_bidx <> $2 AND status <> 'DISABLED'`, n.DriverID, n.NumberBidx); err != nil {
		return PayoutAccount{}, err
	}
	return scanPayoutAccount(q.QueryRow(ctx, `
		INSERT INTO payments.payout_accounts (user_id, bank_code, branch_code, account_holder_name, account_number_enc,
		                                      account_number_bidx, account_number_hint, is_default, payouts_allowed_after)
		VALUES ($1, $2, $3, $4, $5, $6, $7, true, now() + $8::interval)
		ON CONFLICT ON CONSTRAINT payout_accounts_number_key DO UPDATE
		   SET bank_code = EXCLUDED.bank_code, branch_code = EXCLUDED.branch_code,
		       account_holder_name = EXCLUDED.account_holder_name, account_number_enc = EXCLUDED.account_number_enc,
		       account_number_hint = EXCLUDED.account_number_hint, status = 'PENDING_VERIFICATION', is_default = true,
		       verified_at = NULL, verified_by_user_id = NULL, payouts_allowed_after = EXCLUDED.payouts_allowed_after
		RETURNING `+payoutAccountColumns,
		n.DriverID, n.BankCode, n.BranchCode, n.Holder, n.NumberEnc, n.NumberBidx, n.NumberHint, n.CoolDown))
}

// Payout is a payout to a driver.
type Payout struct {
	ID             uuid.UUID
	Ref            string
	DriverID       uuid.UUID
	Kind           string
	Amount         int64
	Status         string
	IdempotencyKey string
	RequestedAt    time.Time
	PaidAt         *time.Time
	FailureReason  *string
}

const payoutColumns = `id, payout_ref, driver_user_id, kind, amount_cents, status, idempotency_key, created_at, paid_at, failure_reason`

func scanPayout(row pgx.Row) (Payout, error) {
	var p Payout
	err := row.Scan(&p.ID, &p.Ref, &p.DriverID, &p.Kind, &p.Amount, &p.Status, &p.IdempotencyKey, &p.RequestedAt, &p.PaidAt, &p.FailureReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return Payout{}, ErrNotFound
	}
	return p, err
}

// PayoutByKey returns the payout made with the idempotency key, or ErrNotFound.
func (r *Repository) PayoutByKey(ctx context.Context, key string) (Payout, error) {
	return scanPayout(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+payoutColumns+` FROM payments.payouts WHERE idempotency_key = $1`, key))
}

// NewPayout is a payout request: EARLY, or WEEKLY for a settlement.
type NewPayout struct {
	Ref            string
	DriverID       uuid.UUID
	AccountID      uuid.UUID
	Amount         int64
	IdempotencyKey string
	SettlementID   *uuid.UUID // set for the weekly payout of that week
}

// CreatePayout stores a payout request (REQUESTED). ErrDuplicate when the key was used, or the
// week already has a payout.
func (r *Repository) CreatePayout(ctx context.Context, n NewPayout) (Payout, error) {
	p, err := scanPayout(db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO payments.payouts (payout_ref, driver_user_id, payout_account_id, kind, amount_cents, idempotency_key, settlement_id)
		VALUES ($1, $2, $3, CASE WHEN $6::uuid IS NULL THEN 'EARLY' ELSE 'WEEKLY' END, $4, $5, $6)
		RETURNING `+payoutColumns, n.Ref, n.DriverID, n.AccountID, n.Amount, n.IdempotencyKey, n.SettlementID))
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && (c == "payouts_idempotency_key_key" || c == "payouts_one_per_settlement_key") {
		return Payout{}, ErrDuplicate
	}
	return p, err
}

// PayoutsInProgress is the total of the driver's payouts not yet sent: they are not in the
// ledger yet, but the money is spoken for.
func (r *Repository) PayoutsInProgress(ctx context.Context, driverID uuid.UUID) (int64, error) {
	var total int64
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT coalesce(sum(amount_cents), 0)::bigint FROM payments.payouts
		 WHERE driver_user_id = $1 AND status IN ('REQUESTED', 'PENDING_APPROVAL', 'APPROVED')`, driverID).Scan(&total)
	return total, err
}

// PayoutCursor is the position after the last payout of a page.
type PayoutCursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

// Payouts returns the driver's payouts newest first, after the cursor (nil for the first page).
func (r *Repository) Payouts(ctx context.Context, driverID uuid.UUID, after *PayoutCursor, limit int) ([]Payout, error) {
	var at *time.Time
	var id *uuid.UUID
	if after != nil {
		at, id = &after.CreatedAt, &after.ID
	}
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT `+payoutColumns+` FROM payments.payouts
		 WHERE driver_user_id = $1 AND ($2::timestamptz IS NULL OR (created_at, id) < ($2, $3::uuid))
		 ORDER BY created_at DESC, id DESC
		 LIMIT $4`, driverID, at, id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Payout, error) { return scanPayout(r) })
}
