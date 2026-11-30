package service

import (
	"context"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/activity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/outbox"
	"github.com/icarri/icarri-backend/internal/trips"
)

// ProjectorName is the projector's consumer name in platform.processed_events.
const ProjectorName = "activity.feed_projector"

// Projector builds Recent Activity from outbox events (docs/specs/shared/background-jobs.md).
// Items are built from the event and the booking, trip or request as it is now; the payload
// carries ids only. It runs in the relay's transaction, and the database keeps one item per user
// and event, so a redelivered event adds nothing.
type Projector struct{ s *Service }

// Projector returns the consumer the outbox relay calls.
func (s *Service) Projector() *Projector { return &Projector{s: s} }

// Name implements outbox.Consumer.
func (p *Projector) Name() string { return ProjectorName }

type payload struct {
	BookingID         uuid.UUID   `json:"booking_id"`
	TripID            uuid.UUID   `json:"trip_id"`
	RideRequestID     *uuid.UUID  `json:"ride_request_id"`
	By                string      `json:"by"`
	CancelledBookings []uuid.UUID `json:"cancelled_bookings"`
}

// Handle implements outbox.Consumer; events it doesn't describe add nothing.
func (p *Projector) Handle(ctx context.Context, e outbox.Event) error {
	switch e.Type {
	case "booking.confirmed", "booking.cancelled", "booking.no_show", "booking.payment_paid", "booking.cash_collected",
		"trip.cancelled", "trip.completed", "ride_request.no_driver_found":
	default:
		return nil
	}
	var pl payload
	if err := e.Decode(&pl); err != nil {
		return err
	}
	switch e.Type {
	case "trip.cancelled", "trip.completed":
		t, err := p.s.deps.Trips.TripFacts(ctx, pl.TripID)
		if err != nil {
			return err
		}
		return p.trip(ctx, e, t, pl)
	case "ride_request.no_driver_found":
		r, err := p.s.deps.Dispatch.RequestFacts(ctx, e.AggregateID)
		if err != nil {
			return err
		}
		return p.add(ctx, e, r.CustomerID, "NO_DRIVER_FOUND", map[string]string{"from": r.From, "to": r.To}, "RIDE_REQUEST", r.ID, "")
	}
	b, err := p.s.deps.Trips.BookingFacts(ctx, pl.BookingID)
	if err != nil {
		return err
	}
	return p.booking(ctx, e, b, pl)
}

func (p *Projector) booking(ctx context.Context, e outbox.Event, b trips.BookingFacts, pl payload) error {
	route := params(b.From, b.To, b)
	switch e.Type {
	case "booking.confirmed":
		if pl.RideRequestID != nil {
			return p.add(ctx, e, b.CustomerID, "RIDE_ACCEPTED", with(route, "name", b.DriverName), "BOOKING", b.ID, "TRACK")
		}
		seats := with(route, "seats", strings.Join(b.SeatLabels, ", "))
		if err := p.add(ctx, e, b.CustomerID, "BOOKING_CONFIRMED", seats, "BOOKING", b.ID, "TRACK"); err != nil {
			return err
		}
		return p.add(ctx, e, b.DriverID, "SEAT_BOOKED", with(seats, "name", b.CustomerName), "TRIP", b.TripID, "VIEW")
	case "booking.cancelled":
		if pl.By != "CUSTOMER" {
			return nil // a driver's or staff cancel arrives as trip.cancelled
		}
		if err := p.add(ctx, e, b.CustomerID, "BOOKING_CANCELLED", route, "BOOKING", b.ID, "VIEW"); err != nil {
			return err
		}
		return p.add(ctx, e, b.DriverID, "PASSENGER_CANCELLED", with(route, "name", b.CustomerName), "TRIP", b.TripID, "VIEW")
	case "booking.no_show":
		return p.add(ctx, e, b.CustomerID, "BOOKING_NO_SHOW", route, "BOOKING", b.ID, "VIEW")
	case "booking.payment_paid", "booking.cash_collected":
		paid := with(with(route, "amount_cents", strconv.FormatInt(b.Total, 10)), "currency", b.Currency)
		if err := p.add(ctx, e, b.CustomerID, "PAYMENT_MADE", paid, "BOOKING", b.ID, "VIEW_RECEIPT"); err != nil {
			return err
		}
		if e.Type == "booking.cash_collected" {
			return p.add(ctx, e, b.DriverID, "PAYMENT_RECEIVED", with(paid, "name", b.CustomerName), "TRIP", b.TripID, "VIEW")
		}
	}
	return nil
}

func (p *Projector) trip(ctx context.Context, e outbox.Event, t trips.TripFacts, pl payload) error {
	route := map[string]string{"from": t.From, "to": t.To, "date": lktime.Today(t.DepartureAt).Format("2006-01-02")}
	if e.Type == "trip.cancelled" {
		for _, b := range t.Bookings {
			if containsID(pl.CancelledBookings, b.ID) {
				if err := p.add(ctx, e, b.CustomerID, "TRIP_CANCELLED", route, "BOOKING", b.ID, "VIEW"); err != nil {
					return err
				}
			}
		}
		return p.add(ctx, e, t.DriverID, "TRIP_CANCELLED", route, "TRIP", t.ID, "VIEW")
	}
	done := 0
	for _, b := range t.Bookings {
		if b.Status != "COMPLETED" {
			continue
		}
		done++
		if err := p.add(ctx, e, b.CustomerID, "RIDE_COMPLETED", route, "BOOKING", b.ID, "RATE"); err != nil {
			return err
		}
	}
	return p.add(ctx, e, t.DriverID, "TRIP_COMPLETED", with(route, "passengers", strconv.Itoa(done)), "TRIP", t.ID, "VIEW")
}

func (p *Projector) add(ctx context.Context, e outbox.Event, userID uuid.UUID, kind string, params map[string]string, subjectType string, subjectID uuid.UUID, action string) error {
	it := repository.Item{Type: kind, TitleKey: "activity." + strings.ToLower(kind), TitleParams: params,
		SubjectType: subjectType, SubjectID: subjectID, OccurredAt: e.OccurredAt}
	if action != "" {
		it.Action = &action
	}
	return p.s.repo.AddItem(ctx, userID, e.ID, it)
}

func params(from, to string, b trips.BookingFacts) map[string]string {
	return map[string]string{"from": from, "to": to, "date": lktime.Today(b.DepartureAt).Format("2006-01-02")}
}

// with returns a copy of m with one more parameter.
func with(m map[string]string, k, v string) map[string]string {
	out := make(map[string]string, len(m)+1)
	for a, b := range m {
		out[a] = b
	}
	out[k] = v
	return out
}

func containsID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// Anonymise deletes the user's Recent Activity (derived data).
func (s *Service) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return s.repo.Anonymise(ctx, userID)
}
