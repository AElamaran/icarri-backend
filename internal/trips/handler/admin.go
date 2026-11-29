package handler

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/trips/service"
)

// registerAdmin adds the staff routes: lookups for any staff member, cancelling with
// user.suspend, SOS handling with sos.handle.
func (h *Handler) registerAdmin(g httpx.Groups) {
	g.Admin.GET("/trips", h.adminTrips)
	g.Admin.POST("/trips/:tripId/cancel", h.adminCancelTrip, g.Can("user.suspend"))
	g.Admin.GET("/bookings", h.adminBookings)
	g.Admin.POST("/bookings/:bookingId/refund", h.adminRefund, g.Can("payout.approve"), g.Idempotent)
	sos := g.Can("sos.handle")
	g.Admin.GET("/sos-alerts", h.adminSOSAlerts, sos)
	g.Admin.POST("/sos-alerts/:alertId/acknowledge", h.adminAcknowledgeSOS, sos)
	g.Admin.POST("/sos-alerts/:alertId/resolve", h.adminResolveSOS, sos)

	ref := g.Can("role.grant") // reference data is for super admins
	g.Admin.GET("/places", h.adminPlaces, ref)
	g.Admin.POST("/places", h.adminCreatePlace, ref)
	g.Admin.PATCH("/places/:placeId", h.adminUpdatePlace, ref)
}

// queryUUID reads an optional uuid query parameter (the contract has checked its format).
func queryUUID(c echo.Context, name string) (*uuid.UUID, error) {
	v := c.QueryParam(name)
	if v == "" {
		return nil, nil
	}
	id, err := uuid.Parse(v)
	if err != nil {
		return nil, problem.Validation(problem.FieldError{Field: name, Code: "format", Message: "Not a valid id."})
	}
	return &id, nil
}

func adminTripAPI(t service.Trip) api.AdminTrip {
	return api.AdminTrip{
		Id: t.ID, TripRef: t.Ref, Kind: api.AdminTripKind(t.Kind), Status: api.TripStatus(t.Status),
		DriverUserId: t.DriverID, DriverName: t.Driver.DisplayName, Vehicle: vehicleSummary(t),
		Origin: location(t.Origin), Destination: location(t.Destination), DepartureAt: t.DepartureAt.UTC(),
		SeatsTotal: t.SeatsTotal, SeatsAvailable: t.SeatsAvailable, PricePerSeat: money(t.Price, t.Currency), CancelReason: t.CancelReason,
	}
}

func adminBookingAPI(b service.AdminBooking) api.AdminBooking {
	out := api.AdminBooking{
		Id: b.ID, BookingRef: b.Ref, Status: api.BookingStatus(b.Status), TripId: b.TripID, TripRef: b.TripRef,
		CustomerUserId: b.CustomerID, CustomerName: b.Customer.DisplayName, SeatCount: b.SeatCount,
		FareTotal: money(b.Total, b.Currency), Payment: payment(b.Booking), CancelReason: b.CancelReason, CreatedAt: b.CreatedAt.UTC(),
	}
	if b.CancelledBy != nil {
		by := api.AdminBookingCancelledBy(*b.CancelledBy)
		out.CancelledBy = &by
	}
	if b.Refunded != nil {
		m := money(*b.Refunded, b.Currency)
		out.Refunded = &m
	}
	return out
}

func (h *Handler) adminRefund(c echo.Context) error {
	id, err := pathID(c, "bookingId")
	if err != nil {
		return err
	}
	var in api.RefundInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	b, err := h.svc.StaffRefund(c.Request().Context(), id, in.Amount.AmountCents, in.Amount.Currency, in.Reason, c.Request().Header.Get("Idempotency-Key"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, adminBookingAPI(b))
}

func adminSOSAPI(v service.SOSView) api.AdminSosAlert {
	out := api.AdminSosAlert{
		Id: v.ID, Status: api.AdminSosAlertStatus(v.Status), BookingId: v.BookingID, BookingRef: v.BookingRef,
		CreatedAt: v.CreatedAt.UTC(), AcknowledgedAt: utc(v.AcknowledgedAt), AcknowledgedByName: v.AcknowledgedByName,
		ResolvedAt: utc(v.ResolvedAt), ResolutionNotes: v.Notes,
	}
	out.RaisedBy.UserId, out.RaisedBy.DisplayName = v.RaisedBy, v.RaisedByName
	out.RaisedBy.Role = api.AdminSosAlertRaisedByRole(v.RaisedByRole)
	if v.Phone != "" {
		phone := v.Phone
		out.RaisedBy.Phone = &phone
	}
	if v.Lat != nil && v.Lng != nil {
		out.Location = &api.GeoPoint{Lat: *v.Lat, Lng: *v.Lng}
	}
	return out
}

func (h *Handler) adminTrips(c echo.Context) error {
	q := service.TripQuery{Ref: c.QueryParam("ref")}
	var err error
	if q.DriverID, err = queryUUID(c, "driver_user_id"); err != nil {
		return err
	}
	if d := c.QueryParam("date"); d != "" {
		day, err := time.Parse(time.DateOnly, d)
		if err != nil {
			return problem.Validation(problem.FieldError{Field: "date", Code: "format", Message: "Use YYYY-MM-DD."})
		}
		q.Date = &day
	}
	trips, next, err := h.svc.AdminTrips(c.Request().Context(), q, limit(c), c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.AdminTrip, len(trips))
	for i, t := range trips {
		items[i] = adminTripAPI(t)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor(next)})
}

func (h *Handler) adminCancelTrip(c echo.Context) error {
	id, err := pathID(c, "tripId")
	if err != nil {
		return err
	}
	var in api.ReasonInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	t, err := h.svc.StaffCancelTrip(c.Request().Context(), id, in.Reason)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, adminTripAPI(t))
}

func (h *Handler) adminBookings(c echo.Context) error {
	q := service.BookingQuery{Ref: c.QueryParam("ref")}
	var err error
	if q.CustomerID, err = queryUUID(c, "customer_user_id"); err != nil {
		return err
	}
	if q.TripID, err = queryUUID(c, "trip_id"); err != nil {
		return err
	}
	bookings, next, err := h.svc.AdminBookings(c.Request().Context(), q, limit(c), c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.AdminBooking, len(bookings))
	for i, b := range bookings {
		items[i] = adminBookingAPI(b)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor(next)})
}

func (h *Handler) adminSOSAlerts(c echo.Context) error {
	alerts, next, err := h.svc.SOSAlerts(c.Request().Context(), c.QueryParam("status"), limit(c), c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.AdminSosAlert, len(alerts))
	for i, a := range alerts {
		items[i] = adminSOSAPI(a)
	}
	// The list carries phone numbers: never cache it.
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor(next)})
}

func (h *Handler) adminAcknowledgeSOS(c echo.Context) error {
	id, err := pathID(c, "alertId")
	if err != nil {
		return err
	}
	v, err := h.svc.AcknowledgeSOS(c.Request().Context(), id)
	if err != nil {
		return err
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, adminSOSAPI(v))
}

func (h *Handler) adminResolveSOS(c echo.Context) error {
	id, err := pathID(c, "alertId")
	if err != nil {
		return err
	}
	var in api.SosResolveInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	v, err := h.svc.ResolveSOS(c.Request().Context(), id, string(in.Outcome), in.Notes)
	if err != nil {
		return err
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, adminSOSAPI(v))
}

func adminPlaceAPI(p service.AdminPlace) api.AdminPlace {
	return api.AdminPlace{
		Id: p.ID, Name: p.Name, NameSi: p.NameSi, NameTa: p.NameTa, Kind: api.AdminPlaceKind(p.Kind), ParentName: p.ParentName,
		Lat: p.Lat, Lng: p.Lng, ParentId: p.ParentID, Slug: p.Slug, PopularityRank: p.Rank, IsActive: p.Active,
	}
}

func (h *Handler) adminPlaces(c echo.Context) error {
	places, next, err := h.svc.AdminPlaces(c.Request().Context(), c.QueryParam("query"), limit(c), c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.AdminPlace, len(places))
	for i, p := range places {
		items[i] = adminPlaceAPI(p)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor(next)})
}

func (h *Handler) adminCreatePlace(c echo.Context) error {
	var in api.PlaceInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	kind := string(in.Kind)
	p, err := h.svc.CreatePlace(c.Request().Context(), service.PlaceFields{
		Name: &in.Name, NameSi: in.NameSi, NameTa: in.NameTa, Kind: &kind, Slug: &in.Slug, ParentID: in.ParentId,
		Lat: &in.Lat, Lng: &in.Lng, Rank: in.PopularityRank,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, adminPlaceAPI(p))
}

// placeUpdate tells "absent" apart from "null" for the nullable fields.
type placeUpdate struct {
	Name           *string         `json:"name"`
	NameSi         json.RawMessage `json:"name_si"`
	NameTa         json.RawMessage `json:"name_ta"`
	ParentID       json.RawMessage `json:"parent_id"`
	Lat            *float64        `json:"lat"`
	Lng            *float64        `json:"lng"`
	PopularityRank *int            `json:"popularity_rank"`
	IsActive       *bool           `json:"is_active"`
}

// nullable decodes an optional, nullable value: absent → false; null → true and nil.
func nullable[T any](raw json.RawMessage) (bool, *T, error) {
	if raw == nil {
		return false, nil, nil
	}
	if string(raw) == "null" {
		return true, nil, nil
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, nil, problem.BadRequest("The request body is not valid JSON.").WithCause(err)
	}
	return true, &v, nil
}

func (h *Handler) adminUpdatePlace(c echo.Context) error {
	id, err := strconv.ParseInt(c.Param("placeId"), 10, 32)
	if err != nil {
		return problem.NotFound()
	}
	var in placeUpdate
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	f := service.PlaceFields{Name: in.Name, Lat: in.Lat, Lng: in.Lng, Rank: in.PopularityRank, Active: in.IsActive}
	if f.SetNameSi, f.NameSi, err = nullable[string](in.NameSi); err != nil {
		return err
	}
	if f.SetNameTa, f.NameTa, err = nullable[string](in.NameTa); err != nil {
		return err
	}
	if f.SetParent, f.ParentID, err = nullable[int32](in.ParentID); err != nil {
		return err
	}
	p, err := h.svc.UpdatePlace(c.Request().Context(), int32(id), f)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, adminPlaceAPI(p))
}
