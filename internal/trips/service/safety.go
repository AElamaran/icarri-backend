package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// Rating is a star rating someone gave on a booking.
type Rating struct {
	ID        uuid.UUID
	Stars     int
	Comment   *string
	CreatedAt time.Time
}

// Ratings is what trips needs from the reviews module. Reviews depends on trips, so it is set
// after both exist (UseRatings); until then bookings show no rating.
type Ratings interface {
	MyRating(ctx context.Context, bookingID, raterID uuid.UUID) (*Rating, error)
}

// UseRatings sets where ratings come from.
func (s *Service) UseRatings(r Ratings) { s.ratings = r }

// RatingWindow is how long after completion a booking can be rated (7 days).
const RatingWindow = 7 * 24 * time.Hour

func (s *Service) myRating(ctx context.Context, bookingID, raterID uuid.UUID) (*Rating, error) {
	if s.ratings == nil {
		return nil, nil
	}
	return s.ratings.MyRating(ctx, bookingID, raterID)
}

// rateable reports whether a booking may still be rated: completed in the last 7 days.
func (s *Service) rateable(b Booking) bool {
	return b.Status == "COMPLETED" && b.CompletedAt != nil && s.now().Sub(*b.CompletedAt) <= RatingWindow
}

// Parties are who is on a booking and where it stands.
type Parties = repository.Parties

// BookingParties returns a booking's customer, driver and status (reviews).
func (s *Service) BookingParties(ctx context.Context, bookingID uuid.UUID) (Parties, error) {
	p, err := s.repo.BookingParties(ctx, bookingID)
	if errors.Is(err, repository.ErrNotFound) {
		return Parties{}, problem.NotFound()
	}
	return p, err
}

// RefreshCard copies a person's card again after their name or ratings changed (reviews).
func (s *Service) RefreshCard(ctx context.Context, userID uuid.UUID) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error { return s.syncCard(ctx, userID) })
}

// SOS is an alert raised during a booking.
type SOS = repository.SOS

// EmergencyNumber is the police emergency number shown next to an SOS (Sri Lanka).
const EmergencyNumber = "119"

// RaiseSOS records an alert for the support team while a booking is active: by its customer, or
// by the driver of its trip. Others get 404.
func (s *Service) RaiseSOS(ctx context.Context, userID, bookingID uuid.UUID, asDriver bool, lat, lng *float64) (SOS, error) {
	if (lat == nil) != (lng == nil) || (lat != nil && (*lat < -90 || *lat > 90 || *lng < -180 || *lng > 180)) {
		return SOS{}, problem.Validation(problem.FieldError{Field: "location", Code: "range", Message: "Send a valid location."})
	}
	p, err := s.BookingParties(ctx, bookingID)
	if err != nil {
		return SOS{}, err
	}
	if (asDriver && p.DriverID != userID) || (!asDriver && p.CustomerID != userID) {
		return SOS{}, problem.NotFound()
	}
	if !in(p.Status, contactBooking...) {
		return SOS{}, problem.InvalidState("SOS is for active bookings. Call 119 in an emergency.")
	}
	var out SOS
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		if out, err = s.repo.CreateSOS(ctx, bookingID, userID, lat, lng); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "booking", bookingID, "sos.raised", map[string]any{"sos_id": out.ID, "booking_id": bookingID, "trip_id": p.TripID})
	})
	return out, err
}

// ActiveBooking returns the customer's next or current booking for Home, or nil.
func (s *Service) ActiveBooking(ctx context.Context, customerID uuid.UUID) (*BookingCard, error) {
	cards, _, err := s.CustomerBookings(ctx, customerID, false, 1, "")
	if err != nil || len(cards) == 0 {
		return nil, err
	}
	return &cards[0], nil
}

// NextTrip returns the driver's next live trip for Home, or nil.
func (s *Service) NextTrip(ctx context.Context, driverID uuid.UUID) (*Trip, error) {
	trips, _, err := s.DriverTrips(ctx, driverID, false, 1, "")
	if err != nil || len(trips) == 0 {
		return nil, err
	}
	return &trips[0], nil
}
