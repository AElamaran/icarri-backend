package handler

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/profile/service"
)

// Admin serves the staff driver endpoints.
type Admin struct{ svc *service.Admin }

// NewAdmin returns the handler.
func NewAdmin(svc *service.Admin) *Admin { return &Admin{svc: svc} }

// Register adds the routes; they need the kyc.review permission (ADM-03).
func (h *Admin) Register(g httpx.Groups) {
	kyc := g.Can("kyc.review")
	g.Admin.GET("/drivers", h.list, kyc)
	g.Admin.GET("/drivers/:userId", h.get, kyc)
	g.Admin.POST("/drivers/:userId/approve", h.approve, kyc)
	g.Admin.POST("/drivers/:userId/reject", h.withReason(h.svc.RejectDriver), kyc)
	g.Admin.POST("/drivers/:userId/suspend", h.withReason(h.svc.SuspendDriver), kyc)
	g.Admin.POST("/drivers/:userId/reinstate", h.withReason(h.svc.ReinstateDriver), kyc)
	g.Admin.POST("/driver-documents/:documentId/approve", h.reviewDocument(true), kyc)
	g.Admin.POST("/driver-documents/:documentId/reject", h.reviewDocument(false), kyc)
	g.Admin.GET("/files/:fileId/download", h.download, kyc)
	h.registerUsers(g)
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func pathUUID(c echo.Context, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		return uuid.Nil, problem.NotFound()
	}
	return id, nil
}

func summaryAPI(d service.DriverSummary) api.AdminDriverSummary {
	return api.AdminDriverSummary{
		UserId: d.UserID, FullName: d.FullName, PhoneHint: d.PhoneHint, Status: api.AdminDriverSummaryStatus(d.Status),
		OperatorKind: api.AdminDriverSummaryOperatorKind(d.OperatorKind), BusinessName: d.BusinessName, SubmittedAt: utc(d.SubmittedAt),
	}
}

func documentAPI(d service.ReviewedDocument) api.AdminDocument {
	out := api.AdminDocument{
		Id: d.ID, DocumentType: api.AdminDocumentDocumentType(d.Type), Status: api.AdminDocumentStatus(d.Status),
		IssuedOn: toDate(d.IssuedOn), ExpiresOn: toDate(d.ExpiresOn), RejectionReason: d.RejectionReason,
		ReviewedAt: utc(d.ReviewedAt), CreatedAt: d.CreatedAt.UTC(),
	}
	if d.NumberHint != "" {
		hint := d.NumberHint
		out.NumberHint = &hint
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

func driverAPI(d service.DriverDetail) api.AdminDriver {
	out := api.AdminDriver{
		UserId: d.UserID, FullName: d.FullName, PhoneHint: d.PhoneHint, Status: api.AdminDriverStatus(d.Status),
		OperatorKind: api.AdminDriverOperatorKind(d.OperatorKind), BusinessName: d.BusinessName, SubmittedAt: utc(d.SubmittedAt),
		RejectionReason: d.RejectionReason, SuspendedReason: d.SuspendedReason, ApprovedAt: utc(d.ApprovedAt),
		RatingAvg: d.RatingAvg, RatingCount: d.RatingCount, CompletedTripCount: d.CompletedTripCount,
		Documents: make([]api.AdminDocument, len(d.Documents)), Vehicles: d.Vehicles,
	}
	if d.Status != "REJECTED" {
		out.RejectionReason = nil // only the current rejection matters
	}
	for i, doc := range d.Documents {
		out.Documents[i] = documentAPI(doc)
	}
	if out.Vehicles == nil {
		out.Vehicles = []api.AdminVehicle{}
	}
	return out
}

func (h *Admin) list(c echo.Context) error {
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	drivers, next, err := h.svc.Drivers(c.Request().Context(), c.QueryParam("status"), c.QueryParam("query"), limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.AdminDriverSummary, len(drivers))
	for i, d := range drivers {
		items[i] = summaryAPI(d)
	}
	var cursor *string
	if next != "" {
		cursor = &next
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": cursor})
}

func (h *Admin) get(c echo.Context) error {
	id, err := pathUUID(c, "userId")
	if err != nil {
		return err
	}
	d, err := h.svc.Driver(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, driverAPI(d))
}

func (h *Admin) approve(c echo.Context) error {
	id, err := pathUUID(c, "userId")
	if err != nil {
		return err
	}
	d, err := h.svc.ApproveDriver(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, driverAPI(d))
}

func (h *Admin) withReason(decide func(ctx context.Context, id uuid.UUID, reason string) (service.DriverDetail, error)) echo.HandlerFunc {
	return func(c echo.Context) error {
		id, err := pathUUID(c, "userId")
		if err != nil {
			return err
		}
		var in api.ReasonInput
		if err := httpx.Decode(c, &in); err != nil {
			return err
		}
		d, err := decide(c.Request().Context(), id, in.Reason)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, driverAPI(d))
	}
}

func (h *Admin) reviewDocument(approve bool) echo.HandlerFunc {
	return func(c echo.Context) error {
		id, err := pathUUID(c, "documentId")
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
		return c.JSON(http.StatusOK, documentAPI(d))
	}
}

func (h *Admin) download(c echo.Context) error {
	id, err := pathUUID(c, "fileId")
	if err != nil {
		return err
	}
	url, expires, err := h.svc.Download(c.Request().Context(), id)
	if err != nil {
		return err
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, api.FileDownload{Url: url, ExpiresAt: expires.UTC()})
}
