package handler

import (
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/profile/service"
)

// Onboarding serves the driver onboarding endpoints.
type Onboarding struct{ svc *service.Onboarding }

// NewOnboarding returns the handler.
func NewOnboarding(svc *service.Onboarding) *Onboarding { return &Onboarding{svc: svc} }

// Register adds the routes. They need the DRIVER role but not approval (ONB).
func (h *Onboarding) Register(g httpx.Groups) {
	g.Driver.GET("/onboarding", h.status)
	g.Driver.POST("/uploads", h.createUpload)
	g.Driver.POST("/onboarding/documents", h.addDocument)
	g.Driver.POST("/onboarding/submit", h.submit)
}

func (h *Onboarding) status(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	cl, err := h.svc.Status(c.Request().Context(), p.UserID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toOnboarding(cl))
}

func (h *Onboarding) createUpload(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	var in api.UploadInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	up, err := h.svc.CreateUpload(c.Request().Context(), p.UserID, string(in.Purpose), string(in.ContentType), int64(in.SizeBytes))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, api.Upload{
		UploadId: up.ID, UploadUrl: up.URL, Method: api.UploadMethod(http.MethodPut), Headers: up.Headers, ExpiresAt: up.ExpiresAt.UTC(),
	})
}

func (h *Onboarding) addDocument(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	var in api.DriverDocumentInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	d, err := h.svc.AddDocument(c.Request().Context(), p.UserID, service.NewDocument{
		Type: string(in.DocumentType), UploadIDs: in.UploadIds, Number: in.DocumentNumber,
		IssuedOn: fromDate(in.IssuedOn), ExpiresOn: fromDate(in.ExpiresOn),
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, api.DriverDocument{
		Id: d.ID, DocumentType: api.DriverDocumentDocumentType(d.Type), Status: api.DriverDocumentStatus(d.Status),
		NumberHint: d.NumberHint, ExpiresOn: toDate(d.ExpiresOn), RejectionReason: d.RejectionReason, CreatedAt: d.CreatedAt.UTC(),
	})
}

func (h *Onboarding) submit(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	cl, err := h.svc.Submit(c.Request().Context(), p.UserID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toOnboarding(cl))
}

func toOnboarding(cl service.Checklist) api.Onboarding {
	out := api.Onboarding{
		DriverStatus: api.OnboardingDriverStatus(cl.DriverStatus), RejectionReason: cl.RejectionReason,
		CanSubmit: cl.CanSubmit, Checklist: make([]api.ChecklistItem, len(cl.Items)),
	}
	for i, it := range cl.Items {
		out.Checklist[i] = api.ChecklistItem{
			Key: api.ChecklistItemKey(it.Key), State: api.ChecklistItemState(it.State), Reason: it.Reason, ReferenceId: it.ReferenceID,
		}
	}
	return out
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
