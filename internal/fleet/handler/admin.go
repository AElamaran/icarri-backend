package handler

import (
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/icarri/icarri-backend/internal/fleet/service"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Admin serves the staff vehicle endpoints.
type Admin struct{ svc *service.Admin }

// NewAdmin returns the handler.
func NewAdmin(svc *service.Admin) *Admin { return &Admin{svc: svc} }

// Register adds the routes; they need the kyc.review permission.
func (h *Admin) Register(g httpx.Groups) {
	kyc := g.Can("kyc.review")
	g.Admin.GET("/vehicles", h.list, kyc)
	g.Admin.GET("/vehicles/:vehicleId", h.get, kyc)
	g.Admin.POST("/vehicles/:vehicleId/approve", h.approve, kyc)
	g.Admin.POST("/vehicles/:vehicleId/reject", h.reject, kyc)
	g.Admin.POST("/vehicle-documents/:documentId/approve", h.reviewDocument(true), kyc)
	g.Admin.POST("/vehicle-documents/:documentId/reject", h.reviewDocument(false), kyc)

	ref := g.Can("role.grant") // reference data is for super admins
	g.Admin.GET("/vehicle-types", h.vehicleTypes, ref)
	g.Admin.PATCH("/vehicle-types/:code", h.updateVehicleType, ref)
}

func adminVehicleTypeAPI(t service.VehicleType) api.AdminVehicleType {
	si, ta := t.NameSi, t.NameTa
	return api.AdminVehicleType{Code: api.VehicleTypeCode(t.Code), Name: t.Name, NameSi: &si, NameTa: &ta,
		DefaultCapacity: t.DefaultCapacity, MaxCapacity: t.MaxCapacity, SeatSelection: t.SeatSelection,
		SortOrder: t.SortOrder, IsActive: t.Active}
}

func (h *Admin) vehicleTypes(c echo.Context) error {
	types, err := h.svc.VehicleTypes(c.Request().Context())
	if err != nil {
		return err
	}
	items := make([]api.AdminVehicleType, len(types))
	for i, t := range types {
		items[i] = adminVehicleTypeAPI(t)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items})
}

func (h *Admin) updateVehicleType(c echo.Context) error {
	var in api.VehicleTypeUpdate
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	t, err := h.svc.UpdateVehicleType(c.Request().Context(), c.Param("code"), service.VehicleTypeChange{
		Name: in.Name, NameSi: in.NameSi, NameTa: in.NameTa, DefaultCapacity: in.DefaultCapacity, MaxCap: in.MaxCapacity,
		SortOrder: in.SortOrder, Active: in.IsActive,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, adminVehicleTypeAPI(t))
}

// AdminDocumentAPI is a vehicle document in the contract's shape.
func AdminDocumentAPI(d service.AdminDocument) api.AdminDocument {
	out := api.AdminDocument{
		Id: d.ID, DocumentType: api.AdminDocumentDocumentType(d.Type), Status: api.AdminDocumentStatus(d.Status),
		NumberHint: d.NumberHint, ExpiresOn: toDate(d.ExpiresOn), RejectionReason: d.RejectionReason, CreatedAt: d.CreatedAt.UTC(),
	}
	out.Files = make([]struct {
		ContentType string             `json:"content_type"`
		FileId      openapi_types.UUID `json:"file_id"`
		SizeBytes   int                `json:"size_bytes"`
	}, len(d.Files))
	for i, f := range d.Files {
		out.Files[i].FileId, out.Files[i].ContentType, out.Files[i].SizeBytes = f.ID, f.ContentType, f.Size
	}
	return out
}

// AdminVehicleAPI is a vehicle in the contract's staff shape.
func AdminVehicleAPI(v service.AdminVehicle) api.AdminVehicle {
	out := api.AdminVehicle{
		Id: v.ID, OwnerUserId: v.OwnerID, OwnerName: v.OwnerName, VehicleType: api.VehicleTypeCode(v.TypeCode),
		DisplayName: v.Make + " " + v.Model, ModelYear: v.ModelYear, PlateNo: v.PlateNo, PassengerCapacity: v.Capacity,
		Status: api.AdminVehicleStatus(v.Status), RejectionReason: v.RejectionReason, Documents: make([]api.AdminDocument, len(v.Documents)),
	}
	for i, d := range v.Documents {
		out.Documents[i] = AdminDocumentAPI(d)
	}
	return out
}

func (h *Admin) list(c echo.Context) error {
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	vs, next, err := h.svc.Vehicles(c.Request().Context(), c.QueryParam("status"), c.QueryParam("plate_no"), limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.AdminVehicle, len(vs))
	for i, v := range vs {
		items[i] = AdminVehicleAPI(v)
	}
	var cursor *string
	if next != "" {
		cursor = &next
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": cursor})
}

func (h *Admin) id(c echo.Context, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		return uuid.Nil, problem.NotFound()
	}
	return id, nil
}

func (h *Admin) get(c echo.Context) error {
	id, err := h.id(c, "vehicleId")
	if err != nil {
		return err
	}
	v, err := h.svc.Vehicle(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, AdminVehicleAPI(v))
}

func (h *Admin) approve(c echo.Context) error {
	id, err := h.id(c, "vehicleId")
	if err != nil {
		return err
	}
	v, err := h.svc.ApproveVehicle(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, AdminVehicleAPI(v))
}

func (h *Admin) reject(c echo.Context) error {
	id, err := h.id(c, "vehicleId")
	if err != nil {
		return err
	}
	var in api.ReasonInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	v, err := h.svc.RejectVehicle(c.Request().Context(), id, in.Reason)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, AdminVehicleAPI(v))
}

func (h *Admin) reviewDocument(approve bool) echo.HandlerFunc {
	return func(c echo.Context) error {
		id, err := h.id(c, "documentId")
		if err != nil {
			return err
		}
		reason := ""
		if !approve {
			var in api.ReasonInput
			if err := httpx.Decode(c, &in); err != nil {
				return err
			}
			reason = in.Reason
		}
		d, err := h.svc.ReviewDocument(c.Request().Context(), id, approve, reason)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, AdminDocumentAPI(d))
	}
}
