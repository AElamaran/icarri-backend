package main

import (
	"context"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/dispatch"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/trips"
)

// Stand-ins for the modules Home reads, for testing Home with Payments down.

type fakeMe struct{}

func (fakeMe) Me(_ context.Context, id uuid.UUID) (api.Me, error) {
	me := api.Me{Id: id, DisplayName: "Nimal Perera"}
	me.Modes.Customer, me.Modes.Driver = true, &api.DriverMode{Status: "APPROVED"}
	return me, nil
}

type noTrips struct{}

func (noTrips) ActiveBooking(context.Context, uuid.UUID) (*api.BookingCard, error)  { return nil, nil }
func (noTrips) NextTrip(context.Context, uuid.UUID) (*api.DriverTripSummary, error) { return nil, nil }

type noDispatch struct{}

func (noDispatch) ActiveRequest(context.Context, uuid.UUID) (*api.CustomerRideRequest, error) {
	return nil, nil
}
func (noDispatch) DriverState(context.Context, uuid.UUID) (bool, int, error) { return false, 0, nil }

func (noTrips) BookingFacts(context.Context, uuid.UUID) (trips.BookingFacts, error) {
	return trips.BookingFacts{}, nil
}
func (noTrips) TripFacts(context.Context, uuid.UUID) (trips.TripFacts, error) {
	return trips.TripFacts{}, nil
}
func (noDispatch) RequestFacts(context.Context, uuid.UUID) (dispatch.RequestFacts, error) {
	return dispatch.RequestFacts{}, nil
}
