// Package service holds the reviews module's business rules (BOOK-18 and the driver's side):
// after a completed booking, the customer rates the driver and the driver rates the customer,
// once each, within 7 days; the ratee's average follows at once.
package service

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/reviews/internal/repository"
	"github.com/icarri/icarri-backend/internal/trips"
)

// Repository is the storage the service needs.
type Repository interface {
	CreateRating(ctx context.Context, n repository.Rating) (repository.Rating, error)
	Rating(ctx context.Context, bookingID, raterID uuid.UUID) (repository.Rating, error)
	Average(ctx context.Context, rateeID uuid.UUID, role string) (*float64, int, error)
	Emit(ctx context.Context, aggregateType string, aggregateID uuid.UUID, eventType string, payload any) error
	Anonymise(ctx context.Context, userID uuid.UUID) error
}

// Bookings is what reviews needs from the trips module.
type Bookings interface {
	BookingParties(ctx context.Context, bookingID uuid.UUID) (trips.Parties, error)
	RefreshCard(ctx context.Context, userID uuid.UUID) error
}

// People is what reviews needs from the profile module.
type People interface {
	SetRating(ctx context.Context, userID uuid.UUID, role string, avg *float64, count int) error
}

// Service is the reviews module's business logic.
type Service struct {
	tx       db.Transactor
	repo     Repository
	bookings Bookings
	people   People
	now      func() time.Time
}

// New returns the service.
func New(tx db.Transactor, repo Repository, bookings Bookings, people People) *Service {
	return &Service{tx: tx, repo: repo, bookings: bookings, people: people, now: time.Now}
}

// Rating is one star rating.
type Rating = repository.Rating

// Rate rates the other party of a completed booking: a customer rates the driver
// (asDriver false), a driver rates the customer (asDriver true). Someone else's booking is 404;
// a booking that isn't completed, or completed more than 7 days ago, is 409 invalid_state; a
// second rating is 409 conflict (BOOK-18).
func (s *Service) Rate(ctx context.Context, raterID, bookingID uuid.UUID, asDriver bool, stars int, comment *string) (Rating, error) {
	if stars < 1 || stars > 5 {
		return Rating{}, problem.Validation(problem.FieldError{Field: "stars", Code: "range", Message: "Choose 1 to 5 stars."})
	}
	if comment != nil {
		c := strings.TrimSpace(*comment)
		if utf8.RuneCountInString(c) > 1000 {
			return Rating{}, problem.Validation(problem.FieldError{Field: "comment", Code: "length", Message: "Use up to 1,000 characters."})
		}
		if comment = &c; c == "" {
			comment = nil
		}
	}
	p, err := s.bookings.BookingParties(ctx, bookingID)
	if err != nil {
		return Rating{}, err
	}
	ratee, role := p.DriverID, "DRIVER"
	if asDriver {
		ratee, role = p.CustomerID, "CUSTOMER"
	}
	if (asDriver && p.DriverID != raterID) || (!asDriver && p.CustomerID != raterID) {
		return Rating{}, problem.NotFound()
	}
	if p.Status != "COMPLETED" || p.CompletedAt == nil {
		return Rating{}, problem.InvalidState("You can rate a ride once it is completed.")
	}
	if s.now().Sub(*p.CompletedAt) > trips.RatingWindow {
		return Rating{}, problem.InvalidState("Ratings close 7 days after the ride.")
	}
	var out Rating
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		out, err = s.repo.CreateRating(ctx, Rating{BookingID: bookingID, RaterID: raterID, RateeID: ratee, RateeRole: role, Stars: stars, Comment: comment})
		if err != nil {
			return err
		}
		avg, n, err := s.repo.Average(ctx, ratee, role)
		if err != nil {
			return err
		}
		if err := s.people.SetRating(ctx, ratee, role, avg, n); err != nil {
			return err
		}
		if err := s.bookings.RefreshCard(ctx, ratee); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "rating", out.ID, "rating.created", map[string]any{"rating_id": out.ID, "booking_id": bookingID, "role": role})
	})
	if errors.Is(err, repository.ErrDuplicate) {
		return Rating{}, problem.Conflict(problem.CodeConflict, "You have already rated this ride.")
	}
	return out, err
}

// MyRating returns the rater's rating on a booking, or nil (trips shows it on the booking).
func (s *Service) MyRating(ctx context.Context, bookingID, raterID uuid.UUID) (*trips.Rating, error) {
	r, err := s.repo.Rating(ctx, bookingID, raterID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &trips.Rating{ID: r.ID, Stars: r.Stars, Comment: r.Comment, CreatedAt: r.CreatedAt}, nil
}

// Anonymise removes the comments the user wrote; the stars stay.
func (s *Service) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error { return s.repo.Anonymise(ctx, userID) })
}
