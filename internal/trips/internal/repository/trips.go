package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Trip is a posted trip with its driver's card.
type Trip struct {
	ID             uuid.UUID
	Ref            string
	Kind           string
	Status         string
	DriverID       uuid.UUID
	VehicleID      uuid.UUID
	VehicleType    string
	VehicleName    string
	PlateNo        string
	SeatSelection  bool
	Origin         Endpoint
	Destination    Endpoint
	DepartureAt    time.Time
	EstArrivalAt   time.Time
	Price          int64
	Currency       string
	SeatsTotal     int
	SeatsAvailable int
	Notes          *string
	StartedAt      *time.Time
	CompletedAt    *time.Time
	CancelledAt    *time.Time
	CancelReason   *string
	Driver         Card
}

const tripColumns = `
	t.id, t.trip_ref, t.kind, t.status, t.driver_user_id, t.vehicle_id, t.vehicle_type_code, t.vehicle_display_name,
	t.vehicle_plate_no, t.seat_selection,
	t.origin_place_id, t.origin_label, ST_Y(t.origin_point::geometry), ST_X(t.origin_point::geometry),
	t.destination_place_id, t.destination_label, ST_Y(t.destination_point::geometry), ST_X(t.destination_point::geometry),
	t.departure_at, t.est_arrival_at, t.price_per_seat_cents, t.currency, t.seats_total, t.seats_available, t.notes,
	t.started_at, t.completed_at, t.cancelled_at, t.cancel_reason,
	coalesce(c.display_name, ''), coalesce(c.is_verified_driver, false), c.driver_rating_avg::float8, coalesce(c.driver_rating_count, 0)`

const tripFrom = ` FROM trips.trips t LEFT JOIN trips.user_cards c ON c.user_id = t.driver_user_id`

func scanTrip(row pgx.Row) (Trip, error) {
	var t Trip
	err := row.Scan(&t.ID, &t.Ref, &t.Kind, &t.Status, &t.DriverID, &t.VehicleID, &t.VehicleType, &t.VehicleName,
		&t.PlateNo, &t.SeatSelection,
		&t.Origin.PlaceID, &t.Origin.Label, &t.Origin.Lat, &t.Origin.Lng,
		&t.Destination.PlaceID, &t.Destination.Label, &t.Destination.Lat, &t.Destination.Lng,
		&t.DepartureAt, &t.EstArrivalAt, &t.Price, &t.Currency, &t.SeatsTotal, &t.SeatsAvailable, &t.Notes,
		&t.StartedAt, &t.CompletedAt, &t.CancelledAt, &t.CancelReason,
		&t.Driver.DisplayName, &t.Driver.Verified, &t.Driver.DriverRatingAvg, &t.Driver.DriverRatingCount)
	t.Driver.UserID = t.DriverID
	if errors.Is(err, pgx.ErrNoRows) {
		return Trip{}, ErrNotFound
	}
	return t, err
}

func collectTrips(rows pgx.Rows, err error) ([]Trip, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Trip, error) { return scanTrip(r) })
}

// NewTrip is a trip to post.
type NewTrip struct {
	Ref           string
	DriverID      uuid.UUID
	VehicleID     uuid.UUID
	VehicleType   string
	VehicleName   string
	PlateNo       string
	SeatSelection bool
	Origin        Endpoint
	Destination   Endpoint
	DepartureAt   time.Time
	EstArrivalAt  time.Time
	Price         int64
	Currency      string
	Notes         *string
	Seats         []Seat     // every seat of the vehicle; the bookable ones are offered
	FromRequest   *uuid.UUID // the accepted ride request of an ON_DEMAND trip; nil for posted trips
}

// CreateTrip posts a SCHEDULED trip with its seats. ErrOverlap when the driver or the vehicle
// already has a live trip at that time. Run it in a transaction.
func (r *Repository) CreateTrip(ctx context.Context, n NewTrip) (uuid.UUID, error) {
	offered := 0
	for _, s := range n.Seats {
		if s.Bookable {
			offered++
		}
	}
	q := db.Q(ctx, r.pool)
	var id uuid.UUID
	err := q.QueryRow(ctx, `
		INSERT INTO trips.trips (trip_ref, kind, driver_user_id, vehicle_id, vehicle_type_code, vehicle_display_name, vehicle_plate_no,
		                         seat_selection, origin_place_id, origin_label, origin_point, destination_place_id, destination_label,
		                         destination_point, departure_at, est_arrival_at, price_per_seat_cents, currency, seats_total,
		                         seats_available, notes, source_ride_request_id)
		VALUES ($1, CASE WHEN $22::uuid IS NULL THEN 'SCHEDULED' ELSE 'ON_DEMAND' END, $2, $3, $4, $5, $6, $7,
		        $8, $9, ST_SetSRID(ST_MakePoint($10, $11), 4326)::geography,
		        $12, $13, ST_SetSRID(ST_MakePoint($14, $15), 4326)::geography,
		        $16, $17, $18, $19, $20, $20, $21, $22)
		RETURNING id`,
		n.Ref, n.DriverID, n.VehicleID, n.VehicleType, n.VehicleName, n.PlateNo, n.SeatSelection,
		n.Origin.PlaceID, n.Origin.Label, n.Origin.Lng, n.Origin.Lat,
		n.Destination.PlaceID, n.Destination.Label, n.Destination.Lng, n.Destination.Lat,
		n.DepartureAt, n.EstArrivalAt, n.Price, n.Currency, offered, n.Notes, n.FromRequest).Scan(&id)
	if c, ok := db.ConstraintError(err, db.CodeExclusionViolation); ok && (c == "trips_driver_overlap_excl" || c == "trips_vehicle_overlap_excl") {
		return uuid.Nil, ErrOverlap
	}
	if err != nil {
		return uuid.Nil, err
	}
	nos, labels, rows, cols, bookable := make([]int16, len(n.Seats)), make([]string, len(n.Seats)), make([]int16, len(n.Seats)), make([]int16, len(n.Seats)), make([]bool, len(n.Seats))
	for i, s := range n.Seats {
		nos[i], labels[i], rows[i], cols[i], bookable[i] = int16(s.No), s.Label, int16(s.Row), int16(s.Col), s.Bookable
	}
	_, err = q.Exec(ctx, `
		INSERT INTO trips.trip_seats (trip_id, seat_no, label, grid_row, grid_col, is_bookable)
		SELECT $1::uuid, * FROM unnest($2::smallint[], $3::text[], $4::smallint[], $5::smallint[], $6::boolean[])`,
		id, nos, labels, rows, cols, bookable)
	return id, err
}

// Trip returns a trip, or ErrNotFound.
func (r *Repository) Trip(ctx context.Context, id uuid.UUID) (Trip, error) {
	return scanTrip(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+tripColumns+tripFrom+` WHERE t.id = $1`, id))
}

// LockTrip returns a trip and locks it until the transaction ends, so bookings and status
// changes of one trip happen one at a time.
func (r *Repository) LockTrip(ctx context.Context, id uuid.UUID) (Trip, error) {
	return scanTrip(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+tripColumns+tripFrom+` WHERE t.id = $1 FOR UPDATE OF t`, id))
}

// TripsByID returns the trips with the given ids.
func (r *Repository) TripsByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Trip, error) {
	trips, err := collectTrips(db.Q(ctx, r.pool).Query(ctx, `SELECT `+tripColumns+tripFrom+` WHERE t.id = ANY($1::uuid[])`, ids))
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]Trip, len(trips))
	for _, t := range trips {
		out[t.ID] = t
	}
	return out, nil
}

// Search is a "Find a Ride" query.
type Search struct {
	FromPlaces, ToPlaces []int32
	DayStart, DayEnd     time.Time // the date in Asia/Colombo
	EarliestDeparture    time.Time // now + 15 minutes
	Seats                int
	VehicleType          *string
	ExcludeDriver        uuid.UUID // the caller's own trips are left out
	After                *Cursor
	Limit                int
}

// SearchTrips returns bookable trips for the query, soonest first.
func (r *Repository) SearchTrips(ctx context.Context, s Search) ([]Trip, error) {
	var at *time.Time
	var id *uuid.UUID
	if s.After != nil {
		at, id = &s.After.At, &s.After.ID
	}
	return collectTrips(db.Q(ctx, r.pool).Query(ctx, `SELECT `+tripColumns+tripFrom+`
		 WHERE t.status = 'SCHEDULED' AND t.kind = 'SCHEDULED'
		   AND t.origin_place_id = ANY($1::integer[]) AND t.destination_place_id = ANY($2::integer[])
		   AND t.departure_at >= greatest($3::timestamptz, $5::timestamptz) AND t.departure_at < $4
		   AND t.seats_available >= $6
		   AND ($7::text IS NULL OR t.vehicle_type_code = $7)
		   AND t.driver_user_id <> $8
		   AND ($9::timestamptz IS NULL OR (t.departure_at, t.id) > ($9, $10::uuid))
		 ORDER BY t.departure_at, t.id
		 LIMIT $11`,
		s.FromPlaces, s.ToPlaces, s.DayStart, s.DayEnd, s.EarliestDeparture, s.Seats, s.VehicleType, s.ExcludeDriver, at, id, s.Limit))
}

// DriverTrips returns the driver's live trips soonest first (upcoming), or their finished trips
// latest first (past).
func (r *Repository) DriverTrips(ctx context.Context, driverID uuid.UUID, upcoming bool, after *Cursor, limit int) ([]Trip, error) {
	var at *time.Time
	var id *uuid.UUID
	if after != nil {
		at, id = &after.At, &after.ID
	}
	if upcoming {
		return collectTrips(db.Q(ctx, r.pool).Query(ctx, `SELECT `+tripColumns+tripFrom+`
			 WHERE t.driver_user_id = $1 AND t.status IN ('SCHEDULED', 'BOARDING', 'IN_PROGRESS')
			   AND ($2::timestamptz IS NULL OR (t.departure_at, t.id) > ($2, $3::uuid))
			 ORDER BY t.departure_at, t.id LIMIT $4`, driverID, at, id, limit))
	}
	return collectTrips(db.Q(ctx, r.pool).Query(ctx, `SELECT `+tripColumns+tripFrom+`
		 WHERE t.driver_user_id = $1 AND t.status IN ('COMPLETED', 'CANCELLED')
		   AND ($2::timestamptz IS NULL OR (t.departure_at, t.id) < ($2, $3::uuid))
		 ORDER BY t.departure_at DESC, t.id DESC LIMIT $4`, driverID, at, id, limit))
}

// DriverBusy reports whether the driver is on a trip now, or has accepted a ride request they
// haven't finished: such drivers get no new ride requests.
func (r *Repository) DriverBusy(ctx context.Context, driverID uuid.UUID) (bool, error) {
	var busy bool
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM trips.trips
		                WHERE driver_user_id = $1
		                  AND (status IN ('BOARDING', 'IN_PROGRESS') OR (kind = 'ON_DEMAND' AND status = 'SCHEDULED')))`, driverID).Scan(&busy)
	return busy, err
}

// Seats returns a trip's seats and whether each is taken.
func (r *Repository) Seats(ctx context.Context, tripID uuid.UUID) ([]Seat, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT s.seat_no, s.label, s.grid_row, s.grid_col, s.is_bookable,
		       EXISTS (SELECT 1 FROM trips.booking_seats b
		                WHERE b.trip_id = s.trip_id AND b.seat_no = s.seat_no AND b.status IN ('HELD', 'CONFIRMED'))
		  FROM trips.trip_seats s
		 WHERE s.trip_id = $1
		 ORDER BY s.seat_no`, tripID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Seat, error) {
		var s Seat
		return s, r.Scan(&s.No, &s.Label, &s.Row, &s.Col, &s.Bookable, &s.Taken)
	})
}

// SetTripStatus moves a trip from one of the statuses to another and stamps the time (started,
// completed or cancelled with the reason). ErrStale when the trip is in none of from.
func (r *Repository) SetTripStatus(ctx context.Context, tripID uuid.UUID, from []string, to string, reason *string) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE trips.trips
		   SET status = $3,
		       started_at = CASE WHEN $3 = 'BOARDING' THEN now() ELSE started_at END,
		       completed_at = CASE WHEN $3 = 'COMPLETED' THEN now() ELSE completed_at END,
		       cancelled_at = CASE WHEN $3 = 'CANCELLED' THEN now() ELSE cancelled_at END,
		       cancel_reason = CASE WHEN $3 = 'CANCELLED' THEN $4 ELSE cancel_reason END
		 WHERE id = $1 AND status = ANY($2::text[])`, tripID, from, to, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}
