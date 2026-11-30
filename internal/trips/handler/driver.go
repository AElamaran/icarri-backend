package handler

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/trips/service"
)

func driverTripSummary(t service.Trip) api.DriverTripSummary {
	return api.DriverTripSummary{
		Id: t.ID, TripRef: t.Ref, Kind: api.DriverTripSummaryKind(t.Kind), Status: api.TripStatus(t.Status),
		DisplayStatus: api.DriverTripSummaryDisplayStatus(service.DisplayStatus(t)), Origin: location(t.Origin), Destination: location(t.Destination),
		DepartureAt: t.DepartureAt.UTC(), Vehicle: vehicleSummary(t), PricePerSeat: money(t.Price, t.Currency),
		SeatsTotal: t.SeatsTotal, SeatsBooked: t.SeatsTotal - t.SeatsAvailable, SeatsAvailable: t.SeatsAvailable,
	}
}

func passenger(p service.Passenger) api.Passenger {
	out := api.Passenger{
		BookingId: p.ID, BookingRef: p.Ref, DisplayName: service.ShortName(p.Customer.DisplayName), Initials: service.Initials(p.Customer.DisplayName),
		Phone: p.Phone, RatingAvg: p.Customer.CustomerRatingAvg, SeatLabels: p.SeatLabels, SeatCount: p.SeatCount,
		Pickup: optLocation(p.Pickup), Dropoff: optLocation(p.Dropoff), Status: api.BookingStatus(p.Status),
		FareTotal: money(p.Total, p.Currency), Payment: payment(p.Booking), AllowedActions: make([]api.PassengerAllowedActions, len(p.Actions)),
		ConversationId: p.ConversationID,
	}
	for i, a := range p.Actions {
		out.AllowedActions[i] = api.PassengerAllowedActions(a)
	}
	return out
}

// DriverTripAPI is a driver's trip in the contract's shape (dispatch answers an accepted offer with it).
func DriverTripAPI(d service.DriverTrip) api.DriverTrip { return driverTrip(d) }

func driverTrip(d service.DriverTrip) api.DriverTrip {
	s := driverTripSummary(d.Trip)
	out := api.DriverTrip{
		Id: s.Id, TripRef: s.TripRef, Kind: api.DriverTripKind(s.Kind), Status: s.Status, DisplayStatus: api.DriverTripDisplayStatus(s.DisplayStatus),
		Origin: s.Origin, Destination: s.Destination, DepartureAt: s.DepartureAt, EstArrivalAt: d.EstArrivalAt.UTC(), Vehicle: s.Vehicle,
		PricePerSeat: s.PricePerSeat, SeatsTotal: s.SeatsTotal, SeatsBooked: s.SeatsBooked, SeatsAvailable: s.SeatsAvailable, Notes: d.Notes,
		Passengers: make([]api.Passenger, len(d.Passengers)), AllowedActions: make([]api.DriverTripAllowedActions, len(d.Actions)),
		StartedAt: utc(d.StartedAt), CompletedAt: utc(d.CompletedAt), CancelledAt: utc(d.CancelledAt), CancelReason: d.CancelReason,
	}
	if d.Seats != nil {
		out.SeatMap = seatMap(d.Trip, d.Seats)
	}
	for i, p := range d.Passengers {
		out.Passengers[i] = passenger(p)
	}
	for i, a := range d.Actions {
		out.AllowedActions[i] = api.DriverTripAllowedActions(a)
	}
	return out
}

func (h *Handler) postTrip(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	var in api.TripCreateInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	t, err := h.svc.PostTrip(c.Request().Context(), me, service.NewTrip{
		VehicleID: in.VehicleId, Origin: *fromInput(&in.Origin), Destination: *fromInput(&in.Destination),
		DepartureAt: in.DepartureAt, EstArrivalAt: in.EstArrivalAt, SeatsTotal: in.SeatsTotal,
		Price: in.PricePerSeat.AmountCents, Currency: in.PricePerSeat.Currency, Notes: in.Notes,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, driverTrip(t))
}

func (h *Handler) driverTrips(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	trips, next, err := h.svc.DriverTrips(c.Request().Context(), me, c.QueryParam("scope") == "past", limit(c), c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.DriverTripSummary, len(trips))
	for i, t := range trips {
		items[i] = driverTripSummary(t)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor(next)})
}

func (h *Handler) driverTrip(c echo.Context) error {
	return h.tripStep(h.svc.DriverTrip)(c)
}

// tripStep serves the driver's trip endpoints that take only the trip id.
func (h *Handler) tripStep(step func(ctx context.Context, driverID, tripID uuid.UUID) (service.DriverTrip, error)) echo.HandlerFunc {
	return func(c echo.Context) error {
		me, err := caller(c)
		if err != nil {
			return err
		}
		id, err := pathID(c, "tripId")
		if err != nil {
			return err
		}
		t, err := step(c.Request().Context(), me, id)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, driverTrip(t))
	}
}

func (h *Handler) cancelTrip(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := pathID(c, "tripId")
	if err != nil {
		return err
	}
	var in api.ReasonInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	t, err := h.svc.CancelTrip(c.Request().Context(), me, id, in.Reason)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, driverTrip(t))
}

// passengerStep serves the driver's per-passenger endpoints.
func (h *Handler) passengerStep(step func(ctx context.Context, driverID, bookingID uuid.UUID) (service.Passenger, error)) echo.HandlerFunc {
	return func(c echo.Context) error {
		me, err := caller(c)
		if err != nil {
			return err
		}
		id, err := pathID(c, "bookingId")
		if err != nil {
			return err
		}
		p, err := step(c.Request().Context(), me, id)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, passenger(p))
	}
}

func (h *Handler) paymentReceived(c echo.Context) error {
	key := c.Request().Header.Get("Idempotency-Key")
	return h.passengerStep(func(ctx context.Context, driverID, bookingID uuid.UUID) (service.Passenger, error) {
		return h.svc.ConfirmPaymentReceived(ctx, driverID, bookingID, key)
	})(c)
}
