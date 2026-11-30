package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/lktime"
)

// Chats keeps each booking's conversation between its customer and driver (the chat module; it
// depends on trips, so it is linked after both exist with UseChats). The calls join the caller's
// transaction, so a booking and its conversation start together.
type Chats interface {
	// OpenBookingChat opens the booking's conversation; it does nothing if one exists.
	OpenBookingChat(ctx context.Context, bookingID, customerID, driverID uuid.UUID) error
	// EndBookingChats says the bookings ended (completed, cancelled or no-show), so their
	// conversations close a while later.
	EndBookingChats(ctx context.Context, bookingIDs []uuid.UUID, endedAt time.Time) error
	// BookingConversations maps bookings to their conversations.
	BookingConversations(ctx context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error)
}

// UseChats sets where bookings keep their conversations.
func (s *Service) UseChats(c Chats) { s.chats = c }

func (s *Service) openChat(ctx context.Context, bookingID, customerID, driverID uuid.UUID) error {
	if s.chats == nil {
		return nil
	}
	return s.chats.OpenBookingChat(ctx, bookingID, customerID, driverID)
}

func (s *Service) endChats(ctx context.Context, bookingIDs ...uuid.UUID) error {
	if s.chats == nil || len(bookingIDs) == 0 {
		return nil
	}
	return s.chats.EndBookingChats(ctx, bookingIDs, s.now())
}

// conversation returns the booking's conversation id, or nil when it has none.
func (s *Service) conversation(ctx context.Context, bookingID uuid.UUID) (*uuid.UUID, error) {
	if s.chats == nil {
		return nil, nil
	}
	ids, err := s.chats.BookingConversations(ctx, []uuid.UUID{bookingID})
	if err != nil {
		return nil, err
	}
	if id, ok := ids[bookingID]; ok {
		return &id, nil
	}
	return nil, nil
}

// BookingChat is how a booking appears in chat: its reference, a title, and each side's name as
// the other side sees it (drivers by display name, customers by short name, as on bookings).
type BookingChat struct {
	Ref              string
	Title            string // "Colombo → Kandy · Sep 3"
	CustomerName     string
	CustomerInitials string
	DriverName       string
	DriverInitials   string
}

// BookingChats describes bookings for the chat list; unknown ids are left out.
func (s *Service) BookingChats(ctx context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]BookingChat, error) {
	bookings, err := s.repo.BookingsByID(ctx, bookingIDs)
	if err != nil {
		return nil, err
	}
	tripIDs := make([]uuid.UUID, 0, len(bookings))
	for _, b := range bookings {
		tripIDs = append(tripIDs, b.TripID)
	}
	trips, err := s.repo.TripsByID(ctx, tripIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]BookingChat, len(bookings))
	for id, b := range bookings {
		t, ok := trips[b.TripID]
		if !ok {
			continue
		}
		out[id] = BookingChat{
			Ref: b.Ref, Title: RouteLabel(t) + " · " + t.DepartureAt.In(lktime.Zone).Format("Jan 2"),
			CustomerName: ShortName(b.Customer.DisplayName), CustomerInitials: Initials(b.Customer.DisplayName),
			DriverName: t.Driver.DisplayName, DriverInitials: Initials(t.Driver.DisplayName),
		}
	}
	return out, nil
}
