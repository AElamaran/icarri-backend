// Package repository is the dispatch module's database access: driver shifts, ride requests and
// the offers sent to nearby drivers. Only the dispatch module can import it. Every query is
// parameterised (ADR 0007). The database allows one open shift per driver, one searching request
// per customer, one offer per driver and request, and one accepted offer per request.
package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Errors the service acts on.
var (
	ErrNotFound      = errors.New("dispatch: not found")
	ErrShiftOpen     = errors.New("dispatch: a shift is already open")
	ErrActiveRequest = errors.New("dispatch: the customer already has a searching request")
	ErrDuplicate     = errors.New("dispatch: already exists")
	ErrUnknownPlace  = errors.New("dispatch: unknown place")
	ErrStale         = errors.New("dispatch: status changed meanwhile")
)

// Repository implements the dispatch service's storage on PostgreSQL.
type Repository struct{ pool *pgxpool.Pool }

// New returns a Repository.
func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// Point is a location.
type Point struct{ Lat, Lng float64 }

// Shift is a driver's online period.
type Shift struct {
	ID           uuid.UUID
	DriverID     uuid.UUID
	VehicleID    uuid.UUID
	WentOnlineAt time.Time
	Location     *Point
	LastSeenAt   time.Time // the last heartbeat (or going online)
}

const shiftColumns = `id, driver_user_id, vehicle_id, went_online_at,
	ST_Y(online_location::geometry), ST_X(online_location::geometry), updated_at`

func scanShift(row pgx.Row) (Shift, error) {
	var s Shift
	var lat, lng *float64
	err := row.Scan(&s.ID, &s.DriverID, &s.VehicleID, &s.WentOnlineAt, &lat, &lng, &s.LastSeenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Shift{}, ErrNotFound
	}
	if lat != nil && lng != nil {
		s.Location = &Point{Lat: *lat, Lng: *lng}
	}
	return s, err
}

// OpenShift returns the driver's open shift, or ErrNotFound when they are offline.
func (r *Repository) OpenShift(ctx context.Context, driverID uuid.UUID) (Shift, error) {
	return scanShift(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+shiftColumns+` FROM dispatch.driver_shifts WHERE driver_user_id = $1 AND went_offline_at IS NULL`, driverID))
}

// OpenShiftByID returns an open shift by id, or ErrNotFound.
func (r *Repository) OpenShiftByID(ctx context.Context, id uuid.UUID) (Shift, error) {
	return scanShift(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+shiftColumns+` FROM dispatch.driver_shifts WHERE id = $1 AND went_offline_at IS NULL`, id))
}

// CreateShift opens a shift. ErrShiftOpen when the driver already has one.
func (r *Repository) CreateShift(ctx context.Context, driverID, vehicleID uuid.UUID, at Point) (Shift, error) {
	s, err := scanShift(db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO dispatch.driver_shifts (driver_user_id, vehicle_id, online_location)
		VALUES ($1, $2, ST_SetSRID(ST_MakePoint($3, $4), 4326)::geography)
		RETURNING `+shiftColumns, driverID, vehicleID, at.Lng, at.Lat))
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "driver_shifts_open_key" {
		return Shift{}, ErrShiftOpen
	}
	return s, err
}

// MoveShift records a heartbeat: the driver's location now.
func (r *Repository) MoveShift(ctx context.Context, shiftID uuid.UUID, at Point) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE dispatch.driver_shifts SET online_location = ST_SetSRID(ST_MakePoint($2, $3), 4326)::geography
		 WHERE id = $1 AND went_offline_at IS NULL`, shiftID, at.Lng, at.Lat)
	return err
}

// CloseShift ends a shift with a reason (MANUAL, HEARTBEAT_TIMEOUT, ...), and expires the
// driver's pending offers.
func (r *Repository) CloseShift(ctx context.Context, shift Shift, reason string) error {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx, `
		UPDATE dispatch.driver_shifts SET went_offline_at = greatest(now(), went_online_at), offline_reason = $2
		 WHERE id = $1 AND went_offline_at IS NULL`, shift.ID, reason); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `
		UPDATE dispatch.ride_request_offers SET status = 'EXPIRED', responded_at = now()
		 WHERE driver_user_id = $1 AND status = 'PENDING'`, shift.DriverID)
	return err
}

// StaleShifts returns open shifts last seen before the time, longest silent first (the sweep).
func (r *Repository) StaleShifts(ctx context.Context, seenBefore time.Time, limit int) ([]Shift, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT `+shiftColumns+` FROM dispatch.driver_shifts
		 WHERE went_offline_at IS NULL AND updated_at < $1
		 ORDER BY updated_at LIMIT $2`, seenBefore, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Shift, error) { return scanShift(row) })
}

// Candidate is an online driver near a pickup.
type Candidate struct {
	ShiftID   uuid.UUID
	DriverID  uuid.UUID
	VehicleID uuid.UUID
	DistanceM int
}

// NearbyShifts returns open shifts seen since the time within the radius of the point, nearest
// first, leaving out the drivers in exclude.
func (r *Repository) NearbyShifts(ctx context.Context, at Point, radiusM int, seenSince time.Time, exclude []uuid.UUID, limit int) ([]Candidate, error) {
	if exclude == nil {
		exclude = []uuid.UUID{} // a nil slice is SQL NULL, and "<> ALL(NULL)" would match nobody
	}
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		WITH p AS (SELECT ST_SetSRID(ST_MakePoint($1, $2), 4326)::geography AS g)
		SELECT s.id, s.driver_user_id, s.vehicle_id, ST_Distance(s.online_location, p.g)::integer
		  FROM dispatch.driver_shifts s, p
		 WHERE s.went_offline_at IS NULL AND s.updated_at >= $4
		   AND ST_DWithin(s.online_location, p.g, $3)
		   AND s.driver_user_id <> ALL($5::uuid[])
		 ORDER BY s.online_location <-> p.g
		 LIMIT $6`, at.Lng, at.Lat, radiusM, seenSince, exclude, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Candidate, error) {
		var c Candidate
		return c, r.Scan(&c.ShiftID, &c.DriverID, &c.VehicleID, &c.DistanceM)
	})
}

// Request is a customer's ride request.
type Request struct {
	ID             uuid.UUID
	Ref            string
	CustomerID     uuid.UUID
	Status         string
	VehicleType    string
	Passengers     int
	Pickup         Place
	Dropoff        Place
	ScheduledFor   *time.Time
	OfferedFare    *int64
	AgreedFare     *int64
	Currency       string
	PaymentMethod  string
	RadiusM        int
	ExpiresAt      time.Time
	AcceptedDriver *uuid.UUID
	AcceptedAt     *time.Time
	TripID         *uuid.UUID
	BookingID      *uuid.UUID
	IdempotencyKey string
	CancelledAt    *time.Time
	CreatedAt      time.Time
}

// Place is a pickup or drop-off.
type Place struct {
	Label   string
	PlaceID *int32
	Point
}

const requestColumns = `id, request_ref, customer_user_id, status, vehicle_type_code, passenger_count,
	pickup_label, pickup_place_id, ST_Y(pickup_point::geometry), ST_X(pickup_point::geometry),
	dropoff_label, dropoff_place_id, ST_Y(dropoff_point::geometry), ST_X(dropoff_point::geometry),
	scheduled_for, offered_fare_cents, agreed_fare_cents, currency, preferred_payment_method, search_radius_m, expires_at,
	accepted_driver_user_id, accepted_at, resulting_trip_id, resulting_booking_id, idempotency_key, cancelled_at, created_at`

func scanRequest(row pgx.Row) (Request, error) {
	var q Request
	err := row.Scan(&q.ID, &q.Ref, &q.CustomerID, &q.Status, &q.VehicleType, &q.Passengers,
		&q.Pickup.Label, &q.Pickup.PlaceID, &q.Pickup.Lat, &q.Pickup.Lng,
		&q.Dropoff.Label, &q.Dropoff.PlaceID, &q.Dropoff.Lat, &q.Dropoff.Lng,
		&q.ScheduledFor, &q.OfferedFare, &q.AgreedFare, &q.Currency, &q.PaymentMethod, &q.RadiusM, &q.ExpiresAt,
		&q.AcceptedDriver, &q.AcceptedAt, &q.TripID, &q.BookingID, &q.IdempotencyKey, &q.CancelledAt, &q.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	return q, err
}

// NewRequest is a ride request to store.
type NewRequest struct {
	Ref            string
	CustomerID     uuid.UUID
	VehicleType    string
	Passengers     int
	Pickup         Place
	Dropoff        Place
	ScheduledFor   *time.Time
	OfferedFare    *int64
	Currency       string
	PaymentMethod  string
	RadiusM        int
	ExpiresAt      time.Time
	IdempotencyKey string
}

// CreateRequest stores a SEARCHING request. ErrActiveRequest when the customer already has one;
// ErrDuplicate when they used the idempotency key; ErrUnknownPlace for a place id that doesn't exist.
func (r *Repository) CreateRequest(ctx context.Context, n NewRequest) (uuid.UUID, error) {
	var id uuid.UUID
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO dispatch.ride_requests (request_ref, customer_user_id, vehicle_type_code, passenger_count,
		                                    pickup_label, pickup_point, pickup_place_id, dropoff_label, dropoff_point, dropoff_place_id,
		                                    scheduled_for, offered_fare_cents, currency, preferred_payment_method, search_radius_m,
		                                    expires_at, idempotency_key)
		VALUES ($1, $2, $3, $4,
		        $5, ST_SetSRID(ST_MakePoint($6, $7), 4326)::geography, $8,
		        $9, ST_SetSRID(ST_MakePoint($10, $11), 4326)::geography, $12,
		        $13, $14, $15, $16, $17, $18, $19)
		RETURNING id`,
		n.Ref, n.CustomerID, n.VehicleType, n.Passengers,
		n.Pickup.Label, n.Pickup.Lng, n.Pickup.Lat, n.Pickup.PlaceID,
		n.Dropoff.Label, n.Dropoff.Lng, n.Dropoff.Lat, n.Dropoff.PlaceID,
		n.ScheduledFor, n.OfferedFare, n.Currency, n.PaymentMethod, n.RadiusM, n.ExpiresAt, n.IdempotencyKey).Scan(&id)
	switch c, _ := db.ConstraintError(err, db.CodeUniqueViolation, db.CodeForeignKey); c {
	case "ride_requests_one_active_key":
		return uuid.Nil, ErrActiveRequest
	case "ride_requests_idempotency_key":
		return uuid.Nil, ErrDuplicate
	case "ride_requests_pickup_place_id_fkey", "ride_requests_dropoff_place_id_fkey":
		return uuid.Nil, ErrUnknownPlace
	}
	return id, err
}

// Request returns a request, or ErrNotFound.
func (r *Repository) Request(ctx context.Context, id uuid.UUID) (Request, error) {
	return scanRequest(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+requestColumns+` FROM dispatch.ride_requests WHERE id = $1`, id))
}

// LockRequest returns a request and locks it until the transaction ends, so offers, acceptance,
// expiry and cancelling happen one at a time.
func (r *Repository) LockRequest(ctx context.Context, id uuid.UUID) (Request, error) {
	return scanRequest(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+requestColumns+` FROM dispatch.ride_requests WHERE id = $1 FOR UPDATE`, id))
}

// RequestByKey returns the customer's request made with the idempotency key, or ErrNotFound.
func (r *Repository) RequestByKey(ctx context.Context, customerID uuid.UUID, key string) (Request, error) {
	return scanRequest(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+requestColumns+`
		 FROM dispatch.ride_requests WHERE customer_user_id = $1 AND idempotency_key = $2`, customerID, key))
}

// SearchingRequest returns the customer's searching request, or ErrNotFound.
func (r *Repository) SearchingRequest(ctx context.Context, customerID uuid.UUID) (Request, error) {
	return scanRequest(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+requestColumns+`
		 FROM dispatch.ride_requests WHERE customer_user_id = $1 AND status = 'SEARCHING'`, customerID))
}

// SearchingNear returns searching requests whose pickup is within their search radius of the
// point, nearest first.
func (r *Repository) SearchingNear(ctx context.Context, at Point, limit int) ([]uuid.UUID, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		WITH p AS (SELECT ST_SetSRID(ST_MakePoint($1, $2), 4326)::geography AS g)
		SELECT q.id FROM dispatch.ride_requests q, p
		 WHERE q.status = 'SEARCHING' AND ST_DWithin(q.pickup_point, p.g, q.search_radius_m)
		 ORDER BY q.pickup_point <-> p.g
		 LIMIT $3`, at.Lng, at.Lat, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// SearchingRequests returns the ids of searching requests, oldest first (the sweep).
func (r *Repository) SearchingRequests(ctx context.Context, limit int) ([]uuid.UUID, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT id FROM dispatch.ride_requests WHERE status = 'SEARCHING' ORDER BY created_at, id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// Accepted is what an acceptance records on the request.
type Accepted struct {
	DriverID  uuid.UUID
	Fare      int64
	TripID    uuid.UUID
	BookingID uuid.UUID
}

// EndRequest moves a SEARCHING request to NO_DRIVER_FOUND, CANCELLED or ACCEPTED (with what was
// agreed). ErrStale when it isn't searching any more.
func (r *Repository) EndRequest(ctx context.Context, id uuid.UUID, to string, accepted *Accepted, reason *string) error {
	var driver, trip, booking *uuid.UUID
	var fare *int64
	if a := accepted; a != nil {
		driver, trip, booking, fare = &a.DriverID, &a.TripID, &a.BookingID, &a.Fare
	}
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE dispatch.ride_requests
		   SET status = $2,
		       accepted_driver_user_id = $3, accepted_at = CASE WHEN $2 = 'ACCEPTED' THEN now() END, agreed_fare_cents = $4,
		       resulting_trip_id = $5, resulting_booking_id = $6,
		       cancelled_at = CASE WHEN $2 = 'CANCELLED' THEN now() END, cancel_reason = $7
		 WHERE id = $1 AND status = 'SEARCHING'`, id, to, driver, fare, trip, booking, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// Offer is a ride request offered to one driver.
type Offer struct {
	ID        uuid.UUID
	RequestID uuid.UUID
	DriverID  uuid.UUID
	ShiftID   uuid.UUID
	Status    string
	DistanceM int
	EtaS      *int
	Quoted    *int64
	ExpiresAt time.Time
	CreatedAt time.Time
}

const offerColumns = `id, ride_request_id, driver_user_id, shift_id, status, coalesce(distance_m, 0), eta_seconds,
	quoted_fare_cents, expires_at, created_at`

func scanOffer(row pgx.Row) (Offer, error) {
	var o Offer
	err := row.Scan(&o.ID, &o.RequestID, &o.DriverID, &o.ShiftID, &o.Status, &o.DistanceM, &o.EtaS, &o.Quoted, &o.ExpiresAt, &o.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Offer{}, ErrNotFound
	}
	return o, err
}

func collectOffers(rows pgx.Rows, err error) ([]Offer, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Offer, error) { return scanOffer(r) })
}

// Offers returns every offer of a request.
func (r *Repository) Offers(ctx context.Context, requestID uuid.UUID) ([]Offer, error) {
	return collectOffers(db.Q(ctx, r.pool).Query(ctx, `SELECT `+offerColumns+`
		 FROM dispatch.ride_request_offers WHERE ride_request_id = $1 ORDER BY created_at, id`, requestID))
}

// Offer returns an offer, or ErrNotFound.
func (r *Repository) Offer(ctx context.Context, id uuid.UUID) (Offer, error) {
	return scanOffer(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+offerColumns+` FROM dispatch.ride_request_offers WHERE id = $1`, id))
}

// LockOffer returns an offer and locks it until the transaction ends. Lock its request first:
// every path locks a request before its offers, so they can't deadlock.
func (r *Repository) LockOffer(ctx context.Context, id uuid.UUID) (Offer, error) {
	return scanOffer(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+offerColumns+` FROM dispatch.ride_request_offers WHERE id = $1 FOR UPDATE`, id))
}

// DriverOffers returns the driver's pending offers that haven't expired, soonest expiry first.
func (r *Repository) DriverOffers(ctx context.Context, driverID uuid.UUID, now time.Time) ([]Offer, error) {
	return collectOffers(db.Q(ctx, r.pool).Query(ctx, `SELECT `+offerColumns+`
		 FROM dispatch.ride_request_offers
		 WHERE driver_user_id = $1 AND status = 'PENDING' AND expires_at > $2
		 ORDER BY expires_at, id`, driverID, now))
}

// NewOffer is an offer to send.
type NewOffer struct {
	RequestID uuid.UUID
	DriverID  uuid.UUID
	ShiftID   uuid.UUID
	DistanceM int
	EtaS      int
	ExpiresAt time.Time
}

// CreateOffer sends a request to a driver. ErrDuplicate when they already had an offer for it.
func (r *Repository) CreateOffer(ctx context.Context, n NewOffer) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO dispatch.ride_request_offers (ride_request_id, driver_user_id, shift_id, distance_m, eta_seconds, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, n.RequestID, n.DriverID, n.ShiftID, n.DistanceM, n.EtaS, n.ExpiresAt)
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "ride_request_offers_once_key" {
		return ErrDuplicate
	}
	return err
}

// ExpireOffers marks a request's pending offers that ran out of time EXPIRED.
func (r *Repository) ExpireOffers(ctx context.Context, requestID uuid.UUID, now time.Time) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE dispatch.ride_request_offers SET status = 'EXPIRED', responded_at = now()
		 WHERE ride_request_id = $1 AND status = 'PENDING' AND expires_at <= $2`, requestID, now)
	return err
}

// EndPendingOffers moves every pending offer of a request to the status (WITHDRAWN or EXPIRED).
func (r *Repository) EndPendingOffers(ctx context.Context, requestID uuid.UUID, to string) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE dispatch.ride_request_offers SET status = $2, responded_at = now()
		 WHERE ride_request_id = $1 AND status = 'PENDING'`, requestID, to)
	return err
}

// RespondOffer moves a pending offer to ACCEPTED (with the quote) or REJECTED (with a reason).
// ErrStale when it isn't pending.
func (r *Repository) RespondOffer(ctx context.Context, id uuid.UUID, to string, quoted *int64, reason *string) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE dispatch.ride_request_offers SET status = $2, quoted_fare_cents = $3, reject_reason = $4, responded_at = now()
		 WHERE id = $1 AND status = 'PENDING'`, id, to, quoted, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// Emit adds an event to the transactional outbox. Payloads carry ids only.
func (r *Repository) Emit(ctx context.Context, aggregateType string, aggregateID uuid.UUID, eventType string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO platform.outbox_events (module, aggregate_type, aggregate_id, event_type, ordering_key, payload)
		VALUES ('dispatch', $1, $2, $3, $4, $5)`, aggregateType, aggregateID, eventType, aggregateID.String(), raw)
	return err
}

// Anonymise blurs the places of the user's ride requests: the names go and the points are
// rounded to about a kilometre; the requests stay.
func (r *Repository) Anonymise(ctx context.Context, userID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE dispatch.ride_requests
		   SET pickup_label = 'Removed', dropoff_label = 'Removed', cancel_reason = NULL,
		       pickup_point = ST_SetSRID(ST_MakePoint(round(ST_X(pickup_point::geometry)::numeric, 2)::float8,
		                                              round(ST_Y(pickup_point::geometry)::numeric, 2)::float8), 4326)::geography,
		       dropoff_point = ST_SetSRID(ST_MakePoint(round(ST_X(dropoff_point::geometry)::numeric, 2)::float8,
		                                               round(ST_Y(dropoff_point::geometry)::numeric, 2)::float8), 4326)::geography
		 WHERE customer_user_id = $1 AND pickup_label <> 'Removed'`, userID)
	return err
}
