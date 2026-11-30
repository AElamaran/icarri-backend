package handler

import (
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/trips/service"
)

// Handler serves the trips endpoints.
type Handler struct{ svc *service.Service }

// New returns the handler.
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// Register adds the routes. Driver routes need an approved driver profile (TRIP-15).
func (h *Handler) Register(g httpx.Groups) {
	g.Ref.GET("/places", h.places)

	g.Customer.GET("/trips", h.search)
	g.Customer.GET("/trips/:tripId", h.trip)
	g.Customer.GET("/trips/:tripId/seats", h.seats)
	g.Customer.POST("/bookings", h.book, g.Idempotent)
	g.Customer.GET("/bookings", h.bookings)
	g.Customer.GET("/bookings/:bookingId", h.booking)
	g.Customer.POST("/bookings/:bookingId/cancel", h.cancelBooking)
	g.Customer.POST("/bookings/:bookingId/pay", h.pay, g.Idempotent)
	g.Customer.POST("/bookings/:bookingId/sos", h.sos(false))

	approved := g.ApprovedDriver
	g.Driver.POST("/trips", h.postTrip, approved, g.Idempotent)
	g.Driver.GET("/trips", h.driverTrips, approved)
	g.Driver.GET("/trips/:tripId", h.driverTrip, approved)
	g.Driver.POST("/trips/:tripId/start", h.tripStep(h.svc.StartTrip), approved)
	g.Driver.POST("/trips/:tripId/depart", h.tripStep(h.svc.DepartTrip), approved)
	g.Driver.POST("/trips/:tripId/complete", h.tripStep(h.svc.CompleteTrip), approved)
	g.Driver.POST("/trips/:tripId/cancel", h.cancelTrip, approved)
	g.Driver.POST("/bookings/:bookingId/arrived", h.passengerStep(h.svc.MarkArrived), approved)
	g.Driver.POST("/bookings/:bookingId/onboard", h.passengerStep(h.svc.MarkOnboard), approved)
	g.Driver.POST("/bookings/:bookingId/no-show", h.passengerStep(h.svc.MarkNoShow), approved)
	g.Driver.POST("/bookings/:bookingId/payment-received", h.paymentReceived, approved, g.Idempotent)
	g.Driver.POST("/bookings/:bookingId/sos", h.sos(true), approved)

	h.registerAdmin(g)
}

func (h *Handler) places(c echo.Context) error {
	places, err := h.svc.Places(c.Request().Context(), c.QueryParam("query"), limit(c))
	if err != nil {
		return err
	}
	items := make([]api.Place, len(places))
	for i, p := range places {
		items[i] = api.Place{Id: p.ID, Name: p.Name, NameSi: p.NameSi, NameTa: p.NameTa, Kind: api.PlaceKind(p.Kind),
			ParentName: p.ParentName, Lat: p.Lat, Lng: p.Lng}
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items})
}

func tripListItem(t service.Trip) api.TripListItem {
	out := api.TripListItem{
		Id: t.ID, TripRef: t.Ref, Origin: location(t.Origin), Destination: location(t.Destination),
		DepartureAt: t.DepartureAt.UTC(), EstArrivalAt: t.EstArrivalAt.UTC(), PricePerSeat: money(t.Price, t.Currency),
		SeatsAvailable: t.SeatsAvailable, SeatsTotal: t.SeatsTotal, SeatSelection: t.SeatSelection, Driver: driverCard(t),
	}
	out.Vehicle.VehicleType, out.Vehicle.DisplayName = api.VehicleTypeCode(t.VehicleType), t.VehicleName
	return out
}

func (h *Handler) search(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	from, _ := strconv.ParseInt(c.QueryParam("from_place_id"), 10, 32)
	to, _ := strconv.ParseInt(c.QueryParam("to_place_id"), 10, 32)
	date, err := time.Parse(time.DateOnly, c.QueryParam("date"))
	if err != nil {
		return problem.Validation(problem.FieldError{Field: "date", Code: "format", Message: "Use a date such as 2026-09-03."})
	}
	in := service.SearchInput{FromPlace: int32(from), ToPlace: int32(to), Date: date, Limit: limit(c), Cursor: c.QueryParam("cursor")}
	in.Seats, _ = strconv.Atoi(c.QueryParam("seats"))
	if v := c.QueryParam("vehicle_type"); v != "" {
		in.VehicleType = &v
	}
	trips, next, err := h.svc.Search(c.Request().Context(), me, in)
	if err != nil {
		return err
	}
	items := make([]api.TripListItem, len(trips))
	for i, t := range trips {
		items[i] = tripListItem(t)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor(next)})
}

func (h *Handler) trip(c echo.Context) error {
	id, err := pathID(c, "tripId")
	if err != nil {
		return err
	}
	t, err := h.svc.Trip(c.Request().Context(), id)
	if err != nil {
		return err
	}
	item := tripListItem(t)
	out := api.TripDetail{
		Id: item.Id, TripRef: item.TripRef, Origin: item.Origin, Destination: item.Destination, DepartureAt: item.DepartureAt,
		EstArrivalAt: item.EstArrivalAt, PricePerSeat: item.PricePerSeat, SeatsAvailable: item.SeatsAvailable, SeatsTotal: item.SeatsTotal,
		SeatSelection: item.SeatSelection, Driver: item.Driver, Status: api.TripStatus(t.Status), VehiclePlateNo: t.PlateNo, Notes: t.Notes,
	}
	out.Vehicle = item.Vehicle
	return c.JSON(http.StatusOK, out)
}

func (h *Handler) seats(c echo.Context) error {
	id, err := pathID(c, "tripId")
	if err != nil {
		return err
	}
	seats, err := h.svc.Seats(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, seatMap(service.Trip{ID: id}, seats))
}

func customerBooking(b service.CustomerBooking) api.CustomerBooking {
	t := b.Trip
	out := api.CustomerBooking{
		Id: b.ID, BookingRef: b.Ref, Status: api.BookingStatus(b.Status), SeatLabels: b.SeatLabels,
		Pickup: optLocation(b.Pickup), Dropoff: optLocation(b.Dropoff), Payment: payment(b.Booking),
		Fare: api.Fare{PricePerSeat: money(b.Price, b.Currency), SeatCount: b.SeatCount, Subtotal: money(b.Subtotal, b.Currency),
			Discount: money(b.Discount, b.Currency), Total: money(b.Total, b.Currency)},
		AllowedActions: make([]api.CustomerBookingAllowedActions, len(b.Actions)), CreatedAt: b.CreatedAt.UTC(),
		ConfirmedAt: utc(b.ConfirmedAt), CompletedAt: utc(b.CompletedAt), CancelledAt: utc(b.CancelledAt), CancelReason: b.CancelReason,
		ConversationId: b.ConversationID,
	}
	if b.CancelledBy != nil {
		by := api.CustomerBookingCancelledBy(*b.CancelledBy)
		out.CancelledBy = &by
	}
	if r := b.MyRating; r != nil {
		out.MyRating = &api.Rating{Id: r.ID, Stars: r.Stars, Comment: r.Comment, CreatedAt: r.CreatedAt.UTC()}
	}
	for i, a := range b.Actions {
		out.AllowedActions[i] = api.CustomerBookingAllowedActions(a)
	}
	out.Trip.Id, out.Trip.TripRef, out.Trip.Kind, out.Trip.Status = t.ID, t.Ref, api.CustomerBookingTripKind(t.Kind), api.TripStatus(t.Status)
	out.Trip.Origin, out.Trip.Destination = location(t.Origin), location(t.Destination)
	out.Trip.DepartureAt, out.Trip.EstArrivalAt, out.Trip.Vehicle = t.DepartureAt.UTC(), t.EstArrivalAt.UTC(), vehicleSummary(t)
	card := driverCard(t)
	out.Driver.UserId, out.Driver.DisplayName, out.Driver.Initials = card.UserId, card.DisplayName, card.Initials
	out.Driver.RatingAvg, out.Driver.RatingCount, out.Driver.Verified, out.Driver.Phone = card.RatingAvg, card.RatingCount, card.Verified, b.DriverPhone
	return out
}

func (h *Handler) book(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	var in api.BookingCreateInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	nb := service.NewBooking{TripID: in.TripId, SeatCount: in.SeatCount, Pickup: fromInput(in.Pickup), Dropoff: fromInput(in.Dropoff),
		IdempotencyKey: c.Request().Header.Get("Idempotency-Key")}
	if in.SeatNos != nil {
		nb.SeatNos = *in.SeatNos
	}
	if in.PaymentMethod != nil {
		nb.PaymentMethod = string(*in.PaymentMethod)
	}
	b, err := h.svc.Book(c.Request().Context(), me, nb)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, customerBooking(b))
}

// BookingCardAPI is a booking card in the contract's shape (Home uses it).
func BookingCardAPI(b service.BookingCard) api.BookingCard {
	t := b.Trip
	out := api.BookingCard{
		Id: b.ID, BookingRef: b.Ref, Status: api.BookingStatus(b.Status), TripKind: api.BookingCardTripKind(t.Kind),
		Origin: location(t.Origin), Destination: location(t.Destination), DepartureAt: t.DepartureAt.UTC(),
		SeatLabels: b.SeatLabels, FareTotal: money(b.Total, b.Currency), Payment: payment(b.Booking),
	}
	out.Vehicle.VehicleType, out.Vehicle.DisplayName = api.VehicleTypeCode(t.VehicleType), t.VehicleName
	return out
}

// DriverTripSummaryAPI is a posting in the contract's shape (Home uses it).
func DriverTripSummaryAPI(t service.Trip) api.DriverTripSummary { return driverTripSummary(t) }

func (h *Handler) sos(asDriver bool) echo.HandlerFunc {
	return func(c echo.Context) error {
		me, err := caller(c)
		if err != nil {
			return err
		}
		id, err := pathID(c, "bookingId")
		if err != nil {
			return err
		}
		var in api.SosInput
		if err := httpx.DecodeOptional(c, &in); err != nil {
			return err
		}
		var lat, lng *float64
		if in.Location != nil {
			lat, lng = &in.Location.Lat, &in.Location.Lng
		}
		// The note isn't stored yet: trips.sos_alerts has no column for it (open question 7).
		s, err := h.svc.RaiseSOS(c.Request().Context(), me, id, asDriver, lat, lng)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusCreated, api.SosAlert{Id: s.ID, BookingId: s.BookingID, Status: api.SosAlertStatus(s.Status),
			CreatedAt: s.CreatedAt.UTC(), EmergencyNumber: service.EmergencyNumber})
	}
}

func (h *Handler) bookings(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	cards, next, err := h.svc.CustomerBookings(c.Request().Context(), me, c.QueryParam("scope") == "past", limit(c), c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.BookingCard, len(cards))
	for i, b := range cards {
		items[i] = BookingCardAPI(b)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor(next)})
}

func (h *Handler) booking(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := pathID(c, "bookingId")
	if err != nil {
		return err
	}
	b, err := h.svc.CustomerBooking(c.Request().Context(), me, id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, customerBooking(b))
}

func (h *Handler) cancelBooking(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := pathID(c, "bookingId")
	if err != nil {
		return err
	}
	var in api.OptionalReasonInput
	if err := httpx.DecodeOptional(c, &in); err != nil {
		return err
	}
	b, err := h.svc.CancelBooking(c.Request().Context(), me, id, in.Reason)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, customerBooking(b))
}

func (h *Handler) pay(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := pathID(c, "bookingId")
	if err != nil {
		return err
	}
	var in api.PayInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	b, err := h.svc.Pay(c.Request().Context(), me, id, string(in.Method), c.Request().Header.Get("Idempotency-Key"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, customerBooking(b))
}
