package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Intent is a payment intent: a top-up or a ride payment.
type Intent struct {
	ID             uuid.UUID
	Ref            string
	Purpose        string // BOOKING or WALLET_TOPUP
	PayerID        uuid.UUID
	PayeeID        *uuid.UUID
	ReferenceType  string
	ReferenceID    uuid.UUID
	Amount         int64
	Currency       string
	Method         string
	Status         string
	Provider       *string
	IdempotencyKey string
	FailureCode    *string
	FailureMessage *string
	ExpiresAt      *time.Time
	SucceededAt    *time.Time
	CreatedAt      time.Time
}

const intentColumns = `id, intent_ref, purpose, payer_user_id, payee_user_id, reference_type, reference_id, amount_cents,
	currency, method, status, provider, idempotency_key, failure_code, failure_message, expires_at, succeeded_at, created_at`

func scanIntent(row pgx.Row) (Intent, error) {
	var i Intent
	err := row.Scan(&i.ID, &i.Ref, &i.Purpose, &i.PayerID, &i.PayeeID, &i.ReferenceType, &i.ReferenceID, &i.Amount,
		&i.Currency, &i.Method, &i.Status, &i.Provider, &i.IdempotencyKey, &i.FailureCode, &i.FailureMessage,
		&i.ExpiresAt, &i.SucceededAt, &i.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Intent{}, ErrNotFound
	}
	return i, err
}

// NewIntent is a payment intent to create.
type NewIntent struct {
	Ref             string
	Purpose         string
	PayerID         uuid.UUID
	PayeeID         *uuid.UUID
	ReferenceType   string
	ReferenceID     uuid.UUID
	Amount          int64
	Currency        string
	Method          string
	Status          string // REQUIRES_ACTION for a checkout, SUCCEEDED for a ride paid at once
	Provider        *string
	ProviderOrderID *string
	IdempotencyKey  string
	ExpiresAt       *time.Time
	LedgerTxnID     *uuid.UUID
}

// CreateIntent stores a payment intent. ErrDuplicate when the payer already used the idempotency
// key; ErrAlreadyPaid when the booking already has a live or successful payment.
func (r *Repository) CreateIntent(ctx context.Context, n NewIntent) (Intent, error) {
	i, err := scanIntent(db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO payments.payment_intents (intent_ref, purpose, payer_user_id, payee_user_id, reference_type, reference_id,
		                                      amount_cents, currency, method, status, provider, provider_order_id, idempotency_key,
		                                      expires_at, ledger_txn_id, succeeded_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, CASE WHEN $10 = 'SUCCEEDED' THEN now() END)
		RETURNING `+intentColumns,
		n.Ref, n.Purpose, n.PayerID, n.PayeeID, n.ReferenceType, n.ReferenceID, n.Amount, n.Currency, n.Method, n.Status,
		n.Provider, n.ProviderOrderID, n.IdempotencyKey, n.ExpiresAt, n.LedgerTxnID))
	switch c, _ := db.ConstraintError(err, db.CodeUniqueViolation); c {
	case "payment_intents_idempotency_key":
		return Intent{}, ErrDuplicate
	case "payment_intents_one_live_key":
		return Intent{}, ErrAlreadyPaid
	}
	return i, err
}

// IntentByKey returns the payer's intent made with the idempotency key, or ErrNotFound.
func (r *Repository) IntentByKey(ctx context.Context, payer uuid.UUID, key string) (Intent, error) {
	return scanIntent(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+intentColumns+` FROM payments.payment_intents WHERE payer_user_id = $1 AND idempotency_key = $2`, payer, key))
}

// PayerIntent returns one of the payer's intents, or ErrNotFound (also for someone else's).
func (r *Repository) PayerIntent(ctx context.Context, payer, id uuid.UUID) (Intent, error) {
	return scanIntent(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+intentColumns+` FROM payments.payment_intents WHERE id = $1 AND payer_user_id = $2`, id, payer))
}

// IntentByRef returns the intent with the reference, or ErrNotFound.
func (r *Repository) IntentByRef(ctx context.Context, ref string) (Intent, error) {
	return scanIntent(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+intentColumns+` FROM payments.payment_intents WHERE intent_ref = $1`, ref))
}

// LockIntentByRef returns the intent with the reference and locks it until the transaction ends.
func (r *Repository) LockIntentByRef(ctx context.Context, ref string) (Intent, error) {
	return scanIntent(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+intentColumns+` FROM payments.payment_intents WHERE intent_ref = $1 FOR UPDATE`, ref))
}

// SucceedIntent marks an intent paid and links its ledger transaction.
func (r *Repository) SucceedIntent(ctx context.Context, id, ledgerTxnID uuid.UUID, providerPaymentID string) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE payments.payment_intents
		   SET status = 'SUCCEEDED', succeeded_at = now(), ledger_txn_id = $2, provider_payment_id = $3
		 WHERE id = $1`, id, ledgerTxnID, providerPaymentID)
	return err
}

// EndIntent moves an unpaid intent to FAILED, CANCELLED or EXPIRED with a reason.
func (r *Repository) EndIntent(ctx context.Context, id uuid.UUID, status, code, message string) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE payments.payment_intents SET status = $2, failure_code = $3, failure_message = $4 WHERE id = $1`,
		id, status, code, message)
	return err
}

// RecordProviderEvent stores a provider notification once. It returns false when the same
// notification was already received (providers retry and duplicate them).
func (r *Repository) RecordProviderEvent(ctx context.Context, provider, key string, intentID *uuid.UUID, signatureValid bool, payload []byte) (bool, error) {
	var id int64
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO payments.provider_events (provider, provider_event_key, payment_intent_id, signature_valid, payload)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT ON CONSTRAINT provider_events_key DO NOTHING
		RETURNING id`, provider, key, intentID, signatureValid, payload).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ProviderEventProcessed records the outcome of handling a provider notification.
func (r *Repository) ProviderEventProcessed(ctx context.Context, provider, key string, processingError *string) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE payments.provider_events SET processed_at = now(), processing_error = $3
		 WHERE provider = $1 AND provider_event_key = $2`, provider, key, processingError)
	return err
}
