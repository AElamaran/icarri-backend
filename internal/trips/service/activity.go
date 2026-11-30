package service

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// BookingFacts is what Recent Activity says about a booking (the activity projector).
type BookingFacts struct {
	ID           uuid.UUID
	TripID       uuid.UUID
	CustomerID   uuid.UUID
	DriverID     uuid.UUID
	Status       string
	From, To     string
	DepartureAt  time.Time
	SeatLabels   []string
	Total        int64
	Currency     string
	CustomerName string // the short name drivers see ("Ishan F.")
	DriverName   string // the display name customers see
}

// TripFacts is what Recent Activity says about a trip and its bookings.
type TripFacts struct {
	ID          uuid.UUID
	DriverID    uuid.UUID
	From, To    string
	DepartureAt time.Time
	Bookings    []BookingFacts
}

func bookingFacts(t Trip, b Booking) BookingFacts {
	return BookingFacts{
		ID: b.ID, TripID: t.ID, CustomerID: b.CustomerID, DriverID: t.DriverID, Status: b.Status,
		From: t.Origin.Label, To: t.Destination.Label, DepartureAt: t.DepartureAt, SeatLabels: b.SeatLabels,
		Total: b.Total, Currency: b.Currency, CustomerName: ShortName(b.Customer.DisplayName), DriverName: t.Driver.DisplayName,
	}
}

// BookingFacts describes a booking for Recent Activity.
func (s *Service) BookingFacts(ctx context.Context, bookingID uuid.UUID) (BookingFacts, error) {
	b, err := s.repo.Booking(ctx, bookingID)
	if err != nil {
		return BookingFacts{}, err
	}
	t, err := s.repo.Trip(ctx, b.TripID)
	if err != nil {
		return BookingFacts{}, err
	}
	return bookingFacts(t, b), nil
}

// TripFacts describes a trip and every booking on it for Recent Activity.
func (s *Service) TripFacts(ctx context.Context, tripID uuid.UUID) (TripFacts, error) {
	t, err := s.repo.Trip(ctx, tripID)
	if err != nil {
		return TripFacts{}, err
	}
	bookings, err := s.repo.TripBookings(ctx, tripID)
	if err != nil {
		return TripFacts{}, err
	}
	out := TripFacts{ID: t.ID, DriverID: t.DriverID, From: t.Origin.Label, To: t.Destination.Label, DepartureAt: t.DepartureAt,
		Bookings: make([]BookingFacts, len(bookings))}
	for i, b := range bookings {
		out.Bookings[i] = bookingFacts(t, b)
	}
	return out, nil
}
