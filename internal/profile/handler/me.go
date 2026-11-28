// Package handler is the profile module's HTTP layer: GET and PATCH /v1/me and the driver
// application. It maps between the contract's types and the service; no rules, no SQL.
package handler

import (
	"encoding/json"
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/profile/service"
)

// Handler serves the profile endpoints.
type Handler struct{ svc *service.Service }

// New returns the handler.
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// Register adds the routes to their endpoint groups.
func (h *Handler) Register(g httpx.Groups) {
	g.Me.GET("", h.get)
	g.Me.PATCH("", h.update)
	g.Me.POST("/driver-application", h.applyAsDriver)
}

func (h *Handler) get(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	me, err := h.svc.Me(c.Request().Context(), p.UserID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, ToAPI(me))
}

// meUpdate tells "absent" apart from "null" for the nullable fields.
type meUpdate struct {
	FullName      *string         `json:"full_name"`
	PreferredName json.RawMessage `json:"preferred_name"`
	Email         json.RawMessage `json:"email"`
	Language      *string         `json:"language"`
}

func (h *Handler) update(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	var in meUpdate
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	u := service.Update{FullName: in.FullName, Language: in.Language}
	var err error
	if u.SetPreferredName, u.PreferredName, err = nullable(in.PreferredName); err != nil {
		return err
	}
	if u.SetEmail, u.Email, err = nullable(in.Email); err != nil {
		return err
	}
	me, err := h.svc.Update(c.Request().Context(), p.UserID, u)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, ToAPI(me))
}

// nullable decodes an optional, nullable string: absent → (false, nil), null → (true, nil).
func nullable(raw json.RawMessage) (set bool, v *string, err error) {
	if raw == nil {
		return false, nil, nil
	}
	if string(raw) == "null" {
		return true, nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, nil, problem.BadRequest("The request body is not valid JSON.").WithCause(err)
	}
	return true, &s, nil
}

func (h *Handler) applyAsDriver(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	var in api.DriverApplicationInput
	if err := httpx.DecodeOptional(c, &in); err != nil {
		return err
	}
	kind := "INDIVIDUAL"
	if in.OperatorKind != nil {
		kind = string(*in.OperatorKind)
	}
	me, err := h.svc.ApplyAsDriver(c.Request().Context(), p.UserID, kind, in.BusinessName)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, ToAPI(me))
}

// ToAPI maps the service's view to the contract's Me.
func ToAPI(m service.Me) api.Me {
	out := api.Me{
		Id: m.ID, FullName: m.FullName, PreferredName: m.PreferredName, DisplayName: m.DisplayName,
		Initials: m.Initials, PhoneHint: m.PhoneHint, EmailHint: m.EmailHint,
		Language: api.MeLanguage(m.Language), Status: api.MeStatus(m.Status),
		ProfileComplete: m.ProfileComplete, IdVerified: m.IDVerified, Roles: []api.MeRoles{},
	}
	for _, r := range m.Roles {
		out.Roles = append(out.Roles, api.MeRoles(r))
	}
	out.Modes.Customer = m.CustomerMode
	if m.Driver != nil {
		kind := api.DriverModeOperatorKind(m.Driver.OperatorKind)
		out.Modes.Driver = &api.DriverMode{
			Status: api.DriverModeStatus(m.Driver.Status), OperatorKind: &kind, BusinessName: m.Driver.BusinessName,
			RatingAvg: m.Driver.RatingAvg, RatingCount: m.Driver.RatingCount,
		}
	}
	if m.Customer != nil {
		out.CustomerRating = &struct {
			RatingAvg   *float64 `json:"rating_avg,omitempty"`
			RatingCount int      `json:"rating_count"`
		}{RatingAvg: m.Customer.RatingAvg, RatingCount: m.Customer.RatingCount}
	}
	return out
}
