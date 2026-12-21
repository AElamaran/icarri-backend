package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Booking is a customer's booking with their card and seat labels.
type Booking struct {
	ID              uuid.UUID
	Ref             string
	TripID          uuid.UUID
	CustomerID      uuid.UUID
	Status          string
	SeatCount       int
	SeatLabels      []string
	Pickup          *Endpoint
	Dropoff         *Endpoint
	Price           int64
	Subtotal        int64
	Discount        int64
	Total           int64
	Currency        string
	PaymentMethod   string
	PaymentStatus   string
	PaymentIntentID *uuid.UUID
	IdempotencyKey  string
	ConfirmedAt     *time.Time
	BoardedAt       *time.Time
	CompletedAt     *time.Time
	CancelledAt     *time.Time
	CancelledBy     *string
	CancelReason    *string
	CreatedAt       time.Time
	Customer        Card
}

const bookingColumns = `
	b.id, b.booking_ref, b.trip_id, b.customer_user_id, b.status, b.seat_count,
	coalesce((SELECT array_agg(ts.label ORDER BY ts.seat_no) FROM trips.booking_seats bs
	            JOIN trips.trip_seats ts ON ts.trip_id = bs.trip_id AND ts.seat_no = bs.seat_no
	           WHERE bs.booking_id = b.id), '{}'),
	b.pickup_label, ST_Y(b.pickup_point::geometry), ST_X(b.pickup_point::geometry),
	b.dropoff_label, ST_Y(b.dropoff_point::geometry), ST_X(b.dropoff_point::geometry),
	b.price_per_seat_cents, b.fare_subtotal_cents, b.discount_cents, b.fare_total_cents, b.currency,
	b.payment_method, b.payment_status, b.payment_intent_id, b.idempotency_key,
	b.confirmed_at, b.boarded_at, b.completed_at, b.cancelled_at, b.cancelled_by, b.cancel_reason, b.created_at,
	coalesce(c.display_name, ''), c.customer_rating_avg::float8, coalesce(c.customer_rating_count, 0)`

const bookingFrom = ` FROM trips.bookings b LEFT JOIN trips.user_cards c ON c.user_id = b.customer_user_id`

func scanBooking(row pgx.Row) (Booking, error) {
	var b Booking
	var pickupLabel, dropoffLabel *string
	var pLat, pLng, dLat, dLng *float64
	err := row.Scan(&b.ID, &b.Ref, &b.TripID, &b.CustomerID, &b.Status, &b.SeatCount, &b.SeatLabels,
		&pickupLabel, &pLat, &pLng, &dropoffLabel, &dLat, &dLng,
		&b.Price, &b.Subtotal, &b.Discount, &b.Total, &b.Currency,
		&b.PaymentMethod, &b.PaymentStatus, &b.PaymentIntentID, &b.IdempotencyKey,
		&b.ConfirmedAt, &b.BoardedAt, &b.CompletedAt, &b.CancelledAt, &b.CancelledBy, &b.CancelReason, &b.CreatedAt,
		&b.Customer.DisplayName, &b.Customer.CustomerRatingAvg, &b.Customer.CustomerRatingCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return Booking{}, ErrNotFound
	}
	if pickupLabel != nil && pLat != nil && pLng != nil {
		b.Pickup = &Endpoint{Label: *pickupLabel, Lat: *pLat, Lng: *pLng}
	}
	if dropoffLabel != nil && dLat != nil && dLng != nil {
		b.Dropoff = &Endpoint{Label: *dropoffLabel, Lat: *dLat, Lng: *dLng}
	}
	b.Customer.UserID = b.CustomerID
	return b, err
}

func collectBookings(rows pgx.Rows, err error) ([]Booking, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Booking, error) { return scanBooking(r) })
}

// FreeSeats returns the lowest-numbered bookable seats nobody holds, up to n.
func (r *Repository) FreeSeats(ctx context.Context, tripID uuid.UUID, n int) ([]int, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT s.seat_no FROM trips.trip_seats s
		 WHERE s.trip_id = $1 AND s.is_bookable
		   AND NOT EXISTS (SELECT 1 FROM trips.booking_seats b
		                    WHERE b.trip_id = s.trip_id AND b.seat_no = s.seat_no AND b.status IN ('HELD', 'CONFIRMED'))
		 ORDER BY s.seat_no LIMIT $2`, tripID, n)
	if err != nil {
		return nil, err
	}
	nos, err := pgx.CollectRows(rows, pgx.RowTo[int16])
	out := make([]int, len(nos))
	for i, no := range nos {
		out[i] = int(no)
	}
	return out, err
}

// NewBooking is a confirmed booking to store.
type NewBooking struct {
	Ref            string
	TripID         uuid.UUID
	CustomerID     uuid.UUID
	SeatNos        []int
	Pickup         *Endpoint
	Dropoff        *Endpoint
	Price          int64
	Currency       string
	PaymentMethod  string
	IdempotencyKey string
}

// CreateBooking stores a CONFIRMED booking and takes its seats. ErrDuplicate when the customer
// already used the idempotency key; ErrSeatTaken when a seat is held by someone else; ErrNoSeats
// when the trip would be oversold; ErrNoSeat for a seat the trip doesn't have. Run it in a
// transaction.
func (r *Repository) CreateBooking(ctx context.Context, n NewBooking) (uuid.UUID, error) {
	q := db.Q(ctx, r.pool)
	var pLabel, dLabel *string
	var pLng, pLat, dLng, dLat *float64
	if p := n.Pickup; p != nil {
		pLabel, pLng, pLat = &p.Label, &p.Lng, &p.Lat
	}
	if d := n.Dropoff; d != nil {
		dLabel, dLng, dLat = &d.Label, &d.Lng, &d.Lat
	}
	seats := len(n.SeatNos)
	var id uuid.UUID
	err := q.QueryRow(ctx, `
		INSERT INTO trips.bookings (booking_ref, trip_id, customer_user_id, status, seat_count,
		                            pickup_label, pickup_point, dropoff_label, dropoff_point,
		                            price_per_seat_cents, fare_subtotal_cents, fare_total_cents, currency,
		                            payment_method, idempotency_key, confirmed_at)
		VALUES ($1, $2, $3, 'CONFIRMED', $4,
		        $5, CASE WHEN $6::float8 IS NULL THEN NULL ELSE ST_SetSRID(ST_MakePoint($6, $7::float8), 4326)::geography END,
		        $8, CASE WHEN $9::float8 IS NULL THEN NULL ELSE ST_SetSRID(ST_MakePoint($9, $10::float8), 4326)::geography END,
		        $11, $11::bigint * $4::smallint, $11::bigint * $4::smallint, $12, $13, $14, now())
		RETURNING id`,
		n.Ref, n.TripID, n.CustomerID, seats, pLabel, pLng, pLat, dLabel, dLng, dLat,
		n.Price, n.Currency, n.PaymentMethod, n.IdempotencyKey).Scan(&id)
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "bookings_idempotency_key" {
		return uuid.Nil, ErrDuplicate
	}
	if err != nil {
		return uuid.Nil, err
	}
	for _, no := range n.SeatNos {
		_, err := q.Exec(ctx, `INSERT INTO trips.booking_seats (booking_id, trip_id, seat_no, status) VALUES ($1, $2, $3, 'CONFIRMED')`,
			id, n.TripID, no)
		if c, ok := db.ConstraintError(err, db.CodeUniqueViolation, db.CodeCheckViolation, db.CodeForeignKey); ok {
			switch c {
			case "booking_seats_taken_key":
				return uuid.Nil, ErrSeatTaken
			case "trips_seats_chk":
				return uuid.Nil, ErrNoSeats
			case "booking_seats_seat_fkey":
				return uuid.Nil, ErrNoSeat
			}
		}
		if err != nil {
			return uuid.Nil, err
		}
	}
	return id, nil
}

// Booking returns a booking, or ErrNotFound.
func (r *Repository) Booking(ctx context.Context, id uuid.UUID) (Booking, error) {
	return scanBooking(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+bookingColumns+bookingFrom+` WHERE b.id = $1`, id))
}

// BookingsByID returns the bookings with these ids; unknown ids are left out.
func (r *Repository) BookingsByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Booking, error) {
	list, err := collectBookings(db.Q(ctx, r.pool).Query(ctx, `SELECT `+bookingColumns+bookingFrom+` WHERE b.id = ANY($1)`, ids))
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]Booking, len(list))
	for _, b := range list {
		out[b.ID] = b
	}
	return out, nil
}

// BookingByKey returns the customer's booking made with the idempotency key, or ErrNotFound.
func (r *Repository) BookingByKey(ctx context.Context, customerID uuid.UUID, key string) (Booking, error) {
	return scanBooking(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+bookingColumns+bookingFrom+`
		 WHERE b.customer_user_id = $1 AND b.idempotency_key = $2`, customerID, key))
}

// TripBookings returns a trip's bookings, oldest first.
func (r *Repository) TripBookings(ctx context.Context, tripID uuid.UUID) ([]Booking, error) {
	return collectBookings(db.Q(ctx, r.pool).Query(ctx, `SELECT `+bookingColumns+bookingFrom+`
		 WHERE b.trip_id = $1 ORDER BY b.created_at, b.id`, tripID))
}

// CustomerBookings returns the customer's live bookings soonest first (upcoming), or their
// finished bookings latest first (past), by departure time.
func (r *Repository) CustomerBookings(ctx context.Context, customerID uuid.UUID, upcoming bool, after *Cursor, limit int) ([]Booking, error) {
	var at *time.Time
	var id *uuid.UUID
	if after != nil {
		at, id = &after.At, &after.ID
	}
	if upcoming {
		return collectBookings(db.Q(ctx, r.pool).Query(ctx, `SELECT `+bookingColumns+bookingFrom+`
			  JOIN trips.trips t ON t.id = b.trip_id
			 WHERE b.customer_user_id = $1 AND b.status IN ('HELD', 'CONFIRMED', 'DRIVER_EN_ROUTE', 'DRIVER_ARRIVED', 'ONBOARD')
			   AND ($2::timestamptz IS NULL OR (t.departure_at, b.id) > ($2, $3::uuid))
			 ORDER BY t.departure_at, b.id LIMIT $4`, customerID, at, id, limit))
	}
	return collectBookings(db.Q(ctx, r.pool).Query(ctx, `SELECT `+bookingColumns+bookingFrom+`
		  JOIN trips.trips t ON t.id = b.trip_id
		 WHERE b.customer_user_id = $1 AND b.status IN ('COMPLETED', 'CANCELLED', 'EXPIRED', 'NO_SHOW')
		   AND ($2::timestamptz IS NULL OR (t.departure_at, b.id) < ($2, $3::uuid))
		 ORDER BY t.departure_at DESC, b.id DESC LIMIT $4`, customerID, at, id, limit))
}

// Change is a booking status change and what it records.
type Change struct {
	From        []string
	To          string
	CancelledBy *string // CANCELLED only
	Reason      *string
}

// SetBookingStatus moves one booking and stamps the time (boarded, completed, cancelled).
// ErrStale when the booking is in none of from.
func (r *Repository) SetBookingStatus(ctx context.Context, bookingID uuid.UUID, c Change) error {
	n, err := r.setStatus(ctx, `b.id = $1`, bookingID, c)
	if err == nil && n == 0 {
		return ErrStale
	}
	return err
}

// SetTripBookingsStatus moves every booking of the trip that is in from, and returns their ids.
func (r *Repository) SetTripBookingsStatus(ctx context.Context, tripID uuid.UUID, c Change) ([]uuid.UUID, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, setStatusSQL(`b.trip_id = $1`)+` RETURNING b.id`, tripID, c.From, c.To, c.CancelledBy, c.Reason)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

func setStatusSQL(where string) string {
	return `
		UPDATE trips.bookings b
		   SET status = $3,
		       boarded_at = CASE WHEN $3 = 'ONBOARD' THEN now() ELSE b.boarded_at END,
		       completed_at = CASE WHEN $3 = 'COMPLETED' THEN now() ELSE b.completed_at END,
		       cancelled_at = CASE WHEN $3 = 'CANCELLED' THEN now() ELSE b.cancelled_at END,
		       cancelled_by = CASE WHEN $3 = 'CANCELLED' THEN $4 ELSE b.cancelled_by END,
		       cancel_reason = CASE WHEN $3 = 'CANCELLED' THEN $5 ELSE b.cancel_reason END
		 WHERE ` + where + ` AND b.status = ANY($2::text[])`
}

func (r *Repository) setStatus(ctx context.Context, where string, arg any, c Change) (int64, error) {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, setStatusSQL(where), arg, c.From, c.To, c.CancelledBy, c.Reason)
	return tag.RowsAffected(), err
}

// ReleaseSeats gives the bookings' seats back to the trip (cancelled or no-show).
func (r *Repository) ReleaseSeats(ctx context.Context, bookingIDs []uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE trips.booking_seats SET status = 'RELEASED', released_at = now()
		 WHERE booking_id = ANY($1::uuid[]) AND status IN ('HELD', 'CONFIRMED')`, bookingIDs)
	return err
}

// SetPayment records how a booking is paid: its method, the payment status (a projection of the
// Payments service) and the payment id.
func (r *Repository) SetPayment(ctx context.Context, bookingID uuid.UUID, method, status string, paymentID *uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE trips.bookings SET payment_method = $2, payment_status = $3, payment_intent_id = coalesce($4, payment_intent_id)
		 WHERE id = $1`, bookingID, method, status, paymentID)
	return err
}
