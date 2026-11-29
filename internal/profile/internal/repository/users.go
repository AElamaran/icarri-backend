package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// NamedUser is a user found by name.
type NamedUser struct {
	UserID    uuid.UUID
	FullName  string
	CreatedAt time.Time // the profile's; the page position
}

// UsersByName returns users whose full name contains part, oldest profile first.
func (r *Repository) UsersByName(ctx context.Context, part string, after *Cursor, limit int) ([]NamedUser, error) {
	var at *time.Time
	var id *uuid.UUID
	if after != nil {
		at, id = &after.At, &after.ID
	}
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT user_id, full_name, created_at FROM profile.user_profiles
		 WHERE full_name ILIKE $1
		   AND ($2::timestamptz IS NULL OR (created_at, user_id) > ($2, $3::uuid))
		 ORDER BY created_at, user_id LIMIT $4`, "%"+likeEscape(part)+"%", at, id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (NamedUser, error) {
		var u NamedUser
		return u, r.Scan(&u.UserID, &u.FullName, &u.CreatedAt)
	})
}

// UserFacts are what staff see of a user's profile.
type UserFacts struct {
	FullName       string
	CompletedCount int
	CancelledCount int
	NoShowCount    int
	CashAllowed    bool
	DriverStatus   *string
}

// UserFacts returns a user's profile facts, or ErrNotFound before they have saved their name.
func (r *Repository) UserFacts(ctx context.Context, userID uuid.UUID) (UserFacts, error) {
	var f UserFacts
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT up.full_name, coalesce(cp.completed_booking_count, 0), coalesce(cp.cancelled_booking_count, 0),
		       coalesce(cp.no_show_count, 0), coalesce(cp.cash_payment_allowed, true), dp.status
		  FROM profile.user_profiles up
		  LEFT JOIN profile.customer_profiles cp ON cp.user_id = up.user_id
		  LEFT JOIN profile.driver_profiles dp ON dp.user_id = up.user_id
		 WHERE up.user_id = $1`, userID).Scan(&f.FullName, &f.CompletedCount, &f.CancelledCount, &f.NoShowCount, &f.CashAllowed,
		&f.DriverStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserFacts{}, ErrNotFound
	}
	return f, err
}
