package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Errors of the finance side.
var (
	ErrStale   = errors.New("payments: status changed meanwhile")
	ErrOverlap = errors.New("payments: commission rule overlaps another")
)

// StaffPayout is a payout with its account and approvals, for finance.
type StaffPayout struct {
	Payout
	Account        PayoutAccount
	ApprovedBy     *uuid.UUID
	SecondApprover *uuid.UUID
	BankReference  *string
	LedgerTxnID    *uuid.UUID // the PAYOUT posting, once sent
}

const staffPayoutSelect = `
	SELECT p.id, p.payout_ref, p.driver_user_id, p.kind, p.amount_cents, p.status, p.idempotency_key, p.created_at, p.paid_at,
	       p.failure_reason, p.approved_by_user_id, p.second_approver_user_id, p.bank_reference, p.ledger_txn_id,
	       a.id, a.user_id, a.bank_code, a.branch_code, a.account_holder_name, a.account_number_bidx, a.account_number_hint,
	       a.status, a.payouts_allowed_after
	  FROM payments.payouts p JOIN payments.payout_accounts a ON a.id = p.payout_account_id`

func scanStaffPayout(row pgx.Row) (StaffPayout, error) {
	var p StaffPayout
	a := &p.Account
	err := row.Scan(&p.ID, &p.Ref, &p.DriverID, &p.Kind, &p.Amount, &p.Status, &p.IdempotencyKey, &p.RequestedAt, &p.PaidAt,
		&p.FailureReason, &p.ApprovedBy, &p.SecondApprover, &p.BankReference, &p.LedgerTxnID,
		&a.ID, &a.OwnerID, &a.BankCode, &a.BranchCode, &a.Holder, &a.NumberBidx, &a.NumberHint, &a.Status, &a.AllowedAfter)
	if errors.Is(err, pgx.ErrNoRows) {
		return StaffPayout{}, ErrNotFound
	}
	return p, err
}

// PayoutQueue returns payouts in the statuses, oldest first.
func (r *Repository) PayoutQueue(ctx context.Context, statuses []string, after *PayoutCursor, limit int) ([]StaffPayout, error) {
	var at *time.Time
	var id *uuid.UUID
	if after != nil {
		at, id = &after.CreatedAt, &after.ID
	}
	rows, err := db.Q(ctx, r.pool).Query(ctx, staffPayoutSelect+`
		 WHERE p.status = ANY($1::text[]) AND ($2::timestamptz IS NULL OR (p.created_at, p.id) > ($2, $3::uuid))
		 ORDER BY p.created_at, p.id LIMIT $4`, statuses, at, id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (StaffPayout, error) { return scanStaffPayout(r) })
}

// StaffPayout returns one payout, or ErrNotFound; lock holds it until the transaction ends.
func (r *Repository) StaffPayout(ctx context.Context, id uuid.UUID, lock bool) (StaffPayout, error) {
	sql := staffPayoutSelect + ` WHERE p.id = $1`
	if lock {
		sql += ` FOR UPDATE OF p`
	}
	return scanStaffPayout(db.Q(ctx, r.pool).QueryRow(ctx, sql, id))
}

// PayoutChange is a payout status change and what it records.
type PayoutChange struct {
	From          []string
	To            string
	Approver      *uuid.UUID // the first approval
	Second        *uuid.UUID // the second approval
	LedgerTxnID   *uuid.UUID // the PAYOUT posting (SENT)
	BankReference *string    // PAID
	FailureReason *string    // FAILED
}

// ChangePayout applies the change; the status history trigger records it. ErrStale when the
// payout isn't in From.
func (r *Repository) ChangePayout(ctx context.Context, id uuid.UUID, c PayoutChange) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE payments.payouts
		   SET status = $3,
		       approved_by_user_id = coalesce($4, approved_by_user_id),
		       approved_at = CASE WHEN $4::uuid IS NOT NULL THEN now() ELSE approved_at END,
		       second_approver_user_id = coalesce($5, second_approver_user_id),
		       second_approved_at = CASE WHEN $5::uuid IS NOT NULL THEN now() ELSE second_approved_at END,
		       ledger_txn_id = coalesce($6, ledger_txn_id),
		       sent_at = CASE WHEN $3 = 'SENT' THEN now() ELSE sent_at END,
		       paid_at = CASE WHEN $3 = 'PAID' THEN now() ELSE paid_at END,
		       bank_reference = coalesce($7, bank_reference),
		       failure_reason = coalesce($8, failure_reason)
		 WHERE id = $1 AND status = ANY($2::text[])`, id, c.From, c.To, c.Approver, c.Second, c.LedgerTxnID, c.BankReference, c.FailureReason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// PayoutAccountByID returns any payout account, or ErrNotFound.
func (r *Repository) PayoutAccountByID(ctx context.Context, id uuid.UUID) (PayoutAccount, error) {
	return scanPayoutAccount(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+payoutAccountColumns+` FROM payments.payout_accounts WHERE id = $1`, id))
}

// VerifyAccount marks a PENDING_VERIFICATION account as verified by the staff member. ErrStale
// when it isn't waiting for verification.
func (r *Repository) VerifyAccount(ctx context.Context, id, staff uuid.UUID) (PayoutAccount, error) {
	a, err := scanPayoutAccount(db.Q(ctx, r.pool).QueryRow(ctx, `
		UPDATE payments.payout_accounts SET status = 'VERIFIED', verified_at = now(), verified_by_user_id = $2
		 WHERE id = $1 AND status = 'PENDING_VERIFICATION'
		RETURNING `+payoutAccountColumns, id, staff))
	if errors.Is(err, ErrNotFound) {
		return PayoutAccount{}, ErrStale
	}
	return a, err
}

// LockBookingPayment returns the booking's successful charge, locked until the transaction
// ends so two refunds can't race; ErrNotFound when it has none.
func (r *Repository) LockBookingPayment(ctx context.Context, bookingID uuid.UUID) (Intent, error) {
	return scanIntent(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+intentColumns+` FROM payments.payment_intents
		 WHERE purpose = 'BOOKING' AND reference_type = 'BOOKING' AND reference_id = $1 AND status = 'SUCCEEDED'
		 FOR UPDATE`, bookingID))
}

// Refund is a completed refund.
type Refund struct {
	ID             uuid.UUID
	IntentID       uuid.UUID
	Amount         int64
	IdempotencyKey string
}

// RefundByKey returns the refund made with the idempotency key, or ErrNotFound.
func (r *Repository) RefundByKey(ctx context.Context, key string) (Refund, error) {
	var f Refund
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT id, payment_intent_id, amount_cents, idempotency_key FROM payments.refunds WHERE idempotency_key = $1`, key).
		Scan(&f.ID, &f.IntentID, &f.Amount, &f.IdempotencyKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return Refund{}, ErrNotFound
	}
	return f, err
}

// RefundedAmount is the total of the intent's successful refunds.
func (r *Repository) RefundedAmount(ctx context.Context, intentID uuid.UUID) (int64, error) {
	var total int64
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT coalesce(sum(amount_cents), 0)::bigint FROM payments.refunds WHERE payment_intent_id = $1 AND status = 'SUCCEEDED'`, intentID).Scan(&total)
	return total, err
}

// NewRefund is a refund to the customer's wallet, already posted.
type NewRefund struct {
	IntentID       uuid.UUID
	Amount         int64
	ReasonCode     string // ADMIN
	IdempotencyKey string
	LedgerTxnID    uuid.UUID
}

// CreateRefund stores a SUCCEEDED refund to the wallet. ErrDuplicate when the key was used.
func (r *Repository) CreateRefund(ctx context.Context, n NewRefund) (Refund, error) {
	f := Refund{IntentID: n.IntentID, Amount: n.Amount, IdempotencyKey: n.IdempotencyKey}
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO payments.refunds (payment_intent_id, amount_cents, destination, reason_code, status, ledger_txn_id, idempotency_key, completed_at)
		VALUES ($1, $2, 'WALLET', $3, 'SUCCEEDED', $4, $5, now()) RETURNING id`,
		n.IntentID, n.Amount, n.ReasonCode, n.LedgerTxnID, n.IdempotencyKey).Scan(&f.ID)
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "refunds_idempotency_key_key" {
		return Refund{}, ErrDuplicate
	}
	return f, err
}

// BookingRefunds returns the refunded total of each booking that has a successful refund.
func (r *Repository) BookingRefunds(ctx context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]int64, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT i.reference_id, sum(f.amount_cents)::bigint
		  FROM payments.refunds f JOIN payments.payment_intents i ON i.id = f.payment_intent_id
		 WHERE i.reference_type = 'BOOKING' AND i.reference_id = ANY($1::uuid[]) AND f.status = 'SUCCEEDED'
		 GROUP BY i.reference_id`, bookingIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]int64{}
	for rows.Next() {
		var id uuid.UUID
		var total int64
		if err := rows.Scan(&id, &total); err != nil {
			return nil, err
		}
		out[id] = total
	}
	return out, rows.Err()
}

// CommissionRuleRow is a commission rate over a time range.
type CommissionRuleRow struct {
	ID          uuid.UUID
	ServiceType string
	VehicleType *string // nil: every vehicle type
	Bps         int
	From        time.Time
	Until       *time.Time // nil: open-ended
}

const ruleColumns = `id, service_type, vehicle_type_code, rate_bps, lower(effective_during),
	CASE WHEN upper_inf(effective_during) THEN NULL ELSE upper(effective_during) END`

func scanRule(row pgx.Row) (CommissionRuleRow, error) {
	var c CommissionRuleRow
	err := row.Scan(&c.ID, &c.ServiceType, &c.VehicleType, &c.Bps, &c.From, &c.Until)
	if errors.Is(err, pgx.ErrNoRows) {
		return CommissionRuleRow{}, ErrNotFound
	}
	return c, err
}

// CommissionRules returns every rule by service, vehicle type and start.
func (r *Repository) CommissionRules(ctx context.Context) ([]CommissionRuleRow, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `SELECT `+ruleColumns+` FROM payments.commission_rules
		 ORDER BY service_type, vehicle_type_code NULLS FIRST, lower(effective_during)`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (CommissionRuleRow, error) { return scanRule(r) })
}

// LockOpenRule returns the open-ended rule of the service and vehicle type (nil: every type),
// locked until the transaction ends; ErrNotFound when there is none.
func (r *Repository) LockOpenRule(ctx context.Context, serviceType string, vehicleType *string) (CommissionRuleRow, error) {
	return scanRule(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+ruleColumns+` FROM payments.commission_rules
		 WHERE service_type = $1 AND vehicle_type_code IS NOT DISTINCT FROM $2 AND upper_inf(effective_during)
		 FOR UPDATE`, serviceType, vehicleType))
}

// EndRule ends a rule at the time.
func (r *Repository) EndRule(ctx context.Context, id uuid.UUID, at time.Time) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE payments.commission_rules SET effective_during = tstzrange(lower(effective_during), $2, '[)') WHERE id = $1`, id, at)
	return err
}

// AddRule adds an open-ended rule from the time. ErrOverlap when it overlaps another rule of the
// same service and vehicle type (the exclusion constraint).
func (r *Repository) AddRule(ctx context.Context, serviceType string, vehicleType *string, bps int, from time.Time) (CommissionRuleRow, error) {
	c, err := scanRule(db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO payments.commission_rules (service_type, vehicle_type_code, rate_bps, effective_during)
		VALUES ($1, $2, $3, tstzrange($4, NULL, '[)'))
		RETURNING `+ruleColumns, serviceType, vehicleType, bps, from))
	if name, ok := db.ConstraintError(err, db.CodeExclusionViolation); ok && name == "commission_rules_no_overlap_excl" {
		return CommissionRuleRow{}, ErrOverlap
	}
	return c, err
}
