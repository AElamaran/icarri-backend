package repository

import (
	"context"
	"errors"
	"strings"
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

// AdminPlace is a place with what staff edit.
type AdminPlace struct {
	Place
	ParentID *int32
	Slug     string
	Rank     int
	Active   bool
}

const adminPlaceSelect = `
	SELECT p.id, p.name_en, p.name_si, p.name_ta, p.kind, parent.name_en, ST_Y(p.centroid::geometry), ST_X(p.centroid::geometry),
	       p.parent_id, p.slug, p.popularity_rank, p.is_active
	  FROM ref.places p LEFT JOIN ref.places parent ON parent.id = p.parent_id`

func scanAdminPlace(row pgx.Row) (AdminPlace, error) {
	var p AdminPlace
	err := row.Scan(&p.ID, &p.Name, &p.NameSi, &p.NameTa, &p.Kind, &p.ParentName, &p.Lat, &p.Lng, &p.ParentID, &p.Slug, &p.Rank, &p.Active)
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminPlace{}, ErrNotFound
	}
	return p, err
}

// AdminPlaces returns places, inactive ones too, by id; query matches part of the English name.
func (r *Repository) AdminPlaces(ctx context.Context, query *string, after int32, limit int) ([]AdminPlace, error) {
	var pattern *string
	if query != nil {
		p := "%" + likeEscape(*query) + "%"
		pattern = &p
	}
	rows, err := db.Q(ctx, r.pool).Query(ctx, adminPlaceSelect+`
		 WHERE ($1::text IS NULL OR p.name_en ILIKE $1) AND p.id > $2
		 ORDER BY p.id LIMIT $3`, pattern, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AdminPlace, error) { return scanAdminPlace(r) })
}

// AdminPlace returns one place, or ErrNotFound.
func (r *Repository) AdminPlace(ctx context.Context, id int32) (AdminPlace, error) {
	return scanAdminPlace(db.Q(ctx, r.pool).QueryRow(ctx, adminPlaceSelect+` WHERE p.id = $1`, id))
}

// PlaceAncestors returns the place and every place above it.
func (r *Repository) PlaceAncestors(ctx context.Context, id int32) ([]int32, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		WITH RECURSIVE up AS (
		    SELECT id, parent_id FROM ref.places WHERE id = $1
		    UNION
		    SELECT p.id, p.parent_id FROM ref.places p JOIN up ON p.id = up.parent_id)
		SELECT id FROM up`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int32])
}

// PlaceFields are a place's editable fields; nil means "leave as it is" on an update.
type PlaceFields struct {
	Name      *string
	SetNameSi bool
	NameSi    *string
	SetNameTa bool
	NameTa    *string
	Kind      *string // create only
	Slug      *string // create only
	SetParent bool
	ParentID  *int32
	Lat, Lng  *float64 // together
	Rank      *int
	Active    *bool
}

// CreatePlace adds a place and returns its id. ErrDuplicate when the slug is taken.
func (r *Repository) CreatePlace(ctx context.Context, f PlaceFields) (int32, error) {
	rank := 0
	if f.Rank != nil {
		rank = *f.Rank
	}
	var id int32
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO ref.places (name_en, name_si, name_ta, kind, slug, parent_id, centroid, popularity_rank)
		VALUES ($1, $2, $3, $4, $5, $6, ST_SetSRID(ST_MakePoint($8, $7), 4326)::geography, $9)
		RETURNING id`, f.Name, f.NameSi, f.NameTa, f.Kind, f.Slug, f.ParentID, f.Lat, f.Lng, rank).Scan(&id)
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "places_slug_key" {
		return 0, ErrDuplicate
	}
	return id, err
}

// UpdatePlace applies the fields to the place. ErrNotFound when there is none.
func (r *Repository) UpdatePlace(ctx context.Context, id int32, f PlaceFields) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE ref.places
		   SET name_en = coalesce($2, name_en),
		       name_si = CASE WHEN $3 THEN $4 ELSE name_si END,
		       name_ta = CASE WHEN $5 THEN $6 ELSE name_ta END,
		       parent_id = CASE WHEN $7 THEN $8 ELSE parent_id END,
		       centroid = CASE WHEN $9::float8 IS NULL THEN centroid ELSE ST_SetSRID(ST_MakePoint($10, $9), 4326)::geography END,
		       popularity_rank = coalesce($11, popularity_rank),
		       is_active = coalesce($12, is_active)
		 WHERE id = $1`, id, f.Name, f.SetNameSi, f.NameSi, f.SetNameTa, f.NameTa, f.SetParent, f.ParentID, f.Lat, f.Lng, f.Rank, f.Active)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// likeEscape escapes LIKE wildcards in user input (likePrefix without the trailing %).
func likeEscape(s string) string { return strings.TrimSuffix(likePrefix(s), "%") }

// UnpaidBookings counts the customer's completed bookings not paid for yet.
func (r *Repository) UnpaidBookings(ctx context.Context, customerID uuid.UUID) (int, error) {
	var n int
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT count(*) FROM trips.bookings
		 WHERE customer_user_id = $1 AND status = 'COMPLETED' AND payment_status IN ('PENDING', 'FAILED')`, customerID).Scan(&n)
	return n, err
}

// Anonymise removes the name and photo on the user's card and the places and reasons on their
// bookings; the bookings themselves stay (financial records).
func (r *Repository) Anonymise(ctx context.Context, userID uuid.UUID) error {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx, `
		UPDATE trips.user_cards SET display_name = 'Anonymous', avatar_object_key = NULL WHERE user_id = $1`, userID); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `
		UPDATE trips.bookings
		   SET pickup_label = NULL, pickup_point = NULL, dropoff_label = NULL, dropoff_point = NULL,
		       cancel_reason = CASE WHEN cancelled_by = 'CUSTOMER' THEN NULL ELSE cancel_reason END
		 WHERE customer_user_id = $1
		   AND (pickup_label IS NOT NULL OR pickup_point IS NOT NULL OR dropoff_label IS NOT NULL OR dropoff_point IS NOT NULL
		        OR (cancelled_by = 'CUSTOMER' AND cancel_reason IS NOT NULL))`, userID)
	return err
}
