// Package handler is the reviews module's HTTP layer: rating the other party of a booking.
package handler

import (
	"net/http"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/reviews/service"
)

// Handler serves the rating endpoints.
type Handler struct{ svc *service.Service }

// New returns the handler.
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// Register adds the routes.
func (h *Handler) Register(g httpx.Groups) {
	g.Customer.POST("/bookings/:bookingId/rating", h.rate(false))
	g.Driver.POST("/bookings/:bookingId/rating", h.rate(true), g.ApprovedDriver)
}

func (h *Handler) rate(asDriver bool) echo.HandlerFunc {
	return func(c echo.Context) error {
		p, ok := reqctx.PrincipalFrom(c.Request().Context())
		if !ok {
			return problem.Unauthenticated()
		}
		id, err := uuid.Parse(c.Param("bookingId"))
		if err != nil {
			return problem.NotFound()
		}
		var in api.RatingInput
		if err := httpx.Decode(c, &in); err != nil {
			return err
		}
		r, err := h.svc.Rate(c.Request().Context(), p.UserID, id, asDriver, in.Stars, in.Comment)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusCreated, api.Rating{Id: r.ID, Stars: r.Stars, Comment: r.Comment, CreatedAt: r.CreatedAt.UTC()})
	}
}
