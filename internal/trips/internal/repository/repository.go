// Package repository is the trips module's database access: places, the people cards shown on
// trips, trips and their seats, bookings and their seats, and the outbox. Only the trips module
// can import it. Every query is parameterised (ADR 0007). The database refuses double-booked
// seats, overselling and overlapping trips; this package turns those refusals into errors.
package repository

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Errors the service acts on.
var (
	ErrNotFound  = errors.New("trips: not found")
	ErrOverlap   = errors.New("trips: overlaps another live trip")
	ErrSeatTaken = errors.New("trips: seat already taken")
	ErrNoSeats   = errors.New("trips: not enough seats")
	ErrNoSeat    = errors.New("trips: no such seat")
	ErrDuplicate = errors.New("trips: idempotency key already used")
	ErrStale     = errors.New("trips: status changed meanwhile")
)

// Repository implements the trips service's storage on PostgreSQL.
type Repository struct{ pool *pgxpool.Pool }

// New returns a Repository.
func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// Place is a row of ref.places.
type Place struct {
	ID         int32
	Name       string
	NameSi     *string
	NameTa     *string
	Kind       string
	ParentName *string
	Lat, Lng   float64
}

// likePrefix escapes LIKE wildcards in user input and makes it a prefix pattern.
func likePrefix(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
}

// SearchPlaces finds places by name for From / To autocomplete: prefix matches first (English,
// Sinhala or Tamil), then similar spellings, popular places first.
func (r *Repository) SearchPlaces(ctx context.Context, query string, limit int) ([]Place, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT p.id, p.name_en, p.name_si, p.name_ta, p.kind, parent.name_en,
		       ST_Y(p.centroid::geometry), ST_X(p.centroid::geometry)
		  FROM ref.places p
		  LEFT JOIN ref.places parent ON parent.id = p.parent_id
		 WHERE p.is_active
		   AND (p.name_en ILIKE $1 OR p.name_si ILIKE $1 OR p.name_ta ILIKE $1 OR similarity(p.name_en, $2) > 0.3)
		 ORDER BY (p.name_en ILIKE $1) DESC, p.popularity_rank DESC, similarity(p.name_en, $2) DESC, p.name_en
		 LIMIT $3`, likePrefix(query), query, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Place, error) {
		var p Place
		return p, r.Scan(&p.ID, &p.Name, &p.NameSi, &p.NameTa, &p.Kind, &p.ParentName, &p.Lat, &p.Lng)
	})
}

// PlaceWithin returns the place and every place inside it (Colombo and its suburbs). Empty when
// the place doesn't exist.
func (r *Repository) PlaceWithin(ctx context.Context, id int32) ([]int32, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		WITH RECURSIVE tree AS (
		    SELECT id FROM ref.places WHERE id = $1 AND is_active
		    UNION -- not ALL: a parent loop would otherwise never end
		    SELECT p.id FROM ref.places p JOIN tree ON p.parent_id = tree.id WHERE p.is_active)
		SELECT id FROM tree`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int32])
}

// Card is a person as shown on trips (a read model kept by this module).
type Card struct {
	UserID              uuid.UUID
	DisplayName         string
	Verified            bool
	DriverRatingAvg     *float64
	DriverRatingCount   int
	CustomerRatingAvg   *float64
	CustomerRatingCount int
	Version             int64 // newer versions replace older ones
}

// UpsertCard stores a person's card unless a newer one is already there.
func (r *Repository) UpsertCard(ctx context.Context, c Card) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO trips.user_cards (user_id, display_name, is_verified_driver, driver_rating_avg, driver_rating_count,
		                              customer_rating_avg, customer_rating_count, source_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (user_id) DO UPDATE
		   SET display_name = EXCLUDED.display_name, is_verified_driver = EXCLUDED.is_verified_driver,
		       driver_rating_avg = EXCLUDED.driver_rating_avg, driver_rating_count = EXCLUDED.driver_rating_count,
		       customer_rating_avg = EXCLUDED.customer_rating_avg, customer_rating_count = EXCLUDED.customer_rating_count,
		       source_version = EXCLUDED.source_version, updated_at = now()
		 WHERE trips.user_cards.source_version <= EXCLUDED.source_version`,
		c.UserID, c.DisplayName, c.Verified, c.DriverRatingAvg, c.DriverRatingCount, c.CustomerRatingAvg, c.CustomerRatingCount, c.Version)
	return err
}

// Endpoint is a trip's or booking's origin, destination, pickup or drop-off.
type Endpoint struct {
	PlaceID  *int32
	Label    string
	Lat, Lng float64
}

// Seat is one seat of a trip.
type Seat struct {
	No       int
	Label    string
	Row, Col int
	Bookable bool
	Taken    bool // read only: held or confirmed by a booking
}

// Cursor is the position after the last item of a page.
type Cursor struct {
	At time.Time
	ID uuid.UUID
}

// Emit adds an event to the transactional outbox; it is published after the transaction commits.
// Payloads carry ids only, never personal data.
func (r *Repository) Emit(ctx context.Context, aggregateType string, aggregateID uuid.UUID, eventType string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO platform.outbox_events (module, aggregate_type, aggregate_id, event_type, ordering_key, payload)
		VALUES ('trips', $1, $2, $3, $4, $5)`, aggregateType, aggregateID, eventType, aggregateID.String(), raw)
	return err
}
