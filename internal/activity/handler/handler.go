// Package handler is the activity module's HTTP layer: Home for each mode and Recent Activity.
package handler

import (
	"net/http"
	"strconv"

	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/activity/service"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Handler serves Home and Recent Activity.
type Handler struct{ svc *service.Service }

// New returns the handler.
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// Register adds the routes. Driver Home needs the DRIVER role only, so drivers still onboarding
// see it (HOME-04).
func (h *Handler) Register(g httpx.Groups) {
	g.Customer.GET("/home", h.customerHome)
	g.Driver.GET("/home", h.driverHome)
	g.Me.GET("/activity", h.activity)
}

func (h *Handler) customerHome(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	home, err := h.svc.CustomerHome(c.Request().Context(), p.UserID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, home)
}

func (h *Handler) driverHome(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	home, err := h.svc.DriverHome(c.Request().Context(), p.UserID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, home)
}

func (h *Handler) activity(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	items, next, err := h.svc.Activity(c.Request().Context(), p.UserID, limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	var cursor *string
	if next != "" {
		cursor = &next
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": cursor})
}
