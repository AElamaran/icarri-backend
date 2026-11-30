package handler

import (
	"net/http"

	"github.com/labstack/echo/v4"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/icarri/icarri-backend/internal/identity/service"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Account serves account deletion and the legal documents in force.
type Account struct{ svc *service.Deletion }

// NewAccount returns the handler.
func NewAccount(svc *service.Deletion) *Account { return &Account{svc: svc} }

// Register adds the routes.
func (h *Account) Register(g httpx.Groups) {
	g.Me.POST("/deletion-request", h.requestDeletion)
	g.Ref.GET("/legal-documents", h.legalDocuments)
}

func (h *Account) requestDeletion(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	after, err := h.svc.RequestDeletion(c.Request().Context(), p.UserID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, api.DeletionRequestResult{Status: api.DeletionRequestResultStatus("PENDING_DELETION"), DeleteAfter: after})
}

func (h *Account) legalDocuments(c echo.Context) error {
	docs, err := h.svc.LegalDocuments(c.Request().Context())
	if err != nil {
		return err
	}
	items := make([]api.LegalDocument, len(docs))
	for i, d := range docs {
		items[i] = api.LegalDocument{DocumentType: api.LegalDocumentDocumentType(d.DocType), Version: d.Version, Url: d.URL,
			EffectiveFrom: openapi_types.Date{Time: lktime.Today(d.EffectiveAt)}} // the Sri Lanka date
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items})
}
