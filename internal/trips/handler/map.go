// Package handler is the trips module's HTTP layer: Find a Ride and bookings for customers,
// posting and running trips for drivers, and the places lookup. It maps between the contract's
// types and the service; no rules, no SQL.
package handler

import (
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/trips/service"
)

func caller(c echo.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

// pathID reads an id from the path; a malformed one is simply not found.
func pathID(c echo.Context, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		return uuid.Nil, problem.NotFound()
	}
	return id, nil
}

func limit(c echo.Context) int {
	n, _ := strconv.Atoi(c.QueryParam("limit"))
	return n
}

func nextCursor(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func money(cents int64, currency string) api.Money {
	return api.Money{AmountCents: cents, Currency: currency}
}

func location(e service.Endpoint) api.Location {
	return api.Location{Label: e.Label, PlaceId: e.PlaceID, Lat: e.Lat, Lng: e.Lng}
}

func optLocation(e *service.Endpoint) *api.Location {
	if e == nil {
		return nil
	}
	l := location(*e)
	return &l
}

func fromInput(in *api.LocationInput) *service.Endpoint {
	if in == nil {
		return nil
	}
	return &service.Endpoint{Label: in.Label, PlaceID: in.PlaceId, Lat: in.Lat, Lng: in.Lng}
}

func driverCard(t service.Trip) api.PersonCard {
	return api.PersonCard{
		UserId: t.DriverID, DisplayName: t.Driver.DisplayName, Initials: service.Initials(t.Driver.DisplayName),
		RatingAvg: t.Driver.DriverRatingAvg, RatingCount: t.Driver.DriverRatingCount, Verified: t.Driver.Verified,
	}
}

func vehicleSummary(t service.Trip) api.VehicleSummary {
	return api.VehicleSummary{VehicleType: api.VehicleTypeCode(t.VehicleType), DisplayName: t.VehicleName, PlateNo: t.PlateNo}
}

func payment(b service.Booking) api.PaymentInfo {
	p := api.PaymentInfo{Method: api.PaymentMethod(b.PaymentMethod), Status: api.PaymentStatus(b.PaymentStatus)}
	if b.PaymentStatus == "PAID" || b.PaymentStatus == "CASH_COLLECTED" {
		// The booking keeps no payment time; completion is when it was settled.
		p.PaidAt = utc(b.CompletedAt)
	}
	return p
}

func seatMap(t service.Trip, seats []service.Seat) *api.SeatMap {
	m := &api.SeatMap{TripId: t.ID, Seats: make([]api.Seat, len(seats))}
	for i, s := range seats {
		m.Seats[i] = api.Seat{SeatNo: s.No, Label: s.Label, Row: s.Row, Col: s.Col, State: api.SeatState(service.SeatState(s))}
		m.Rows, m.Cols = max(m.Rows, s.Row), max(m.Cols, s.Col)
	}
	return m
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
