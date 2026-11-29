// Package handler is the dispatch module's HTTP layer: the driver's shift and offers, and the
// customer's ride requests. It maps between the contract's types and the service; no rules.
package handler

import (
	"net/http"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/icarri/icarri-backend/internal/dispatch/service"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Handler serves the dispatch endpoints.
type Handler struct{ svc *service.Service }

// New returns the handler.
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// Register adds the routes. Driver routes need an approved driver (TRIP, REQ-10).
func (h *Handler) Register(g httpx.Groups) {
	approved := g.ApprovedDriver
	g.Driver.GET("/shift", h.shift, approved)
	g.Driver.PUT("/shift", h.updateShift, approved)
	g.Driver.PUT("/shift/location", h.location, approved)
	g.Driver.GET("/offers", h.offers, approved)
	g.Driver.POST("/offers/:offerId/accept", h.accept, approved)
	g.Driver.POST("/offers/:offerId/reject", h.reject, approved)

	g.Customer.POST("/ride-requests", h.createRequest, g.Idempotent)
	g.Customer.GET("/ride-requests/:requestId", h.request)
	g.Customer.POST("/ride-requests/:requestId/cancel", h.cancelRequest)
}

func caller(c echo.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

func pathID(c echo.Context, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		return uuid.Nil, problem.NotFound()
	}
	return id, nil
}

func lkr(cents *int64, currency string) *api.Money {
	if cents == nil {
		return nil
	}
	return &api.Money{AmountCents: *cents, Currency: currency}
}

func location(p service.Place) api.Location {
	return api.Location{Label: p.Label, PlaceId: p.PlaceID, Lat: p.Lat, Lng: p.Lng}
}

func shiftView(s service.Shift) api.Shift {
	out := api.Shift{Online: s.Online, WentOnlineAt: s.WentOnlineAt, LastLocationAt: s.LastSeenAt}
	if s.Online {
		id := s.ID
		out.ShiftId = &id
		v := api.VehicleSummary{VehicleType: api.VehicleTypeCode(s.Vehicle.TypeCode), DisplayName: s.Vehicle.DisplayName, PlateNo: s.Vehicle.PlateNo}
		out.Vehicle = &v
	}
	return out
}

func (h *Handler) shift(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	s, err := h.svc.Shift(c.Request().Context(), me)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, shiftView(s))
}

func (h *Handler) updateShift(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	var in api.ShiftUpdateInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	var s service.Shift
	if in.Online {
		var at *service.Point
		if in.Location != nil {
			at = &service.Point{Lat: in.Location.Lat, Lng: in.Location.Lng}
		}
		s, err = h.svc.GoOnline(c.Request().Context(), me, in.VehicleId, at)
	} else {
		s, err = h.svc.GoOffline(c.Request().Context(), me)
	}
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, shiftView(s))
}

func (h *Handler) location(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	var in api.LocationHeartbeat
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	if err := h.svc.Heartbeat(c.Request().Context(), me, service.Point{Lat: in.Lat, Lng: in.Lng}); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handler) offers(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	offers, err := h.svc.Offers(c.Request().Context(), me)
	if err != nil {
		return err
	}
	items := make([]api.DriverOffer, len(offers))
	for i, o := range offers {
		r := o.Request
		d := api.DriverOffer{Id: o.ID, Status: api.DriverOfferStatus(o.Status), ExpiresAt: o.ExpiresAt.UTC(), DistanceM: o.DistanceM, EtaSeconds: o.EtaS}
		d.RideRequest.Id, d.RideRequest.RequestRef, d.RideRequest.VehicleType = r.ID, r.Ref, api.VehicleTypeCode(r.VehicleType)
		d.RideRequest.Pickup, d.RideRequest.Dropoff, d.RideRequest.PassengerCount = location(r.Pickup), location(r.Dropoff), r.Passengers
		d.RideRequest.ScheduledFor, d.RideRequest.OfferedFare = r.ScheduledFor, lkr(r.OfferedFare, r.Currency)
		d.RideRequest.PaymentMethod = api.PaymentMethod(r.PaymentMethod)
		d.RideRequest.Customer.DisplayName = service.ShortName(o.Customer.DisplayName)
		d.RideRequest.Customer.RatingAvg, d.RideRequest.Customer.RatingCount = o.Customer.CustomerRatingAvg, o.Customer.CustomerRatingCount
		items[i] = d
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) accept(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := pathID(c, "offerId")
	if err != nil {
		return err
	}
	var in api.OfferAcceptInput
	if err := httpx.DecodeOptional(c, &in); err != nil {
		return err
	}
	var quoted *int64
	currency := ""
	if in.QuotedFare != nil {
		quoted, currency = &in.QuotedFare.AmountCents, in.QuotedFare.Currency
	}
	trip, err := h.svc.Accept(c.Request().Context(), me, id, quoted, currency)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, trip)
}

func (h *Handler) reject(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := pathID(c, "offerId")
	if err != nil {
		return err
	}
	var in api.OptionalReasonInput
	if err := httpx.DecodeOptional(c, &in); err != nil {
		return err
	}
	if err := h.svc.Reject(c.Request().Context(), me, id, in.Reason); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// RequestAPI is a ride request in the contract's shape (Home uses it).
func RequestAPI(v service.RequestView) api.CustomerRideRequest { return requestView(v) }

func requestView(v service.RequestView) api.CustomerRideRequest {
	out := api.CustomerRideRequest{
		Id: v.ID, RequestRef: v.Ref, Status: api.RideRequestStatus(v.Status), VehicleType: api.VehicleTypeCode(v.VehicleType),
		Pickup: location(v.Pickup), Dropoff: location(v.Dropoff), PassengerCount: v.Passengers, ScheduledFor: v.ScheduledFor,
		OfferedFare: lkr(v.OfferedFare, v.Currency), AgreedFare: lkr(v.AgreedFare, v.Currency), PaymentMethod: api.PaymentMethod(v.PaymentMethod),
		ExpiresAt: v.ExpiresAt.UTC(), BookingId: v.BookingID, CreatedAt: v.CreatedAt.UTC(),
	}
	if v.Driver != nil && v.AcceptedDriver != nil && v.Vehicle != nil {
		out.Driver = &struct {
			DisplayName string             `json:"display_name"`
			Initials    string             `json:"initials"`
			RatingAvg   *float64           `json:"rating_avg,omitempty"`
			RatingCount int                `json:"rating_count"`
			UserId      openapi_types.UUID `json:"user_id"`
			Vehicle     api.VehicleSummary `json:"vehicle"`
			Verified    bool               `json:"verified"`
		}{DisplayName: v.Driver.DisplayName, Initials: initials(v.Driver.DisplayName), RatingAvg: v.Driver.DriverRatingAvg,
			RatingCount: v.Driver.DriverRatingCount, UserId: *v.AcceptedDriver, Vehicle: *v.Vehicle, Verified: v.Driver.Verified}
	}
	return out
}

// initials are up to two capital initials: "Nimal Perera" → "NP".
func initials(name string) string {
	var out []rune
	for _, w := range strings.Fields(name) {
		if r := []rune(w)[0]; unicode.IsLetter(r) {
			out = append(out, unicode.ToUpper(r))
		}
		if len(out) == 2 {
			break
		}
	}
	return string(out)
}

func place(in api.LocationInput) service.Place {
	return service.Place{Label: in.Label, PlaceID: in.PlaceId, Point: service.Point{Lat: in.Lat, Lng: in.Lng}}
}

func (h *Handler) createRequest(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	var in api.RideRequestInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	nr := service.NewRequest{VehicleType: string(in.VehicleType), Pickup: place(in.Pickup), Dropoff: place(in.Dropoff),
		ScheduledFor: in.ScheduledFor, IdempotencyKey: c.Request().Header.Get("Idempotency-Key")}
	if in.PassengerCount != nil {
		nr.Passengers = *in.PassengerCount
	}
	if in.OfferedFare != nil {
		nr.OfferedFare, nr.Currency = &in.OfferedFare.AmountCents, in.OfferedFare.Currency
	}
	if in.PaymentMethod != nil {
		nr.PaymentMethod = string(*in.PaymentMethod)
	}
	v, err := h.svc.CreateRequest(c.Request().Context(), me, nr)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, requestView(v))
}

func (h *Handler) request(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := pathID(c, "requestId")
	if err != nil {
		return err
	}
	v, err := h.svc.RequestView(c.Request().Context(), me, id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, requestView(v))
}

func (h *Handler) cancelRequest(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := pathID(c, "requestId")
	if err != nil {
		return err
	}
	var in api.OptionalReasonInput
	if err := httpx.DecodeOptional(c, &in); err != nil {
		return err
	}
	v, err := h.svc.CancelRequest(c.Request().Context(), me, id, in.Reason)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, requestView(v))
}
