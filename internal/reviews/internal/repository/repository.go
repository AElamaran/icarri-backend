// Package repository is the reviews module's database access: star ratings after a booking.
// Only the reviews module can import it. Every query is parameterised (ADR 0007). The database
// allows one rating per booking and rater, 1 to 5 stars, and nobody rating themselves.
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
	ErrNotFound  = errors.New("reviews: not found")
	ErrDuplicate = errors.New("reviews: already rated")
)

// Repository implements the reviews service's storage on PostgreSQL.
type Repository struct{ pool *pgxpool.Pool }

// New returns a Repository.
func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// Rating is one star rating.
type Rating struct {
	ID        uuid.UUID
	BookingID uuid.UUID
	RaterID   uuid.UUID
	RateeID   uuid.UUID
	RateeRole string // DRIVER or CUSTOMER
	Stars     int
	Comment   *string
	CreatedAt time.Time
}

const ratingColumns = `id, booking_id, rater_user_id, ratee_user_id, ratee_role, stars, comment, created_at`

func scanRating(row pgx.Row) (Rating, error) {
	var r Rating
	err := row.Scan(&r.ID, &r.BookingID, &r.RaterID, &r.RateeID, &r.RateeRole, &r.Stars, &r.Comment, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rating{}, ErrNotFound
	}
	return r, err
}

// CreateRating stores a rating. ErrDuplicate when the rater already rated the booking.
func (r *Repository) CreateRating(ctx context.Context, n Rating) (Rating, error) {
	out, err := scanRating(db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO reviews.ratings (booking_id, rater_user_id, ratee_user_id, ratee_role, stars, comment)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+ratingColumns, n.BookingID, n.RaterID, n.RateeID, n.RateeRole, n.Stars, n.Comment))
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "ratings_once_key" {
		return Rating{}, ErrDuplicate
	}
	return out, err
}

// Rating returns the rater's rating on a booking, or ErrNotFound.
func (r *Repository) Rating(ctx context.Context, bookingID, raterID uuid.UUID) (Rating, error) {
	return scanRating(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+ratingColumns+` FROM reviews.ratings WHERE booking_id = $1 AND rater_user_id = $2`, bookingID, raterID))
}

// Average returns a person's published average and count in a role (nil average when none).
func (r *Repository) Average(ctx context.Context, rateeID uuid.UUID, role string) (*float64, int, error) {
	var avg *float64
	var n int
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT round(avg(stars), 2)::float8, count(*)::integer FROM reviews.ratings
		 WHERE ratee_user_id = $1 AND ratee_role = $2 AND status = 'PUBLISHED'`, rateeID, role).Scan(&avg, &n)
	return avg, n, err
}

// Emit adds an event to the transactional outbox. Payloads carry ids only.
func (r *Repository) Emit(ctx context.Context, aggregateType string, aggregateID uuid.UUID, eventType string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO platform.outbox_events (module, aggregate_type, aggregate_id, event_type, ordering_key, payload)
		VALUES ('reviews', $1, $2, $3, $4, $5)`, aggregateType, aggregateID, eventType, aggregateID.String(), raw)
	return err
}

// Anonymise removes the comments the user wrote; the stars stay, so averages don't change.
func (r *Repository) Anonymise(ctx context.Context, userID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE reviews.ratings SET comment = NULL WHERE rater_user_id = $1 AND comment IS NOT NULL`, userID)
	return err
}
