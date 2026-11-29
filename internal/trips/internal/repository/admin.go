package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

func cursorArgs(after *Cursor) (*time.Time, *uuid.UUID) {
	if after == nil {
		return nil, nil
	}
	return &after.At, &after.ID
}

// TripFilter narrows the staff trip search; nil fields match everything.
type TripFilter struct {
	Ref      *string
	DriverID *uuid.UUID
	From, To *time.Time // departure in [From, To)
}

// AdminTrips returns trips for staff, latest departure first.
func (r *Repository) AdminTrips(ctx context.Context, f TripFilter, after *Cursor, limit int) ([]Trip, error) {
	at, id := cursorArgs(after)
	return collectTrips(db.Q(ctx, r.pool).Query(ctx, `SELECT `+tripColumns+tripFrom+`
		 WHERE ($1::text IS NULL OR t.trip_ref = $1) AND ($2::uuid IS NULL OR t.driver_user_id = $2)
		   AND ($3::timestamptz IS NULL OR t.departure_at >= $3) AND ($4::timestamptz IS NULL OR t.departure_at < $4)
		   AND ($5::timestamptz IS NULL OR (t.departure_at, t.id) < ($5, $6::uuid))
		 ORDER BY t.departure_at DESC, t.id DESC LIMIT $7`, f.Ref, f.DriverID, f.From, f.To, at, id, limit))
}

// BookingFilter narrows the staff booking search; nil fields match everything.
type BookingFilter struct {
	Ref        *string
	CustomerID *uuid.UUID
	TripID     *uuid.UUID
}

// AdminBookings returns bookings for staff, newest first.
func (r *Repository) AdminBookings(ctx context.Context, f BookingFilter, after *Cursor, limit int) ([]Booking, error) {
	at, id := cursorArgs(after)
	return collectBookings(db.Q(ctx, r.pool).Query(ctx, `SELECT `+bookingColumns+bookingFrom+`
		 WHERE ($1::text IS NULL OR b.booking_ref = $1) AND ($2::uuid IS NULL OR b.customer_user_id = $2)
		   AND ($3::uuid IS NULL OR b.trip_id = $3)
		   AND ($4::timestamptz IS NULL OR (b.created_at, b.id) < ($4, $5::uuid))
		 ORDER BY b.created_at DESC, b.id DESC LIMIT $6`, f.Ref, f.CustomerID, f.TripID, at, id, limit))
}

// SOSAlert is an SOS alert as support staff see it.
type SOSAlert struct {
	ID             uuid.UUID
	BookingID      uuid.UUID
	BookingRef     string
	RaisedBy       uuid.UUID
	CustomerID     uuid.UUID // the booking's customer: RaisedBy is the driver otherwise
	Lat, Lng       *float64
	Status         string
	CreatedAt      time.Time
	AcknowledgedAt *time.Time
	AcknowledgedBy *uuid.UUID
	ResolvedAt     *time.Time
	Notes          *string
}

const sosSelect = `
	SELECT s.id, s.booking_id, b.booking_ref, s.raised_by_user_id, b.customer_user_id,
	       ST_Y(s.location::geometry), ST_X(s.location::geometry), s.status, s.created_at,
	       s.acknowledged_at, s.acknowledged_by_user_id, s.resolved_at, s.resolution_notes
	  FROM trips.sos_alerts s JOIN trips.bookings b ON b.id = s.booking_id`

func scanSOS(row pgx.Row) (SOSAlert, error) {
	var s SOSAlert
	err := row.Scan(&s.ID, &s.BookingID, &s.BookingRef, &s.RaisedBy, &s.CustomerID, &s.Lat, &s.Lng, &s.Status, &s.CreatedAt,
		&s.AcknowledgedAt, &s.AcknowledgedBy, &s.ResolvedAt, &s.Notes)
	if errors.Is(err, pgx.ErrNoRows) {
		return SOSAlert{}, ErrNotFound
	}
	return s, err
}

// SOSAlerts returns the alerts in a status, oldest first.
func (r *Repository) SOSAlerts(ctx context.Context, status string, after *Cursor, limit int) ([]SOSAlert, error) {
	at, id := cursorArgs(after)
	rows, err := db.Q(ctx, r.pool).Query(ctx, sosSelect+`
		 WHERE s.status = $1 AND ($2::timestamptz IS NULL OR (s.created_at, s.id) > ($2, $3::uuid))
		 ORDER BY s.created_at, s.id LIMIT $4`, status, at, id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SOSAlert, error) { return scanSOS(r) })
}

// SOSAlertByID returns one alert, or ErrNotFound.
func (r *Repository) SOSAlertByID(ctx context.Context, id uuid.UUID) (SOSAlert, error) {
	return scanSOS(db.Q(ctx, r.pool).QueryRow(ctx, sosSelect+` WHERE s.id = $1`, id))
}

// AcknowledgeSOS marks an OPEN alert as being handled by the staff member. ErrStale when it
// isn't open, ErrNotFound when there is none.
func (r *Repository) AcknowledgeSOS(ctx context.Context, id, staff uuid.UUID) error {
	return r.sosChange(ctx, id, `
		UPDATE trips.sos_alerts SET status = 'ACKNOWLEDGED', acknowledged_at = now(), acknowledged_by_user_id = $2
		 WHERE id = $1 AND status = 'OPEN'`, id, staff)
}

// ResolveSOS closes an OPEN or ACKNOWLEDGED alert as RESOLVED or FALSE_ALARM with the notes; an
// alert resolved without acknowledging first is acknowledged by the same staff member.
func (r *Repository) ResolveSOS(ctx context.Context, id uuid.UUID, outcome, notes string, staff uuid.UUID) error {
	return r.sosChange(ctx, id, `
		UPDATE trips.sos_alerts
		   SET status = $2, resolution_notes = $3, resolved_at = now(),
		       acknowledged_at = coalesce(acknowledged_at, now()), acknowledged_by_user_id = coalesce(acknowledged_by_user_id, $4)
		 WHERE id = $1 AND status IN ('OPEN', 'ACKNOWLEDGED')`, id, outcome, notes, staff)
}

func (r *Repository) sosChange(ctx context.Context, id uuid.UUID, sql string, args ...any) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var exists bool
	if err := db.Q(ctx, r.pool).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM trips.sos_alerts WHERE id = $1)`, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return ErrStale
}
