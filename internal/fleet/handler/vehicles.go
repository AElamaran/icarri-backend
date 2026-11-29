// Package handler is the fleet module's HTTP layer: the driver's vehicles and their documents.
// It maps between the contract's types and the service; no rules, no SQL.
package handler

import (
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/icarri/icarri-backend/internal/fleet/service"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Handler serves the fleet endpoints.
type Handler struct{ svc *service.Service }

// New returns the handler.
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// Register adds the routes. They need the DRIVER role but not approval, so drivers can register
// vehicles while onboarding (ONB).
func (h *Handler) Register(g httpx.Groups) {
	g.Ref.GET("/vehicle-types", h.vehicleTypes)
	g.Driver.GET("/vehicles", h.list)
	g.Driver.POST("/vehicles", h.create)
	g.Driver.GET("/vehicles/:vehicleId", h.get)
	g.Driver.POST("/vehicles/:vehicleId/documents", h.addDocument)
	g.Driver.POST("/vehicles/:vehicleId/submit", h.submit)
}

func (h *Handler) vehicleTypes(c echo.Context) error {
	types, err := h.svc.VehicleTypes(c.Request().Context())
	if err != nil {
		return err
	}
	items := make([]api.VehicleType, len(types))
	for i, t := range types {
		si, ta := t.NameSi, t.NameTa
		items[i] = api.VehicleType{Code: api.VehicleTypeCode(t.Code), Name: t.Name, NameSi: &si, NameTa: &ta,
			DefaultCapacity: t.DefaultCapacity, MaxCapacity: t.MaxCapacity, SeatSelection: t.SeatSelection}
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items})
}

func caller(c echo.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

func vehicleID(c echo.Context) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Param("vehicleId"))
	if err != nil {
		return uuid.Nil, problem.NotFound()
	}
	return id, nil
}

func (h *Handler) list(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	vs, err := h.svc.Vehicles(c.Request().Context(), me)
	if err != nil {
		return err
	}
	items := make([]api.Vehicle, len(vs))
	for i, v := range vs {
		items[i] = toVehicle(v)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) create(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	var in api.VehicleInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	v, err := h.svc.CreateVehicle(c.Request().Context(), me, service.NewVehicle{
		TypeCode: string(in.VehicleType), Make: in.Make, Model: in.Model, ModelYear: in.ModelYear,
		Colour: in.Colour, PlateNo: in.PlateNo, Capacity: in.PassengerCapacity,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, toVehicle(v))
}

func (h *Handler) get(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := vehicleID(c)
	if err != nil {
		return err
	}
	v, err := h.svc.Vehicle(c.Request().Context(), me, id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toVehicle(v))
}

func (h *Handler) addDocument(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := vehicleID(c)
	if err != nil {
		return err
	}
	var in api.VehicleDocumentInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	d, err := h.svc.AddDocument(c.Request().Context(), me, id, service.NewDocument{
		Type: string(in.DocumentType), UploadIDs: in.UploadIds, Number: in.DocumentNumber, ExpiresOn: fromDate(in.ExpiresOn),
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, toDocument(d))
}

func (h *Handler) submit(c echo.Context) error {
	me, err := caller(c)
	if err != nil {
		return err
	}
	id, err := vehicleID(c)
	if err != nil {
		return err
	}
	v, err := h.svc.Submit(c.Request().Context(), me, id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toVehicle(v))
}

func toVehicle(v service.Vehicle) api.Vehicle {
	isOwner := v.IsOwner
	out := api.Vehicle{
		Id: v.ID, VehicleType: api.VehicleTypeCode(v.TypeCode), Make: v.Make, Model: v.Model,
		DisplayName: v.Make + " " + v.Model, ModelYear: v.ModelYear, Colour: v.Colour, PlateNo: v.PlateNo,
		PassengerCapacity: v.Capacity, Status: api.VehicleStatus(v.Status), RejectionReason: v.RejectionReason,
		IsOwner: &isOwner, Documents: make([]api.VehicleDocument, len(v.Documents)),
	}
	if l := v.Layout; l != nil {
		out.SeatLayout = &struct {
			Cols      int `json:"cols"`
			Rows      int `json:"rows"`
			SeatCount int `json:"seat_count"`
		}{Cols: l.Cols, Rows: l.Rows, SeatCount: l.Seats}
	}
	for i, d := range v.Documents {
		out.Documents[i] = toDocument(d)
	}
	return out
}

func toDocument(d service.Document) api.VehicleDocument {
	return api.VehicleDocument{
		Id: d.ID, DocumentType: api.VehicleDocumentDocumentType(d.Type), Status: api.VehicleDocumentStatus(d.Status),
		NumberHint: d.NumberHint, ExpiresOn: toDate(d.ExpiresOn), RejectionReason: d.RejectionReason, CreatedAt: d.CreatedAt.UTC(),
	}
}

func toDate(t *time.Time) *openapi_types.Date {
	if t == nil {
		return nil
	}
	return &openapi_types.Date{Time: *t}
}

func fromDate(d *openapi_types.Date) *time.Time {
	if d == nil {
		return nil
	}
	return &d.Time
}
