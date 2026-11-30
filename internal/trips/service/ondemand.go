package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// OnDemand is an accepted ride request to turn into a trip and its booking (spec REQ).
type OnDemand struct {
	RequestID     uuid.UUID
	DriverID      uuid.UUID
	CustomerID    uuid.UUID
	Vehicle       fleet.TripVehicle
	Pickup        Endpoint
	Dropoff       Endpoint
	DepartureAt   time.Time // the scheduled time, or now
	Fare          int64     // the agreed fare for the whole ride
	Currency      string
	PaymentMethod string
}

// CreateOnDemand creates the ON_DEMAND trip and the customer's CONFIRMED booking for an accepted
// request; it joins the caller's transaction. The ride is hired whole, so the booking is one unit
// at the agreed fare (a per-seat split could leave cents over). 409 trip_overlap when the driver
// has a posted trip at that time.
func (s *Service) CreateOnDemand(ctx context.Context, o OnDemand) (tripID, bookingID uuid.UUID, err error) {
	arrival := o.DepartureAt.Add(time.Duration(Distance(o.Pickup, o.Dropoff)/s.cfg.SpeedKmh*float64(time.Hour)) + s.cfg.ArrivalBuffer)
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		for _, person := range []uuid.UUID{o.DriverID, o.CustomerID} {
			if err := s.syncCard(ctx, person); err != nil {
				return err
			}
		}
		request := o.RequestID
		var err error
		tripID, err = s.repo.CreateTrip(ctx, repository.NewTrip{
			Ref: newRef("TR"), DriverID: o.DriverID, VehicleID: o.Vehicle.ID, VehicleType: o.Vehicle.TypeCode,
			VehicleName: o.Vehicle.DisplayName, PlateNo: o.Vehicle.PlateNo, Origin: o.Pickup, Destination: o.Dropoff,
			DepartureAt: o.DepartureAt, EstArrivalAt: arrival, Price: o.Fare, Currency: o.Currency,
			Seats: []repository.Seat{{No: 1, Label: "1", Row: 1, Col: 1, Bookable: true}}, FromRequest: &request,
		})
		if err != nil {
			return err
		}
		bookingID, err = s.repo.CreateBooking(ctx, repository.NewBooking{
			Ref: newRef("BK"), TripID: tripID, CustomerID: o.CustomerID, SeatNos: []int{1}, Pickup: &o.Pickup, Dropoff: &o.Dropoff,
			Price: o.Fare, Currency: o.Currency, PaymentMethod: o.PaymentMethod, IdempotencyKey: "ride-request:" + o.RequestID.String(),
		})
		if err != nil {
			return err
		}
		if err := s.openChat(ctx, bookingID, o.CustomerID, o.DriverID); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "booking", bookingID, "booking.confirmed", map[string]any{"booking_id": bookingID, "trip_id": tripID, "ride_request_id": o.RequestID})
	})
	if errors.Is(err, repository.ErrOverlap) {
		return uuid.Nil, uuid.Nil, problem.Conflict(problem.CodeTripOverlap, "You have a trip at that time.")
	}
	return tripID, bookingID, err
}

// DriverBusy reports whether the driver is on a trip or has an accepted ride to do.
func (s *Service) DriverBusy(ctx context.Context, driverID uuid.UUID) (bool, error) {
	return s.repo.DriverBusy(ctx, driverID)
}
