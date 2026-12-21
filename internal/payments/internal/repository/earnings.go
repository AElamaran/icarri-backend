package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Rule is the commission rule applied to an earning.
type Rule struct {
	ID  uuid.UUID
	Bps int // 1500 = 15%
}

// CommissionRule returns the rule in effect at the time for the service, preferring one for the
// vehicle type over the general one. ErrNotFound when finance hasn't set one.
func (r *Repository) CommissionRule(ctx context.Context, serviceType, vehicleType string, at time.Time) (Rule, error) {
	var rule Rule
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT id, rate_bps FROM payments.commission_rules
		 WHERE service_type = $1 AND (vehicle_type_code = $2 OR vehicle_type_code IS NULL) AND effective_during @> $3::timestamptz
		 ORDER BY vehicle_type_code NULLS LAST
		 LIMIT 1`, serviceType, vehicleType, at).Scan(&rule.ID, &rule.Bps)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rule{}, ErrNotFound
	}
	return rule, err
}

// OpenSettlement returns the driver's settlement for the week starting on the Monday, creating it
// if needed. start and end are dates (midnight UTC).
func (r *Repository) OpenSettlement(ctx context.Context, driverID uuid.UUID, start, end time.Time) (uuid.UUID, error) {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx, `
		INSERT INTO payments.settlements (driver_user_id, period_start, period_end) VALUES ($1, $2, $3)
		ON CONFLICT ON CONSTRAINT settlements_period_key DO NOTHING`, driverID, start, end); err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	err := q.QueryRow(ctx, `SELECT id FROM payments.settlements WHERE driver_user_id = $1 AND period_start = $2`, driverID, start).Scan(&id)
	return id, err
}

// Earning is a driver's earning from one booking.
type Earning struct {
	ID          uuid.UUID
	BookingID   uuid.UUID
	ServiceType string
	Collection  string // ONLINE or CASH
	RouteLabel  string
	Gross       int64
	Bps         int
	Commission  int64
	Net         int64
	EarnedAt    time.Time
}

const earningColumns = `id, booking_id, service_type, collection_method, route_label, gross_cents, commission_bps,
	commission_cents, net_cents, earned_at`

func scanEarning(row pgx.Row) (Earning, error) {
	var e Earning
	err := row.Scan(&e.ID, &e.BookingID, &e.ServiceType, &e.Collection, &e.RouteLabel, &e.Gross, &e.Bps, &e.Commission, &e.Net, &e.EarnedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Earning{}, ErrNotFound
	}
	return e, err
}

// NewEarning is an earning to record.
type NewEarning struct {
	DriverID     uuid.UUID
	BookingID    uuid.UUID
	ServiceType  string
	Collection   string
	RouteLabel   string
	Gross        int64
	Rule         Rule
	Commission   int64
	EarnedAt     time.Time
	SettlementID uuid.UUID
	LedgerTxnID  *uuid.UUID
}

// AddEarning records an earning and adds it to the week's running settlement totals.
// ErrDuplicate when the booking already has an earning. Run it in a transaction.
func (r *Repository) AddEarning(ctx context.Context, n NewEarning) (Earning, error) {
	q := db.Q(ctx, r.pool)
	e, err := scanEarning(q.QueryRow(ctx, `
		INSERT INTO payments.earning_items (driver_user_id, booking_id, service_type, collection_method, route_label, gross_cents,
		                                    commission_rule_id, commission_bps, commission_cents, net_cents, earned_at, settlement_id, ledger_txn_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $6::bigint - $9::bigint, $10, $11, $12)
		RETURNING `+earningColumns,
		n.DriverID, n.BookingID, n.ServiceType, n.Collection, n.RouteLabel, n.Gross, n.Rule.ID, n.Rule.Bps, n.Commission,
		n.EarnedAt, n.SettlementID, n.LedgerTxnID))
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "earning_items_booking_id_key" {
		return Earning{}, ErrDuplicate
	}
	if err != nil {
		return Earning{}, err
	}
	// Online rides add their net to what we pay out; on cash rides the driver already holds the
	// fare, so the commission is what they owe us.
	_, err = q.Exec(ctx, `
		UPDATE payments.settlements
		   SET online_gross_cents        = online_gross_cents + CASE WHEN $2 = 'ONLINE' THEN $3::bigint ELSE 0 END,
		       cash_gross_cents          = cash_gross_cents + CASE WHEN $2 = 'CASH' THEN $3::bigint ELSE 0 END,
		       commission_cents          = commission_cents + $4::bigint,
		       cash_commission_due_cents = cash_commission_due_cents + CASE WHEN $2 = 'CASH' THEN $4::bigint ELSE 0 END,
		       net_payable_cents         = net_payable_cents + CASE WHEN $2 = 'ONLINE' THEN $3::bigint - $4::bigint ELSE -$4::bigint END,
		       ride_count                = ride_count + CASE WHEN $5 <> 'PARCEL' THEN 1 ELSE 0 END,
		       parcel_count              = parcel_count + CASE WHEN $5 = 'PARCEL' THEN 1 ELSE 0 END
		 WHERE id = $1`, n.SettlementID, n.Collection, n.Gross, n.Commission, n.ServiceType)
	return e, err
}

// EarningByBooking returns a booking's earning, or ErrNotFound.
func (r *Repository) EarningByBooking(ctx context.Context, bookingID uuid.UUID) (Earning, error) {
	return scanEarning(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+earningColumns+` FROM payments.earning_items WHERE booking_id = $1`, bookingID))
}

// Earnings returns the driver's earnings in [from, to), newest first.
func (r *Repository) Earnings(ctx context.Context, driverID uuid.UUID, from, to time.Time) ([]Earning, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT `+earningColumns+` FROM payments.earning_items
		 WHERE driver_user_id = $1 AND earned_at >= $2 AND earned_at < $3
		 ORDER BY earned_at DESC, id DESC`, driverID, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Earning, error) { return scanEarning(r) })
}

// Settlement is a driver's week (Monday to the next Monday, exclusive).
type Settlement struct {
	ID          uuid.UUID
	DriverID    uuid.UUID
	PeriodStart time.Time // dates, midnight UTC
	PeriodEnd   time.Time
	Status      string // OPEN, CALCULATED, PAYOUT_CREATED, INVOICED, CLOSED
}

const settlementColumns = `id, driver_user_id, period_start, period_end, status`

// DueSettlements returns open settlements of weeks that ended on or before the date, oldest first.
func (r *Repository) DueSettlements(ctx context.Context, today time.Time, limit int) ([]Settlement, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `SELECT `+settlementColumns+` FROM payments.settlements
		 WHERE status = 'OPEN' AND period_end <= $1::date ORDER BY period_start, id LIMIT $2`, today, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Settlement, error) {
		var s Settlement
		return s, row.Scan(&s.ID, &s.DriverID, &s.PeriodStart, &s.PeriodEnd, &s.Status)
	})
}

// LockSettlement returns a settlement locked for update, or ErrNotFound.
func (r *Repository) LockSettlement(ctx context.Context, id uuid.UUID) (Settlement, error) {
	var s Settlement
	err := db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+settlementColumns+` FROM payments.settlements WHERE id = $1 FOR UPDATE`, id).
		Scan(&s.ID, &s.DriverID, &s.PeriodStart, &s.PeriodEnd, &s.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Settlement{}, ErrNotFound
	}
	return s, err
}

// SetSettlementStatus moves a settlement on and records when it was calculated.
func (r *Repository) SetSettlementStatus(ctx context.Context, id uuid.UUID, status string) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE payments.settlements SET status = $2, calculated_at = coalesce(calculated_at, now()) WHERE id = $1`, id, status)
	return err
}
