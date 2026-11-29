package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Parties are who is on a booking and where it stands (ratings need them).
type Parties struct {
	BookingID   uuid.UUID
	TripID      uuid.UUID
	CustomerID  uuid.UUID
	DriverID    uuid.UUID
	Status      string
	CompletedAt *time.Time
}

// BookingParties returns a booking's customer, driver and status, or ErrNotFound.
func (r *Repository) BookingParties(ctx context.Context, bookingID uuid.UUID) (Parties, error) {
	var p Parties
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT b.id, b.trip_id, b.customer_user_id, t.driver_user_id, b.status, b.completed_at
		  FROM trips.bookings b JOIN trips.trips t ON t.id = b.trip_id
		 WHERE b.id = $1`, bookingID).Scan(&p.BookingID, &p.TripID, &p.CustomerID, &p.DriverID, &p.Status, &p.CompletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Parties{}, ErrNotFound
	}
	return p, err
}

// SOS is an alert raised during a booking.
type SOS struct {
	ID        uuid.UUID
	BookingID uuid.UUID
	Status    string
	CreatedAt time.Time
}

// CreateSOS records an OPEN alert for the support team, with the location when the app sent one.
func (r *Repository) CreateSOS(ctx context.Context, bookingID, raisedBy uuid.UUID, lat, lng *float64) (SOS, error) {
	s := SOS{BookingID: bookingID}
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO trips.sos_alerts (booking_id, raised_by_user_id, location)
		VALUES ($1, $2, CASE WHEN $3::float8 IS NULL THEN NULL ELSE ST_SetSRID(ST_MakePoint($4::float8, $3), 4326)::geography END)
		RETURNING id, status, created_at`, bookingID, raisedBy, lat, lng).Scan(&s.ID, &s.Status, &s.CreatedAt)
	return s, err
}
