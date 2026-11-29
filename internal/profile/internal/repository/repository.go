// Package repository is the profile module's database access: user, customer and driver profiles.
// Only the profile module can import it. Every query is parameterised (ADR 0007).
package repository

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// ErrNotFound is returned when a row doesn't exist.
var ErrNotFound = errors.New("profile: not found")

// Repository implements the profile service's storage on PostgreSQL.
type Repository struct{ pool *pgxpool.Pool }

// New returns a Repository.
func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// Names are a user's names.
type Names struct {
	FullName      string
	PreferredName *string
}

// Names returns the user's names, or ErrNotFound before the profile is complete.
func (r *Repository) Names(ctx context.Context, userID uuid.UUID) (Names, error) {
	var n Names
	err := db.Q(ctx, r.pool).QueryRow(ctx,
		`SELECT full_name, preferred_name FROM profile.user_profiles WHERE user_id = $1`, userID).Scan(&n.FullName, &n.PreferredName)
	if errors.Is(err, pgx.ErrNoRows) {
		return Names{}, ErrNotFound
	}
	return n, err
}

// CreateProfile completes a profile: the user profile and the customer profile.
func (r *Repository) CreateProfile(ctx context.Context, userID uuid.UUID, n Names) error {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx,
		`INSERT INTO profile.user_profiles (user_id, full_name, preferred_name) VALUES ($1, $2, $3)`,
		userID, n.FullName, n.PreferredName); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `INSERT INTO profile.customer_profiles (user_id) VALUES ($1)`, userID)
	return err
}

// UpdateNames changes the names; nil fullName keeps it, setPreferred decides whether
// preferredName (possibly nil, to clear) is written.
func (r *Repository) UpdateNames(ctx context.Context, userID uuid.UUID, fullName *string, setPreferred bool, preferred *string) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE profile.user_profiles
		   SET full_name = coalesce($2, full_name),
		       preferred_name = CASE WHEN $3 THEN $4 ELSE preferred_name END
		 WHERE user_id = $1`, userID, fullName, setPreferred, preferred)
	return err
}

// Customer is the customer profile.
type Customer struct {
	RatingAvg          *float64
	RatingCount        int
	CashPaymentAllowed bool // switched off after repeated cash no-shows
}

// Customer returns the customer profile, or ErrNotFound.
func (r *Repository) Customer(ctx context.Context, userID uuid.UUID) (Customer, error) {
	var c Customer
	err := db.Q(ctx, r.pool).QueryRow(ctx,
		`SELECT rating_avg::float8, rating_count, cash_payment_allowed FROM profile.customer_profiles WHERE user_id = $1`, userID).Scan(&c.RatingAvg, &c.RatingCount, &c.CashPaymentAllowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return Customer{}, ErrNotFound
	}
	return c, err
}

// Driver is the driver profile.
type Driver struct {
	Status       string
	OperatorKind string
	BusinessName *string
	RatingAvg    *float64
	RatingCount  int
}

// Driver returns the driver profile, or ErrNotFound.
func (r *Repository) Driver(ctx context.Context, userID uuid.UUID) (Driver, error) {
	var d Driver
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT status, operator_kind, business_name, rating_avg::float8, rating_count
		  FROM profile.driver_profiles WHERE user_id = $1`, userID).Scan(
		&d.Status, &d.OperatorKind, &d.BusinessName, &d.RatingAvg, &d.RatingCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return Driver{}, ErrNotFound
	}
	return d, err
}

// CreateDriver starts a driver profile in ONBOARDING.
func (r *Repository) CreateDriver(ctx context.Context, userID uuid.UUID, operatorKind string, businessName *string) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO profile.driver_profiles (user_id, operator_kind, business_name) VALUES ($1, $2, $3)`,
		userID, operatorKind, businessName)
	return err
}

// SetRating stores a person's average rating as a driver or as a customer.
func (r *Repository) SetRating(ctx context.Context, userID uuid.UUID, role string, avg *float64, count int) error {
	table := "profile.customer_profiles"
	if role == "DRIVER" {
		table = "profile.driver_profiles"
	}
	// The table name comes from the fixed choice above, never from input.
	_, err := db.Q(ctx, r.pool).Exec(ctx, `UPDATE `+table+` SET rating_avg = $2, rating_count = $3 WHERE user_id = $1`, userID, avg, count)
	return err
}

// IDVerified reports whether the user has an approved NIC.
func (r *Repository) IDVerified(ctx context.Context, userID uuid.UUID) (bool, error) {
	var ok bool
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM profile.driver_documents
		                WHERE driver_user_id = $1 AND document_type_code = 'NIC' AND status = 'APPROVED')`, userID).Scan(&ok)
	return ok, err
}
